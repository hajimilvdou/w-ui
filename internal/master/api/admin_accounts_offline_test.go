package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// --- 仅用于构造历史会话。生产环境签发管理员令牌必须带真实账号的权限版本 ---
func (a *AuthService) issueToken(id uint, username, role string, epoch int64, ttl time.Duration) (string, error) {
	key, err := a.getSecret()
	if err != nil {
		return "", err
	}
	return signSessionToken(key, id, username, role, epoch, ttl)
}

func (a *AuthService) IssueToken(id uint, username, role string, ttl time.Duration) (string, error) {
	var ep int64
	if role == "admin" {
		ep = a.AdminSessionEpoch(context.Background())
	}
	return a.issueToken(id, username, role, ep, ttl)
}

func (a *AuthService) IssueUserToken(user *store.User, ttl time.Duration) (string, error) {
	return a.issueToken(user.ID, user.Username, "user", user.SessionEpoch, ttl)
}

func TestOfflineAdminMFA(t *testing.T) {
	// --- RFC 6238 第一个 SHA1 向量，截为验证器的六位 ---
	if totpCode([]byte("12345678901234567890"), 59/30) != "287082" {
		t.Fatal("动态口令不符合标准")
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	auth, err := NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	router := NewAdminRouter(AdminDeps{Store: st, Hub: hub.NewHub(st), Auth: auth, now: func() time.Time { return now }})
	send := func(cookie *http.Cookie, method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s 期望 %d，实际 %d", method, path, status, w.Code)
		}
		return w
	}
	decode := func(w *httptest.ResponseRecorder, into any) {
		t.Helper()
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
	ownerBody := `{"username":"first","password":"offline-owner"}`
	operatorBody := `{"username":"second","password":"offline-operator"}`
	owner := send(nil, "POST", "auth/setup", ownerBody, 200).Result().Cookies()[0]
	send(owner, "POST", "admins", operatorBody, 400)
	createOperator := strings.TrimSuffix(operatorBody, "}") + `,"access":{"users":"read","plans":"write","templates":"read","servers":"read","nodes":"write"}}`
	send(owner, "POST", "admins", createOperator, 201)
	send(owner, "POST", "admins", createOperator, 409)
	send(owner, "DELETE", "admins/1", "", 404)
	operator := send(nil, "POST", "auth/login", operatorBody, 200).Result().Cookies()[0]
	for _, path := range []string{"admins", "backup/download", "settings", "system/version", "audit-logs"} {
		send(operator, "GET", path, "", 403)
	}
	send(operator, "POST", "auth/revoke-sessions", "", 403)
	send(operator, "POST", "admins/1/reset-otp", "", 403)
	send(operator, "POST", "system/update/apply", "{}", 403)
	send(operator, "POST", "backup/restore", "", 403)
	send(operator, "GET", "backup/schedule", "", 403)
	send(operator, "PUT", "backup/schedule", "{}", 403)
	send(operator, "POST", "backup/migration", "{}", 403)
	send(operator, "POST", "nodes/1/cmd", `{"action":"self_update"}`, 403)
	send(operator, "POST", "sub-ip-cert/check", "{}", 403)
	send(operator, "GET", "users", "", 200)
	send(operator, "GET", "plans/catalog", "", 200)
	inb := store.Inbound{Name: "test", Tag: "test", Protocol: "anytls", ListenPort: 443, SettingsJSON: `{"tlsKeyPem":"hidden","tlsCertSource":"acme","streamSettings":{"privateKey":"hidden"}}`}
	if err := st.DB().Create(&inb).Error; err != nil {
		t.Fatal(err)
	}
	response := send(operator, "GET", "inbounds", "", 200).Body.String()
	if strings.Contains(response, "hidden") || !strings.Contains(response, "acme") {
		t.Fatal("业务管理员应只读取入站可编辑字段")
	}
	// --- 直接请求写接口也不能替换证书或迁移密钥，普通业务字段仍可编辑 ---
	send(operator, "POST", "nodes/1/token", "", 403)
	path := fmt.Sprintf("inbounds/%d", inb.ID)
	for _, edit := range []string{
		`{"SettingsJSON":"{}"}`, `{"NodeID":2}`, `{"TLSMode":"none"}`, `{"Protocol":"http"}`,
		`{"settings_patch":{"tlsKeyPem":null}}`, `{"settings_patch":{"certFile":"file","keyFile":"key"}}`,
	} {
		send(operator, "PUT", path, edit, 403)
	}
	for _, settings := range []string{
		`{"tlsCertSource":"custom","certFile":"file","keyFile":"key"}`,
		`{"streamSettings":{"tlsSettings":{"certificates":[{"certificateFile":"file","keyFile":"key"}]}}}`,
	} {
		send(operator, "POST", "inbounds", fmt.Sprintf(`{"NodeID":1,"Protocol":"anytls","ListenPort":443,"SettingsJSON":%q}`, settings), 403)
	}
	node := store.Node{Name: "offline"}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	send(owner, "POST", fmt.Sprintf("nodes/%d/token", node.ID), "", 200)
	var created store.Inbound
	decode(send(operator, "POST", "inbounds", fmt.Sprintf(`{"NodeID":%d,"Protocol":"anytls","ListenPort":8443,"SettingsJSON":"{\"tlsCertSource\":\"self_signed\"}"}`, node.ID), 201), &created)
	if strings.Contains(created.SettingsJSON, "KeyPem") {
		t.Fatal("创建回执泄露私钥")
	}
	send(operator, "PUT", fmt.Sprintf("inbounds/%d", created.ID), `{"Name":"edited","settings_patch":{"paddingScheme":"test"}}`, 200)
	var setup struct{ Secret, URI string }
	decode(send(operator, "POST", "auth/otp/setup", "{}", 200), &setup)
	secret, err := otpEncoding.DecodeString(setup.Secret)
	if err != nil || len(secret) != 20 {
		t.Fatal("二维码密钥格式错误")
	}
	code := func() string { return totpCode(secret, now.Unix()/30) }
	body := fmt.Sprintf(`{"password":"offline-operator","enabled":true,"code":"%s","secret":"%s"}`, code(), setup.Secret)
	var result struct{ Codes []string }
	decode(send(operator, "PUT", "auth/otp", body, 200), &result)
	if len(result.Codes) != 10 {
		t.Fatal("恢复码未生成")
	}
	send(operator, "GET", "users", "", 401)
	send(owner, "GET", "admins", "", 200)
	login := func(otp string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return send(nil, "POST", "auth/login", operatorBody[:len(operatorBody)-1]+fmt.Sprintf(`,"code":"%s"}`, otp), status)
	}
	if w := login("", 200); len(w.Result().Cookies()) > 0 || !strings.Contains(w.Body.String(), "requires_otp") {
		t.Fatal("二步验证被跳过")
	}
	login(code(), 401)
	now = now.Add(30 * time.Second)
	operator = login(code(), 200).Result().Cookies()[0]
	login(code(), 401)
	login(result.Codes[0], 200)
	login(result.Codes[0], 401)
	var list []struct {
		Username   string
		Owner, OTP bool
	}
	decode(send(owner, "GET", "admins", "", 200), &list)
	if len(list) != 2 || !list[0].Owner || list[1].Owner || !list[1].OTP {
		t.Fatalf("管理员列表错误 %+v", list)
	}
	change := `{"current_password":"offline-operator","new_password":"operator-changed"}`
	changed := send(operator, "POST", "auth/change-password", change, 200).Result().Cookies()[0]
	send(operator, "GET", "users", "", 401)
	send(changed, "GET", "admins", "", 403)
	operatorBody = strings.Replace(operatorBody, "offline-operator", "operator-changed", 1)
	now = now.Add(30 * time.Second)
	operator = login(code(), 200).Result().Cookies()[0]
	send(owner, "POST", "admins/2/reset-otp", "", 200)
	send(operator, "GET", "users", "", 401)
	operator = login("", 200).Result().Cookies()[0]
	send(owner, "DELETE", "admins/2", "", 200)
	send(operator, "GET", "users", "", 401)
	send(owner, "GET", "admins", "", 200)
	// --- 主管理员丢失手机时用恢复码解绑，旧会话立即作废 ---
	decode(send(owner, "POST", "auth/otp/setup", "{}", 200), &setup)
	secret, err = otpEncoding.DecodeString(setup.Secret)
	if err != nil {
		t.Fatal(err)
	}
	enroll := fmt.Sprintf(`{"password":"offline-owner","enabled":true,"code":"%s","secret":"%s"}`, code(), setup.Secret)
	enrolled := send(owner, "PUT", "auth/otp", enroll, 200)
	decode(enrolled, &result)
	send(owner, "GET", "admins", "", 401)
	current := enrolled.Result().Cookies()[0]
	remove := fmt.Sprintf(`{"password":"offline-owner","enabled":false,"code":"%s"}`, result.Codes[0])
	send(current, "PUT", "auth/otp", remove, 200)
	send(current, "GET", "admins", "", 401)
	if len(send(nil, "POST", "auth/login", ownerBody, 200).Result().Cookies()) != 1 {
		t.Fatal("恢复登录失败")
	}
}
