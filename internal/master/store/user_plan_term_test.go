package store

import (
	"testing"
	"time"
)

// --- 在内存中模拟升级前的绑定，再次启动时也要保留已切出的期限 ---
func TestUserPlanTermUpgrade(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.DB()
	if err := db.Where("key = ?", SettingAutoFirewall).Delete(&SystemSetting{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&UserPlanTerm{}); err != nil {
		t.Fatal(err)
	}
	plans := []Plan{{Name: "current"}, {Name: "past"}}
	if err := db.Create(&plans).Error; err != nil {
		t.Fatal(err)
	}
	end := time.Date(2030, 1, 10, 9, 15, 0, 0, time.UTC)
	u := User{Username: "upgrade", UUID: "upgrade", PlanID: plans[0].ID, ExpireAt: &end, TrafficUsedBytes: 123}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.migrateAndSeed(); err != nil {
		t.Fatal(err)
	}
	var got User
	var setting SystemSetting
	if err := db.Where("key = ?", SettingAutoFirewall).First(&setting).Error; err != nil || setting.Value != "false" {
		t.Fatal("升级后不应自动接管防火墙", err)
	}
	if err := db.First(&got, u.ID).Error; err != nil || got.PlanID != u.PlanID || got.ExpireAt == nil || !got.ExpireAt.Equal(end) || got.TrafficUsedBytes != u.TrafficUsedBytes {
		t.Fatal("升级未保留用户套餐、到期时间或用量", err)
	}
	past := UserPlanTerm{UserID: u.ID, PlanID: plans[1].ID}
	if err := db.Create(&past).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.migrateAndSeed(); err != nil {
		t.Fatal(err)
	}
	var saved UserPlanTerm
	if err := db.Where("user_id = ? AND plan_id = ?", u.ID, past.PlanID).First(&saved).Error; err != nil || saved.ExpireAt != nil {
		t.Fatal("重复升级丢失历史永久套餐", err)
	}
}
