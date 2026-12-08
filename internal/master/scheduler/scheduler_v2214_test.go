package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"w-ui/internal/master/store"
)

func TestB10SchedulerStampsQuotaResetUTCAt(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sched_b10.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	pAuto := store.Plan{Name: "AutoRenew-B10", ExpireAction: "auto_renew", DefaultExpireDays: 30, MonthlyResetEnabled: false}
	pMonth := store.Plan{Name: "Monthly-B10", ExpireAction: "disable", MonthlyResetEnabled: true, ResetMode: "fixed_day", ResetDay: 15}
	st.DB().Create(&pAuto)
	st.DB().Create(&pMonth)

	expiredAt := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	uAuto1 := store.User{Username: "auto1", PasswordHash: "x", UUID: "u-auto1", SubToken: "t-auto1", PlanID: pAuto.ID, Enabled: true, ExpireAt: &expiredAt, TrafficUsedBytes: 500}
	uMonth := store.User{Username: "month1", PasswordHash: "x", UUID: "u-month1", SubToken: "t-month1", PlanID: pMonth.ID, Enabled: true, TrafficUsedBytes: 800, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	st.DB().Create(&uAuto1)
	st.DB().Create(&uMonth)
	st.DB().Model(&store.User{}).Where("id = ?", uMonth.ID).Update("created_at", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))

	s := New(st, nil)
	nowRenew := time.Date(2026, 12, 8, 14, 30, 15, 0, time.UTC)
	s.EnforceExpiredUsers(ctx, nowRenew)

	var gotAuto1 store.User
	st.ReadDB().First(&gotAuto1, uAuto1.ID)
	if gotAuto1.QuotaResetUTCAt == nil || gotAuto1.QuotaResetUTCAt.UnixMilli() != nowRenew.UnixMilli() || gotAuto1.QuotaResetUTCDate != "2026-12-08" {
		t.Fatalf("B10 failed: EnforceExpiredUsers auto_renew expected QuotaResetUTCAt=%v, got %+v", nowRenew, gotAuto1)
	}

	// Monthly reset on 2026-12-15 stamps due (2026-12-15 00:00:00Z).
	_ = st.SetSetting(ctx, store.SettingLastTrafficResetDate, "2026-12-14")
	nowMonthly := time.Date(2026, 12, 15, 6, 45, 0, 0, time.UTC)
	if err := s.resetMonthlyUserTraffic(ctx, nowMonthly); err != nil {
		t.Fatalf("resetMonthlyUserTraffic failed: %v", err)
	}
	var gotMonth store.User
	st.ReadDB().First(&gotMonth, uMonth.ID)
	wantDue := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	if gotMonth.QuotaResetUTCAt == nil || !gotMonth.QuotaResetUTCAt.Equal(wantDue) || gotMonth.QuotaResetUTCDate != "2026-12-15" {
		t.Fatalf("B10 failed: monthly reset expected QuotaResetUTCAt=%v, got %+v", wantDue, gotMonth)
	}
}
