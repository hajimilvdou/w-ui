package api

import (
	"encoding/json"
	"errors"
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

	// 第八轮 P1 (5.1): 删除被套餐用作覆盖的 Clash 模板 C 时，若默认模板 S（含 PASS）无法安全接替 Clash，
	// 必须拒绝删除（400）并完整回滚，保留模板 C、套餐映射与用户偏好；默认模板兼容时可正常删除。
	var defOverridePlan store.Plan
	if err := st.DB().Where("name = ?", "def-ok-override").First(&defOverridePlan).Error; err != nil {
		t.Fatal(err)
	}
	overrideUser := store.User{Username: "u-del-check", UUID: "11111111-1111-1111-1111-111111111111", SubToken: "tok-del-check", PlanID: defOverridePlan.ID, PreferredTemplateID: clashCellTpl.ID}
	if err := st.DB().Create(&overrideUser).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodDelete, fmt.Sprintf("templates/%d", clashCellTpl.ID), "", 400)
	var stillTpl store.SubTemplate
	var stillPlan store.Plan
	var stillUser store.User
	if err := st.DB().First(&stillTpl, clashCellTpl.ID).Error; err != nil {
		t.Fatal("回滚失败：原覆盖模板不应被删除")
	}
	if err := st.DB().First(&stillPlan, defOverridePlan.ID).Error; err != nil || !strings.Contains(stillPlan.ClientTemplatesJSON, fmt.Sprintf(`"clash":%d`, clashCellTpl.ID)) {
		t.Fatalf("回滚失败：套餐映射不应被部分清除: %s", stillPlan.ClientTemplatesJSON)
	}
	if err := st.DB().First(&stillUser, overrideUser.ID).Error; err != nil || stillUser.PreferredTemplateID != clashCellTpl.ID {
		t.Fatalf("回滚失败：用户偏好不应被清除: %d", stillUser.PreferredTemplateID)
	}
	// 对照：默认模板兼容三端时，删除覆盖模板可正常成功（200）。
	extraCompatResp := send(http.MethodPost, "templates", `{"Name":"compat-override","ClientFamily":"clash","GroupsSpecJSON":"[{\"name\":\"Extra\",\"type\":\"select\",\"include_all\":true}]"}`, 201)
	var extraCompatTpl store.SubTemplate
	if err := json.Unmarshal(extraCompatResp.Body.Bytes(), &extraCompatTpl); err != nil || extraCompatTpl.ID == 0 {
		t.Fatal("创建对照模板失败")
	}
	send(http.MethodPost, "plans", fmt.Sprintf(`{"name":"del-ok-plan","default_template_id":%d,"client_templates_json":"{\"clash\":%d}"}`, tpl.ID, extraCompatTpl.ID), 201)
	send(http.MethodDelete, fmt.Sprintf("templates/%d", extraCompatTpl.ID), "", 200)

	// 第八轮 P1 (5.2) & 第九轮 P1 (5.2): 管理员与用户门户对偏好模板使用同一套格式校验规则：
	// 单端合法偏好（sing-box 含 PASS）两侧均放行；空 ClientFamily 视为三端通用，更新或选为偏好时必须三端兼容。
	if err := validatePreferredTemplateRef(st.DB(), sbTpl.ID); err != nil {
		t.Fatalf("管理员设置合法 sing-box 专用偏好不应被 Clash 保留名拦截: %v", err)
	}
	send(http.MethodPut, fmt.Sprintf("templates/%d", clashCellTpl.ID), `{"ClientFamily":""}`, 400)
	legacyEmptyCell := store.SubTemplate{Name: "legacy-empty-cell", ClientFamily: "clash", UserVisible: true, GroupsSpecJSON: `[{"name":"CELLULAR","type":"select","include_all":true}]`}
	if err := st.DB().Create(&legacyEmptyCell).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&legacyEmptyCell).Update("client_family", "").Error; err != nil {
		t.Fatal(err)
	}
	portalUser := store.User{PortalAccess: store.PortalTemplate, Username: "u-portal-pref", UUID: "22222222-2222-2222-2222-222222222222", SubToken: "tok-portal-pref", PlanID: defOverridePlan.ID, SessionEpoch: 1}
	if err := st.DB().Create(&portalUser).Error; err != nil {
		t.Fatal(err)
	}
	var validErr templateValidationError
	if err := savePreferredTemplate(st.DB(), portalUser.ID, 1, legacyEmptyCell.ID); !errors.As(err, &validErr) {
		t.Fatalf("用户门户不应允许选择不兼容三端的空类别偏好模板: %v", err)
	}
	if err := savePreferredTemplate(st.DB(), portalUser.ID, 1, sbTpl.ID); err != nil {
		t.Fatalf("用户门户应允许选择合法单端 sing-box 偏好模板: %v", err)
	}

	// 第九轮 & 第十轮 P1 (5.1): DefaultTemplateID 为 0 时，无论套餐显式还是隐式（client_templates_json="{}"）依赖自动选模，
	// 删除、修改 ClientFamily 导致接替模板不兼容、或创建零默认套餐落入不兼容首项时均必须拦截（400）；存在兼容同类模板时正常放行。
	stAuto, sendAuto := offlinePlanRouter(t)
	if err := stAuto.DB().Where("1 = 1").Delete(&store.SubTemplate{}).Error; err != nil {
		t.Fatal(err)
	}
	firstClash := store.SubTemplate{Name: "first-clash", ClientFamily: "clash", GroupsSpecJSON: `[{"name":"CELLULAR","type":"select","include_all":true}]`}
	surgeOnly := store.SubTemplate{Name: "surge-only", ClientFamily: "surge", GroupsSpecJSON: `[{"name":"节点选择","type":"select","include_all":true}]`}
	if err := stAuto.DB().Create(&firstClash).Error; err != nil {
		t.Fatal(err)
	}
	if err := stAuto.DB().Create(&surgeOnly).Error; err != nil {
		t.Fatal(err)
	}
	// 1) 隐式零默认套餐（client_templates_json="{}"）依赖 surgeOnly：删除 surgeOnly 或将其改类为 clash 均须拦截（400）。
	implicitAutoPlan := store.Plan{Name: "auto-implicit-zero", DefaultTemplateID: 0, ClientTemplatesJSON: "{}"}
	if err := stAuto.DB().Create(&implicitAutoPlan).Error; err != nil {
		t.Fatal(err)
	}
	sendAuto(http.MethodDelete, fmt.Sprintf("templates/%d", surgeOnly.ID), "", 400)
	sendAuto(http.MethodPut, fmt.Sprintf("templates/%d", surgeOnly.ID), `{"ClientFamily":"clash"}`, 400)
	// 2) 显式指定 Surge 映射且无其他 Surge 模板时删除 surgeOnly -> 同样拦截（400）。
	autoPlan := store.Plan{Name: "auto-zero-def", DefaultTemplateID: 0, ClientTemplatesJSON: fmt.Sprintf(`{"surge":%d}`, surgeOnly.ID)}
	if err := stAuto.DB().Create(&autoPlan).Error; err != nil {
		t.Fatal(err)
	}
	sendAuto(http.MethodDelete, fmt.Sprintf("templates/%d", surgeOnly.ID), "", 400)
	// 3) 添加兼容 Surge 备份模板后，删除 surgeOnly 应正常成功（200）。
	surgeBackup := store.SubTemplate{Name: "surge-backup", ClientFamily: "surge", GroupsSpecJSON: `[{"name":"备用主组","type":"select","include_all":true}]`}
	if err := stAuto.DB().Create(&surgeBackup).Error; err != nil {
		t.Fatal(err)
	}
	sendAuto(http.MethodDelete, fmt.Sprintf("templates/%d", surgeOnly.ID), "", 200)
	// 4) 移除兼容 Surge 备份后仅剩含 CELLULAR 的首个 Clash 模板：新建零默认套餐须直接拦截（400）。
	if err := stAuto.DB().Where("id = ?", surgeBackup.ID).Delete(&store.SubTemplate{}).Error; err != nil {
		t.Fatal(err)
	}
	sendAuto(http.MethodPost, "plans", `{"name":"zero-def-bad-fallback","default_template_id":0}`, 400)
	// 5) 若全库只有兼容首个模板且套餐 default=0 无 Surge 覆盖，编辑首个模板加入 CELLULAR 也必须被拦下（400）。
	if err := stAuto.DB().Model(&firstClash).Update("groups_spec_json", `[{"name":"普通主组","type":"select","include_all":true}]`).Error; err != nil {
		t.Fatal(err)
	}
	sendAuto(http.MethodPut, fmt.Sprintf("templates/%d", firstClash.ID), `{"GroupsSpecJSON":"[{\"name\":\"CELLULAR\",\"type\":\"select\",\"include_all\":true}]"}`, 400)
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

	// 第八轮 P0 (3): 旧套餐一处别名冲突（singbox vs sfa）不得导致无冲突的 Clash 映射丢失而回退到直连默认模板；
	// 发生冲突的客户端本身则应拒绝下发（503），不得静默落入直连默认模板；反向冲突亦然。
	rejectOnlyTpl := store.SubTemplate{Name: "legacy-clash-reject", ClientFamily: "clash", GroupsSpecJSON: `[{"name":"拒绝主组","type":"select","proxies":["REJECT"]}]`, RuleSource: "metacubex_official"}
	directDefaultTpl := store.SubTemplate{Name: "legacy-direct-default", ClientFamily: "", GroupsSpecJSON: `[{"name":"直连默认","type":"select","proxies":["DIRECT"]}]`, RuleSource: "metacubex_official"}
	sbOne := store.SubTemplate{Name: "legacy-sb-1", ClientFamily: "singbox", GroupsSpecJSON: `[{"name":"SB一号","type":"select","include_all":true}]`, RuleSource: "metacubex_official"}
	sbTwo := store.SubTemplate{Name: "legacy-sb-2", ClientFamily: "singbox", GroupsSpecJSON: `[{"name":"SB二号","type":"select","include_all":true}]`, RuleSource: "metacubex_official"}
	for _, row := range []*store.SubTemplate{&rejectOnlyTpl, &directDefaultTpl, &sbOne, &sbTwo} {
		if err := f.st.DB().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 1) singbox/sfa 冲突，clash=rejectOnlyTpl，default=directDefaultTpl
	if err := f.st.DB().Model(&f.plan).Updates(map[string]any{
		"default_template_id":   directDefaultTpl.ID,
		"client_templates_json": fmt.Sprintf(`{"clash":%d,"singbox":%d,"sfa":%d}`, rejectOnlyTpl.ID, sbOne.ID, sbTwo.ID),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("clash"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `name: "拒绝主组"`) || strings.Contains(resp.Body.String(), `name: "直连默认"`) {
		t.Fatalf("sing-box 别名冲突不应拖累 Clash 回退到直连默认模板: code=%d body=%s", resp.Code, resp.Body.String())
	}
	if resp := f.pull("singbox"); resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("存在别名冲突的 sing-box 本身应拒绝下发 (503) 而非回退直连默认: code=%d", resp.Code)
	}
	// 2) 反向：clash/mihomo 冲突，singbox=sbOne，default=directDefaultTpl
	if err := f.st.DB().Model(&f.plan).Updates(map[string]any{
		"default_template_id":   directDefaultTpl.ID,
		"client_templates_json": fmt.Sprintf(`{"clash":%d,"mihomo":%d,"singbox":%d}`, rejectOnlyTpl.ID, aliasTpl.ID, sbOne.ID),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("singbox"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"tag": "SB一号"`) {
		t.Fatalf("Clash 别名冲突不应拖累 sing-box 回退到默认模板: code=%d body=%s", resp.Code, resp.Body.String())
	}
	if resp := f.pull("clash"); resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("存在别名冲突的 Clash 本身应拒绝下发 (503): code=%d", resp.Code)
	}
	// 3) 同 ID 别名与零值别名应无冲突正常生效
	if err := f.st.DB().Model(&f.plan).Updates(map[string]any{
		"client_templates_json": fmt.Sprintf(`{"clash":%d,"mihomo":%d,"singbox":%d,"sfa":0}`, rejectOnlyTpl.ID, rejectOnlyTpl.ID, sbOne.ID),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("clash"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `name: "拒绝主组"`) {
		t.Fatalf("同 ID 别名应正常合并生效: code=%d", resp.Code)
	}
	if resp := f.pull("singbox"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"tag": "SB一号"`) {
		t.Fatalf("零值别名应被忽略，sing-box 应正常命中: code=%d", resp.Code)
	}
	// 4) 第八轮 P1 (5.2): 类别写成 "sing-box" 的个人偏好应与 singbox 客户端规范化匹配，且不影响 Clash。
	sbDashPref := store.SubTemplate{Name: "pref-sing-dash", ClientFamily: "sing-box", GroupsSpecJSON: `[{"name":"PASS","type":"select","include_all":true}]`, RuleSource: "metacubex_official"}
	if err := f.st.DB().Create(&sbDashPref).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Model(&f.user).Update("preferred_template_id", sbDashPref.ID).Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("singbox"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"tag": "PASS"`) {
		t.Fatalf("client_family=sing-box 的个人偏好应被 singbox 订阅命中: code=%d body=%s", resp.Code, resp.Body.String())
	}
	if resp := f.pull("clash"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `name: "拒绝主组"`) {
		t.Fatalf("sing-box 个人偏好不应干扰 Clash 订阅: code=%d body=%s", resp.Code, resp.Body.String())
	}
	// 第九轮 P1 (5.1): 默认 ID 为 0 且无显式映射/偏好时，自动回退选模应能按规范化类别命中 client_family="sing-box" 模板。
	if err := f.st.DB().Model(&f.user).Update("preferred_template_id", 0).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Model(&f.plan).Updates(map[string]any{"default_template_id": 0, "client_templates_json": "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Where("id NOT IN ?", []uint{directDefaultTpl.ID, sbDashPref.ID}).Delete(&store.SubTemplate{}).Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("singbox"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"tag": "PASS"`) {
		t.Fatalf("自动回退选模应命中规范化同类的 sing-box 模板而非全表首条: code=%d body=%s", resp.Code, resp.Body.String())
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
