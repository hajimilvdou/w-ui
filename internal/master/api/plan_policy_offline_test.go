package api

import (
	"encoding/json"
	"net/http"
	"testing"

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
