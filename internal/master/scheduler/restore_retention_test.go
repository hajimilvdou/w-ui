package scheduler

import (
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

func TestRetentionRestoreMustWaitForNewLedgerReset(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	active := openRetentionStore(t, filepath.Join(dir, "active.db"))
	candidate := openRetentionStore(t, filepath.Join(dir, "candidate.db"))
	if err := active.SetSetting(ctx, store.SettingLastTrafficResetDate, now.Format(time.DateOnly)); err != nil {
		t.Fatal(err)
	}
	if err := candidate.SetSettings(ctx, map[string]string{
		store.SettingLastTrafficResetDate: "2026-07-10",
		store.SettingTrafficRetentionDays: "2",
	}); err != nil {
		t.Fatal(err)
	}
	// --- 旧库本月已结算，新库仍需 15 日的账本才能正确补算 ---
	plan := store.Plan{Name: "monthly", MonthlyResetEnabled: true, ResetDay: 15}
	if err := candidate.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{Username: "offline", PlanID: plan.ID, CreatedAt: now.AddDate(0, -2, 0), TrafficUsedBytes: 900}
	if err := candidate.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := candidate.DB().Create(&store.TrafficDaily{
		StatDate: "2026-07-15", UserID: user.ID, NodeID: 1, BilledBytes: 410,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := candidate.Close(); err != nil {
		t.Fatal(err)
	}
	// --- 第一张表执行完成后切库，无需定时等待或启动任何服务 ---
	switched := false
	err := active.DB().Callback().Delete().After("gorm:delete").Register("test:cutover", func(tx *gorm.DB) {
		if switched || tx.Statement.Table != "node_latency_logs" {
			return
		}
		switched = true
		if _, err := active.RestoreFromFile(ctx, candidate.DBPath(), filepath.Join(dir, "backups")); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	job := New(active, nil)
	stale := active.RetentionAt(now)
	job.RunOnce(ctx, now)
	if !switched {
		t.Fatal("未执行预定的切库操作")
	}
	checkCount := func(want int64) {
		t.Helper()
		var count int64
		if err := active.ReadDB().Model(&store.TrafficDaily{}).Count(&count).Error; err != nil || count != want {
			t.Errorf("新库应保留 %d 条日账，实际 %d 条，错误 %v", want, count, err)
		}
	}
	checkCount(1)
	if n, err := stale.PruneOldTraffic(ctx, 2, true); err == nil || n != 0 {
		t.Fatalf("过期任务应停止，实际清理 %d 条，错误 %v", n, err)
	}
	job.RunOnce(ctx, now)
	var got store.User
	if err := active.ReadDB().First(&got, user.ID).Error; err != nil || got.TrafficUsedBytes != 410 || got.QuotaResetUTCDate != "2026-07-15" {
		t.Fatalf("补算金额或日期不正确: %d, %s, %v", got.TrafficUsedBytes, got.QuotaResetUTCDate, err)
	}
	checkCount(0)
}

func TestExpiryChangesBelongToActiveDatabase(t *testing.T) {
	active := openRetentionStore(t, ":memory:")
	previous := openRetentionStore(t, ":memory:")
	job := New(active, nil)
	expired := map[uint]int64{7: 12}
	job.enforcedDB, job.enforcedExpire = previous.DB(), expired
	if !job.recordExpiryChanges(active.DB(), expired, false) {
		t.Fatal("切库后不应复用相同用户 ID 的通知记录")
	}
	if job.recordExpiryChanges(previous.DB(), nil, true) {
		t.Fatal("迟到的旧库续期结果触发了同步")
	}
	if job.recordExpiryChanges(active.DB(), expired, false) {
		t.Fatal("同一库重复到期触发了同步")
	}
	if !job.recordExpiryChanges(active.DB(), nil, true) {
		t.Fatal("当前库续期没有触发同步")
	}
}
