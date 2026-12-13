package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"w-ui/internal/master/store"
)

// --- 两套字段名共用校验，按字节保存整数，部分更新保留未提交的限制 ---
func TestOfflinePlanWriteLimits(t *testing.T) {
	st, send := offlinePlanRouter(t)
	res := send(http.MethodPost, "plans", `{"Name":"original","TrafficLimitBytes":268435456,"SpeedLimitKbps":256,"MonthlyResetEnabled":false,"DefaultExpireDays":0}`, 201)
	var plan store.Plan
	if err := json.Unmarshal(res.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("plans/%d", plan.ID)
	read := func() store.Plan {
		t.Helper()
		var got store.Plan
		if err := st.DB().First(&got, plan.ID).Error; err != nil {
			t.Fatal(err)
		}
		return got
	}
	send(http.MethodPut, path, `{"name":"revised"}`, 200)
	if got := read(); got.TrafficLimitBytes != 268435456 || got.SpeedLimitKbps != 256 || got.MonthlyResetEnabled || got.DefaultExpireDays != 0 {
		t.Fatal("unrelated edit changed limits")
	}
	send(http.MethodPut, path, `{"traffic_limit_bytes":9007199254740993,"MaxOnlineIPs":3,"SpeedLimitKbps":1}`, 200)
	if got := read(); got.TrafficLimitBytes != 9007199254740993 || got.MaxOnlineIPs != 3 || got.SpeedLimitKbps != 1 {
		t.Fatalf("limits after edit: %d, %d, %d", got.TrafficLimitBytes, got.MaxOnlineIPs, got.SpeedLimitKbps)
	}
	send(http.MethodPut, path, `{"TrafficLimitBytes":0,"max_online_ips":0,"speed_limit_kbps":0,"MonthlyResetEnabled":true}`, 200)
	if got := read(); got.TrafficLimitBytes != 0 || got.MaxOnlineIPs != 0 || got.SpeedLimitKbps != 0 || !got.MonthlyResetEnabled {
		t.Fatal("explicit zero values not persisted")
	}
}

// --- 成员限制和静态认证节点版本一起写入，单独改名无需更新节点 ---
func TestOfflinePlanWriteVersion(t *testing.T) {
	st, send := offlinePlanRouter(t)
	db := st.DB()
	node := store.Node{Name: "local", ConfigVersion: 7}
	plan := store.Plan{Name: "baseline"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	row := store.Inbound{NodeID: node.ID, Tag: "offline", Protocol: "socks5", Enabled: true}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("plans/%d", plan.ID)
	if err := db.Exec("CREATE TRIGGER ignore_version BEFORE UPDATE OF config_version ON nodes BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, `{"speed_limit_kbps":256}`, 200)
	if err := db.Create(&store.User{PlanID: plan.ID, Username: "member", UUID: "member"}).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, `{"Name":"renamed"}`, 200)
	const update = `{"Name":"updated","SpeedLimitKbps":1536,"MonthlyResetEnabled":false,"DefaultExpireDays":0}`
	send(http.MethodPut, path, update, 500)
	var got store.Plan
	if err := db.First(&got, plan.ID).Error; err != nil || got.Name != "renamed" || got.SpeedLimitKbps != 256 || !got.MonthlyResetEnabled || got.DefaultExpireDays != 30 {
		t.Fatalf("partial plan update: %v", err)
	}
	if err := db.Exec("DROP TRIGGER ignore_version").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, update, 200)
	if err := db.First(&got, plan.ID).Error; err != nil || got.Name != "updated" || got.SpeedLimitKbps != 1536 || got.MonthlyResetEnabled || got.DefaultExpireDays != 0 {
		t.Fatalf("incorrect plan fields: %v", err)
	}
	if err := db.First(&node, node.ID).Error; err != nil || node.ConfigVersion != 8 {
		t.Fatalf("version=%d, %v", node.ConfigVersion, err)
	}
}

func TestOfflinePlanWriteRejectInvalid(t *testing.T) {
	st, send := offlinePlanRouter(t)
	p := store.Plan{Name: "original", SpeedLimitKbps: 256}
	if err := st.DB().Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("plans/%d", p.ID)
	for _, field := range []string{
		`"ResetDay":0`, `"reset_day":-1`, `"reset_day":32`, `"ResetDay":1.5`, `"reset_mode":"unknown"`, `"ResetMode":""`,
		`"traffic_limit_bytes":1.5`, `"TrafficLimitBytes":-1`, `"MaxOnlineIPs":-1`, `"max_connections":-1`, `"speed_limit_kbps":-1`, `"SpeedLimitKbps":null`, `"speed_limit_kbps":0,"SpeedLimitKbps":1`, `"max_connections":"2"`, `"traffic_limit_bytes":9223372036854775808`,
	} {
		body := `{"Name":"invalid",` + field + `}`
		send(http.MethodPut, path, body, 400)
		send(http.MethodPost, "plans", body, 400)
	}
	var got []store.Plan
	if err := st.DB().Find(&got).Error; err != nil || len(got) != 1 || got[0].Name != p.Name || got[0].SpeedLimitKbps != 256 {
		t.Fatalf("invalid edit persisted: %v", err)
	}
}

func TestOfflinePlanResetSettings(t *testing.T) {
	st, send := offlinePlanRouter(t)
	created := send(http.MethodPost, "plans", `{"Name":"monthly"}`, http.StatusCreated)
	var plan store.Plan
	if err := json.Unmarshal(created.Body.Bytes(), &plan); err != nil || plan.ResetDay != 1 || plan.ResetMode != "fixed_day" {
		t.Fatalf("省略重置设置应使用每月 1 日 %v", err)
	}
	path := fmt.Sprintf("plans/%d", plan.ID)
	// --- 切换重置方式、暂停月度重置不应丢失上一次指定的固定日 ---
	for _, edit := range []struct {
		body    string
		mode    string
		enabled bool
	}{
		{`{"reset_day":31}`, "fixed_day", true},
		{`{"reset_mode":"bind_date"}`, "bind_date", true},
		{`{"MonthlyResetEnabled":false}`, "bind_date", false},
		{`{"ResetMode":"fixed_day","monthly_reset_enabled":true}`, "fixed_day", true},
	} {
		send(http.MethodPut, path, edit.body, http.StatusOK)
		var got store.Plan
		if err := st.DB().First(&got, plan.ID).Error; err != nil || got.ResetDay != 31 || got.ResetMode != edit.mode || got.MonthlyResetEnabled != edit.enabled {
			t.Fatalf("重置设置未按字段保存 %s，错误 %v", edit.body, err)
		}
	}
}
