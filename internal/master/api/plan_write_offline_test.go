package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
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
		`"ExpireAction":"renew"`, `"expire_action":" "`, `"OverLimitAction":"disable"`, `"over_limit_action":""`,
		`"TrafficCalcMode":"max"`, `"traffic_calc_mode":"invalid"`, `"traffic_calc_mode":" "`, `"TrafficCalcMode":null`,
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

func TestOfflinePlanActions(t *testing.T) {
	st, send := offlinePlanRouter(t)
	send(http.MethodPost, "plans", `{"Name":"actions","ExpireAction":" AUTO_RENEW ","over_limit_action":" KICK_OLDEST "}`, http.StatusCreated)
	read := func(expiry, limit string) uint {
		t.Helper()
		var plan store.Plan
		if err := st.DB().First(&plan).Error; err != nil || plan.ExpireAction != expiry || plan.OverLimitAction != limit {
			t.Fatalf("套餐策略应为 %s / %s，实际 %s / %s，错误 %v", expiry, limit, plan.ExpireAction, plan.OverLimitAction, err)
		}
		return plan.ID
	}
	id := read("auto_renew", "kick_oldest")
	path := fmt.Sprintf("plans/%d", id)
	send(http.MethodPut, path, `{"expire_action":"Throttle","OverLimitAction":"Warn_Only"}`, http.StatusOK)
	read("throttle", "warn_only")
	send(http.MethodPut, path, `{"ExpireAction":"disable","OverLimitAction":"reject_new"}`, http.StatusOK)
	read("disable", "reject_new")
	if err := st.DB().Model(&store.Plan{}).Where("id = ?", id).Update("expire_action", "legacy").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, `{"Name":"renamed"}`, http.StatusOK)
	read("legacy", "reject_new")
}

func TestOfflinePlanNodeBillingNumbers(t *testing.T) {
	st, send := offlinePlanRouter(t)
	body := func(fields string) string {
		doc := `{"items":{"inb:1":{` + fields + `}}}`
		return fmt.Sprintf(`{"Name":"example","NodeOverridesJSON":%q}`, doc)
	}
	original := `"multiplier":2.9e-1,"max_conns":1,"alias":"one"`
	send(http.MethodPost, "plans", body(original), http.StatusCreated)
	var plan store.Plan
	if err := st.DB().First(&plan).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("plans/%d", plan.ID)
	for _, field := range []string{
		`"multiplier":1e-400`, `"multiplier":-1E-400`, `"multiplier":-1`, `"multiplier":1e400`,
		`"max_conns":-1`, `"max_conns":0.1`, `"max_conns":9007199254740992`, `"quota_gb":-1`, `"speed_mbps":1e-400`,
	} {
		send(http.MethodPut, path, body(field), http.StatusBadRequest)
		send(http.MethodPost, "plans", body(field), http.StatusBadRequest)
	}
	var rows []store.Plan
	if err := st.DB().Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].NodeOverridesJSON != plan.NodeOverridesJSON {
		t.Fatalf("无效输入改写了套餐 %v", err)
	}
	for _, field := range []string{`"multiplier":0`, `"multiplier":0.00E-400`, `"multiplier":null`, `"alias":"one"`} {
		send(http.MethodPut, path, body(field), http.StatusOK)
	}
}

// --- 从管理端保存到订阅展示、节点配置和账本，全部使用内存数据 ---
func TestOfflinePlanNodeBillingFlow(t *testing.T) {
	f := newSubscriptionFixture(t)
	nodeID, inboundID := f.inbound.NodeID, f.inbound.ID
	update := offlineNodeEditor(t, f.st, nodeID)
	base := 1.0
	var used int64
	for i, tc := range []struct {
		base      float64
		mode      string
		fields    string
		effective float64
		charge    int64
	}{
		{2, "both", `"multiplier":0`, 0, 0},
		{2, "both", `"alias":"entry"`, 2, 100},
		{2, "up_only", `"alias":"entry"`, 2, 40},
		{2, "down_only", `"alias":"entry"`, 2, 60},
		{2, "double_2x", `"multiplier":0.5`, 0.5, 50},
		{0, "both", `"multiplier":0.29`, 0.29, 15},
	} {
		if tc.base != base {
			update(map[string]any{"traffic_multiplier": tc.base}, nodeID)
			base = tc.base
		}
		doc := fmt.Sprintf(`{"items":{"inb:%d":{%s}}}`, inboundID, tc.fields)
		body := fmt.Sprintf(`{"NodeOverridesJSON":%q,"traffic_calc_mode":" %s "}`, doc, strings.ToUpper(tc.mode))
		patch, fields, err := readPlanFields(httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body)))
		if err != nil {
			t.Fatal(err)
		}
		if sync, err := savePlanEdit(f.st.DB(), f.plan.ID, &patch, fields, ""); err != nil || !sync {
			t.Fatalf("未触发套餐同步 %v", err)
		}
		if err := f.st.DB().First(&f.user.Plan, f.plan.ID).Error; err != nil {
			t.Fatal(err)
		}
		nodes, err := buildUserNodesIR(f.st.ReadDB(), &f.user)
		if err != nil || len(nodes) != 1 || nodes[0].Multiplier != tc.effective {
			t.Fatalf("订阅倍率应为 %v，错误 %v", tc.effective, err)
		}
		cfg, err := hub.BuildNodeConfig(t.Context(), f.st, nodeID)
		if err != nil || len(cfg.Users) != 1 || cfg.Users[0].QuotaRule == nil {
			t.Fatalf("节点计费配置缺失 %v", err)
		}
		rule := cfg.Users[0].QuotaRule
		if rule.Mode != tc.mode {
			t.Fatalf("节点计费模式 %q，预期 %q", rule.Mode, tc.mode)
		}
		rate, overridden := rule.Inbounds[inboundID]
		if rule.Multiplier != tc.base || overridden != (tc.base != tc.effective) || (overridden && rate != tc.effective) {
			t.Fatalf("节点倍率应为 %v，基础倍率 %v", tc.effective, tc.base)
		}
		report := protocol.TrafficReportPayload{
			NodeID: nodeID, XrayBootID: t.Name(), Seq: int64(i + 1), BatchID: fmt.Sprint(i + 1),
			UserDeltas: []protocol.UserTrafficDelta{{UserID: f.user.ID, InboundID: inboundID, UpBytes: 20, DownBytes: 30}},
		}
		ack, err := f.st.IngestTrafficReport(t.Context(), report, time.Now())
		used += tc.charge
		if err != nil || ack.Duplicate || ack.QuotaBilled[f.user.ID] != f.plan.TrafficLimitBytes-used {
			t.Fatalf("倍率 %v 下应累计扣除 %d 字节，错误 %v", tc.effective, used, err)
		}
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

func TestOfflinePlanExtraSettings(t *testing.T) {
	st, send := offlinePlanRouter(t)
	// --- 历史异常只影响相应字段，其他资料仍可单独保存 ---
	p := store.Plan{Name: "old", AutoThrottleRulesJSON: "[null]", ForwardQuotaJSON: "[]"}
	if err := st.DB().Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("plans/%d", p.ID)
	send(http.MethodPut, path, `{"Name":"updated"}`, http.StatusOK)
	for _, field := range []string{
		`"AutoThrottleRulesJSON":"{}"`, `"auto_throttle_rules_json":"[null]"`, `"AutoThrottleRulesJSON":"[{}]"`,
		`"ForwardQuotaJSON":"null"`, `"forward_quota_json":"[]"`, `"ForwardQuotaJSON":"{\"enabled\":\"false\"}"`,
		`"ForwardQuotaJSON":"{\"max_rules\":-1}"`, `"ForwardQuotaJSON":"{\"max_conns\":1.5}"`,
		`"ForwardQuotaJSON":"{\"allowed_chain_ids\":[0]}"`, `"ForwardQuotaJSON":"{\"allowed_chain_ids\":null}"`,
	} {
		body := `{"Name":"invalid",` + field + `}`
		send(http.MethodPut, path, body, http.StatusBadRequest)
		send(http.MethodPost, "plans", body, http.StatusBadRequest)
	}
	check := func(rules, quota string) {
		t.Helper()
		var got store.Plan
		if err := st.DB().First(&got, p.ID).Error; err != nil || got.Name != "updated" ||
			got.AutoThrottleRulesJSON != rules || got.ForwardQuotaJSON != quota {
			t.Fatalf("套餐扩展字段未按原值保存 %v", err)
		}
	}
	check(p.AutoThrottleRulesJSON, p.ForwardQuotaJSON)
	const rules = `[{"threshold_mbps":10.5,"duration_sec":5,"limit_mbps":2,"penalty_min":3}]`
	const quota = `{"enabled":true,"max_rules":0,"allowed_chain_ids":[2],"extra":"keep"}`
	send(http.MethodPut, path, fmt.Sprintf(`{"AutoThrottleRulesJSON":%q,"ForwardQuotaJSON":%q}`, rules, quota), http.StatusOK)
	check(rules, quota)
	send(http.MethodPut, path, `{"auto_throttle_rules_json":"[]","forward_quota_json":"{}"}`, http.StatusOK)
	check("[]", "{}")
}
