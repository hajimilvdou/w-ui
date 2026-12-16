package store

import "testing"

// --- 模拟升级前缺项、旧版默认关闭和已开启。手动关闭后再次启动不能重开。 ---
func TestFirewallDefaultUpgrade(t *testing.T) {
	for _, prior := range []string{"missing", "false", "true"} {
		t.Run(prior, func(t *testing.T) {
			st, err := Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			db := st.DB()
			if st.GetSetting(t.Context(), SettingAutoFirewall, "") != "true" {
				t.Fatal("新安装未默认放行")
			}
			nodes := []Node{
				{Name: "inherit"}, {Name: "manual", FirewallMode: "off"},
				{Name: "auto", FirewallMode: "on"}, {Name: "monitor", MonitorOnly: true},
			}
			if err := db.Create(&nodes).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Delete(&SystemSetting{Key: firewallDefaultMigrated}).Error; err != nil {
				t.Fatal(err)
			}
			if prior == "missing" {
				err = db.Delete(&SystemSetting{Key: SettingAutoFirewall}).Error
			} else {
				err = st.SetSetting(t.Context(), SettingAutoFirewall, prior)
			}
			if err != nil {
				t.Fatal(err)
			}
			check := func(want string) {
				t.Helper()
				if err := st.migrateAndSeed(); err != nil {
					t.Fatal(err)
				}
				var setting SystemSetting
				if err := db.First(&setting, "key = ?", SettingAutoFirewall).Error; err != nil || setting.Value != want {
					t.Fatalf("全局设置 %q，期望 %q: %v", setting.Value, want, err)
				}
				var got []Node
				if err := db.Order("id").Find(&got).Error; err != nil || len(got) != len(nodes) {
					t.Fatalf("查询服务器失败: %v", err)
				}
				for i, n := range got {
					version := nodes[i].ConfigVersion
					if i == 0 && prior != "true" {
						version++
					}
					if n.ConfigVersion != version || n.FirewallMode != nodes[i].FirewallMode || n.ManagesPorts(want == "true") != (i == 2 || i == 0 && want == "true") {
						t.Fatalf("%s 配置版本 %d，策略 %q", n.Name, n.ConfigVersion, n.FirewallMode)
					}
				}
			}
			check("true")
			if err := st.SetSetting(t.Context(), SettingAutoFirewall, "false"); err != nil {
				t.Fatal(err)
			}
			check("false")
		})
	}
}
