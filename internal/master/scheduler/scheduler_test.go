package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"w-ui/internal/master/store"
)

func TestResetMonthlyUserTrafficAtomicCommitAndRollback(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sched.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	today := time.Now().UTC()
	plan := store.Plan{
		Name:                "MonthlyPlan",
		TrafficLimitBytes:   100 << 20,
		ResetDay:            today.Day(),
		MonthlyResetEnabled: true,
	}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	u := store.User{
		Username:         "alice",
		PasswordHash:     "x",
		UUID:             "uuid-sched-1",
		SubToken:         "tok-sched-1",
		PlanID:           plan.ID,
		TrafficUsedBytes: 50000,
		Enabled:          true,
	}
	if err := st.DB().Create(&u).Error; err != nil {
		t.Fatal(err)
	}

	sched := New(st, nil)

	// 1. Force a failure when writing scheduler_last_reset_date: traffic reset MUST roll back too!
	if err := st.DB().Exec(`
		CREATE TRIGGER fail_sched_marker BEFORE INSERT ON system_settings
		WHEN NEW.key = 'scheduler_last_reset_date'
		BEGIN
			SELECT RAISE(ABORT, 'simulated marker failure');
		END;
	`).Error; err != nil {
		t.Fatal(err)
	}
	sched.resetMonthlyUserTraffic(ctx, today)

	var afterFail store.User
	st.DB().First(&afterFail, u.ID)
	if afterFail.TrafficUsedBytes != 50000 {
		t.Fatalf("expected traffic_used_bytes rolled back to 50000 on marker failure, got %d", afterFail.TrafficUsedBytes)
	}
	if got := st.GetSetting(ctx, "scheduler_last_reset_date", ""); got != "" {
		t.Fatalf("expected scheduler_last_reset_date unset after failed tx, got %q", got)
	}

	// 2. Remove failure trigger and retry on the same day: both reset and marker must commit atomically.
	if err := st.DB().Exec("DROP TRIGGER fail_sched_marker").Error; err != nil {
		t.Fatal(err)
	}
	sched.resetMonthlyUserTraffic(ctx, today)

	var afterOK store.User
	st.DB().First(&afterOK, u.ID)
	if afterOK.TrafficUsedBytes != 0 {
		t.Fatalf("expected traffic_used_bytes reset to 0 on retry, got %d", afterOK.TrafficUsedBytes)
	}
	if got := st.GetSetting(ctx, "scheduler_last_reset_date", ""); got != today.Format("2006-01-02") {
		t.Fatalf("expected scheduler_last_reset_date=%s, got %q", today.Format("2006-01-02"), got)
	}

	// 3. New traffic accrued later the same day must be preserved when reset runs again.
	if err := st.DB().Model(&store.User{}).Where("id = ?", u.ID).Update("traffic_used_bytes", 12345).Error; err != nil {
		t.Fatal(err)
	}
	sched.resetMonthlyUserTraffic(ctx, today)
	var afterSecond store.User
	st.DB().First(&afterSecond, u.ID)
	if afterSecond.TrafficUsedBytes != 12345 {
		t.Fatalf("expected same-day new traffic 12345 preserved, got %d", afterSecond.TrafficUsedBytes)
	}
}

func TestQuotaResetUTCDateForZeroUsedAndAutoRenew(t *testing.T) {
	ctx := context.Background()
	st := openRetentionStore(t, ":memory:")
	db := st.DB()
	now := time.Date(2026, 7, 15, 2, 0, 0, 0, time.UTC)
	expired := now.Add(-time.Hour)
	monthly := store.Plan{Name: "Monthly", ResetDay: 15, MonthlyResetEnabled: true}
	auto := store.Plan{Name: "AutoRenew", ExpireAction: "auto_renew", DefaultExpireDays: 30}
	for _, plan := range []*store.Plan{&monthly, &auto} {
		if err := db.Create(plan).Error; err != nil {
			t.Fatal(err)
		}
	}
	// --- 两列的建表默认值均为 true，创建后显式写入 false ---
	if err := db.Model(&auto).Update("monthly_reset_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	users := []store.User{
		{Username: "zero-used", PlanID: monthly.ID, CreatedAt: now.AddDate(0, -1, 0)},
		{Username: "active", PlanID: auto.ID, TrafficUsedBytes: 999, ExpireAt: &expired},
		{Username: "disabled", PlanID: auto.ID, TrafficUsedBytes: 888, ExpireAt: &expired},
	}
	for i := range users {
		users[i].UUID = users[i].Username
		users[i].SubToken = users[i].Username
	}
	if err := db.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	disabledID := users[2].ID
	if err := db.Model(&users[2]).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	read := func(id uint) store.User {
		t.Helper()
		var got store.User
		if err := db.First(&got, id).Error; err != nil {
			t.Fatal(err)
		}
		return got
	}

	sched := New(st, nil)
	sched.EnforceExpiredUsers(ctx, now)
	if got := read(disabledID); got.Enabled || got.TrafficUsedBytes != 888 || got.ExpireAt == nil || !got.ExpireAt.Equal(expired) || got.QuotaResetUTCAt != nil {
		t.Fatal("到期巡检不应处理停用账号")
	}
	if got := read(users[1].ID); got.TrafficUsedBytes != 0 || got.QuotaResetUTCAt == nil {
		t.Fatal("到期巡检未处理启用账号")
	}
	if err := sched.resetMonthlyUserTraffic(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, user := range users {
		got := read(user.ID)
		if got.TrafficUsedBytes != 0 || got.QuotaResetUTCDate != now.Format(time.DateOnly) || got.QuotaResetUTCAt == nil {
			t.Fatalf("%s 未正确记录清零周期", got.Username)
		}
		if got.Enabled != (user.ID != disabledID) {
			t.Fatalf("%s 结算后启用状态变化", got.Username)
		}
		if user.PlanID == auto.ID && (got.ExpireAt == nil || !got.ExpireAt.Equal(now.AddDate(0, 0, 30))) {
			t.Fatalf("%s 未按套餐顺延到期日", got.Username)
		}
	}
}
