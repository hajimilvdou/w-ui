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
