package scheduler

import (
	"strings"
	"testing"
	"time"

	"w-ui/internal/master/store"
)

func openRetentionStore(t *testing.T, path string) *store.Store {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestRetentionInvalidSettingsPreserveData(t *testing.T) {
	st := openRetentionStore(t, ":memory:")
	ctx := t.Context()
	now := time.Now().UTC()
	if err := st.SetSettings(ctx, map[string]string{
		store.SettingLatencyRetentionDays: "106752",
		store.SettingMetricsRetentionDays: "broken",
		store.SettingTrafficRetentionDays: "-1",
	}); err != nil {
		t.Fatal(err)
	}
	old := now.AddDate(0, 0, -120)
	records := []any{
		&store.NodeLatencyLog{NodeID: 1, TargetID: 1, SampledAt: now},
		&store.NodeMetricsHistory{NodeID: 1, SampledAt: old},
		&store.TrafficDaily{StatDate: old.Format(time.DateOnly), UserID: 1, NodeID: 1},
		&store.NodeTrafficDaily{StatDate: old.Format(time.DateOnly), NodeID: 1},
	}
	for _, row := range records {
		if err := st.DB().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := New(st, nil).pruneOldLogs(ctx, st.RetentionAt(now), true); err == nil {
		t.Error("损坏的历史保留设置应返回错误")
	}
	for _, row := range records {
		var count int64
		if err := st.ReadDB().Model(row).Count(&count).Error; err != nil || count != 1 {
			t.Errorf("无效留存设置不应删除 %T，剩余 %d 条，错误 %v", row, count, err)
		}
	}
}

func TestRetentionFailureDoesNotBlockOtherTables(t *testing.T) {
	st := openRetentionStore(t, ":memory:")
	ctx := t.Context()
	// --- UTC 日期比本地日期早一天，边界日的两类账本都要保留 ---
	now := time.Date(2026, 7, 18, 1, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	if err := st.SetSetting(ctx, store.SettingTrafficRetentionDays, "2"); err != nil {
		t.Fatal(err)
	}
	for _, date := range []string{"2026-07-14", "2026-07-15"} {
		if err := st.DB().Create(&store.TrafficDaily{StatDate: date, UserID: 1, NodeID: 1}).Error; err != nil {
			t.Fatal(err)
		}
		if err := st.DB().Create(&store.NodeTrafficDaily{StatDate: date, NodeID: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DB().Exec("CREATE TRIGGER reject_daily BEFORE DELETE ON traffic_dailies BEGIN SELECT RAISE(ABORT, 'test'); END").Error; err != nil {
		t.Fatal(err)
	}
	job := New(st, nil)
	if err := job.pruneOldLogs(ctx, st.RetentionAt(now), true); err == nil || !strings.Contains(err.Error(), "每日流量") {
		t.Fatalf("应报告日账清理错误: %v", err)
	}
	var nodes []store.NodeTrafficDaily
	if err := st.DB().Find(&nodes).Error; err != nil || len(nodes) != 1 || nodes[0].StatDate != "2026-07-15" {
		t.Fatalf("节点日账没有按 UTC 边界独立清理: %v, %+v", err, nodes)
	}
	if err := st.DB().Exec("DROP TRIGGER reject_daily").Error; err != nil {
		t.Fatal(err)
	}
	if err := job.pruneOldLogs(ctx, st.RetentionAt(now), true); err != nil {
		t.Fatal(err)
	}
	var users []store.TrafficDaily
	if err := st.DB().Find(&users).Error; err != nil || len(users) != 1 || users[0].StatDate != "2026-07-15" {
		t.Fatalf("用户日账没有按 UTC 边界清理: %v, %+v", err, users)
	}
}
