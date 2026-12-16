package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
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
	LineUsed          map[uint]*protocol.LineUsage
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

// ComputeQuotaRemainingBytes 用于单用户换算，批量生成配置时复用同一节点的倍率。
func ComputeQuotaRemainingBytes(u *User, nodeMult float64, now time.Time) int64 {
	return u.QuotaThreshold(billing.NewQuotaScale(nodeMult), now)
}

// QuotaThreshold 返回原始字节上报阈值，零表示不限或免费，负值表示已阻断。
func (u *User) QuotaThreshold(scale billing.QuotaScale, now time.Time) int64 {
	if u == nil {
		return 0
	}
	limit := u.EffectiveTrafficLimit()
	if limit <= 0 {
		return 0
	}
	if u.IsBlockedAt(now) {
		return -1
	}
	return scale.RawBytes(limit-u.TrafficUsedBytes, u.Plan.TrafficCalcMode)
}

// ParseNodeTrafficMode 统一网卡计费口径。无效值读取时兼容旧账本，写入时由调用方拒绝。
func ParseNodeTrafficMode(raw string) (string, bool) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "both", "up_only", "down_only", "max":
		return mode, true
	default:
		return "both", false
	}
}

// EffectiveTrafficMode 返回月用量、预测和探针展示实际采用的网卡计费口径。
func (n *Node) EffectiveTrafficMode() string {
	mode, _ := ParseNodeTrafficMode(n.TrafficCalcMode)
	return mode
}

// NICDirections 保留实测方向，仅将旧版未区分方向的剩余流量均分，奇数字节归发送侧。
func (d NodeTrafficDaily) NICDirections() (rx, tx int64) {
	rx, tx = max(0, d.NICRxBytes), max(0, d.NICTxBytes)
	if d.NICTotalBytes > rx && d.NICTotalBytes-rx > tx {
		unknown := d.NICTotalBytes - rx - tx
		rx += unknown / 2
		tx += unknown - unknown/2
	}
	return rx, tx
}

// --- 网卡、代理和链式日账与用户扣量共用事务，失败时不得推进批次水位 ---
func writeNodeTraffic(tx *gorm.DB, report *protocol.TrafficReportPayload, date string) error {
	row := NodeTrafficDaily{
		NodeID: report.NodeID, StatDate: date,
		NICTotalBytes:   max(0, report.NICDeltaBytes),
		NICRxBytes:      max(0, report.NICRxDeltaBytes),
		NICTxBytes:      max(0, report.NICTxDeltaBytes),
		ProxyTotalBytes: max(0, report.ProxyBytes),
		ChainTotalBytes: max(0, report.ChainBytes),
		PeakSpeedBps:    max(0, report.PeakSpeedBps),
	}
	if row.NICRxBytes > math.MaxInt64-row.NICTxBytes {
		return billing.ErrOverflow
	}
	if row.NICTotalBytes == 0 {
		row.NICTotalBytes = row.NICRxBytes + row.NICTxBytes
	} else if row.NICRxBytes == 0 && row.NICTxBytes == 0 {
		row.NICRxBytes, row.NICTxBytes = row.NICDirections()
	}

	// --- 在同一条 SQL 内先检查剩余空间，防止 SQLite 将溢出的整数转成浮点数 ---
	written := tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "stat_date"}, {Name: "node_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"nic_total_bytes":   gorm.Expr("nic_total_bytes + excluded.nic_total_bytes"),
			"nic_rx_bytes":      gorm.Expr("nic_rx_bytes + excluded.nic_rx_bytes"),
			"nic_tx_bytes":      gorm.Expr("nic_tx_bytes + excluded.nic_tx_bytes"),
			"proxy_total_bytes": gorm.Expr("proxy_total_bytes + excluded.proxy_total_bytes"),
			"chain_total_bytes": gorm.Expr("chain_total_bytes + excluded.chain_total_bytes"),
			"peak_speed_bps":    gorm.Expr("MAX(peak_speed_bps, excluded.peak_speed_bps)"),
		}),
		Where: clause.Where{Exprs: []clause.Expression{gorm.Expr(
			"nic_total_bytes <= ? AND nic_rx_bytes <= ? AND nic_tx_bytes <= ? AND proxy_total_bytes <= ? AND chain_total_bytes <= ?",
			math.MaxInt64-row.NICTotalBytes, math.MaxInt64-row.NICRxBytes, math.MaxInt64-row.NICTxBytes,
			math.MaxInt64-row.ProxyTotalBytes, math.MaxInt64-row.ChainTotalBytes,
		)}},
	}).Create(&row)
	if written.Error != nil {
		return fmt.Errorf("写入节点流量日账: %w", written.Error)
	}
	if written.RowsAffected != 1 {
		return fmt.Errorf("节点流量日账累计失败: %w", billing.ErrOverflow)
	}
	return nil
}

// --- 一次读取当前倍率和本次启动的计费水位。重放不更新水位，新批次与扣量一起提交 ---
func beginTrafficBatch(tx *gorm.DB, report *protocol.TrafficReportPayload, now time.Time) (multiplier float64, duplicate bool, err error) {
	var state struct {
		TrafficMultiplier float64
		LastSeq           int64
		LastBatchID       string
	}
	if err := tx.Table("nodes AS n").
		Select("n.traffic_multiplier, b.last_seq, b.last_batch_id").
		Joins("LEFT JOIN agent_report_boot_states AS b ON b.node_id = n.id AND b.xray_boot_id = ?", report.XrayBootID).
		Where("n.id = ?", report.NodeID).Take(&state).Error; err != nil {
		return 0, false, fmt.Errorf("读取节点 %d 的倍率和计费水位: %w", report.NodeID, err)
	}
	if report.Seq <= state.LastSeq || report.BatchID == state.LastBatchID {
		return state.TrafficMultiplier, true, nil
	}

	written := tx.Exec(`INSERT INTO agent_report_boot_states
		(node_id, xray_boot_id, last_seq, last_batch_id, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(node_id, xray_boot_id) DO UPDATE SET
			last_seq = excluded.last_seq, last_batch_id = excluded.last_batch_id, updated_at = excluded.updated_at`,
		report.NodeID, report.XrayBootID, report.Seq, report.BatchID, now.UTC())
	if written.Error != nil {
		return 0, false, fmt.Errorf("保存 Agent 计费水位: %w", written.Error)
	}
	if written.RowsAffected != 1 {
		return 0, false, errors.New("Agent 计费水位未推进")
	}
	return state.TrafficMultiplier, false, nil
}

// --- 优先保留有效统计日。跨日补报缺少有效日期时，先用采集时刻恢复日账归属 ---
func trafficReportTime(statDate string, capturedMS int64, now time.Time) (string, time.Time) {
	today := now.UTC().Format(time.DateOnly)
	_, err := time.Parse(time.DateOnly, statDate)
	validDay := err == nil && statDate <= today
	if capturedMS > 0 && capturedMS <= now.UnixMilli() {
		at := time.UnixMilli(capturedMS).UTC()
		if day := at.Format(time.DateOnly); !validDay || day == statDate {
			return day, at
		}
	}
	// --- 旧版无采集时刻，或日期与时刻冲突时，沿用按日判断的兼容规则 ---
	if validDay {
		return statDate, time.Time{}
	}
	return today, time.Time{}
}

// IngestTrafficReport 原子写入节点与用户流量，重复批次仅刷新当前额度和阻断名单。
func (s *Store) IngestTrafficReport(ctx context.Context, report protocol.TrafficReportPayload, now time.Time) (*IngestTrafficResult, error) {
	if report.NodeID == 0 || report.XrayBootID == "" || report.BatchID == "" || report.Seq <= 0 {
		return nil, errors.New("invalid traffic report: missing node_id, xray_boot_id, batch_id, or seq")
	}
	statDate, capturedAt := trafficReportTime(report.StatDate, report.CapturedAtUnixMS, now)

	result := &IngestTrafficResult{}

	err := s.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		nodeMult, duplicate, err := beginTrafficBatch(tx, &report, now)
		if err != nil {
			return err
		}
		result.Duplicate = duplicate
		var billedByUser map[uint]int64
		var wasBlocked map[uint]bool
		if !duplicate {
			mult := billing.NodeMultiplier(nodeMult)

			if err := writeNodeTraffic(tx, &report, statDate); err != nil {
				return err
			}

			// --- 按批读取套餐与重置时间，历史明细和本周期扣量分别统计 ---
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
			wasBlocked = make(map[uint]bool, len(userIDSet))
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
			planInboundMults := make(map[uint]map[uint]float64)
			rates := make(billing.Rates)

			type trafficDailyKey struct {
				userID    uint
				inboundID uint
			}
			userBilledTotals := make(map[uint]int64, len(userIDSet))
			trafficRows := make([]TrafficDaily, 0, len(report.UserDeltas))
			trafficRowIdx := make(map[trafficDailyKey]int, len(report.UserDeltas))
			for _, d := range report.UserDeltas {
				up := max(0, d.UpBytes)
				down := max(0, d.DownBytes)
				if d.UserID == 0 || (up == 0 && down == 0) {
					continue
				}
				effMult := mult
				policy := policies[d.UserID]
				if policy.overrides != "" {
					inbMults, cached := planInboundMults[policy.planID]
					if !cached {
						// --- 沿用旧套餐的解析规则，保留可解析的入口倍率 ---
						var ov nodeOverridesDoc
						_ = json.Unmarshal([]byte(policy.overrides), &ov)
						if len(ov.Items) > 0 {
							inbMults = make(map[uint]float64, len(ov.Items))
							for key, item := range ov.Items {
								if item.Multiplier == nil || *item.Multiplier < 0 {
									continue
								}
								rest, ok := strings.CutPrefix(key, "inb:")
								if !ok || rest == "" {
									continue
								}
								id, parseErr := strconv.ParseUint(rest, 10, 64)
								if parseErr != nil || strconv.FormatUint(id, 10) != rest {
									continue
								}
								inbMults[uint(id)] = *item.Multiplier
							}
						}
						planInboundMults[policy.planID] = inbMults
					}
					if len(inbMults) > 0 {
						if overrideMult, ok := inbMults[d.InboundID]; ok {
							effMult = overrideMult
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

			// --- 日明细保留迟到数据，当前周期只累计与用户总量同一批已确认扣量 ---
			var lines []LineUsage
			for _, row := range trafficRows {
				if row.InboundID != 0 && row.BilledBytes > 0 && policies[row.UserID].quotaEligible {
					lines = append(lines, LineUsage{UserID: row.UserID, InboundID: row.InboundID, BilledBytes: row.BilledBytes})
				}
			}
			if err := addLineUsage(tx, lines); err != nil {
				return fmt.Errorf("写入线路用量: %w", err)
			}
			billedByUser = userBilledTotals
			if err := incrementTraffic(tx, userBilledTotals); err != nil {
				return err
			}
		}

		// --- 重复上报仍刷新节点在线时间 ---
		utcNow := now.UTC()
		if err := tx.Model(&Node{}).Where("id = ?", report.NodeID).Update("last_seen_at", &utcNow).Error; err != nil {
			return fmt.Errorf("update node last_seen_at: %w", err)
		}

		// --- 在入账事务中读取最新策略。重放同样刷新全部余额，读取失败则回滚水位 ---
		if err := result.loadQuotaAck(tx, now, nodeMult, billedByUser, wasBlocked); err != nil {
			return fmt.Errorf("准备计费回执策略: %w", err)
		}
		result.LineUsed, err = NodeLineUsage(tx, report.NodeID, 0)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// --- 已启用、永不过期且不限流量的账号不会出现在回执中。其余账号沿用同一套 Go 判定 ---
func (result *IngestTrafficResult) loadQuotaAck(tx *gorm.DB, now time.Time, nodeMult float64, billed map[uint]int64, wasBlocked map[uint]bool) error {
	rows, err := tx.Table("users AS u").
		Select("u.id, u.uuid, u.username, u.enabled, u.expire_at, u.plan_id, u.traffic_used_bytes, u.traffic_limit_override, " +
			"COALESCE(p.id, 0), COALESCE(p.traffic_limit_bytes, 0), COALESCE(p.traffic_calc_mode, '')").
		Joins("LEFT JOIN plans AS p ON p.id = u.plan_id").
		Where("u.enabled IS NOT 1 OR u.expire_at IS NOT NULL OR COALESCE(u.traffic_limit_override, p.traffic_limit_bytes, 0) > 0").
		Order("u.id").Rows()
	if err != nil {
		return err
	}
	defer rows.Close()

	result.BlockedClients = make([]string, 0)
	scale := billing.NewQuotaScale(nodeMult)
	var u User
	for rows.Next() {
		if err := rows.Scan(&u.ID, &u.UUID, &u.Username, &u.Enabled, &u.ExpireAt, &u.PlanID, &u.TrafficUsedBytes, &u.TrafficLimitOverride,
			&u.Plan.ID, &u.Plan.TrafficLimitBytes, &u.Plan.TrafficCalcMode); err != nil {
			return err
		}
		if u.IsBlockedAt(now) {
			result.BlockedClients = append(result.BlockedClients, u.UUID)
			if !result.Duplicate && billed[u.ID] > 0 && !wasBlocked[u.ID] {
				result.NewlyBlockedUsers = append(result.NewlyBlockedUsers, u)
			}
		}
		rem := u.QuotaThreshold(scale, now)
		if rem != 0 {
			if result.QuotaRemaining == nil {
				result.QuotaRemaining = make(map[uint]int64)
			}
			result.QuotaRemaining[u.ID] = rem
		}
		if balance := u.QuotaBalanceAdjustment(rem); balance > 0 {
			if result.QuotaBilled == nil {
				result.QuotaBilled = make(map[uint]int64)
			}
			result.QuotaBilled[u.ID] = balance
		}
	}
	return rows.Err()
}
