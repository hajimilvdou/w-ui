package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"w-ui/internal/master/api"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
)

func TestFullAdminUserSubscriptionAndProbeSkinWorkflow(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "w-ui.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	adminPath := st.GetSetting(ctx, store.SettingAdminPath, "/w-admin")
	userPath := st.GetSetting(ctx, store.SettingUserPath, "/u-box")

	h := hub.NewHub(st)
	auth, err := api.NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}
	skinMgr, err := skin.NewManager(filepath.Join(dir, "skins"))
	if err != nil {
		t.Fatal(err)
	}

	builtInProbe := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("BUILTIN_PROBE_UI"))
	})

	gw := gateway.NewGateway(&gateway.DomainConfig{
		AdminPath:     adminPath,
		UserPath:      userPath,
		ProbeDisabled: !st.IsProbeEnabled(ctx),
	}, gateway.Handlers{})

	adminAPI := api.NewAdminRouter(api.AdminDeps{
		Store:   st,
		Hub:     h,
		Auth:    auth,
		Gateway: gw,
		Skins:   skinMgr,
		DataDir: dir,
	})
	userAPI := api.NewUserRouter(st, h, auth)
	subH := api.NewSubHandler(st, auth)

	gw.SetHandlers(gateway.Handlers{
		ProbeStatic:   skinMgr.WrapStaticHandler(builtInProbe, func(*http.Request) bool { return true }),
		ProbeSnapshot: http.HandlerFunc(h.HandleProbeSnapshot),
		ProbeWS:       http.HandlerFunc(h.HandleProbeWS),
		UserAPI:       userAPI,
		AdminAPI:      adminAPI,
		SubHandler:    subH,
		AgentWS:       http.HandlerFunc(h.ServeAgentHTTP),
	})

	srv := httptest.NewServer(gw)
	defer srv.Close()

	adminJar, _ := cookiejar.New(nil)
	adminClient := &http.Client{Jar: adminJar}

	// 1. Setup admin account & verify cookie path is strictly scoped to adminPath!
	setupResp, err := adminClient.Post(srv.URL+adminPath+"/api/auth/setup", "application/json",
		strings.NewReader(`{"username":"wcat","password":"password123"}`))
	if err != nil || setupResp.StatusCode != 200 {
		t.Fatalf("admin setup failed: err=%v status=%v", err, setupResp)
	}
	foundScopedCookie := false
	for _, ck := range setupResp.Cookies() {
		if ck.Name == api.AdminCookieName && ck.Path == adminPath && ck.HttpOnly {
			foundScopedCookie = true
		}
	}
	_ = setupResp.Body.Close()
	if !foundScopedCookie {
		t.Fatalf("expected HttpOnly admin cookie strictly scoped to Path=%s", adminPath)
	}

	// 2. Create a dual-stack Node, VLESS REALITY Inbound, Plan, and Friend User.
	postJSON := func(c *http.Client, path, payload string) (int, map[string]any) {
		resp, err := c.Post(srv.URL+path, "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	code, nodeOut := postJSON(adminClient, adminPath+"/api/nodes", `{"name":"jp-osaka","region_code":"JP","public_ipv4":"203.0.113.196","public_ipv6":"2001:db8:6::2b8","traffic_multiplier":1.5}`)
	if code != 201 || nodeOut["install_token"] == "" {
		t.Fatalf("create node failed: %d %+v", code, nodeOut)
	}
	nodeID := uint(nodeOut["node"].(map[string]any)["ID"].(float64))

	code, _ = postJSON(adminClient, adminPath+"/api/inbounds", `{"NodeID":`+itoaUint(nodeID)+`,"Tag":"jp-vless","Name":"日本大阪","Protocol":"vless","ListenPort":443,"TLSMode":"reality","SNIOrDomain":"www.apple.com","EntryIPMode":"dual_prefer_v4","ExitIPMode":"dual_prefer_v6","SettingsJSON":"{\"publicKey\":\"pub123\",\"flow\":\"xtls-rprx-vision\",\"streamSettings\":{\"network\":\"tcp\"}}","Enabled":true}`)
	if code != 201 {
		t.Fatalf("create inbound failed: %d", code)
	}

	code, planOut := postJSON(adminClient, adminPath+"/api/plans", `{"Name":"拼车标准包","TrafficLimitBytes":107374182400,"SpeedLimitKbps":50000,"MaxOnlineIPs":3}`)
	if code != 201 {
		t.Fatalf("create plan failed: %d %+v", code, planOut)
	}
	planID := uint(planOut["ID"].(float64))

	code, userOut := postJSON(adminClient, adminPath+"/api/users", `{"username":"alice","password":"alicepass","portal_access":8,"plan_id":`+itoaUint(planID)+`,"expire_days":30}`)
	if code != 201 {
		t.Fatalf("create user failed: %d %+v", code, userOut)
	}
	oldSubToken := userOut["user"].(map[string]any)["SubToken"].(string)

	// 3. Pull subscription with Clash/Mihomo UA -> verify dual-stack fallback & X25519MLKEM768 & Userinfo header!
	subReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/s/"+oldSubToken, nil)
	subReq.Header.Set("User-Agent", "ClashVerge/2.0 mihomo")
	subResp, err := http.DefaultClient.Do(subReq)
	if err != nil || subResp.StatusCode != 200 {
		t.Fatalf("subscription pull failed: err=%v status=%v", err, subResp)
	}
	subBody, _ := io.ReadAll(subResp.Body)
	_ = subResp.Body.Close()
	if !strings.Contains(string(subBody), "support-x25519mlkem768: true") || !strings.Contains(string(subBody), "type: fallback") {
		t.Fatalf("expected dual-stack fallback + X25519MLKEM768 in Clash YAML, got:\n%s", string(subBody))
	}
	if subResp.Header.Get("Subscription-Userinfo") == "" {
		t.Fatal("missing Subscription-Userinfo header")
	}

	// Invalid token must return silent empty 404.
	badSub, _ := http.Get(srv.URL + "/s/nonexistent-token-12345678")
	if badSub.StatusCode != 404 {
		t.Fatalf("expected 404 for invalid sub token, got %d", badSub.StatusCode)
	}
	_ = badSub.Body.Close()

	// 4. Friend Self-Service Portal login -> reset leaked token -> old token returns 404!
	friendJar, _ := cookiejar.New(nil)
	friendClient := &http.Client{Jar: friendJar}
	code, _ = postJSON(friendClient, userPath+"/api/auth/login", `{"username":"alice","password":"alicepass"}`)
	if code != 200 {
		t.Fatalf("friend login failed: %d", code)
	}
	code, resetOut := postJSON(friendClient, userPath+"/api/me/reset-token", `{}`)
	if code != 200 || resetOut["sub_url"] == "" {
		t.Fatalf("friend reset-token failed: %d %+v", code, resetOut)
	}
	oldCheck, _ := http.Get(srv.URL + "/s/" + oldSubToken)
	if oldCheck.StatusCode != 404 {
		t.Fatalf("expected old token 404 after reset, got %d", oldCheck.StatusCode)
	}
	_ = oldCheck.Body.Close()

	// 5. Verify default-off Probe returns Silent404 on /, then hot-enable via PUT /api/settings -> Upload Custom Probe Skin -> Verify -> Purge!
	offProbeResp, _ := http.Get(srv.URL + "/")
	if offProbeResp.StatusCode != 404 {
		t.Fatalf("expected / to return 404 when probe_enabled defaults to false, got %d", offProbeResp.StatusCode)
	}
	_ = offProbeResp.Body.Close()

	putReq, _ := http.NewRequest(http.MethodPut, srv.URL+adminPath+"/api/settings", strings.NewReader(`{"probe_enabled":"true"}`))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := adminClient.Do(putReq)
	if err != nil || putResp.StatusCode != 200 {
		t.Fatalf("hot-enable probe failed: err=%v status=%v", err, putResp)
	}
	_ = putResp.Body.Close()

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, _ := zw.Create("index.html")
	_, _ = fw.Write([]byte("<html>CUSTOM_CAT_PROBE_SKIN</html>"))
	_ = zw.Close()

	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("name", "My Dark Skin")
	part, _ := mw.CreateFormFile("file", "my-skin.zip")
	_, _ = part.Write(zipBuf.Bytes())
	_ = mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, srv.URL+adminPath+"/api/probe-skins/upload", &mp)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := adminClient.Do(upReq)
	if err != nil || upResp.StatusCode != 201 {
		t.Fatalf("upload probe skin failed: err=%v status=%v", err, upResp)
	}
	var skinRec map[string]any
	_ = json.NewDecoder(upResp.Body).Decode(&skinRec)
	_ = upResp.Body.Close()
	skinID := skinRec["ID"].(string)

	code, _ = postJSON(adminClient, adminPath+"/api/probe-skins/"+skinID+"/activate", `{}`)
	if code != 200 {
		t.Fatalf("activate skin failed: %d", code)
	}
	probeResp, _ := http.Get(srv.URL + "/")
	probeBody, _ := io.ReadAll(probeResp.Body)
	_ = probeResp.Body.Close()
	if !strings.Contains(string(probeBody), "CUSTOM_CAT_PROBE_SKIN") {
		t.Fatalf("expected custom probe skin on /, got %q", string(probeBody))
	}

	// Rollback to built-in probe.
	postJSON(adminClient, adminPath+"/api/probe-skins/reset-default", `{}`)
	probeResp2, _ := http.Get(srv.URL + "/")
	probeBody2, _ := io.ReadAll(probeResp2.Body)
	_ = probeResp2.Body.Close()
	if string(probeBody2) != "BUILTIN_PROBE_UI" {
		t.Fatalf("expected rollback to built-in probe, got %q", string(probeBody2))
	}

	// Purge/uninstall probe module data and verify / returns 404 again immediately.
	code, purgeOut := postJSON(adminClient, adminPath+"/api/probe/purge", `{}`)
	if code != 200 || purgeOut["ok"] != true {
		t.Fatalf("probe purge failed: %d %+v", code, purgeOut)
	}
	purgedResp, _ := http.Get(srv.URL + "/")
	if purgedResp.StatusCode != 404 {
		t.Fatalf("expected / to return 404 after probe purge, got %d", purgedResp.StatusCode)
	}
	_ = purgedResp.Body.Close()

	// 6. Verify all 5 analytics endpoints and SQLite hot backup download.
	for _, ep := range []string{
		"/api/analytics/dashboard?range=month",
		"/api/analytics/users?range=month",
		"/api/analytics/nodes?range=month",
		"/api/analytics/servers",
		"/api/analytics/detail",
	} {
		resp, err := adminClient.Get(srv.URL + adminPath + ep)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("analytics endpoint %s failed: err=%v status=%v", ep, err, resp)
		}
		_ = resp.Body.Close()
	}

	bkResp, err := adminClient.Get(srv.URL + adminPath + "/api/backup/download")
	if err != nil || bkResp.StatusCode != 200 {
		t.Fatalf("backup download failed: err=%v status=%v", err, bkResp)
	}
	bkHdr := make([]byte, 16)
	_, _ = io.ReadFull(bkResp.Body, bkHdr)
	_ = bkResp.Body.Close()
	if !strings.HasPrefix(string(bkHdr), "SQLite format 3") {
		t.Fatalf("expected valid SQLite backup file, got header %q", string(bkHdr))
	}
}

func itoaUint(v uint) string {
	b, _ := json.Marshal(v)
	return string(b)
}
