package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func TestOfflinePlanPolicyValidation(t *testing.T) {
	st, send := offlinePlanRouter(t)
	body := func(p store.Plan) string {
		t.Helper()
		data, err := json.Marshal(map[string]string{"Name": "unsafe", "NodeTagsJSON": p.NodeTagsJSON, "NodeOverridesJSON": p.NodeOverridesJSON})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	send(http.MethodPost, "plans", `{"Name":"initial"}`, 201)
	bad := []store.Plan{}
	for _, raw := range []string{
		"", "null", "[", `{} {}`, `{"explicit_selection":null}`,
		`{"selected_keys":null}`, `{"selected_keys":[null]}`, `{"selected_keys":"inb:1"}`,
		`{"selected_keys":["inb:1bad"]}`, `{"selected_keys":["ext:2:"]}`,
		`{"items":{"inb:1":{"multiplier":-1}}}`,
		`{"selected_key":["inb:2"]}`, `{"explicit_selection":true,"explicit_selection":false}`,
	} {
		bad = append(bad, store.Plan{NodeTagsJSON: "[]", NodeOverridesJSON: raw})
	}
	for _, raw := range []string{"", "null", "bad", `[null]`, `[" "]`, `["vip",123]`} {
		bad = append(bad, store.Plan{NodeTagsJSON: raw, NodeOverridesJSON: "{}"})
	}
	for _, p := range bad {
		send(http.MethodPost, "plans", body(p), 400)
		send(http.MethodPut, "plans/1", body(p), 400)
	}
	var saved []store.Plan
	if err := st.DB().Find(&saved).Error; err != nil || len(saved) != 1 || saved[0].Name != "initial" {
		t.Fatal("无效权限不应创建或改写套餐")
	}
	send(http.MethodPut, "plans/1", body(store.Plan{NodeTagsJSON: "[]", NodeOverridesJSON: `{"explicit_selection":true,"selected_keys":[]}`}), 200)
}

func TestOfflinePlanPolicySubscription(t *testing.T) {
	f := newSubscriptionFixture(t)
	for _, tc := range []struct {
		tags, overrides string
		want            int
	}{
		{"[]", "{}", 1},
		{"[]", `{"items":{"inb:1":{"speed_mbps":0.5}}}`, 1},
		{`[" SNAPSHOT "]`, "{}", 1},
		{`["other"]`, `{"selected_keys":["inb:1"]}`, 1},
		{`["other"]`, `{"explicit_selection":false,"selected_keys":["inb:1"]}`, 0},
		{"[]", `{"explicit_selection":true,"selected_keys":[]}`, 0},
		{"[]", `{"selected_keys":["ext:1:nA"]}`, 0},
		{"[]", `{"selected_keys":[`, -1},
		{"[]", `{"selected_keys":["inb:1x"]}`, -1},
		{"[]", `{"items":{"inb:1":{"multiplier":"bad"}}}`, -1},
		{`["snapshot",false]`, "{}", -1},
	} {
		plan := f.plan
		plan.NodeTagsJSON, plan.NodeOverridesJSON = tc.tags, tc.overrides
		u := f.user
		u.Plan = plan
		got, err := buildUserNodesIR(f.st.ReadDB(), &u)
		allowed := hub.PlanAllowsInbound(plan, f.inbound, "snapshot")
		if allowed != (tc.want == 1) || (tc.want < 0 && (err == nil || len(got) != 0)) || (tc.want >= 0 && (err != nil || len(got) != tc.want)) {
			t.Errorf("订阅和节点授权不一致，预期 %d，实际 %d，允许 %t，错误 %v", tc.want, len(got), allowed, err)
		}
	}
	if err := f.st.DB().Model(&f.plan).Update("node_overrides_json", "broken").Error; err != nil {
		t.Fatal(err)
	}
	if f.pull("clash").Code != http.StatusServiceUnavailable {
		t.Fatal("损坏的套餐仍能生成订阅")
	}
	if _, err := buildUserNodesIR(f.st.ReadDB(), &f.user); err == nil {
		t.Fatal("缺失关联套餐不应默认全选")
	}
}

func TestOfflinePlanPolicyRepair(t *testing.T) {
	var version string
	st, send := offlineAdminRouter(t, func(router chi.Router, deps AdminDeps) {
		router.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if version != "" && r.Method == http.MethodPut {
					r.Header.Set("If-Match", version)
				}
				next.ServeHTTP(w, r)
			})
		})
		registerAdminPlanRoutes(router, deps)
	})
	const selected = `{"selected_keys":["inb:8"],"items":{"inb:8":{"alias":"keep"}}}`
	for _, p := range []store.Plan{
		{Name: "tags", NodeTagsJSON: "broken", NodeOverridesJSON: selected},
		{Name: "selection", NodeTagsJSON: `["vip"]`, NodeOverridesJSON: `{"explicit_selection":true,"explicit_selection":false}`},
		{Name: "both", NodeTagsJSON: "null", NodeOverridesJSON: "null"},
		{Name: "good"},
	} {
		if err := st.DB().Create(&p).Error; err != nil {
			t.Fatal(err)
		}
	}
	type row struct {
		store.Plan
		InvalidNodeTags      bool
		InvalidNodeOverrides bool
		NodeRepairVersion    string
		NodePolicyVersion    string
	}
	list := func() []row {
		t.Helper()
		res := send(http.MethodGet, "plans", "", 200)
		var rows []row
		if err := json.Unmarshal(res.Body.Bytes(), &rows); err != nil || len(rows) != 4 {
			t.Fatal("套餐列表读取失败")
		}
		return rows
	}
	rows := list()
	for i, r := range rows {
		if r.InvalidNodeTags != (i == 0 || i == 2) || r.InvalidNodeOverrides != (i == 1 || i == 2) {
			t.Fatalf("第 %d 个套餐异常标记错误", i+1)
		}
	}
	send(http.MethodPut, "plans/1", `{"Name":"renamed"}`, 200)
	current := list()[0]
	if !current.InvalidNodeTags || current.NodeTagsJSON != "broken" || current.NodeOverridesJSON != selected {
		t.Fatal("普通编辑不应替换受损配置")
	}
	if current.NodeRepairVersion == "" || rows[3].NodeRepairVersion != "" {
		t.Fatal("只应为受损套餐生成修复版本")
	}
	quoted, err := json.Marshal(current.NodeRepairVersion)
	if err != nil {
		t.Fatal(err)
	}
	version = string(quoted)
	send(http.MethodPut, "plans/1", `{"NodeTagsJSON":"[]"}`, 200)
	// --- 时间相同也必须识别已完成的修复 ---
	if err := st.DB().Model(&current.Plan).UpdateColumn("updated_at", current.UpdatedAt).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, "plans/1", `{"NodeOverridesJSON":"{}"}`, 412)
	fixed := list()[0]
	if fixed.InvalidNodeTags || fixed.InvalidNodeOverrides || fixed.NodeOverridesJSON != selected || fixed.Name != "renamed" {
		t.Fatal("修复后原有选择被覆盖")
	}
	// --- 两页同时编辑正常套餐，后保存的旧别名草稿不能恢复已撤销的节点 ---
	if fixed.NodePolicyVersion == "" {
		t.Fatal("正常套餐缺少节点编辑版本")
	}
	version = `"` + fixed.NodePolicyVersion + `"`
	const removeAll = `{"explicit_selection":true,"selected_keys":[]}`
	send(http.MethodPut, "plans/1", `{"NodeOverridesJSON":"{\"explicit_selection\":true,\"selected_keys\":[]}"}`, 200)
	if err := st.DB().Model(&fixed.Plan).UpdateColumn("updated_at", fixed.UpdatedAt).Error; err != nil {
		t.Fatal(err)
	}
	stale, err := json.Marshal(map[string]string{"Name": "stale", "NodeOverridesJSON": selected})
	if err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, "plans/1", string(stale), 412)
	cleared := list()[0]
	if cleared.NodeOverridesJSON != removeAll || cleared.Name != fixed.Name || cleared.NodePolicyVersion == fixed.NodePolicyVersion {
		t.Fatal("过期草稿改写了节点或套餐名称")
	}
	version = `"` + cleared.NodePolicyVersion + `"`
	send(http.MethodPut, "plans/1", `{"UsePlanNodeNames":true}`, 200)
	if err := st.DB().Model(&cleared.Plan).UpdateColumn("updated_at", cleared.UpdatedAt).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, "plans/1", `{"UsePlanNodeNames":false}`, 412)
}
