package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"w-ui/internal/master/store"
)

// --- 全程使用内存路由及临时库，不请求任何上游规则 ---
func TestOfflineTemplateContentSave(t *testing.T) {
	st, send := offlinePlanRouter(t)
	const original = `[{"name":"existing","type":"select","future_flag":true}]`
	tpl := store.SubTemplate{Name: "original", GroupsSpecJSON: original}
	if err := st.DB().Create(&tpl).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("templates/%d", tpl.ID)
	for _, tc := range []struct{ column, preview, value string }{
		{"groups_spec_json", "groups", `{}`},
		{"GroupsSpecJSON", "groups", `[null]`},
		{"GroupsSpecJSON", "groups", `[{"name":"same"},{"name":"same"}]`},
		{"GroupsSpecJSON", "groups", `[{"name":"one","proxies":["two"]},{"name":"two","proxies":["one"]}]`},
		{"GroupsSpecJSON", "groups", `[{"name":"self","proxies":["self"]}]`},
		{"GroupsSpecJSON", "groups", `[{"name":"DIRECT"}]`},
		{"GroupsSpecJSON", "groups", `[{"name":"one","filter":"["}]`},
		{"groups_spec_json", "groups", `[{"name":"one","exclude_filter":"("}]`},
		{"GroupsSpecJSON", "groups", `[{"name":"one","include_type":"["}]`},
		{"CustomRulesJSON", "custom_rules", `null`},
		{"custom_rules_json", "custom_rules", `[{"url":false}]`},
		{"CustomRulesJSON", "custom_rules", `[null]`},
		{"CustomRulesJSON", "custom_rules", `[{"url":"rules.invalid/file.yaml"}]`},
		{"CustomRulesJSON", "custom_rules", `[{"url":"https://rules.invalid/one","format":"unsupported"}]`},
		{"CustomRulesJSON", "custom_rules", `[{"url":"https://rules.invalid/two","behavior":"invalid"}]`},
		{"CustomRulesJSON", "custom_rules", `[{"url":"https://rules.invalid/three.mrs","behavior":"classical"}]`},
		{"CustomRulesJSON", "custom_rules", `[{"url":"https://user:pass@rules.invalid/four.yaml"}]`},
	} {
		body, err := json.Marshal(map[string]string{"Name": "changed", tc.column: tc.value})
		if err != nil {
			t.Fatal(err)
		}
		send(http.MethodPost, "templates", string(body), 400)
		send(http.MethodPut, path, string(body), 400)
		send(http.MethodPost, "templates/preview", fmt.Sprintf(`{"%s":%s}`, tc.preview, tc.value), 400)
	}
	send(http.MethodPut, path, `{"cdn_mirror":"http://mirror.invalid/"}`, 400)
	send(http.MethodPost, "templates/preview", `{"cdn_mirror":"https://user:pass@mirror.invalid/"}`, 400)
	send(http.MethodPut, path, `{"groups_spec_json":"["}`, 400)
	send(http.MethodPut, path, `{"user_visible":false,"is_builtin":true}`, 200)
	var got store.SubTemplate
	if err := st.DB().First(&got, tpl.ID).Error; err != nil || got.Name != tpl.Name || got.GroupsSpecJSON != original || got.UserVisible || got.IsBuiltin {
		t.Fatalf("unrelated fields changed: %v", err)
	}
	send(http.MethodPost, "templates/preview", `{"groups":[{"name":"valid","filter":"x|y"}],"custom_rules":[]}`, 200)
	send(http.MethodPut, path, `{"groups_spec_json":"[]","custom_rules_json":"[]","user_visible":true}`, 200)
	if err := st.DB().First(&got, tpl.ID).Error; err != nil || got.GroupsSpecJSON != "[]" || !got.UserVisible {
		t.Fatalf("explicit clear failed: %v", err)
	}
	var builtins []store.SubTemplate
	if err := st.DB().Where("is_builtin = ?", true).Find(&builtins).Error; err != nil || len(builtins) == 0 {
		t.Fatalf("builtin templates: %v", err)
	}
	for _, row := range builtins {
		if _, err := decodeTemplateContent([]byte(row.GroupsSpecJSON), []byte(row.CustomRulesJSON)); err != nil {
			t.Fatalf("builtin template %d: %v", row.ID, err)
		}
	}
}

func TestOfflineTemplateContentRead(t *testing.T) {
	f := newSubscriptionFixture(t)
	for _, field := range []string{"groups_spec_json", "custom_rules_json"} {
		if err := f.st.DB().Model(&f.tpl).Update(field, `[{"name":"partial"},42]`).Error; err != nil {
			t.Fatal(err)
		}
		resp := f.pull("clash")
		if resp.Code != http.StatusServiceUnavailable || resp.Header().Get("Subscription-Userinfo") != "" || strings.Contains(resp.Body.String(), "partial") {
			t.Fatalf("%s returned %d with invalid template", field, resp.Code)
		}
		if resp := f.pull("base64"); resp.Code != 200 || resp.Body.Len() == 0 {
			t.Fatal("plain links unexpectedly depend on the template")
		}
		if err := f.st.DB().Model(&f.tpl).Update(field, "[]").Error; err != nil {
			t.Fatal(err)
		}
		if resp := f.pull("clash"); resp.Code != 200 {
			t.Fatal("repaired template not applied")
		}
	}
}

func TestOfflineTemplateEmptyRegions(t *testing.T) {
	f := newSubscriptionFixture(t)
	var tpl store.SubTemplate
	if err := f.st.DB().Where("is_builtin = ? AND rule_source = ?", true, "blackmatrix7").First(&tpl).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Model(&f.plan).Update("default_template_id", tpl.ID).Error; err != nil {
		t.Fatal(err)
	}
	// --- 套餐只有一个非地区节点，内置模板应继续使用节点选择组 ---
	resp := f.pull("clash")
	const want = `name: "AI 服务专用"
    type: select
    proxies:
      - "节点选择"`
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), want) || strings.Contains(resp.Body.String(), "美国节点") {
		t.Fatal("地区组为空时仍优先选择了无效成员")
	}
	if err := f.st.DB().Model(&f.inbound).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	resp = f.pull("singbox")
	if resp.Code != http.StatusServiceUnavailable || resp.Header().Get("Subscription-Userinfo") != "" || strings.Contains(resp.Body.String(), "direct") {
		t.Fatalf("空主策略组下发了直连配置，状态码 %d", resp.Code)
	}
}
