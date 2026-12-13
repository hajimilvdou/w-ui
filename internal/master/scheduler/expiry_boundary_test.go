package scheduler

import (
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestExpiryCoincidesWithMonthlyReset(t *testing.T) {
	st := openRetentionStore(t, ":memory:")
	ctx := t.Context()
	now := time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)
	if err := st.SetSetting(ctx, store.SettingLastTrafficResetDate, "2028-02-28"); err != nil {
		t.Fatal(err)
	}
	plan := store.Plan{Name: "monthly", ExpireAction: "auto_renew", DefaultExpireDays: 14, ResetDay: 31, MonthlyResetEnabled: true}
	node := store.Node{Name: "offline", TrafficMultiplier: 1}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{Username: "boundary", Enabled: true, PlanID: plan.ID, ExpireAt: &now, CreatedAt: now.AddDate(0, -2, 0), TrafficUsedBytes: 800}
	if err := st.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if !user.ProxyEnabledAt(now.Add(-time.Nanosecond)) || user.ProxyEnabledAt(now) {
		t.Error("到期边界应为有效期的第一个无效时刻")
	}
	job := New(st, nil)
	job.RunOnce(ctx, now)
	// --- 31 日在闰年二月落到 29 日，恰好也是自动续期时刻 ---
	captured := now.Add(time.Second)
	_, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "offline", BatchID: "usage", Seq: 1,
		CapturedAtUnixMS: captured.UnixMilli(), StatDate: captured.Format(time.DateOnly),
		UserDeltas: []protocol.UserTrafficDelta{{UserID: user.ID, InboundID: 1, UpBytes: 130, DownBytes: 280}},
	}, captured)
	if err != nil {
		t.Fatal(err)
	}
	job.EnforceExpiredUsers(ctx, now.Add(5*time.Minute))
	var got store.User
	if err := st.ReadDB().First(&got, user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.TrafficUsedBytes != 410 || got.QuotaResetUTCAt == nil || !got.QuotaResetUTCAt.Equal(now) ||
		got.ExpireAt == nil || !got.ExpireAt.Equal(now.AddDate(0, 0, 14)) {
		t.Errorf("新周期用量 %d，重置时间 %v，到期时间 %v", got.TrafficUsedBytes, got.QuotaResetUTCAt, got.ExpireAt)
	}
}

// --- 旧套餐续期日超出可表示范围时，不能拖住其他套餐的到期处理和月度重置 ---
func TestExpiryInvalidPeriodIsolation(t *testing.T) {
	st := openRetentionStore(t, ":memory:")
	db, ctx := st.DB(), t.Context()
	now := time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC)
	plans := []store.Plan{
		{Name: "overflow", ExpireAction: "auto_renew", DefaultExpireDays: 999999999},
		{Name: "negative", ExpireAction: "auto_renew", DefaultExpireDays: -1},
		{Name: "normal", ExpireAction: "auto_renew", DefaultExpireDays: 7},
		{Name: "disabled", ExpireAction: "disable"},
		{Name: "monthly", MonthlyResetEnabled: true, ResetDay: 1},
	}
	if err := db.Create(&plans).Error; err != nil {
		t.Fatal(err)
	}
	users := make([]store.User, len(plans))
	for i, p := range plans {
		users[i] = store.User{Username: p.Name, UUID: p.Name, SubToken: p.Name, PlanID: p.ID,
			ExpireAt: &now, TrafficUsedBytes: 57, CreatedAt: now.AddDate(0, -1, 0)}
	}
	users[4].ExpireAt = nil
	if err := db.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	read := func(i int) store.User {
		t.Helper()
		var got store.User
		if err := db.First(&got, users[i].ID).Error; err != nil {
			t.Fatal(err)
		}
		return got
	}
	job := New(st, nil)
	job.EnforceExpiredUsers(ctx, now)
	if got := read(2); got.ExpireAt == nil || !got.ExpireAt.Equal(now.AddDate(0, 0, 7)) || got.TrafficUsedBytes != 0 {
		t.Error("有效套餐未正常续期")
	}
	if read(3).Enabled {
		t.Error("停用策略未执行")
	}
	if err := job.resetMonthlyUserTraffic(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := read(4); got.TrafficUsedBytes != 0 || got.QuotaResetUTCDate != now.Format(time.DateOnly) {
		t.Fatal("独立的月度额度未重置")
	}
	for _, i := range []int{0, 1} {
		got := read(i)
		if !got.Enabled || !got.IsBlockedAt(now) || got.ExpireAt == nil || !got.ExpireAt.Equal(now) ||
			got.TrafficUsedBytes != 57 || got.QuotaResetUTCAt != nil || job.enforcedExpire[got.ID] != now.Unix() {
			t.Fatalf("异常套餐 %d 未保留原用量和到期拦截", i)
		}
	}
	// --- 修复套餐后，下次到期巡检即可恢复，无需等待下一个月度周期 ---
	if err := db.Model(&plans[0]).Update("default_expire_days", 0).Error; err != nil {
		t.Fatal(err)
	}
	retry := now.Add(5 * time.Minute)
	job.EnforceExpiredUsers(ctx, retry)
	if got := read(0); got.ExpireAt == nil || !got.ExpireAt.Equal(retry.AddDate(0, 0, 30)) || got.TrafficUsedBytes != 0 {
		t.Fatal("修复后未按零天默认规则续期")
	}
}

func TestExpiryLegacyOffsetUsesInstant(t *testing.T) {
	st := openRetentionStore(t, ":memory:")
	now := time.Date(2026, 7, 1, 2, 0, 0, 0, time.UTC)
	plan := store.Plan{Name: "fixed", ExpireAction: "disable"}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	past := now.Add(-time.Minute).In(time.FixedZone("UTC+8", 8*3600))
	future := now.Add(time.Minute).In(time.FixedZone("UTC-7", -7*3600))
	for _, sample := range []struct {
		name    string
		at      time.Time
		enabled bool
	}{
		{"past", past, false}, {"future", future, true},
	} {
		user := store.User{Username: sample.name, UUID: sample.name, SubToken: sample.name, PlanID: plan.ID, ExpireAt: &sample.at, Enabled: true}
		if err := st.DB().Create(&user).Error; err != nil {
			t.Fatal(err)
		}
		New(st, nil).EnforceExpiredUsers(t.Context(), now)
		if err := st.ReadDB().First(&user, user.ID).Error; err != nil || user.Enabled != sample.enabled {
			t.Errorf("%s 的到期状态错误，启用=%v，错误 %v", sample.name, user.Enabled, err)
		}
	}
}

func TestExpiryBatchRollbackAndRecovery(t *testing.T) {
	st := openRetentionStore(t, ":memory:")
	db := st.DB()
	now := time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC)
	plans := []store.Plan{
		{Name: "monthly", ExpireAction: "auto_renew", DefaultExpireDays: 30},
		{Name: "disable", ExpireAction: "disable"},
	}
	if err := db.Create(&plans).Error; err != nil {
		t.Fatal(err)
	}
	users := make([]store.User, 502)
	for i := range users {
		name := fmt.Sprintf("expiry-%d", i)
		users[i] = store.User{Username: name, UUID: name, SubToken: name, PlanID: plans[i%2].ID, ExpireAt: &now, TrafficUsedBytes: 51}
	}
	if err := db.CreateInBatches(&users, 30).Error; err != nil {
		t.Fatal(err)
	}
	job := New(st, nil)
	if err := db.Exec("CREATE TRIGGER stop_expiry BEFORE UPDATE ON users WHEN OLD.username = 'expiry-501' BEGIN SELECT RAISE(ABORT, 'test'); END").Error; err != nil {
		t.Fatal(err)
	}
	job.EnforceExpiredUsers(t.Context(), now)
	var modified int64
	if err := db.Model(&store.User{}).Where("enabled = ? OR traffic_used_bytes = ?", false, 0).Count(&modified).Error; err != nil || modified != 0 {
		t.Fatalf("末批失败后仍有 %d 个用户被更改: %v", modified, err)
	}
	if err := db.Exec("DROP TRIGGER stop_expiry").Error; err != nil {
		t.Fatal(err)
	}
	writes := 0
	if err := db.Callback().Update().Before("gorm:update").Register("test:expiry_batches", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			writes++
		}
	}); err != nil {
		t.Fatal(err)
	}
	job.EnforceExpiredUsers(t.Context(), now)
	var renewed, disabled int64
	if err := db.Model(&store.User{}).Where("plan_id = ? AND expire_at = ? AND traffic_used_bytes = 0 AND enabled = ?", plans[0].ID, now.AddDate(0, 0, 30), true).Count(&renewed).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&store.User{}).Where("plan_id = ? AND enabled = ? AND traffic_used_bytes = 51", plans[1].ID, false).Count(&disabled).Error; err != nil {
		t.Fatal(err)
	}
	if renewed != 251 || disabled != 251 || writes != 4 {
		t.Fatalf("续期 %d 个，停用 %d 个，更新语句 %d 条", renewed, disabled, writes)
	}
}
