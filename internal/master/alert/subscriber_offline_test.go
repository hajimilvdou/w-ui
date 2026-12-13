package alert

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

// --- 直接截取待发任务，不连接通知通道 ---
func subscriberFixture(t *testing.T, size int, hasNode bool) (*Engine, []store.User, func(time.Time, string, int)) {
	t.Helper()
	e := offlineAlertEngine(t)
	if hasNode {
		if err := e.store.DB().Create(&store.Node{Name: "offline"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	plan := store.Plan{Name: "monthly", TrafficLimitBytes: 100, MonthlyResetEnabled: true, ResetDay: 15}
	if err := e.store.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	users := make([]store.User, size)
	for i := range users {
		name := fmt.Sprintf("offline-%d", i)
		users[i] = store.User{Username: name, PlanID: plan.ID, UUID: name, SubToken: name, TrafficUsedBytes: 85}
	}
	if err := e.store.DB().CreateInBatches(&users, 30).Error; err != nil {
		t.Fatal(err)
	}
	jobs := make(chan dispatchJob, 2*size+1)
	check := func(now time.Time, rule string, want int) {
		t.Helper()
		e.evaluate(t.Context(), now, jobs)
		if got := len(jobs); got != want {
			t.Errorf("%s 预期 %d 条提醒，实际 %d", now, want, got)
		}
		for len(jobs) > 0 {
			if job := <-jobs; job.notification.RuleType != rule {
				t.Fatalf("提醒类型 %s，预期 %s", job.notification.RuleType, rule)
			}
		}
	}
	return e, users, check
}

func TestOfflineSubscriberActualReset(t *testing.T) {
	e, users, check := subscriberFixture(t, 1, true)
	now := time.Date(2028, 1, 31, 23, 0, 0, 0, time.UTC)
	check(now, "sub_quota", 1)
	check(now.Add(time.Hour), "sub_quota", 0)
	reset := time.Date(2028, 2, 15, 0, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{reset, reset.Add(3 * time.Hour)} {
		if err := e.store.DB().Model(&users[0]).Updates(store.QuotaResetStamp(at)).Error; err != nil {
			t.Fatal(err)
		}
		check(at, "sub_quota", 1)
		check(at.Add(time.Minute), "sub_quota", 0)
	}
	for i, tc := range []struct{ used, want int }{{98, 1}, {85, 0}, {99, 0}} {
		if err := e.store.DB().Model(&users[0]).Update("traffic_used_bytes", tc.used).Error; err != nil {
			t.Fatal(err)
		}
		check(reset.Add(time.Duration(4+i)*time.Hour), "sub_quota", tc.want)
	}
}

func TestOfflineSubscriberNoNodes(t *testing.T) {
	_, _, check := subscriberFixture(t, 1, false)
	check(time.Now().UTC(), "sub_quota", 1)
}

func TestOfflineSubscriberExpiry(t *testing.T) {
	e, users, check := subscriberFixture(t, 1, true)
	now := time.Date(2028, 2, 22, 2, 0, 0, 0, time.UTC)
	expiry := now.AddDate(0, 0, 7)
	if err := e.store.DB().Model(&users[0]).Updates(map[string]any{"expire_at": expiry, "traffic_limit_override": 0}).Error; err != nil {
		t.Fatal(err)
	}
	check(now.Add(-time.Second), "sub_expiry", 0)
	check(now, "sub_expiry", 1)
	check(expiry.Add(-72*time.Hour), "sub_expiry", 1)
	check(expiry.Add(-24*time.Hour), "sub_expiry", 1)
	check(expiry.Add(-time.Second), "sub_expiry", 0)
	if err := e.store.DB().Model(&users[0]).Update("expire_at", expiry.Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	check(expiry, "sub_expiry", 1)
}

func TestOfflineSubscriberLargeBatch(t *testing.T) {
	_, _, check := subscriberFixture(t, 5001, true)
	now := time.Now().UTC()
	check(now, "sub_quota", 5001)
	check(now.Add(15*time.Second), "sub_quota", 0)
}

func TestOfflineSubscriberInterruptedBatch(t *testing.T) {
	e, users, check := subscriberFixture(t, 501, false)
	now := time.Now().UTC()
	check(now, "sub_quota", 501)
	if err := e.store.DB().Model(&users[0]).Update("traffic_used_bytes", 96).Error; err != nil {
		t.Fatal(err)
	}
	// --- 第一批出现升级，第二批失败，重读成功前不提交任何新状态 ---
	reads := 0
	err := e.store.ReadDB().Callback().Query().Before("gorm:query").Register("test:subscriber_read", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			reads++
			if reads == 2 {
				tx.AddError(errors.New("模拟第二批读取失败"))
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	check(now.Add(time.Minute), "sub_quota", 0)
	check(now.Add(2*time.Minute), "sub_quota", 1)
	check(now.Add(3*time.Minute), "sub_quota", 0)
}

func TestOfflineSubscriberInactive(t *testing.T) {
	e, users, check := subscriberFixture(t, 3, false)
	now := time.Now().UTC().Truncate(time.Second)
	check(now, "sub_quota", 3)
	if err := e.store.DB().Model(&users[0]).Update("expire_at", now.Add(time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.store.DB().Model(&users[1]).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.store.DB().Delete(&users[2]).Error; err != nil {
		t.Fatal(err)
	}
	check(now.Add(time.Minute), "sub_quota", 0)
	if len(e.subscribers) != 0 {
		t.Fatal("已过期、停用和删除用户不应继续占用去重记录")
	}
}
