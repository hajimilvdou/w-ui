package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"w-ui/pkg/protocol"
)

// IngestTrafficResult describes the idempotent outcome of processing one Agent TrafficReport.
type IngestTrafficResult struct {
	Duplicate         bool
	BlockedClients    []string       // Authoritative blocked User UUIDs to piggyback on traffic.ack
	NewlyBlockedUsers []User         // Users newly exceeding quota in this report (pushed cluster-wide)
	QuotaRemaining    map[uint]int64 // Per-user local early-flush remaining raw-byte threshold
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
	if nodeMult <= 0 {
		return 0
	}
	scale := nodeMult
	if u.Plan.TrafficCalcMode == "double_2x" {
		scale *= 2.0
	}
	raw := int64(math.Round(float64(limit-u.TrafficUsedBytes) / scale))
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
	statDate := report.StatDate
	if len(statDate) != 10 {
		statDate = now.UTC().Format("2006-01-02")
	}

	result := &IngestTrafficResult{}

	var nodeMult float64 = 1.0
	var billedByUser map[uint]int64
	wasBlocked := make(map[uint]bool)

	err := s.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var node Node
		if err := tx.First(&node, report.NodeID).Error; err != nil {
			return fmt.Errorf("load node %d: %w", report.NodeID, err)
		}
		nodeMult = node.TrafficMultiplier

		// 1. Idempotency & monotonicity guard against stale/duplicate/replayed reports.
		var state AgentReportState
		err := tx.First(&state, "node_id = ?", report.NodeID).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil {
			if state.LastBatchID == report.BatchID {
				result.Duplicate = true
			} else if state.XrayBootID == report.XrayBootID && report.Seq <= state.LastSeq {
				// Older/out-of-order frame from the same Xray boot instance: ignore safely.
				result.Duplicate = true
			}
		}

		if !result.Duplicate {
			mult := node.TrafficMultiplier
			if mult < 0 {
				mult = 1.0
			}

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
			userPlanMap := make(map[uint]Plan, len(userIDSet))
			if len(userIDSet) > 0 {
				uids := make([]uint, 0, len(userIDSet))
				for uid := range userIDSet {
					uids = append(uids, uid)
				}
				var urows []User
				if err := tx.Preload("Plan").Where("id IN ?", uids).Find(&urows).Error; err == nil {
					for i := range urows {
						userPlanMap[urows[i].ID] = urows[i].Plan
						wasBlocked[urows[i].ID] = urows[i].IsBlockedAt(now)
					}
				}
			}
			type nodeOverrideItem struct {
				Multiplier *float64 `json:"multiplier"`
			}
			type nodeOverridesDoc struct {
				Items map[string]nodeOverrideItem `json:"items"`
			}
			planOverrides := make(map[uint]nodeOverridesDoc)

			userBilledTotals := make(map[uint]int64, len(report.UserDeltas))
			for _, d := range report.UserDeltas {
				up := maxInt64(0, d.UpBytes)
				down := maxInt64(0, d.DownBytes)
				if d.UserID == 0 || (up == 0 && down == 0) {
					continue
				}
				effMult := mult
				calcMode := "both"
				if pl, ok := userPlanMap[d.UserID]; ok {
					if pl.TrafficCalcMode != "" {
						calcMode = pl.TrafficCalcMode
					}
					ov, cached := planOverrides[pl.ID]
					if !cached {
						_ = json.Unmarshal([]byte(pl.NodeOverridesJSON), &ov)
						planOverrides[pl.ID] = ov
					}
					if item, ok := ov.Items[fmt.Sprintf("inb:%d", d.InboundID)]; ok && item.Multiplier != nil && *item.Multiplier >= 0 {
						effMult = *item.Multiplier
					}
				}
				var baseBytes int64
				switch calcMode {
				case "down_only":
					baseBytes = down
				case "up_only":
					baseBytes = up
				case "double_2x":
					baseBytes = (up + down) * 2
				default:
					baseBytes = up + down
				}
				billed := int64(math.Round(float64(baseBytes) * effMult))
				userBilledTotals[d.UserID] += billed

				td := TrafficDaily{
					StatDate:     statDate,
					UserID:       d.UserID,
					NodeID:       report.NodeID,
					InboundID:    d.InboundID,
					RawUpBytes:   up,
					RawDownBytes: down,
					BilledBytes:  billed,
				}
				if err := tx.Clauses(clause.OnConflict{
					Columns: []clause.Column{
						{Name: "stat_date"},
						{Name: "user_id"},
						{Name: "node_id"},
						{Name: "inbound_id"},
					},
					DoUpdates: clause.Assignments(map[string]any{
						"raw_up_bytes":   gorm.Expr("raw_up_bytes + ?", up),
						"raw_down_bytes": gorm.Expr("raw_down_bytes + ?", down),
						"billed_bytes":   gorm.Expr("billed_bytes + ?", billed),
					}),
				}).Create(&td).Error; err != nil {
					return fmt.Errorf("upsert traffic_daily: %w", err)
				}
			}

			billedByUser = userBilledTotals
			for uid, billed := range userBilledTotals {
				if billed <= 0 {
					continue
				}
				if err := tx.Model(&User{}).Where("id = ?", uid).
					Update("traffic_used_bytes", gorm.Expr("traffic_used_bytes + ?", billed)).Error; err != nil {
					return fmt.Errorf("increment user %d traffic: %w", uid, err)
				}
			}

			// 4. Persist watermark inside the same transaction so restarts cannot double-count.
			watermark := AgentReportState{
				NodeID:      report.NodeID,
				XrayBootID:  report.XrayBootID,
				LastSeq:     report.Seq,
				LastBatchID: report.BatchID,
				UpdatedAt:   now.UTC(),
			}
			if err := tx.Save(&watermark).Error; err != nil {
				return fmt.Errorf("save agent_report_state: %w", err)
			}
		}

		// 5. Update node heartbeat timestamp.
		utcNow := now.UTC()
		if err := tx.Model(&Node{}).Where("id = ?", report.NodeID).Update("last_seen_at", &utcNow).Error; err != nil {
			return fmt.Errorf("update node last_seen_at: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// 6. Compute authoritative blocked_clients fallback list & per-user remaining quota thresholds
	//    outside the write transaction using the concurrent WAL reader pool.
	var users []User
	if err := s.ReadDB().WithContext(ctx).Preload("Plan").Find(&users).Error; err != nil {
		return nil, fmt.Errorf("load users for blocked list: %w", err)
	}
	blocked := make([]string, 0)
	remMap := make(map[uint]int64)
	for i := range users {
		if users[i].IsBlockedAt(now) {
			blocked = append(blocked, users[i].UUID)
			if !result.Duplicate && billedByUser[users[i].ID] > 0 && !wasBlocked[users[i].ID] {
				result.NewlyBlockedUsers = append(result.NewlyBlockedUsers, users[i])
			}
		}
		if rem := ComputeQuotaRemainingBytes(&users[i], nodeMult, now); rem != 0 {
			remMap[users[i].ID] = rem
		}
	}
	result.BlockedClients = blocked
	if len(remMap) > 0 {
		result.QuotaRemaining = remMap
	}
	return result, nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
