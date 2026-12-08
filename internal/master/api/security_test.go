package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"w-ui/internal/master/api"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/scheduler"
	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

func TestXFFSpoofingDoesNotBypassLoginRateLimit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "xff_test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	authSvc, err := api.NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}

	// External public client spoofing rotating X-Forwarded-For values must still be rate-limited by RemoteAddr.
	for i := 0; i < 6; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		req.RemoteAddr = "203.0.113.42:54321"
		req.Header.Set("X-Forwarded-For", "198.51.100."+strconv.Itoa(i+1))
		authSvc.RecordLoginFailure(ctx, req)
	}
	checkReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	checkReq.RemoteAddr = "203.0.113.42:54322"
	checkReq.Header.Set("X-Forwarded-For", "198.51.100.99")
	if err := authSvc.CheckLoginAllowed(ctx, checkReq); err == nil {
		t.Fatal("expected public client spoofing XFF to be rate-limited after 6 failures")
	}
}

func TestPlanACLStrictUserIDsAndSubscriptionFixes(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "acl_test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "NodeA", PublicIPv4: "1.2.3.4", HasIPv4: true, PublicVisible: true}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	inb1 := store.Inbound{NodeID: node.ID, Tag: "inb-1", Name: "Allowed-Node", Protocol: "vless", ListenPort: 443, TLSMode: "reality", SNIOrDomain: "aws.amazon.com", SettingsJSON: `{"publicKey":"pk1"}`, Enabled: true}
	inb2 := store.Inbound{NodeID: node.ID, Tag: "inb-2", Name: "Blocked-Node", Protocol: "vless", ListenPort: 8443, TLSMode: "reality", SNIOrDomain: "aws.amazon.com", SettingsJSON: `{"publicKey":"pk2"}`, Enabled: true}
	if err := st.DB().Create(&inb1).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&inb2).Error; err != nil {
		t.Fatal(err)
	}

	plan := store.Plan{
		Name:              "StrictPlan",
		NodeOverridesJSON: `{"explicit_selection":true,"selected_keys":["inb:` + strconv.Itoa(int(inb1.ID)) + `"]}`,
	}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{
		Username:     "alice",
		PasswordHash: "x",
		UUID:         "11111111-2222-3333-4444-555555555555",
		SubToken:     "tok-alice-strict",
		PlanID:       plan.ID,
		Enabled:      true,
		SubEnabled:   true,
	}
	if err := st.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	user.Plan = plan

	// 1. BuildNodeConfig must scope user to inb1 ONLY and serialize non-nil empty []uint{} on inb2.
	cfg, err := hub.BuildNodeConfig(ctx, st, node.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig failed: %v", err)
	}
	if len(cfg.Inbounds) != 2 {
		t.Fatalf("expected 2 inbounds, got %d", len(cfg.Inbounds))
	}
	for _, spec := range cfg.Inbounds {
		if spec.InboundID == inb1.ID {
			if len(spec.UserIDs) != 1 || spec.UserIDs[0] != user.ID {
				t.Fatalf("expected inb1 UserIDs=[%d], got %#v", user.ID, spec.UserIDs)
			}
		}
		if spec.InboundID == inb2.ID {
			if spec.UserIDs == nil || len(spec.UserIDs) != 0 {
				t.Fatalf("expected inb2 UserIDs=non-nil empty slice, got %#v (isNil=%v)", spec.UserIDs, spec.UserIDs == nil)
			}
		}
	}

	// 2. Subscription handler accepts ?target=clash alias and excludes inb2.
	authSvc, _ := api.NewAuthService(st)
	subH := api.NewSubHandler(st, authSvc)
	rr := httptest.NewRecorder()
	subH.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/s/tok-alice-strict?target=clash", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 on ?target=clash, got %d: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, "Allowed-Node") || strings.Contains(body, "Blocked-Node") {
		t.Fatalf("subscription ACL mismatch:\n%s", body)
	}

	// 3. Duplicate names deduplicated, sing-box drops deprecated block outbound & server_port on Hy2 port hopping,
	//    and ss:// uses RawURLEncoding + %20 fragment.
	dupNodes := []sub.ProxyNodeIR{
		{Name: "Dup Node", Protocol: "ss", Server: "1.1.1.1", Port: 443, Method: "aes-256-gcm", Password: "p+w/1=2"},
		{Name: "Dup Node", Protocol: "hysteria2", Server: "2.2.2.2", Port: 443, PortHopRange: "20000-20010", Password: "pw", TLS: true, SNI: "example.com"},
	}
	_, sbBytes, err := sub.Render(dupNodes, sub.RenderOptions{Format: sub.FormatSingBox})
	if err != nil {
		t.Fatalf("sing-box render failed: %v", err)
	}
	sbStr := string(sbBytes)
	if strings.Contains(sbStr, `"type": "block"`) {
		t.Fatalf("sing-box output must not emit deprecated block outbound:\n%s", sbStr)
	}
	if !strings.Contains(sbStr, `"Dup Node (2)"`) {
		t.Fatalf("expected deduplicated node name in sing-box:\n%s", sbStr)
	}
	var sbDoc struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	_ = json.Unmarshal(sbBytes, &sbDoc)
	for _, ob := range sbDoc.Outbounds {
		if ob["type"] == "hysteria2" {
			if _, hasSinglePort := ob["server_port"]; hasSinglePort {
				t.Fatalf("hysteria2 outbound with server_ports must omit server_port: %#v", ob)
			}
		}
	}

	_, uriB64, _ := sub.Render(dupNodes, sub.RenderOptions{Format: sub.FormatURI})
	rawURIs, _ := base64.StdEncoding.DecodeString(string(uriB64))
	uriStr := string(rawURIs)
	if !strings.Contains(uriStr, "#Dup%20Node") || strings.Contains(uriStr, "#Dup+Node") {
		t.Fatalf("expected RFC 3986 %%20 URI fragment, got:\n%s", uriStr)
	}
	firstLine := strings.Split(uriStr, "\n")[0]
	if strings.Contains(firstLine, "=") {
		t.Fatalf("expected unpadded SIP002 RawURLEncoding in ss:// URI, got: %s", firstLine)
	}
}

func TestSecurityHardeningDisabledUserMassAssignAndValidation(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "sec_test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	h := hub.NewHub(st)
	authSvc, _ := api.NewAuthService(st)
	gw := gateway.NewGateway(&gateway.DomainConfig{AdminPath: "/w-admin", UserPath: "/u-box"}, gateway.Handlers{})

	adminSrv := httptest.NewServer(api.NewAdminRouter(api.AdminDeps{
		Store: st, Hub: h, Auth: authSvc, Gateway: gw, DataDir: tmpDir,
	}))
	defer adminSrv.Close()
	userSrv := httptest.NewServer(api.NewUserRouter(st, h, authSvc))
	defer userSrv.Close()

	// Setup admin
	resp, err := http.Post(adminSrv.URL+"/api/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"Password123!"}`))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("admin setup failed: %v", err)
	}
	adminCookies := resp.Cookies()
	_ = resp.Body.Close()

	adminReq := func(method, path string, body any) (*http.Response, string) {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, adminSrv.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, ck := range adminCookies {
			req.AddCookie(ck)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(res.Body)
		return res, buf.String()
	}

	// Create plan & permanent user (never_expire=true even though DefaultExpireDays=30)
	resPlan, rawPlan := adminReq("POST", "/api/plans", map[string]any{
		"Name":                "Default30",
		"DefaultExpireDays":   30,
		"MonthlyResetEnabled": false,
	})
	if resPlan.StatusCode != 201 {
		t.Fatalf("create plan failed: %d %s", resPlan.StatusCode, rawPlan)
	}
	var createdPlan store.Plan
	_ = json.Unmarshal([]byte(rawPlan), &createdPlan)
	if createdPlan.MonthlyResetEnabled {
		t.Fatal("expected MonthlyResetEnabled=false to persist instead of GORM default:true override")
	}

	resUser, rawUser := adminReq("POST", "/api/users", map[string]any{
		"username":     "bob",
		"password":     "BobPass123",
		"plan_id":      createdPlan.ID,
		"never_expire": true,
	})
	if resUser.StatusCode != 201 {
		t.Fatalf("create user failed: %d %s", resUser.StatusCode, rawUser)
	}
	var userOut struct {
		User struct {
			ID       uint       `json:"ID"`
			UUID     string     `json:"UUID"`
			ExpireAt *time.Time `json:"ExpireAt"`
		} `json:"user"`
	}
	_ = json.Unmarshal([]byte(rawUser), &userOut)
	if userOut.User.ExpireAt != nil {
		t.Fatalf("expected never_expire=true user to have nil ExpireAt, got %v", userOut.User.ExpireAt)
	}
	origUUID := userOut.User.UUID

	// Mass assignment attempt on PUT /api/users/{id} must not alter uuid or password_hash
	resPatch, _ := adminReq("PUT", "/api/users/"+strconv.Itoa(int(userOut.User.ID)), map[string]any{
		"uuid":          "hacked-uuid",
		"password_hash": "hacked-hash",
		"nickname":      "Bobby",
	})
	if resPatch.StatusCode != 200 {
		t.Fatalf("user patch failed: %d", resPatch.StatusCode)
	}
	var reloadedUser store.User
	_ = st.DB().First(&reloadedUser, userOut.User.ID).Error
	if reloadedUser.UUID != origUUID || reloadedUser.PasswordHash == "hacked-hash" {
		t.Fatalf("mass assignment bypassed protection! uuid=%s hash=%s", reloadedUser.UUID, reloadedUser.PasswordHash)
	}

	// Deleting plan with active users must fail with 409 Conflict
	resDelPlan, _ := adminReq("DELETE", "/api/plans/"+strconv.Itoa(int(createdPlan.ID)), nil)
	if resDelPlan.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 when deleting plan in use, got %d", resDelPlan.StatusCode)
	}

	// Cert validate must reject local filesystem paths
	resVal, _ := adminReq("POST", "/api/certs/validate", map[string]any{
		"cert_file": "/etc/passwd",
		"key_file":  "/etc/passwd",
	})
	if resVal.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for local cert_file validation, got %d", resVal.StatusCode)
	}

	// Settings must reject reserved admin_path and identical paths
	resBadPath, _ := adminReq("PUT", "/api/settings", map[string]string{"admin_path": "/api"})
	if resBadPath.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for reserved admin_path /api, got %d", resBadPath.StatusCode)
	}

	// Login as user Bob, verify /api/me=200, then disable Bob and verify /api/me immediately returns 401!
	uLoginResp, err := http.Post(userSrv.URL+"/api/auth/login", "application/json", strings.NewReader(`{"username":"bob","password":"BobPass123"}`))
	if err != nil || uLoginResp.StatusCode != 200 {
		t.Fatalf("user login failed: %v", err)
	}
	userCookies := uLoginResp.Cookies()
	_ = uLoginResp.Body.Close()

	meReq, _ := http.NewRequest("GET", userSrv.URL+"/api/me", nil)
	for _, ck := range userCookies {
		meReq.AddCookie(ck)
	}
	meRes, err := http.DefaultClient.Do(meReq)
	if err != nil || meRes.StatusCode != 200 {
		t.Fatalf("expected 200 on /api/me while enabled, got %v %v", meRes, err)
	}
	_ = meRes.Body.Close()

	// Disable Bob via admin
	_, _ = adminReq("PUT", "/api/users/"+strconv.Itoa(int(userOut.User.ID)), map[string]any{"enabled": false})

	meReq2, _ := http.NewRequest("GET", userSrv.URL+"/api/me", nil)
	for _, ck := range userCookies {
		meReq2.AddCookie(ck)
	}
	meRes2, err := http.DefaultClient.Do(meReq2)
	if err != nil || meRes2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on /api/me immediately after disabling user, got %v %v", meRes2, err)
	}
	_ = meRes2.Body.Close()

	// Scheduler EnforceExpiredUsers: auto-renews auto_renew plan user, disables disable plan user.
	now := time.Now().UTC()
	past := now.Add(-2 * time.Hour)
	planAuto := store.Plan{Name: "AutoRenewPlan", ExpireAction: "auto_renew", DefaultExpireDays: 30}
	_ = st.DB().Create(&planAuto).Error
	uAuto := store.User{Username: "auto1", PasswordHash: "x", UUID: "22222222-2222-3333-4444-555555555555", SubToken: "t-auto1", PlanID: planAuto.ID, ExpireAt: &past, Enabled: true, SubEnabled: true}
	_ = st.DB().Create(&uAuto).Error
	uExp := store.User{Username: "exp1", PasswordHash: "x", UUID: "33333333-2222-3333-4444-555555555555", SubToken: "t-exp1", PlanID: createdPlan.ID, ExpireAt: &past, Enabled: true, SubEnabled: true}
	_ = st.DB().Create(&uExp).Error

	sched := scheduler.New(st, h)
	sched.EnforceExpiredUsers(ctx, now)

	var rAuto, rExp store.User
	_ = st.DB().First(&rAuto, uAuto.ID).Error
	_ = st.DB().First(&rExp, uExp.ID).Error
	if rAuto.ExpireAt == nil || !rAuto.ExpireAt.After(now) {
		t.Fatalf("expected auto_renew expired user to roll forward, got %v", rAuto.ExpireAt)
	}
	if rExp.Enabled {
		t.Fatal("expected expired user with ExpireAction=disable to be disabled by scheduler")
	}

	// Expired exact custom cert must be skipped in favor of a valid wildcard cert.
	tlsMgr, err := gateway.NewTLSManager(filepath.Join(tmpDir, "tls"))
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	kder, _ := x509.MarshalECPrivateKey(priv)
	kPEM := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}))

	makeCert := func(cn string, sans []string, nb, na time.Time) string {
		tpl := &x509.Certificate{
			SerialNumber: big.NewInt(99),
			Subject:      pkix.Name{CommonName: cn},
			DNSNames:     sans,
			NotBefore:    nb,
			NotAfter:     na,
		}
		der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &priv.PublicKey, priv)
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	expiredPEM := makeCert("expired.example.com", []string{"expired.example.com"}, now.Add(-48*time.Hour), now.Add(-1*time.Hour))
	validWildPEM := makeCert("*.example.com", []string{"*.example.com"}, now.Add(-1*time.Hour), now.Add(48*time.Hour))

	tlsMgr.LoadCustomCerts([]gateway.CustomCertEntry{
		{Domains: []string{"expired.example.com"}, CertPEM: expiredPEM, KeyPEM: kPEM},
		{Domains: []string{"*.example.com"}, CertPEM: validWildPEM, KeyPEM: kPEM},
	})
	gotCert, err := tlsMgr.TLSConfig().GetCertificate(&tls.ClientHelloInfo{ServerName: "expired.example.com"})
	if err != nil || gotCert == nil || gotCert.Leaf == nil {
		t.Fatalf("expected valid wildcard fallback cert, got cert=%v err=%v", gotCert, err)
	}
	if gotCert.Leaf.Subject.CommonName != "*.example.com" {
		t.Fatalf("expected expired exact cert to be skipped and wildcard *.example.com returned, got %q", gotCert.Leaf.Subject.CommonName)
	}
}

func TestSubForceHTTPSRejectsPlaintextHTTP(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sub_https_test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	authSvc, err := api.NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}
	plan := store.Plan{Name: "Basic", NodeTagsJSON: "[]"}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{
		Username:     "alice",
		PasswordHash: "hash",
		UUID:         "11111111-2222-3333-4444-555555555555",
		SubToken:     "1234567890abcdef1234567890abcdef",
		PlanID:       plan.ID,
		Enabled:      true,
		SubEnabled:   true,
	}
	if err := st.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	subH := api.NewSubHandler(st, authSvc)

	// Enable strict HTTPS-only subscription enforcement.
	if err := st.SetSetting(ctx, store.SettingSubForceHTTPS, "true"); err != nil {
		t.Fatal(err)
	}

	// Plaintext HTTP must return featureless 404 even with a spoofed X-Forwarded-Proto header.
	rPlain := httptest.NewRequest(http.MethodGet, "http://panel.example.com/s/"+user.SubToken+"?t=clash", nil)
	rPlain.RemoteAddr = "203.0.113.55:44321"
	rPlain.Header.Set("X-Forwarded-Proto", "https")
	rrPlain := httptest.NewRecorder()
	subH.ServeHTTP(rrPlain, rPlain)
	if rrPlain.Code != http.StatusNotFound || rrPlain.Body.Len() != 0 {
		t.Fatalf("expected empty 404 on spoofed plaintext HTTP when sub_force_https=true, got %d %q", rrPlain.Code, rrPlain.Body.String())
	}

	// Plaintext HTTP via explicitly registered trusted HTTPS proxy succeeds.
	trustedSubH := gateway.WithTrustedHTTPSProxies(subH, map[netip.Addr]struct{}{netip.MustParseAddr("10.0.0.9"): {}})
	rProxy := httptest.NewRequest(http.MethodGet, "http://panel.example.com/s/"+user.SubToken+"?t=clash", nil)
	rProxy.RemoteAddr = "10.0.0.9:51234"
	rProxy.Header.Set("X-Forwarded-Proto", "https")
	rrProxy := httptest.NewRecorder()
	trustedSubH.ServeHTTP(rrProxy, rProxy)
	if rrProxy.Code != http.StatusOK {
		t.Fatalf("expected 200 via trusted HTTPS proxy, got %d %q", rrProxy.Code, rrProxy.Body.String())
	}

	// Native TLS request succeeds with hardened Clash output.
	rTLS := httptest.NewRequest(http.MethodGet, "https://panel.example.com/s/"+user.SubToken+"?t=clash", nil)
	rrTLS := httptest.NewRecorder()
	subH.ServeHTTP(rrTLS, rTLS)
	if rrTLS.Code != http.StatusOK {
		t.Fatalf("expected 200 on native TLS request, got %d %q", rrTLS.Code, rrTLS.Body.String())
	}
	body := rrTLS.Body.String()
	if !strings.Contains(body, "respect-rules: true") || !strings.Contains(body, "AND,((NETWORK,UDP),(DST-PORT,443)),REJECT") {
		t.Fatalf("expected hardened anti-leak Clash subscription on HTTPS, got:\n%s", body)
	}
}

func TestCreateExplicitZeroOverridesAtomic(t *testing.T) {
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "zero_overrides.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	h := hub.NewHub(st)
	authSvc, _ := api.NewAuthService(st)
	gw := gateway.NewGateway(&gateway.DomainConfig{AdminPath: "/w-admin", UserPath: "/u-box"}, gateway.Handlers{})
	adminSrv := httptest.NewServer(api.NewAdminRouter(api.AdminDeps{
		Store: st, Hub: h, Auth: authSvc, Gateway: gw, DataDir: tmpDir,
	}))
	defer adminSrv.Close()

	resp, err := http.Post(adminSrv.URL+"/api/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"Password123!"}`))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("admin setup failed: %v", err)
	}
	adminCookies := resp.Cookies()
	_ = resp.Body.Close()

	postJSON := func(path string, payload map[string]any) (int, string) {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, adminSrv.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		for _, ck := range adminCookies {
			req.AddCookie(ck)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(res.Body)
		return res.StatusCode, buf.String()
	}

	// 1. Hidden IPv6-only node with has_ipv4=false and traffic_multiplier=0 must persist exact zeros in DB.
	zeroMult := 0.0
	code, rawNode := postJSON("/api/nodes", map[string]any{
		"name":               "hidden-zero-node",
		"public_ipv6":        "2001:db8::1",
		"public_visible":     false,
		"traffic_multiplier": zeroMult,
	})
	if code != http.StatusCreated {
		t.Fatalf("POST /api/nodes failed: %d %s", code, rawNode)
	}
	var nodeResp struct {
		Node store.Node `json:"node"`
	}
	_ = json.Unmarshal([]byte(rawNode), &nodeResp)
	var dbNode store.Node
	if err := st.ReadDB().First(&dbNode, nodeResp.Node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if dbNode.PublicVisible || dbNode.HasIPv4 || dbNode.TrafficMultiplier != 0 {
		t.Fatalf("expected hidden/no-v4/0x node in DB, got pub=%v v4=%v mult=%v", dbNode.PublicVisible, dbNode.HasIPv4, dbNode.TrafficMultiplier)
	}

	// 2. Disabled inbound must persist enabled=false.
	code, rawInb := postJSON("/api/inbounds", map[string]any{
		"NodeID":     dbNode.ID,
		"Name":       "disabled-vless",
		"Protocol":   "vless",
		"ListenPort": 14430,
		"Enabled":    false,
	})
	if code != http.StatusCreated {
		t.Fatalf("POST /api/inbounds failed: %d %s", code, rawInb)
	}
	var inbResp store.Inbound
	_ = json.Unmarshal([]byte(rawInb), &inbResp)
	var dbInb store.Inbound
	if err := st.ReadDB().First(&dbInb, inbResp.ID).Error; err != nil {
		t.Fatal(err)
	}
	if dbInb.Enabled {
		t.Fatal("expected created inbound enabled=false in DB")
	}

	// 3. Hidden template must persist user_visible=false.
	code, rawTpl := postJSON("/api/templates", map[string]any{
		"Name":        "hidden-tpl",
		"UserVisible": false,
	})
	if code != http.StatusCreated {
		t.Fatalf("POST /api/templates failed: %d %s", code, rawTpl)
	}
	var tplResp store.SubTemplate
	_ = json.Unmarshal([]byte(rawTpl), &tplResp)
	var dbTpl store.SubTemplate
	if err := st.ReadDB().First(&dbTpl, tplResp.ID).Error; err != nil {
		t.Fatal(err)
	}
	if dbTpl.UserVisible {
		t.Fatal("expected created template user_visible=false in DB")
	}
}


