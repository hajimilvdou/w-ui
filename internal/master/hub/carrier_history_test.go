package hub

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestCarrierPruneRequiresCompleteSettings(t *testing.T) {
	h, node := metricsTestHub(t)
	var target store.ProbeTarget
	if err := h.store.DB().First(&target).Error; err != nil {
		t.Fatal(err)
	}
	tp := protocol.TelemetryPushPayload{NodeID: node.ID, Carriers: []protocol.CarrierSample{{TargetID: target.ID, RTTMs: 27}}}
	h.recordTelemetry(t.Context(), nil, tp)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h.PruneStaleCarriers(ctx)
	live, _ := h.LiveSnapshot()
	if len(live[node.ID].CarrierHistory[target.ID]) != 1 || len(live[node.ID].CarrierHistoryTS[target.ID]) != 1 {
		t.Error("取消的查询不应清除仍启用的测点历史")
	}
	if err := h.store.DB().Model(&target).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	h.PruneStaleCarriers(t.Context())
	// --- 旧配置的最后一帧可能晚于停用操作抵达 ---
	h.recordTelemetry(t.Context(), nil, tp)
	live, _ = h.LiveSnapshot()
	if len(live[node.ID].CarrierHistory) != 0 || len(live[node.ID].CarrierHistoryTS) != 0 || len(live[node.ID].LastTelemetry.Carriers) != 0 {
		t.Error("晚到的上报重新写入了已停用测点")
	}
	var count int64
	if err := h.store.DB().Model(&store.NodeLatencyLog{}).Count(&count).Error; err != nil || count != 1 {
		t.Errorf("停用后应只保留原有一条历史记录: %d, %v", count, err)
	}
	if err := h.store.DB().Model(&target).Update("enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	h.PruneStaleCarriers(t.Context())
	tp.Carriers = append([]protocol.CarrierSample{{TargetID: 999999}}, tp.Carriers...)
	h.recordTelemetry(t.Context(), nil, tp)
	live, _ = h.LiveSnapshot()
	got := live[node.ID].LastTelemetry.Carriers
	if len(got) != 1 || got[0].TargetID != target.ID || tp.Carriers[0].TargetID != 999999 {
		t.Fatal("重新启用后应只保留有效样本，且不修改原始帧")
	}
	h.ClearProbeCaches()
	live, _ = h.LiveSnapshot()
	if len(live[node.ID].LastTelemetry.Carriers) != 0 {
		t.Error("清空曲线后仍残留上一帧测点")
	}
}

func TestCarrierChangeRollbackOnIncompleteSettings(t *testing.T) {
	h, node := metricsTestHub(t)
	db := h.store.DB()
	var target store.ProbeTarget
	if err := db.First(&target).Error; err != nil {
		t.Fatal(err)
	}
	tp := protocol.TelemetryPushPayload{NodeID: node.ID, Carriers: []protocol.CarrierSample{{TargetID: target.ID, RTTMs: 42}}}
	h.recordTelemetry(t.Context(), nil, tp)
	// --- 全局列表已读取，自定义配置读取失败时不得发布部分结果 ---
	fail := errors.New("offline node read failure")
	if err := db.Callback().Query().Before("gorm:query").Register("test:fail_node_read", func(tx *gorm.DB) {
		if tx.Statement.Table == "nodes" {
			tx.AddError(fail)
		}
	}); err != nil {
		t.Fatal(err)
	}
	err := h.UpdateProbeTargets(t.Context(), func(tx *gorm.DB) error {
		return tx.Model(&target).Update("enabled", false).Error
	})
	if !errors.Is(err, fail) {
		t.Fatalf("读取配置失败应终止修改: %v", err)
	}
	if err := db.First(&target, target.ID).Error; err != nil || !target.Enabled {
		t.Fatalf("事务没有回滚: %v", err)
	}
	live, _ := h.LiveSnapshot()
	if len(live[node.ID].CarrierHistory[target.ID]) != 1 {
		t.Fatal("失败的配置变更清除了曲线")
	}
}
