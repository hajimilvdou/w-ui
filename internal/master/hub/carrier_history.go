package hub

import (
	"context"
	"log"
	"maps"
	"slices"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- nil 表示配置尚未读到，空集合表示所有测点都已停用 ---
type carrierIDs map[uint]struct{}

func (ids carrierIDs) filter(samples []protocol.CarrierSample) []protocol.CarrierSample {
	if ids == nil {
		return samples
	}
	stale := func(c protocol.CarrierSample) bool {
		_, ok := ids[c.TargetID]
		return !ok
	}
	if !slices.ContainsFunc(samples, stale) {
		return samples
	}
	// --- 迟到的旧配置可能只影响一部分样本，不修改调用方的切片 ---
	return slices.DeleteFunc(slices.Clone(samples), stale)
}

// 调用方持有 h.mu，延迟值、时间戳和最近一帧必须使用同一份配置。
func (st *NodeLiveState) retainCarriers(active carrierIDs) {
	st.activeCarriers = active
	st.LastTelemetry.Carriers = active.filter(st.LastTelemetry.Carriers)
	maps.DeleteFunc(st.CarrierHistory, func(id uint, _ []float64) bool {
		_, keep := active[id]
		return !keep
	})
	maps.DeleteFunc(st.CarrierHistoryTS, func(id uint, _ []int64) bool {
		_, keep := active[id]
		return !keep
	})
}

// UpdateProbeTargets 将测点变更和配置读取放在同一事务中，提交后再通知节点。
// change 只通过 tx 读写数据库，避免在锁内等待网络。
func (h *Hub) UpdateProbeTargets(ctx context.Context, change func(tx *gorm.DB) error) error {
	if err := h.syncCarrierTargets(ctx, change); err != nil {
		return err
	}
	h.BroadcastConfigSync(ctx)
	h.broadcastProbeSnapshot(ctx)
	return nil
}

// PruneStaleCarriers 按当前配置清理失效曲线。查询失败时保留上一次完整状态。
func (h *Hub) PruneStaleCarriers(ctx context.Context) {
	if h.store == nil {
		return
	}
	if err := h.syncCarrierTargets(ctx, nil); err != nil {
		if ctx.Err() == nil {
			log.Printf("[hub] 刷新测点配置失败: %v", err)
		}
		return
	}
	h.broadcastProbeSnapshot(ctx)
}

func (h *Hub) syncCarrierTargets(ctx context.Context, change func(*gorm.DB) error) error {
	// --- 先等待正在落库的上报完成，再提交变更，避免删除后被旧帧写回 ---
	h.agentStoreMu.Lock()
	defer h.agentStoreMu.Unlock()
	db := h.store.ReadDB()
	if change != nil {
		db = h.store.DB()
	}
	var global []uint
	var nodes []store.Node
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if change != nil {
			if err := change(tx); err != nil {
				return err
			}
		}
		if err := tx.Model(&store.ProbeTarget{}).Where("enabled = ?", true).Pluck("id", &global).Error; err != nil {
			return err
		}
		return tx.Select("ID", "CustomTargetsJSON", "CustomTargetNextID").
			Where("custom_targets_json <> '' AND custom_targets_json <> '[]'").Find(&nodes).Error
	})
	if err != nil {
		return err
	}

	// --- 普通节点共享只读集合，仅为自定义测点构建独立索引 ---
	defaults := make(carrierIDs, len(global))
	for _, id := range global {
		defaults[id] = struct{}{}
	}
	custom := make(map[uint]carrierIDs, len(nodes))
	for _, node := range nodes {
		if targets := ResolveNodeProbeTargets(node, nil); len(targets) > 0 {
			ids := make(carrierIDs, len(targets))
			for _, target := range targets {
				ids[target.TargetID] = struct{}{}
			}
			custom[node.ID] = ids
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	for id, st := range h.liveStates {
		if st == nil {
			continue
		}
		active := custom[id]
		if active == nil {
			active = defaults
		}
		st.retainCarriers(active)
		// --- 变更已提交，待补写队列也不能带回失效测点 ---
		if b := h.metricsBuckets[id]; b != nil {
			b.latency.pending = slices.DeleteFunc(b.latency.pending, func(row store.NodeLatencyLog) bool {
				_, keep := active[row.TargetID]
				return !keep
			})
		}
	}
	return nil
}
