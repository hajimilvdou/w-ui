package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"w-ui/internal/master/store"
)

func TestW02MonthlyQuotaRebuildsFromDailyLedgerAndCatchesUpDowntime(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sched_w02.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// 1. Same-day billing before hourly scheduler runs must be preserved, NOT zeroed!
	plan15 := store.Plan{Name: "Day15", ResetDay: 15, MonthlyResetEnabled: true}
	plan31 := store.Plan{Name: "Day31", ResetDay: 31, MonthlyResetEnabled: true}
	st.DB().Create(&plan15)
	st.DB().Create(&plan31)

	createdOld := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	uSameDay := store.User{
		Username:         "sameday",
		PasswordHash:     "x",
		UUID:             "w02-u1",
		SubToken:         "w02-t1",
		PlanID:           plan15.ID,
		TrafficUsedBytes: 1350,
		Enabled:          true,
		CreatedAt:        createdOld,
	}
	uMissed := store.User{
		Username:         "missed",
		PasswordHash:     "x",
		UUID:             "w02-u2",
		SubToken:         "w02-t2",
		PlanID:           plan15.ID,
		TrafficUsedBytes: 5000,
		Enabled:          true,
		CreatedAt:        createdOld,
	}
	uManual := store.User{
		Username:          "manual",
		PasswordHash:      "x",
		UUID:              "w02-u3",
		SubToken:          "w02-t3",
		PlanID:            plan15.ID,
		TrafficUsedBytes:  40,
		QuotaResetUTCDate: "2026-07-16", // Already manually reset after 2026-07-15 cutoff
		Enabled:           true,
		CreatedAt:         createdOld,
	}
	uNew := store.User{
		Username:         "newbie",
		PasswordHash:     "x",
		UUID:             "w02-u4",
		SubToken:         "w02-t4",
		PlanID:           plan15.ID,
		TrafficUsedBytes: 77,
		Enabled:          true,
		CreatedAt:        time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC), // Created after 2026-07-15 cutoff
	}
	uMonthEnd := store.User{
		Username:         "monthend",
		PasswordHash:     "x",
		UUID:             "w02-u5",
		SubToken:         "w02-t5",
		PlanID:           plan31.ID,
		TrafficUsedBytes: 900,
		Enabled:          true,
		CreatedAt:        createdOld,
	}
	for _, u := range []*store.User{&uSameDay, &uMissed, &uManual, &uNew, &uMonthEnd} {
		if err := st.DB().Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Seed TrafficDaily rows.
	seedDaily := []store.TrafficDaily{
		// uSameDay: 1000 yesterday (07-14), 350 today (07-15) before scheduler ran
		{StatDate: "2026-07-14", UserID: uSameDay.ID, NodeID: 1, InboundID: 1, BilledBytes: 1000},
		{StatDate: "2026-07-15", UserID: uSameDay.ID, NodeID: 1, InboundID: 1, BilledBytes: 350},
		// uMissed: 900 before cutoff (07-14), 100 on 07-15, 250 on 07-17
		{StatDate: "2026-07-14", UserID: uMissed.ID, NodeID: 1, InboundID: 1, BilledBytes: 900},
		{StatDate: "2026-07-15", UserID: uMissed.ID, NodeID: 1, InboundID: 1, BilledBytes: 100},
		{StatDate: "2026-07-17", UserID: uMissed.ID, NodeID: 1, InboundID: 1, BilledBytes: 250},
		// uMonthEnd: Feb 28 clamping catch-up on Mar 2
		{StatDate: "2026-02-27", UserID: uMonthEnd.ID, NodeID: 1, InboundID: 1, BilledBytes: 800},
		{StatDate: "2026-02-28", UserID: uMonthEnd.ID, NodeID: 1, InboundID: 1, BilledBytes: 60},
		{StatDate: "2026-03-01", UserID: uMonthEnd.ID, NodeID: 1, InboundID: 1, BilledBytes: 40},
	}
	for _, row := range seedDaily {
		if err := st.DB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}

	sched := New(st, nil)

	// Scenario A: Month-end clamping catch-up (last=2026-02-25, now=2026-03-02 -> Feb 28 boundary!).
	if err := st.SetSetting(ctx, store.SettingLastTrafficResetDate, "2026-02-25"); err != nil {
		t.Fatal(err)
	}
	sched.resetMonthlyUserTraffic(ctx, time.Date(2026, 3, 2, 4, 0, 0, 0, time.UTC))
	var gotEnd store.User
	st.DB().First(&gotEnd, uMonthEnd.ID)
	if gotEnd.TrafficUsedBytes != 100 || gotEnd.QuotaResetUTCDate != "2026-02-28" {
		t.Fatalf("month-end catch-up mismatch: used=%d date=%q (want 100, 2026-02-28)", gotEnd.TrafficUsedBytes, gotEnd.QuotaResetUTCDate)
	}

	// Scenario B: Same-day pre-reset billing on 2026-07-15 (last=2026-07-14).
	if err := st.SetSetting(ctx, store.SettingLastTrafficResetDate, "2026-07-14"); err != nil {
		t.Fatal(err)
	}
	sched.resetMonthlyUserTraffic(ctx, time.Date(2026, 7, 15, 3, 0, 0, 0, time.UTC))
	var gotSame store.User
	st.DB().First(&gotSame, uSameDay.ID)
	if gotSame.TrafficUsedBytes != 350 || gotSame.QuotaResetUTCDate != "2026-07-15" {
		t.Fatalf("same-day reset wiped today usage: used=%d date=%q (want 350, 2026-07-15)", gotSame.TrafficUsedBytes, gotSame.QuotaResetUTCDate)
	}

	// Scenario C: Downtime crossing reset day (last=2026-07-10, now=2026-07-18).
	// Reset uMissed's quota_reset_utc_date back to "" so we test catching up from 07-10 -> 07-18 directly.
	st.DB().Model(&store.User{}).Where("id = ?", uMissed.ID).Updates(map[string]any{
		"traffic_used_bytes":   5000,
		"quota_reset_utc_date": "",
	})
	if err := st.SetSetting(ctx, store.SettingLastTrafficResetDate, "2026-07-10"); err != nil {
		t.Fatal(err)
	}
	sched.RunOnce(ctx, time.Date(2026, 7, 18, 6, 0, 0, 0, time.UTC))

	var gotMissed, gotManual, gotNew store.User
	st.DB().First(&gotMissed, uMissed.ID)
	st.DB().First(&gotManual, uManual.ID)
	st.DB().First(&gotNew, uNew.ID)

	if gotMissed.TrafficUsedBytes != 350 || gotMissed.QuotaResetUTCDate != "2026-07-15" {
		t.Fatalf("downtime catch-up mismatch: used=%d date=%q (want 350, 2026-07-15)", gotMissed.TrafficUsedBytes, gotMissed.QuotaResetUTCDate)
	}
	if gotManual.TrafficUsedBytes != 40 || gotManual.QuotaResetUTCDate != "2026-07-16" {
		t.Fatalf("manual reset user should be skipped: used=%d date=%q", gotManual.TrafficUsedBytes, gotManual.QuotaResetUTCDate)
	}
	if gotNew.TrafficUsedBytes != 77 || gotNew.QuotaResetUTCDate != "" {
		t.Fatalf("account created after cutoff should be skipped: used=%d date=%q", gotNew.TrafficUsedBytes, gotNew.QuotaResetUTCDate)
	}
}
