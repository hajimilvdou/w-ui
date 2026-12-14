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
		if _, err := decodeTemplateContent([]byte(row.GroupsSpecJSON), []byte(row.CustomRulesJSON), templateValidationFormat(row.ClientFamily)); err != nil {
			t.Fatalf("builtin template %d: %v", row.ID, err)
		}
	}

	// 第五轮 P1 (4.1): 保存、预览、更新与订阅读取按目标格式一致校验保留策略组名。
	// sing-box 模板允许组名 PASS，而修改其 ClientFamily 为 clash 时必须拦截；Surge 模板拦截 REJECT-NO-DROP / CELLULAR。
	sbResp := send(http.MethodPost, "templates", `{"Name":"sb-pass","ClientFamily":"singbox","GroupsSpecJSON":"[{\"name\":\"PASS\",\"type\":\"select\",\"include_all\":true}]"}`, 201)
	var sbTpl store.SubTemplate
	if err := json.Unmarshal(sbResp.Body.Bytes(), &sbTpl); err != nil || sbTpl.ID == 0 {
		t.Fatalf("sing-box 模板保存失败: %s", sbResp.Body.String())
	}
	previewPass := send(http.MethodPost, "templates/preview", `{"format":"singbox","groups":[{"name":"PASS","type":"select","proxies":["DIRECT"]}]}`, 200)
	var pv struct{ Preview string }
	if err := json.Unmarshal(previewPass.Body.Bytes(), &pv); err != nil || !strings.Contains(pv.Preview, `"tag": "PASS"`) {
		t.Fatalf("sing-box 预览应允许组名 PASS: %s", previewPass.Body.String())
	}
	send(http.MethodPut, fmt.Sprintf("templates/%d", sbTpl.ID), `{"ClientFamily":"clash"}`, 400)
	send(http.MethodPost, "templates", `{"Name":"surge-bad1","ClientFamily":"surge","GroupsSpecJSON":"[{\"name\":\"REJECT-NO-DROP\",\"type\":\"select\",\"include_all\":true}]"}`, 400)
	send(http.MethodPost, "templates", `{"Name":"surge-bad2","ClientFamily":"surge","GroupsSpecJSON":"[{\"name\":\"CELLULAR\",\"type\":\"select\",\"include_all\":true}]"}`, 400)
	send(http.MethodPost, "templates/preview", `{"format":"surge","groups":[{"name":"REJECT-NO-DROP","type":"select","include_all":true}]}`, 400)

	// 第六轮 P1 (5.1): 套餐显式跨客户端分配模板时，必须在保存前按对应客户端格式预检保留名兼容性，避免首次拉取才报 503。
	clashCellResp := send(http.MethodPost, "templates", `{"Name":"clash-cell","ClientFamily":"clash","GroupsSpecJSON":"[{\"name\":\"CELLULAR\",\"type\":\"select\",\"include_all\":true}]"}`, 201)
	var clashCellTpl store.SubTemplate
	if err := json.Unmarshal(clashCellResp.Body.Bytes(), &clashCellTpl); err != nil || clashCellTpl.ID == 0 {
		t.Fatalf("Clash 模板保存 CELLULAR 失败: %s", clashCellResp.Body.String())
	}
	send(http.MethodPost, "plans", fmt.Sprintf(`{"name":"cross-bad-clash","client_templates_json":"{\"clash\":%d}"}`, sbTpl.ID), 400)
	send(http.MethodPost, "plans", fmt.Sprintf(`{"name":"cross-bad-surge","client_templates_json":"{\"surge\":%d}"}`, clashCellTpl.ID), 400)
	okPlanResp := send(http.MethodPost, "plans", fmt.Sprintf(`{"name":"cross-ok","client_templates_json":"{\"singbox\":%d,\"clash\":%d}"}`, sbTpl.ID, clashCellTpl.ID), 201)
	var okPlan store.Plan
	if err := json.Unmarshal(okPlanResp.Body.Bytes(), &okPlan); err != nil || okPlan.ID == 0 {
		t.Fatalf("兼容的跨客户端分配应正常创建套餐: %s", okPlanResp.Body.String())
	}
	send(http.MethodPut, fmt.Sprintf("plans/%d", okPlan.ID), fmt.Sprintf(`{"client_templates_json":"{\"clash\":%d}"}`, sbTpl.ID), 400)

	// 第七轮 P1 (5.1): 默认模板覆盖未显式指定格式、已分配模板后续修改破坏跨格式兼容、sing-box 首位 REJECT 预检与别名冲突校验。
	// 1) 将含 PASS 的 sing-box 模板设为默认且未覆写 clash -> 拒绝 400；显式为 clash 覆写兼容模板后 -> 允许 201。
	send(http.MethodPost, "plans", fmt.Sprintf(`{"name":"def-bad-pass","default_template_id":%d}`, sbTpl.ID), 400)
	send(http.MethodPost, "plans", fmt.Sprintf(`{"name":"def-ok-override","default_template_id":%d,"client_templates_json":"{\"clash\":%d,\"surge\":%d}"}`, sbTpl.ID, clashCellTpl.ID, tpl.ID), 201)
	// 2) 原本兼容的 sing-box 模板已显式分给 clash 后，再往模板新增 PASS 组 -> PUT 模板拒绝 400。
	cleanSbResp := send(http.MethodPost, "templates", `{"Name":"sb-clean","ClientFamily":"singbox","GroupsSpecJSON":"[{\"name\":\"Safe\",\"type\":\"select\",\"include_all\":true}]"}`, 201)
	var cleanSbTpl store.SubTemplate
	if err := json.Unmarshal(cleanSbResp.Body.Bytes(), &cleanSbTpl); err != nil || cleanSbTpl.ID == 0 {
		t.Fatal("创建兼容 sing-box 模板失败")
	}
	send(http.MethodPost, "plans", fmt.Sprintf(`{"name":"assigned-clash","client_templates_json":"{\"clash\":%d}"}`, cleanSbTpl.ID), 201)
	send(http.MethodPut, fmt.Sprintf("templates/%d", cleanSbTpl.ID), `{"GroupsSpecJSON":"[{\"name\":\"PASS\",\"type\":\"select\",\"include_all\":true}]"}`, 400)
	// 3) 首位 REJECT 主组模板分给 singbox -> 预检直接拒绝 400。
	rejResp := send(http.MethodPost, "templates", `{"Name":"clash-rej","ClientFamily":"clash","GroupsSpecJSON":"[{\"name\":\"主组\",\"type\":\"select\",\"proxies\":[\"REJECT\",\"DIRECT\"]}]"}`, 201)
	var rejTpl store.SubTemplate
	if err := json.Unmarshal(rejResp.Body.Bytes(), &rejTpl); err != nil || rejTpl.ID == 0 {
		t.Fatal("创建 Clash 拒绝优先模板失败")
	}
	send(http.MethodPost, "plans", fmt.Sprintf(`{"name":"bad-sb-rej","client_templates_json":"{\"singbox\":%d}"}`, rejTpl.ID), 400)
	// 4) client_templates_json 冲突别名（clash 与 mihomo 指向不同模板）-> 拒绝 400。
	send(http.MethodPost, "plans", fmt.Sprintf(`{"name":"alias-conflict","client_templates_json":"{\"clash\":%d,\"mihomo\":%d}"}`, clashCellTpl.ID, cleanSbTpl.ID), 400)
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
	// 新 P1 (4.3): 旧库中若留有非法 HTTP/含凭据镜像，订阅读取必须同样拒绝（503），不得静默下发。
	if err := f.st.DB().Model(&f.tpl).Update("cdn_mirror", "http://user:secret@mirror.invalid/").Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("clash"); resp.Code != http.StatusServiceUnavailable || strings.Contains(resp.Body.String(), "secret") {
		t.Fatalf("非法存量镜像未被订阅读取拦截或泄露凭据: code=%d", resp.Code)
	}
	if err := f.st.DB().Model(&f.tpl).Update("cdn_mirror", "fastly_jsdelivr").Error; err != nil {
		t.Fatal(err)
	}
	// 第五轮 P1 (4.1): sing-box 模板使用组名 PASS 时，sing-box 实际订阅读取应成功（不再被按 Clash 规则误拦 503）。
	if err := f.st.DB().Model(&f.tpl).Updates(map[string]any{
		"client_family":    "singbox",
		"groups_spec_json": `[{"name":"PASS","type":"select","include_all":true}]`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("singbox"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"tag": "PASS"`) {
		t.Fatalf("sing-box 模板组名 PASS 应正常下发: code=%d body=%s", resp.Code, resp.Body.String())
	}
	// 第七轮 P1 (5.1): 套餐 client_templates_json 使用别名 "mihomo" 时，实际订阅读取应规范化命中对应模板。
	aliasTpl := store.SubTemplate{
		Name:           "alias-clash-tpl",
		ClientFamily:   "clash",
		GroupsSpecJSON: `[{"name":"别名主组","type":"select","include_all":true}]`,
		RuleSource:     "metacubex_official",
	}
	if err := f.st.DB().Create(&aliasTpl).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Model(&f.plan).Updates(map[string]any{
		"default_template_id":   0,
		"client_templates_json": fmt.Sprintf(`{"mihomo":%d}`, aliasTpl.ID),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("clash"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `name: "别名主组"`) {
		t.Fatalf("client_templates_json 中的 mihomo 别名未被 Clash 订阅命中: code=%d body=%s", resp.Code, resp.Body.String())
	}
}

func TestOfflineBuiltinRegionTemplateMatching(t *testing.T) {
	// P2-04: 直接读取真实 store.Open 初始化的内置模板，核对地区正则边界（USA/JPN 命中，London-Plus 不误入美国）。
	f := newSubscriptionFixture(t)
	var tpl store.SubTemplate
	if err := f.st.DB().Where("is_builtin = ? AND rule_source = ?", true, "blackmatrix7").First(&tpl).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Model(&f.plan).Update("default_template_id", tpl.ID).Error; err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		tag, name string
		port      int
	}{
		{"inb-plus", "London-Plus", 24001},
		{"inb-usa", "USA-01", 24002},
		{"inb-jpn", "JPN-Tokyo", 24003},
	} {
		if err := f.st.DB().Create(&store.Inbound{
			NodeID: f.inbound.NodeID, Tag: item.tag, Name: item.name, Protocol: "trojan", ListenPort: item.port, Enabled: true,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	resp := f.pull("clash")
	if resp.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.Code)
	}
	body := resp.Body.String()
	jpIdx := strings.Index(body, `name: "日本节点"`)
	usIdx := strings.Index(body, `name: "美国节点"`)
	rpIdx := strings.Index(body, "\nrule-providers:")
	if jpIdx < 0 || usIdx <= jpIdx || rpIdx <= usIdx {
		t.Fatalf("missing region groups in Clash YAML:\n%s", body)
	}
	usSection := body[usIdx:rpIdx]
	if !strings.Contains(usSection, `"USA-01"`) || strings.Contains(usSection, `"London-Plus"`) {
		t.Fatalf("美国节点分组边界异常:\n%s", usSection)
	}
	if !strings.Contains(body[jpIdx:usIdx], `"JPN-Tokyo"`) {
		t.Fatalf("日本节点分组未命中 JPN-Tokyo:\n%s", body[jpIdx:usIdx])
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
