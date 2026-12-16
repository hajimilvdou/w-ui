package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 直接调用路由，认证、授权、事务和响应都走生产代码，无监听、无实际 Agent。 ---
func TestOfflineOpenAPI(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	auth, err := NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	router := NewAdminRouter(AdminDeps{Store: st, Auth: auth, Hub: hub.NewHub(st), now: func() time.Time { return now }})
	send := func(cookie *http.Cookie, key, method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s got %d, want %d", method, path, w.Code, status)
		}
		return w
	}
	pw, err := protocol.GenerateSecureToken(12)
	if err != nil {
		t.Fatal(err)
	}
	login := func(user string) string { return fmt.Sprintf(`{"username":%q,"password":%q}`, user, pw) }
	owner := send(nil, "", "POST", "auth/setup", login("first"), 200).Result().Cookies()[0]
	admin := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return send(owner, "", method, path, body, status)
	}
	plan := store.Plan{Name: "standard", TrafficLimitBytes: 1024, SpeedLimitKbps: 500, DefaultExpireDays: 30}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.Node{Name: "remote", MonthlyQuotaBytes: 6000, TrafficOffsetRx: 200, Secret: pw, PublicHost: "node.invalid"}).Error; err != nil {
		t.Fatal(err)
	}
	admin("POST", "keys", `{"name":"bad","scopes":["system.write"]}`, 400)
	admin("POST", "keys", `{"name":"bad","scopes":["users.read","users.read"]}`, 400)
	admin("POST", "keys", `{"name":"bad","scopes":["users.read"],"expires_at":"2000-01-01T00:00:00Z"}`, 400)
	type issued struct {
		ID    uint
		Token string
	}
	issue := func(scopes []string) issued {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"name": "shop", "scopes": scopes, "expires_at": now.Add(time.Hour)})
		w := admin("POST", "keys", string(body), 201)
		var k issued
		if json.Unmarshal(w.Body.Bytes(), &k) != nil || k.ID == 0 || k.Token == "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("issuing key")
		}
		return k
	}
	revoke := func(k issued) { admin("DELETE", fmt.Sprintf("keys/%d", k.ID), "", 200) }
	call := func(k issued, m, p, b string, s int) string {
		t.Helper()
		return send(nil, k.Token, m, "v1/"+p, b, s).Body.String()
	}
	scopes := []string{"users.read", "users.create", "users.status", "users.renew", "plans.read", "servers.read", "traffic.read"}
	// 每把单权限密钥都不能越界访问任何其他开放路由。
	for _, scope := range scopes {
		k := issue([]string{scope})
		send(owner, k.Token, "GET", "auth/status", "", 401)
		send(owner, k.Token, "GET", "keys", "", 401)
		send(owner, k.Token, "POST", "admins", "{}", 401)
		for _, route := range openRoutes() {
			if route.scope != scope {
				path := "v1" + strings.ReplaceAll(route.path, "{id}", "1")
				send(nil, k.Token, route.method, path, "", 403)
				send(owner, k.Token, route.method, path, "", 403)
			}
		}
		revoke(k)
		call(k, "GET", "users", "", 401)
	}
	k := issue(scopes)
	admin("GET", "v1/users", "", 401)
	for _, p := range []string{"users", "admins", "keys", "backup/download", "audit-logs", "settings"} {
		send(nil, k.Token, "GET", p, "", 401)
	}
	for _, p := range []string{"keys", "admins", "audit-logs"} {
		if body := admin("GET", p, "", 200).Body.String(); strings.Contains(body, k.Token) || strings.Contains(body, protocol.HashToken(k.Token)) {
			t.Fatalf("密钥泄露 %s", p)
		}
	}
	if !strings.Contains(call(k, "GET", "plans", "", 200), "standard") {
		t.Fatal("plans")
	}
	servers := call(k, "GET", "servers", "", 200)
	if !strings.Contains(servers, "remote") || strings.Contains(servers, pw) || strings.Contains(servers, "node.invalid") {
		t.Fatal("server scope")
	}
	if traffic := call(k, "GET", "traffic", "", 200); !strings.Contains(traffic, `"used_bytes":200`) || strings.Contains(traffic, "remote") {
		t.Fatal(traffic)
	}
	payload := fmt.Sprintf(`{"username":"member","password":%q,"plan_id":%d}`, pw, plan.ID)
	call(k, "POST", "users", strings.Replace(payload, "member", "", 1), 400)
	call(k, "POST", "users", strings.Replace(payload, fmt.Sprintf(`"plan_id":%d`, plan.ID), `"plan_id":99999`, 1), 400)
	created := call(k, "POST", "users", payload, 201)
	var user store.User
	if err := st.DB().Where("username = ?", "member").First(&user).Error; err != nil || user.ExpireAt == nil || !CheckPassword(user.PasswordHash, pw) {
		t.Fatal("开通失败")
	}
	call(k, "POST", "users", payload, 409)
	path := fmt.Sprintf("users/%d", user.ID)
	one := call(k, "GET", path, "", 200)
	list := call(k, "GET", "users?limit=1&username=member", "", 200)
	if !strings.Contains(one, `"speed_limit_kbps":500`) || !strings.Contains(list, `"traffic_limit_bytes":1024`) {
		t.Fatal("未继承套餐")
	}
	for _, secret := range []string{pw, user.UUID, user.SubToken, user.PasswordHash} {
		if strings.Contains(list+one+created, secret) {
			t.Fatal("用户凭据泄漏")
		}
	}
	call(k, "GET", "users/0", "", 400)
	call(k, "GET", "users/99999", "", 404)
	call(k, "GET", "users?limit=201", "", 400)
	if strings.TrimSpace(call(k, "GET", fmt.Sprintf("users?after=%d", user.ID), "", 200)) != "[]" {
		t.Fatal("翻页错误")
	}
	call(k, "PUT", path+"/enabled", `{}`, 400)
	call(k, "PUT", path+"/enabled", `{"enabled":false}`, 200)
	renew := fmt.Sprintf(`{"days":5,"expected_expire_at":%q}`, user.ExpireAt.Format(time.RFC3339Nano))
	renewOnly := issue([]string{"users.renew"})
	call(renewOnly, "POST", path+"/renew", strings.TrimSuffix(renew, "}")+`,"enabled":true,"portal_access":15}`, 200)
	revoke(renewOnly)
	call(k, "POST", path+"/renew", renew, 409)
	var updated store.User
	if err := st.DB().First(&updated, user.ID).Error; err != nil || updated.Enabled || updated.PortalAccess != 0 || !updated.ExpireAt.Equal(user.ExpireAt.AddDate(0, 0, 5)) {
		t.Fatal("重复续期或误启用")
	}
	statusOnly := issue([]string{"users.status"})
	call(statusOnly, "PUT", path+"/enabled", `{"enabled":true,"expire_at":null,"portal_access":15}`, 200)
	if err := st.DB().First(&updated, user.ID).Error; err != nil || !updated.Enabled || updated.PortalAccess != 0 || !updated.ExpireAt.Equal(user.ExpireAt.AddDate(0, 0, 5)) {
		t.Fatal("停启操作越过字段边界")
	}
	revoke(statusOnly)
	now = now.Add(time.Hour)
	call(k, "GET", "plans", "", 401)
	revoke(k)

	// --- 勾选仅查看、取消全部、改为可修改。变更权限即时撤销原会话。 ---
	admin("POST", "admins", strings.TrimSuffix(login("staff"), "}")+`,"access":{"users":"read"}}`, 201)
	var staff store.AdminUser
	if err := st.DB().Where("username = ?", "staff").First(&staff).Error; err != nil {
		t.Fatal(err)
	}
	access := fmt.Sprintf("admins/%d/access", staff.ID)
	operator := func() *http.Cookie {
		return send(nil, "", "POST", "auth/login", login("staff"), 200).Result().Cookies()[0]
	}
	ck := operator()
	request := func(m, p, b string, s int) string { t.Helper(); return send(ck, "", m, p, b, s).Body.String() }
	admin("PUT", "admins/1/access", `{"access":{}}`, 404)
	admin("PUT", access, `{"access":{"settings":"write"}}`, 400)
	if !strings.Contains(admin("GET", "admins", "", 200).Body.String(), `"users":"read"`) {
		t.Fatal("管理员列表未显示实际权限")
	}
	// --- 用量总数与线路明细分开授权。系统占位名随界面语言变化。 ---
	if err := st.DB().Create(&store.TrafficDaily{UserID: user.ID, StatDate: now.Format(time.DateOnly), NodeID: 999, BilledBytes: 37}).Error; err != nil {
		t.Fatal(err)
	}
	usage := path + "/usage?lang=en"
	if body := request("GET", usage, "", 200); !strings.Contains(body, `"billed":37`) || strings.Contains(body, `"history"`) || strings.Contains(body, `"lines"`) {
		t.Fatal("仅查看用户应只返回每日用量")
	}
	if body := admin("GET", usage, "", 200).Body.String(); !strings.Contains(body, "Deleted server") || !strings.Contains(body, "Unassigned route") {
		t.Fatal("主管理员应看到英文线路记录")
	}
	profile := request("GET", "users", "", 200)
	if strings.Contains(profile, user.SubToken) || strings.Contains(profile, user.UUID) || !strings.Contains(profile, "member") {
		t.Fatal("只读账户用户字段错误")
	}
	for _, p := range []string{"keys", "admins", "plans", "users/portal", path + "/uris", "analytics/detail", "nodes", "inbounds", "templates", "chains"} {
		request("GET", p, "", 403)
	}
	request("DELETE", path, "", 403)
	request("POST", "keys", "", 403)
	request("POST", "users/batch-action", "", 403)
	request("PUT", access, `{"access":{"users":"write"}}`, 403)
	admin("PUT", access, `{"access":{}}`, 200)
	request("GET", "users", "", 401)
	ck = operator()
	request("GET", "users", "", 403)
	request("GET", "auth/otp", "", 200)
	admin("PUT", access, `{"access":{"users":"write","plans":"read"}}`, 200)
	ck = operator()
	request("GET", "plans", "", 200)
	request("POST", "plans", "", 403)
	request("POST", "users", strings.Replace(payload, "member", "friend", 1), 201)
	request("POST", "wizard/preflight", "", 403)
	request("POST", "nodes/1/cmd", "", 403)

	// --- 通过真实路由覆盖跨栏目操作及只读投影，不调用 Agent。 ---
	admin("PUT", access, `{"access":{"servers":"read","nodes":"read","chains":"read","templates":"read","traffic":"read"}}`, 200)
	ck = operator()
	if err := st.DB().Create(&store.ChainRoute{Name: "chain", ExitPassword: pw}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.Inbound{Name: "test", NodeID: 1, Tag: "offline", Protocol: "anytls", ListenPort: 443, SettingsJSON: fmt.Sprintf(`{"password":%q}`, pw)}).Error; err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"chains", "inbounds", "templates", "external-subs", "nodes"} {
		if body := request("GET", path, "", 200); strings.Contains(body, pw) {
			t.Fatalf("只读返回包含凭据 %s", path)
		}
		request("POST", path, "{}", 403)
	}
	request("GET", "nodes/1/impact", "", 403)
	request("GET", "analytics/detail", "", 200)
	request("GET", "analytics/users", "", 403)
	request("GET", "analytics/nodes", "", 200)
	request("GET", "analytics/servers", "", 200)
	if dashboard := request("GET", "analytics/dashboard", "", 200); strings.Contains(dashboard, user.Username) || !strings.Contains(dashboard, `"top_users":[]`) {
		t.Fatal("无用户权限时概览只应保留统计")
	}
	admin("PUT", access, `{"access":{"traffic":"read","templates":"write"}}`, 200)
	ck = operator()
	request("GET", "analytics/servers", "", 403)
	for _, endpoint := range []string{"analytics/dashboard", "analytics/detail"} {
		if body := request("GET", endpoint, "", 200); strings.Contains(body, "remote") || !strings.Contains(body, `"kpi"`) {
			t.Fatalf("%s 不应显示未授权的服务器信息", endpoint)
		}
	}
	request("GET", "analytics/nodes", "", 403)
	if dashboard := request("GET", "analytics/dashboard", "", 200); !strings.Contains(dashboard, `"top_nodes":[]`) {
		t.Fatal("无节点权限时仍显示节点排名")
	}
	// --- 业务模板预览使用独立示例，不投递已配置的线路信息。 ---
	source := store.ExternalSub{Name: "external", SourceType: "manual_uri", ParsedNodesJSON: fmt.Sprintf(`[{"id":"sample","name":"customer","protocol":"trojan","password":%q,"server":"private.invalid","port":443}]`, pw)}
	if err := st.DB().Create(&source).Error; err != nil {
		t.Fatal(err)
	}
	preview := request("POST", "templates/preview", `{"format":"clash"}`, 200)
	if strings.Contains(preview, pw) || strings.Contains(preview, "private.invalid") || !strings.Contains(preview, "example.invalid") {
		t.Fatal("模板预览与实际线路未隔离")
	}
	if body := admin("POST", "templates/preview", `{"format":"clash"}`, 200).Body.String(); !strings.Contains(body, "private.invalid") {
		t.Fatal("主管理员未取到实际预览数据")
	}
	request("GET", "users", "", 403)
	request("GET", "nodes/1/brutal/state", "", 403)
	admin("PUT", access, `{"access":{"nodes":"write","servers":"read"}}`, 200)
	ck = operator()
	request("POST", "nodes/1/cmd", `{"action":"brutal_install"}`, 403)
	request("PUT", "inbounds/1", `{"settings_patch":{"tcpBrutal":{"enabled":true}}}`, 403)
	request("POST", "inbounds", `{"NodeID":1,"Protocol":"anytls","ListenPort":8443,"SettingsJSON":"{\"tcpBrutal\":{\"enabled\":true}}"}`, 403)
	request("DELETE", "inbounds/1", "", 403)
	request("DELETE", "nodes/1", "", 403)
	request("POST", "probe-targets", "{}", 403)
}

// --- 诊断与影响名单包含同样的三类明细，逐一验证缺少任一权限的情形。 ---
func TestOfflineAdminDiagnosisPermissions(t *testing.T) {
	claims := AuthClaims{OperatorRevision: 1}
	for _, route := range []string{"/api/users/{id}/diagnosis", "/api/nodes/{id}/impact"} {
		if businessAllowed(&claims, "GET", route) {
			t.Fatalf("缺失权限不应开放 %s", route)
		}
		claims.Access = map[string]string{"users": "read", "nodes": "read", "servers": "read"}
		if !businessAllowed(&claims, "GET", route) {
			t.Fatalf("三项查看权限应允许 %s", route)
		}
		for _, key := range []string{"users", "nodes", "servers"} {
			delete(claims.Access, key)
			if businessAllowed(&claims, "GET", route) {
				t.Fatalf("缺少 %s 权限时不应开放 %s", key, route)
			}
			claims.Access[key] = "read"
		}
		claims.Access = nil
	}
}

func TestOfflineOpenAPIDocument(t *testing.T) {
	data, err := os.ReadFile("../../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Scope string `json:"x-scope"`
		}
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	for _, route := range openRoutes() {
		method := strings.ToLower(route.method)
		ops := spec.Paths[route.path]
		if ops[method].Scope != route.scope {
			t.Fatalf("OpenAPI 权限不一致 %s %s", route.method, route.path)
		}
		delete(ops, method)
	}
	for path, ops := range spec.Paths {
		if len(ops) > 0 {
			t.Fatalf("文档包含未实现接口 %s %v", path, ops)
		}
	}
}
