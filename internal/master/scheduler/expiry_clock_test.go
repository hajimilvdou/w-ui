package scheduler

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/internal/master/store"
)

// --- 虚拟时钟推进到两次巡检之间。证书任务只等待取消，不访问网络 ---
func TestRenewalClock(t *testing.T) {
	st := openRetentionStore(t, ":memory:")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		db := st.DB()
		start := time.Now().UTC()
		due := start.Add(83 * time.Second)
		plan := store.Plan{Name: "automatic", ExpireAction: "auto_renew", DefaultExpireDays: 3}
		if err := db.Create(&plan).Error; err != nil {
			t.Fatal(err)
		}
		create := func(name string) store.User {
			t.Helper()
			expires := due
			u := store.User{Username: name, UUID: name, SubToken: name, PlanID: plan.ID, ExpireAt: &expires,
				Enabled: true, TrafficUsedBytes: 83, CreatedAt: start}
			if err := db.Create(&u).Error; err != nil {
				t.Fatal(err)
			}
			return u
		}
		auto, manual, disabled := create("auto"), create("manual"), create("disabled")
		nearby := create("nearby")
		if err := db.Model(&nearby).Update("expire_at", due.Add(time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		check := func(u store.User, expires time.Time, used int64, enabled bool) {
			t.Helper()
			var got store.User
			if err := db.First(&got, u.ID).Error; err != nil || got.ExpireAt == nil ||
				!got.ExpireAt.Equal(expires) || got.TrafficUsedBytes != used || got.Enabled != enabled {
				t.Fatalf("%s 到期时间 %v，已用 %d，启用 %v，错误 %v", u.Username, got.ExpireAt, got.TrafficUsedBytes, got.Enabled, err)
			}
		}
		if err := st.SetSetting(ctx, store.SettingLastTrafficResetDate, start.Format(time.DateOnly)); err != nil {
			t.Fatal(err)
		}
		job := New(st, nil)
		busy := false
		job.SetSubIPCertHook(func(ctx context.Context) {
			busy = true
			<-ctx.Done()
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			job.Run(ctx)
		}()
		synctest.Wait()
		time.Sleep(11 * time.Second)
		synctest.Wait()
		if !busy {
			t.Fatal("未进入证书维护任务")
		}
		later := due.AddDate(0, 0, 10)
		if err := db.Model(&manual).Update("expire_at", later).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&disabled).Update("enabled", false).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&plan).Update("default_expire_days", 7).Error; err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Until(due) - time.Nanosecond)
		synctest.Wait()
		check(auto, due, 83, true)
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		check(auto, due.AddDate(0, 0, 7), 0, true)
		check(manual, later, 83, true)
		check(disabled, due, 83, false)
		check(nearby, due.Add(time.Second), 83, true)
		time.Sleep(renewalBatchSpacing)
		synctest.Wait()
		check(nearby, due.Add(renewalBatchSpacing).AddDate(0, 0, 7), 0, true)
		// 初次扫描后新增的过期账号由五分钟巡检兜底。
		missed := create("late")
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		check(missed, start.Add(5*time.Minute).AddDate(0, 0, 7), 0, true)
		cancel()
		<-done
	})
}

// --- 迟到的旧库任务不能修改账号，末批写入失败时此前的分块也应回滚 ---
func TestRenewalClockRollback(t *testing.T) {
	st := openRetentionStore(t, ":memory:")
	db := st.DB()
	now := time.Date(2030, 1, 7, 0, 0, 0, 0, time.UTC)
	plan := store.Plan{Name: "monthly", ExpireAction: "auto_renew", DefaultExpireDays: 7}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	users := make([]store.User, userBatchSize+1)
	for i := range users {
		name := fmt.Sprintf("pending-%d", i)
		users[i] = store.User{Username: name, UUID: name, SubToken: name, PlanID: plan.ID, ExpireAt: &now, TrafficUsedBytes: 71}
	}
	if err := db.CreateInBatches(&users, 30).Error; err != nil {
		t.Fatal(err)
	}
	ids := make([]uint, len(users))
	for i := range users {
		ids[i] = users[i].ID
	}
	check := func(want int64) {
		t.Helper()
		var n int64
		if err := db.Model(&store.User{}).Where("traffic_used_bytes = 0 AND expire_at = ?", now.AddDate(0, 0, 7)).Count(&n).Error; err != nil || n != want {
			t.Fatalf("续期数量 %d，预期 %d，错误 %v", n, want, err)
		}
	}
	other := openRetentionStore(t, ":memory:")
	New(other, nil).renewScheduled(t.Context(), db, now, ids)
	check(0)
	job := New(st, nil)
	if err := db.Exec(fmt.Sprintf("CREATE TRIGGER stop_renew BEFORE UPDATE ON users WHEN OLD.id = %d BEGIN SELECT RAISE(ABORT, 'test'); END", ids[userBatchSize])).Error; err != nil {
		t.Fatal(err)
	}
	job.renewScheduled(t.Context(), db, now, ids)
	check(0)
	if err := db.Exec("DROP TRIGGER stop_renew").Error; err != nil {
		t.Fatal(err)
	}
	job.EnforceExpiredUsers(t.Context(), now)
	check(int64(len(ids)))
}
