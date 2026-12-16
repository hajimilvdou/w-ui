package store

import "testing"

// --- 模拟升级前的 NULL、明确清空的权限及升级后出现的空值。 ---
func TestAdminAccessUpgrade(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.DB()
	if err := db.Delete(&SystemSetting{Key: "admin_access_migrated"}).Error; err != nil {
		t.Fatal(err)
	}
	accounts := []AdminUser{
		{Username: "owner"},
		{Username: "legacy", OperatorRevision: 1},
		{Username: "limited", OperatorRevision: 1, Access: map[string]string{}},
	}
	if err := db.Create(&accounts).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.migrateAndSeed(); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&AdminUser{Username: "new", OperatorRevision: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.migrateAndSeed(); err != nil {
		t.Fatal(err)
	}
	var got []AdminUser
	if err := st.ReadDB().Order("id").Find(&got).Error; err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0].Access != nil || len(got[1].Access) != 7 || got[1].Access["traffic"] != "read" ||
		got[2].Access == nil || len(got[2].Access) != 0 || got[3].Access != nil {
		t.Fatal("只有首次升级前未设置权限的业务管理员应获得原有权限")
	}
}
