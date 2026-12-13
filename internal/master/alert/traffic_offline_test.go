package alert

import (
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func offlineAlertEngine(t *testing.T) *Engine {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	// --- 不启用任何发送通道，只核对本地事件 ---
	cfg.Channels = AlertChannels{}
	if err := SaveConfig(ctx, st, cfg); err != nil {
		t.Fatal(err)
	}
	return NewEngine(st, hub.NewHub(st))
}

func TestOfflineUsageAlertCycles(t *testing.T) {
	e := offlineAlertEngine(t)
	st, ctx := e.store, t.Context()
	node := store.Node{Name: "offline", MonthlyQuotaBytes: 100, QuotaResetDay: 12}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	count := func(want int64) {
		t.Helper()
		var got int64
		if err := st.DB().Model(&store.AlertEvent{}).Where("rule_type = ?", "traffic").Count(&got).Error; err != nil || got != want {
			t.Fatalf("流量告警 %d 条，预期 %d，错误 %v", got, want, err)
		}
	}
	now := time.Date(2025, 1, 12, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 18; i++ {
		row := store.NodeTrafficDaily{NodeID: node.ID, StatDate: now.Format(time.DateOnly), NICTotalBytes: 85}
		if err := st.DB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		e.EvaluateOnce(ctx, now)
		e.EvaluateOnce(ctx, now.Add(time.Minute))
		count(int64(i + 1))
		now = now.AddDate(0, 1, 0)
	}
	// --- 日账不可用时不触发流量告警，恢复后允许从预警升级为严重 ---
	now = now.AddDate(0, -1, 1)
	if err := st.DB().Migrator().DropTable(&store.NodeTrafficDaily{}); err != nil {
		t.Fatal(err)
	}
	state := e.stateFor(node.ID)
	state.seenOnline = true
	state.offlineStartAt = now.Add(-2 * time.Minute)
	e.EvaluateOnce(ctx, now)
	count(18)
	var offline int64
	if err := st.DB().Model(&store.AlertEvent{}).Where("rule_type = ?", "offline").Count(&offline).Error; err != nil || offline != 1 {
		t.Fatalf("日账失败时仍应记录离线告警，实际 %d，错误 %v", offline, err)
	}
	if err := st.DB().AutoMigrate(&store.NodeTrafficDaily{}); err != nil {
		t.Fatal(err)
	}
	row := store.NodeTrafficDaily{NodeID: node.ID, StatDate: now.Format(time.DateOnly), NICTotalBytes: 85}
	if err := st.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	e.EvaluateOnce(ctx, now)
	count(18)
	if err := st.DB().Model(&row).Update("nic_total_bytes", 98).Error; err != nil {
		t.Fatal(err)
	}
	e.EvaluateOnce(ctx, now)
	e.EvaluateOnce(ctx, now.Add(time.Minute))
	count(19)
	// --- 新周期直接达到严重级别，校正回预警线后不重复通知 ---
	now = now.AddDate(0, 1, 0)
	row = store.NodeTrafficDaily{NodeID: node.ID, StatDate: now.Format(time.DateOnly), NICTotalBytes: 98}
	if err := st.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	e.EvaluateOnce(ctx, now)
	if err := st.DB().Model(&row).Update("nic_total_bytes", 85).Error; err != nil {
		t.Fatal(err)
	}
	e.EvaluateOnce(ctx, now.Add(time.Minute))
	count(20)
}
