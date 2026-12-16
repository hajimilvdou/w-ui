package scheduler

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/testutil"
)

func TestMonthlyResetAcrossBatches(t *testing.T) {
	st, err := store.Open(filepath.Join(testutil.TempDir(t), "reset.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx := t.Context()
	now := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	if err := st.SetSetting(ctx, store.SettingLastTrafficResetDate, "2026-02-27"); err != nil {
		t.Fatal(err)
	}
	plan := store.Plan{Name: "month-end", MonthlyResetEnabled: true, ResetMode: "fixed_day", ResetDay: 31}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	// --- 停机期间跨过二月末和自定义重置日，最后一个用户无明细 ---
	users := make([]store.User, 503)
	for i := range users {
		name := fmt.Sprintf("reset-%d", i)
		users[i] = store.User{Username: name, UUID: name, SubToken: name, PlanID: plan.ID,
			CreatedAt: now.AddDate(0, -2, 0), TrafficUsedBytes: 999}
	}
	users[501].CustomResetDay = 3
	if err := st.DB().CreateInBatches(&users, 30).Error; err != nil {
		t.Fatal(err)
	}
	var rows []store.TrafficDaily
	for _, u := range users[:502] {
		rows = append(rows,
			store.TrafficDaily{UserID: u.ID, InboundID: 1, StatDate: "2026-02-28", BilledBytes: 10},
			store.TrafficDaily{UserID: u.ID, InboundID: 1, StatDate: "2026-03-04", BilledBytes: int64(u.ID)},
			store.TrafficDaily{UserID: u.ID, InboundID: 1, StatDate: "2026-03-05", BilledBytes: 2000})
	}
	if err := st.DB().CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	writes := 0
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:count_resets", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			writes++
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := New(st, nil).resetMonthlyUserTraffic(ctx, now); err != nil {
		t.Fatal(err)
	}
	var got []store.User
	if err := st.DB().Order("id").Find(&got).Error; err != nil || len(got) != len(users) {
		t.Fatalf("读取重置结果失败: %d, %v", len(got), err)
	}
	var lines []store.LineUsage
	if err := st.DB().Order("user_id").Find(&lines).Error; err != nil || len(lines) != 502 {
		t.Fatalf("读取单线用量失败 %d, %v", len(lines), err)
	}
	for i, u := range got {
		date, used := "2026-02-28", int64(u.ID)+10
		switch i {
		case 501:
			date, used = "2026-03-03", int64(u.ID)
		case 502:
			used = 0
		}
		if used > 0 && (lines[i].UserID != u.ID || lines[i].BilledBytes != used) {
			t.Fatalf("用户 %d 单线用量 %d，预期与账号用量一致 %d", u.ID, lines[i].BilledBytes, used)
		}
		if u.QuotaResetUTCDate != date || u.TrafficUsedBytes != used {
			t.Fatalf("用户 %d 重置日期=%s，用量=%d，预期 %s 和 %d", u.ID, u.QuotaResetUTCDate, u.TrafficUsedBytes, date, used)
		}
	}
	if writes > 3 {
		t.Fatalf("两个重置日期、503 名用户执行了 %d 次更新", writes)
	}
}
