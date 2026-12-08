package scheduler

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

func TestX02EnforceExpiredUsersWriteTxAndOrderBarrier(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sched_x02.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	past := now.Add(-2 * time.Hour)

	pDisable := store.Plan{Name: "DisablePlan", ExpireAction: "disable", DefaultExpireDays: 30}
	pAuto := store.Plan{Name: "AutoRenewPlan", ExpireAction: "auto_renew", DefaultExpireDays: 30}
	st.DB().Create(&pDisable)
	st.DB().Create(&pAuto)

	// Simulate manual renew transaction (same pattern as admin_users.go single/batch renew).
	manualRenew := func(uid uint, days int, at time.Time) error {
		return st.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var u store.User
			if err := tx.First(&u, uid).Error; err != nil {
				return err
			}
			base := at
			if u.ExpireAt != nil && u.ExpireAt.After(base) {
				base = *u.ExpireAt
			}
			next := base.AddDate(0, 0, days)
			return tx.Model(&store.User{}).Where("id = ?", uid).Updates(map[string]any{
				"expire_at": next,
				"enabled":   true,
			}).Error
		})
	}

	// Case 1: Manual renew holds SQLite write tx FIRST and commits before EnforceExpiredUsers runs.
	// Scheduler must observe the committed renewed expire_at and NEVER disable or wipe usage!
	u1 := store.User{
		Username: "x02-dis-1", PasswordHash: "x", UUID: "x02-u1", SubToken: "x02-t1",
		PlanID: pDisable.ID, ExpireAt: &past, TrafficUsedBytes: 777, Enabled: true,
	}
	u2 := store.User{
		Username: "x02-auto-1", PasswordHash: "x", UUID: "x02-u2", SubToken: "x02-t2",
		PlanID: pAuto.ID, ExpireAt: &past, TrafficUsedBytes: 888, Enabled: true,
	}
	st.DB().Create(&u1)
	st.DB().Create(&u2)

	sched := New(st, nil)
	txStarted := make(chan struct{})
	releaseManual := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = st.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			close(txStarted)
			<-releaseManual
			for _, id := range []uint{u1.ID, u2.ID} {
				if err := tx.Model(&store.User{}).Where("id = ?", id).Updates(map[string]any{
					"expire_at": now.AddDate(0, 0, 15),
					"enabled":   true,
				}).Error; err != nil {
					return err
				}
			}
			return nil
		})
	}()
	<-txStarted
	enforceDone := make(chan struct{})
	go func() {
		sched.EnforceExpiredUsers(ctx, now)
		close(enforceDone)
	}()
	// Give EnforceExpiredUsers time to queue on SQLite's single write connection.
	time.Sleep(40 * time.Millisecond)
	close(releaseManual)
	wg.Wait()
	<-enforceDone

	var got1, got2 store.User
	st.DB().First(&got1, u1.ID)
	st.DB().First(&got2, u2.ID)
	want15 := now.AddDate(0, 0, 15)
	if !got1.Enabled || got1.ExpireAt == nil || !got1.ExpireAt.Equal(want15) || got1.TrafficUsedBytes != 777 {
		t.Fatalf("disable-plan user clobbered after manual renew: enabled=%v exp=%v used=%d", got1.Enabled, got1.ExpireAt, got1.TrafficUsedBytes)
	}
	if !got2.Enabled || got2.ExpireAt == nil || !got2.ExpireAt.Equal(want15) || got2.TrafficUsedBytes != 888 {
		t.Fatalf("auto_renew user clobbered after manual renew: enabled=%v exp=%v used=%d", got2.Enabled, got2.ExpireAt, got2.TrafficUsedBytes)
	}

	// Case 2: EnforceExpiredUsers commits FIRST, then manual renew extends from the committed expire_at.
	u3 := store.User{
		Username: "x02-auto-2", PasswordHash: "x", UUID: "x02-u3", SubToken: "x02-t3",
		PlanID: pAuto.ID, ExpireAt: &past, TrafficUsedBytes: 999, Enabled: true,
	}
	u4 := store.User{
		Username: "x02-dis-2", PasswordHash: "x", UUID: "x02-u4", SubToken: "x02-t4",
		PlanID: pDisable.ID, ExpireAt: &past, TrafficUsedBytes: 555, Enabled: true,
	}
	st.DB().Create(&u3)
	st.DB().Create(&u4)

	sched.EnforceExpiredUsers(ctx, now)
	if err := manualRenew(u3.ID, 10, now); err != nil {
		t.Fatalf("manualRenew after auto_renew failed: %v", err)
	}
	var got3, got4 store.User
	st.DB().First(&got3, u3.ID)
	st.DB().First(&got4, u4.ID)
	want40 := now.AddDate(0, 0, 40) // 30d auto_renew + 10d manual renew
	if !got3.Enabled || got3.ExpireAt == nil || !got3.ExpireAt.Equal(want40) || got3.TrafficUsedBytes != 0 {
		t.Fatalf("expected auto_renew(30d)+manual(10d)=40d and used=0, got enabled=%v exp=%v used=%d", got3.Enabled, got3.ExpireAt, got3.TrafficUsedBytes)
	}
	if got4.Enabled {
		t.Fatalf("expected expired disable-plan user disabled, still enabled")
	}

	// Case 3: Write failure mid-transaction rolls back ALL updates and does not update enforcedExpire!
	u5 := store.User{
		Username: "x02-fail-1", PasswordHash: "x", UUID: "x02-u5", SubToken: "x02-t5",
		PlanID: pDisable.ID, ExpireAt: &past, Enabled: true,
	}
	u6 := store.User{
		Username: "x02-fail-2", PasswordHash: "x", UUID: "x02-u6", SubToken: "x02-t6",
		PlanID: pDisable.ID, ExpireAt: &past, Enabled: true,
	}
	st.DB().Create(&u5)
	st.DB().Create(&u6)

	if err := st.DB().Exec(`
		CREATE TRIGGER block_x02_u6 BEFORE UPDATE ON users
		WHEN NEW.username = 'x02-fail-2'
		BEGIN SELECT RAISE(ABORT, 'injected expire write failure'); END;
	`).Error; err != nil {
		t.Fatal(err)
	}
	sched.EnforceExpiredUsers(ctx, now)

	var got5, got6 store.User
	st.DB().First(&got5, u5.ID)
	st.DB().First(&got6, u6.ID)
	if !got5.Enabled || !got6.Enabled {
		t.Fatalf("mid-tx write failure must roll back ALL users in batch, got u5=%v u6=%v", got5.Enabled, got6.Enabled)
	}
	sched.enforcedMu.Lock()
	_, recorded5 := sched.enforcedExpire[u5.ID]
	sched.enforcedMu.Unlock()
	if recorded5 {
		t.Fatal("failed transaction must NOT record u5 in enforcedExpire")
	}
}

func TestX09MonthlyQuotaFailureDefersTrafficDailyPruneUntilRecovery(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sched_x09.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// Short retention (2 days): on 2026-07-18, cutoffDate = 2026-07-16.
	// 2026-07-15 is OLDER than retention cutoffDate, yet REQUIRED for monthly reset catch-up from 2026-07-10!
	_ = st.SetSetting(ctx, store.SettingTrafficRetentionDays, "2")
	_ = st.SetSetting(ctx, store.SettingLastTrafficResetDate, "2026-07-10")

	plan := store.Plan{Name: "Monthly15", ResetDay: 15, MonthlyResetEnabled: true}
	st.DB().Create(&plan)
	u := store.User{
		Username: "x09-alice", PasswordHash: "x", UUID: "x09-u1", SubToken: "x09-t1",
		PlanID: plan.ID, TrafficUsedBytes: 9999, Enabled: true,
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	st.DB().Create(&u)

	for _, row := range []store.TrafficDaily{
		{StatDate: "2026-07-14", UserID: u.ID, NodeID: 1, InboundID: 1, BilledBytes: 5000},
		{StatDate: "2026-07-15", UserID: u.ID, NodeID: 1, InboundID: 1, BilledBytes: 400},
		{StatDate: "2026-07-17", UserID: u.ID, NodeID: 1, InboundID: 1, BilledBytes: 250},
	} {
		st.DB().Create(&row)
	}
	st.DB().Create(&store.NodeTrafficDaily{StatDate: "2026-07-14", NodeID: 1, NICTotalBytes: 300})

	// Inject failure when updating user quota during monthly reset.
	if err := st.DB().Exec(`
		CREATE TRIGGER fail_x09_user_upd BEFORE UPDATE ON users
		WHEN NEW.username = 'x09-alice'
		BEGIN SELECT RAISE(ABORT, 'injected quota rebuild failure'); END;
	`).Error; err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 7, 18, 5, 0, 0, 0, time.UTC)
	sched := New(st, nil)
	sched.RunOnce(ctx, now)

	// 1. Marker must NOT advance, user quota must NOT change, and ALL TrafficDaily rows MUST remain intact!
	if marker := st.GetSetting(ctx, store.SettingLastTrafficResetDate, ""); marker != "2026-07-10" {
		t.Fatalf("expected marker unchanged at 2026-07-10, got %q", marker)
	}
	var dailyCnt int64
	st.DB().Model(&store.TrafficDaily{}).Count(&dailyCnt)
	if dailyCnt != 3 {
		t.Fatalf("X09 failed: TrafficDaily pruned despite monthly reset failure (remaining=%d, want 3)", dailyCnt)
	}
	// NodeTrafficDaily still prunes normally.
	var nodeDailyCnt int64
	st.DB().Model(&store.NodeTrafficDaily{}).Count(&nodeDailyCnt)
	if nodeDailyCnt != 0 {
		t.Fatalf("expected NodeTrafficDaily pruned normally, remaining=%d", nodeDailyCnt)
	}

	// 2. Remove failure trigger and retry RunOnce -> quota rebuilds accurately from 07-15 + 07-17 = 650,
	//    marker advances to 2026-07-18, and NOW old TrafficDaily (< 2026-07-16) is pruned!
	if err := st.DB().Exec(`DROP TRIGGER fail_x09_user_upd`).Error; err != nil {
		t.Fatal(err)
	}
	sched.RunOnce(ctx, now)

	var got store.User
	st.DB().First(&got, u.ID)
	if got.TrafficUsedBytes != 650 || got.QuotaResetUTCDate != "2026-07-15" {
		t.Fatalf("expected rebuilt quota 650 on 2026-07-15, got used=%d date=%q", got.TrafficUsedBytes, got.QuotaResetUTCDate)
	}
	if marker := st.GetSetting(ctx, store.SettingLastTrafficResetDate, ""); marker != "2026-07-18" {
		t.Fatalf("expected marker advanced to 2026-07-18, got %q", marker)
	}
	st.DB().Model(&store.TrafficDaily{}).Count(&dailyCnt)
	if dailyCnt != 1 {
		t.Fatalf("expected only 2026-07-17 TrafficDaily kept after successful rebuild + prune, got %d", dailyCnt)
	}
}
