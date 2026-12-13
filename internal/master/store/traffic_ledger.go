package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"w-ui/internal/billing"
	"w-ui/pkg/protocol"
)

// --- 限制单条 SQL 的绑定参数数量，用户更新每行需要三个参数 ---
const (
	trafficReadBatchSize  = 500
	trafficWriteBatchSize = 100
)

// incrementTraffic 在调用方的入账事务中分批累加每位用户的实际扣量。
func incrementTraffic(tx *gorm.DB, totals map[uint]int64) error {
	ids := make([]uint, 0, len(totals))
	for id, billed := range totals {
		if billed > 0 {
			ids = append(ids, id)
		}
	}
	for batch := range slices.Chunk(ids, trafficWriteBatchSize) {
		args := make([]any, 0, 2*len(batch))
		for _, id := range batch {
			args = append(args, id, totals[id])
		}
		change := gorm.Expr("traffic_used_bytes + CASE id"+strings.Repeat(" WHEN ? THEN ?", len(batch))+" ELSE 0 END", args...)
		result := tx.Model(&User{}).Where("id IN ?", batch).Update("traffic_used_bytes", change)
		if result.Error != nil {
			return fmt.Errorf("批量累加用户流量: %w", result.Error)
		}
		if result.RowsAffected != int64(len(batch)) {
			return fmt.Errorf("用户流量更新不完整: 实际 %d，预期 %d", result.RowsAffected, len(batch))
		}
	}
	return nil
}

// IngestTrafficResult describes the idempotent outcome of processing one Agent TrafficReport.
type IngestTrafficResult struct {
	Duplicate         bool
	BlockedClients    []string       // Authoritative blocked User UUIDs to piggyback on traffic.ack
	NewlyBlockedUsers []User         // Users newly exceeding quota in this report (pushed cluster-wide)
	QuotaRemaining    map[uint]int64 // Per-user local early-flush remaining raw-byte threshold
	QuotaBilled       map[uint]int64 // 仅传与旧版原始字节阈值不同的正余额
}

// QuotaBalanceAdjustment 返回新版节点需要的计费字节余额，相同余额和停用状态复用原值。
func (u *User) QuotaBalanceAdjustment(raw int64) int64 {
	limit := u.EffectiveTrafficLimit()
	if raw < 0 || limit <= 0 || u.TrafficUsedBytes >= limit {
		return 0
	}
	if remaining := limit - u.TrafficUsedBytes; remaining != raw {
		return remaining
	}
	return 0
}

// ComputeQuotaRemainingBytes calculates the raw-equivalent local byte threshold before a user hits their quota on nodeMult.
// Returns 0 for unlimited (or 0x free node), -1 if already exhausted, or >=1 positive byte threshold.
func ComputeQuotaRemainingBytes(u *User, nodeMult float64, now time.Time) int64 {
	if u == nil {
		return 0
	}
	limit := u.EffectiveTrafficLimit()
	if limit <= 0 {
		return 0
	}
	if u.IsBlockedAt(now) || u.TrafficUsedBytes >= limit {
		return -1
	}
	scale := billing.NodeMultiplier(nodeMult)
	if scale == 0 {
		return 0
	}
	if u.Plan.TrafficCalcMode == "double_2x" {
		scale *= 2.0
	}
	if scale == 1 {
		return limit - u.TrafficUsedBytes
	}
	rounded := math.Round(float64(limit-u.TrafficUsedBytes) / scale)
	if rounded >= math.MaxInt64 {
		return math.MaxInt64
	}
	raw := int64(rounded)
	if raw < 1 {
		raw = 1
	}
	return raw
}

// IngestTrafficReport atomically persists a 30s Agent traffic batch with strict replay/restart protection:
//   - Checks AgentReportState (XrayBootID + Seq + BatchID) inside the transaction so Master restarts
//     or out-of-order replays NEVER double-count traffic.
//   - Applies confirmed bidirectional multiplier billing: billed = round((up + down) * node.TrafficMultiplier).
//   - Updates both NodeTrafficDaily (3-layer reconciliation) and TrafficDaily + User.TrafficUsedBytes.
//   - Computes and returns the authoritative BlockedClients list (disabled / expired / over-quota users)
//     for fallback enforcement even if proactive WSS pushes were missed during jitter.
func (s *Store) IngestTrafficReport(ctx context.Context, report protocol.TrafficReportPayload, now time.Time) (*IngestTrafficResult, error) {
	if report.NodeID == 0 || report.XrayBootID == "" || report.BatchID == "" || report.Seq <= 0 {
		return nil, errors.New("invalid traffic report: missing node_id, xray_boot_id, batch_id, or seq")
	}
	today := now.UTC().Format(time.DateOnly)
	statDate := report.StatDate
	if _, err := time.Parse(time.DateOnly, statDate); err != nil || statDate > today {
		statDate = today
	}
	var capturedAt time.Time
	if report.CapturedAtUnixMS > 0 {
		at := time.UnixMilli(report.CapturedAtUnixMS).UTC()
		if at.Format(time.DateOnly) == statDate && !at.After(now) {
			capturedAt = at
		}
	}

	result := &IngestTrafficResult{}

	var nodeMult float64 = 1.0
	var billedByUser map[uint]int64
	wasBlocked := make(map[uint]bool)

	err := s.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var node Node
		if err := tx.Select("id", "traffic_multiplier").First(&node, report.NodeID).Error; err != nil {
			return fmt.Errorf("load node %d: %w", report.NodeID, err)
		}
		nodeMult = node.TrafficMultiplier

		// 1. Idempotency & monotonicity guard per (node_id, xray_boot_id) against stale/duplicate/replayed reports.
		var state AgentReportBootState
		err := tx.Where("node_id = ? AND xray_boot_id = ?", report.NodeID, report.XrayBootID).
			Take(&state).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("读取 Agent 计费水位: %w", err)
		}
		result.Duplicate = err == nil &&
			(state.LastBatchID == report.BatchID || report.Seq <= state.LastSeq)

		if !result.Duplicate {
			mult := billing.NodeMultiplier(nodeMult)

			// 2. Upsert NodeTrafficDaily (3-layer server reconciliation: NIC vs Proxy vs Chain).
			nicDelta := maxInt64(0, report.NICDeltaBytes)
			nicRx := maxInt64(0, report.NICRxDeltaBytes)
			nicTx := maxInt64(0, report.NICTxDeltaBytes)
			if nicRx == 0 && nicTx == 0 && nicDelta > 0 {
				// Backward compatibility with older agents that only send combined nic_delta_bytes.
				nicRx = nicDelta / 2
				nicTx = nicDelta - nicRx
			}
			if nicDelta == 0 && (nicRx > 0 || nicTx > 0) {
				nicDelta = nicRx + nicTx
			}
			proxyDelta := maxInt64(0, report.ProxyBytes)
			chainDelta := maxInt64(0, report.ChainBytes)
			peakSpeed := maxInt64(0, report.PeakSpeedBps)

			nodeDaily := NodeTrafficDaily{
				StatDate:        statDate,
				NodeID:          report.NodeID,
				NICTotalBytes:   nicDelta,
				NICRxBytes:      nicRx,
				NICTxBytes:      nicTx,
				ProxyTotalBytes: proxyDelta,
				ChainTotalBytes: chainDelta,
				PeakSpeedBps:    peakSpeed,
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "stat_date"}, {Name: "node_id"}},
				DoUpdates: clause.Assignments(map[string]any{
					"nic_total_bytes":   gorm.Expr("nic_total_bytes + ?", nicDelta),
					"nic_rx_bytes":      gorm.Expr("nic_rx_bytes + ?", nicRx),
					"nic_tx_bytes":      gorm.Expr("nic_tx_bytes + ?", nicTx),
					"proxy_total_bytes": gorm.Expr("proxy_total_bytes + ?", proxyDelta),
					"chain_total_bytes": gorm.Expr("chain_total_bytes + ?", chainDelta),
					"peak_speed_bps":    gorm.Expr("CASE WHEN ? > peak_speed_bps THEN ? ELSE peak_speed_bps END", peakSpeed, peakSpeed),
				}),
			}).Create(&nodeDaily).Error; err != nil {
				return fmt.Errorf("upsert node_traffic_daily: %w", err)
			}

			// 3. Upsert per-user TrafficDaily and increment User.TrafficUsedBytes honoring Plan calc mode & per-node multiplier override.
			userIDSet := make(map[uint]struct{}, len(report.UserDeltas))
			for _, d := range report.UserDeltas {
				if d.UserID > 0 {
					userIDSet[d.UserID] = struct{}{}
				}
			}
			type billingPolicy struct {
				planID          uint
				mode, overrides string
				quotaEligible   bool
				used            int64
			}
			policies := make(map[uint]billingPolicy, len(userIDSet))
			for uids := range slices.Chunk(slices.Collect(maps.Keys(userIDSet)), trafficReadBatchSize) {
				var urows []User
				if err := tx.Select("id", "plan_id", "quota_reset_utc_date", "quota_reset_utc_at", "enabled", "expire_at",
					"traffic_used_bytes", "traffic_limit_override").
					Preload("Plan", func(plan *gorm.DB) *gorm.DB {
						return plan.Select("id", "traffic_calc_mode", "traffic_limit_bytes", "node_overrides_json")
					}).Where("id IN ?", uids).Find(&urows).Error; err != nil {
					return fmt.Errorf("读取计费用户和套餐: %w", err)
				}
				for i := range urows {
					u := &urows[i]
					dateOK := u.QuotaResetUTCDate == "" || statDate >= u.QuotaResetUTCDate
					timeOK := capturedAt.IsZero() || u.QuotaResetUTCAt == nil ||
						capturedAt.UnixMilli() >= u.QuotaResetUTCAt.UnixMilli()
					policies[u.ID] = billingPolicy{
						planID: u.Plan.ID, mode: u.Plan.TrafficCalcMode, used: u.TrafficUsedBytes,
						overrides: u.Plan.NodeOverridesJSON, quotaEligible: dateOK && timeOK,
					}
					wasBlocked[u.ID] = u.IsBlockedAt(now)
				}
			}
			type nodeOverrideItem struct {
				Multiplier *float64 `json:"multiplier"`
			}
			type nodeOverridesDoc struct {
				Items map[string]nodeOverrideItem `json:"items"`
			}
			planOverrides := make(map[uint]nodeOverridesDoc)
			rates := make(billing.Rates)

			type trafficDailyKey struct {
				userID    uint
				inboundID uint
			}
			userBilledTotals := make(map[uint]int64, len(report.UserDeltas))
			trafficRows := make([]TrafficDaily, 0, len(report.UserDeltas))
			trafficRowIdx := make(map[trafficDailyKey]int, len(report.UserDeltas))
			for _, d := range report.UserDeltas {
				up := maxInt64(0, d.UpBytes)
				down := maxInt64(0, d.DownBytes)
				if d.UserID == 0 || (up == 0 && down == 0) {
					continue
				}
				effMult := mult
				policy := policies[d.UserID]
				if policy.overrides != "" {
					ov, cached := planOverrides[policy.planID]
					if !cached {
						// --- 沿用旧套餐的解析规则，保留可解析的入口倍率 ---
						_ = json.Unmarshal([]byte(policy.overrides), &ov)
						planOverrides[policy.planID] = ov
					}
					if len(ov.Items) > 0 {
						if item, ok := ov.Items[fmt.Sprintf("inb:%d", d.InboundID)]; ok && item.Multiplier != nil && *item.Multiplier >= 0 {
							effMult = *item.Multiplier
						}
					}
				}
				billed, err := rates.Charge(policy.mode, up, down, effMult)
				if err != nil {
					return err
				}
				if policy.quotaEligible {
					total := userBilledTotals[d.UserID]
					if billed > math.MaxInt64-total || policy.used > math.MaxInt64-(total+billed) {
						return billing.ErrOverflow
					}
					userBilledTotals[d.UserID] = total + billed
				}

				key := trafficDailyKey{userID: d.UserID, inboundID: d.InboundID}
				if idx, exists := trafficRowIdx[key]; exists {
					row := &trafficRows[idx]
					if up > math.MaxInt64-row.RawUpBytes || down > math.MaxInt64-row.RawDownBytes || billed > math.MaxInt64-row.BilledBytes {
						return billing.ErrOverflow
					}
					row.RawUpBytes += up
					row.RawDownBytes += down
					row.BilledBytes += billed
				} else {
					trafficRowIdx[key] = len(trafficRows)
					trafficRows = append(trafficRows, TrafficDaily{
						StatDate:     statDate,
						UserID:       d.UserID,
						NodeID:       report.NodeID,
						InboundID:    d.InboundID,
						RawUpBytes:   up,
						RawDownBytes: down,
						BilledBytes:  billed,
					})
				}
			}

			// Bounded 100-row batch upsert for TrafficDaily (unique per stat_date, user_id, node_id, inbound_id).
			if len(trafficRows) > 0 {
				// --- SQLite 的整数相加溢出会转为浮点数，拒绝该行并回滚整个批次 ---
				written := tx.Clauses(clause.OnConflict{
					Columns: []clause.Column{
						{Name: "stat_date"},
						{Name: "user_id"},
						{Name: "node_id"},
						{Name: "inbound_id"},
					},
					DoUpdates: clause.Assignments(map[string]any{
						"raw_up_bytes":   gorm.Expr("raw_up_bytes + excluded.raw_up_bytes"),
						"raw_down_bytes": gorm.Expr("raw_down_bytes + excluded.raw_down_bytes"),
						"billed_bytes":   gorm.Expr("billed_bytes + excluded.billed_bytes"),
					}),
					Where: clause.Where{Exprs: []clause.Expression{gorm.Expr(
						"raw_up_bytes <= ? - excluded.raw_up_bytes AND raw_down_bytes <= ? - excluded.raw_down_bytes AND billed_bytes <= ? - excluded.billed_bytes",
						int64(math.MaxInt64), int64(math.MaxInt64), int64(math.MaxInt64),
					)}},
				}).CreateInBatches(&trafficRows, trafficWriteBatchSize)
				if written.Error != nil {
					return fmt.Errorf("批量写入流量日明细: %w", written.Error)
				}
				if written.RowsAffected != int64(len(trafficRows)) {
					return fmt.Errorf("流量日明细写入不完整: %d/%d", written.RowsAffected, len(trafficRows))
				}
			}

			billedByUser = userBilledTotals
			if err := incrementTraffic(tx, userBilledTotals); err != nil {
				return err
			}

			// 4. Persist per-(node_id, xray_boot_id) watermark inside the same transaction so restarts/replays cannot double-count.
			watermark := AgentReportBootState{
				NodeID:      report.NodeID,
				XrayBootID:  report.XrayBootID,
				LastSeq:     report.Seq,
				LastBatchID: report.BatchID,
				UpdatedAt:   now.UTC(),
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "node_id"}, {Name: "xray_boot_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"last_seq", "last_batch_id", "updated_at"}),
			}).Create(&watermark).Error; err != nil {
				return fmt.Errorf("保存 Agent 计费水位: %w", err)
			}
		}

		// 5. Update node heartbeat timestamp.
		utcNow := now.UTC()
		if err := tx.Model(&Node{}).Where("id = ?", report.NodeID).Update("last_seen_at", &utcNow).Error; err != nil {
			return fmt.Errorf("update node last_seen_at: %w", err)
		}

		// 6. Compute authoritative blocked_clients fallback list & per-user remaining quota thresholds
		//    inside the write transaction so a policy read failure rolls back the ledger and watermark atomically.
		var users []User
		blocked := make([]string, 0)
		remaining := make(map[uint]int64)
		if err := tx.Select("id", "uuid", "username", "enabled", "expire_at",
			"plan_id", "traffic_used_bytes", "traffic_limit_override").
			Preload("Plan", func(plan *gorm.DB) *gorm.DB {
				return plan.Select("id", "traffic_limit_bytes", "traffic_calc_mode")
			}).FindInBatches(&users, trafficReadBatchSize, func(_ *gorm.DB, _ int) error {
			for i := range users {
				u := &users[i]
				if u.IsBlockedAt(now) {
					blocked = append(blocked, u.UUID)
					if !result.Duplicate && billedByUser[u.ID] > 0 && !wasBlocked[u.ID] {
						result.NewlyBlockedUsers = append(result.NewlyBlockedUsers, *u)
					}
				}
				rem := ComputeQuotaRemainingBytes(u, nodeMult, now)
				if rem != 0 {
					remaining[u.ID] = rem
				}
				if balance := u.QuotaBalanceAdjustment(rem); balance > 0 {
					if result.QuotaBilled == nil {
						result.QuotaBilled = make(map[uint]int64)
					}
					result.QuotaBilled[u.ID] = balance
				}
			}
			return nil
		}).Error; err != nil {
			return fmt.Errorf("准备计费回执策略: %w", err)
		}
		result.BlockedClients = blocked
		if len(remaining) != 0 {
			result.QuotaRemaining = remaining
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
