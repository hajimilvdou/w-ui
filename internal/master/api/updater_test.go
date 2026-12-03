package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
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

func TestUpdaterPlanCatalogAndHy2ACMEContract(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	h := hub.NewHub(st)
	authSvc, err := api.NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}
	tlsMgr, err := gateway.NewTLSManager(filepath.Join(tmpDir, "certs"))
	if err != nil {
		t.Fatal(err)
	}
	skinMgr, err := skin.NewManager(filepath.Join(tmpDir, "skins"))
	if err != nil {
		t.Fatal(err)
	}

	router := api.NewAdminRouter(api.AdminDeps{
		Store:   st,
		Hub:     h,
		Auth:    authSvc,
		TLS:     tlsMgr,
		Skins:   skinMgr,
		DataDir: tmpDir,
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	// Setup admin & capture session cookie
	resp, err := http.Post(srv.URL+"/api/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"Password123!"}`))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("setup failed: status=%v err=%v", resp, err)
	}
	cookies := resp.Cookies()
	_ = resp.Body.Close()

	doReq := func(method, path, body, ct string) (*http.Response, []byte) {
		var rdr *bytes.Reader
		if body != "" {
			rdr = bytes.NewReader([]byte(body))
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rdr)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(res.Body)
		return res, buf.Bytes()
	}

	// 1. Check /api/system/version (and verify default hajimilvdou/w-ui repo fallback even when stored empty)
	_ = st.SetSetting(ctx, store.SettingUpdateRepo, "")
	res, raw := doReq("GET", "/api/system/version", "", "")
	if res.StatusCode != 200 || !strings.Contains(string(raw), `"master"`) || !strings.Contains(string(raw), `"update_repo":"hajimilvdou/w-ui"`) {
		t.Fatalf("/api/system/version failed or missing default repo: %d %s", res.StatusCode, string(raw))
	}

	// 2. Check /api/system/update/check against local mock manifest server
	manifestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"v9.9.9","changelog":"Hot update test","assets":{"linux-amd64":{"url":"https://example.com/w-ui-master","sha256":"abc"}}}`))
	}))
	defer manifestSrv.Close()

	res, raw = doReq("POST", "/api/system/update/check", `{"manifest_url":"`+manifestSrv.URL+`"}`, "application/json")
	if res.StatusCode != 200 || !strings.Contains(string(raw), `"has_update":true`) {
		t.Fatalf("update/check failed: %d %s", res.StatusCode, string(raw))
	}

	// 3. Verify /api/system/update/apply strictly rejects non-ELF uploads (anti-brick safety!)
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("file", "bad.bin")
	_, _ = fw.Write([]byte("NOT_AN_ELF_FILE_CONTENT"))
	_ = mw.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/api/system/update/apply", &mpBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	resBad, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resBad.Body.Close()
	if resBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting non-ELF upload, got %d", resBad.StatusCode)
	}

	// 4. Verify Hysteria2 ACME cert mode vs Self-Signed in BuildUserNodesIR + Plan explicit node selection & aliases
	node := store.Node{Name: "jp-01", PublicHost: "hy2.example.com", PublicIPv4: "203.0.113.10", HasIPv4: true, TrafficMultiplier: 1.0, PublicVisible: true}
	st.DB().Create(&node)
	inbACME := store.Inbound{
		NodeID:       node.ID,
		Tag:          "hy2-acme",
		Name:         "JP-HY2-ACME",
		Protocol:     "hysteria2",
		ListenPort:   8443,
		TLSMode:      "tls",
		SNIOrDomain:  "hy2.example.com",
		EntryIPMode:  "dual_prefer_v4",
		ExitIPMode:   "dual_prefer_v4",
		SettingsJSON: `{"tlsCertSource":"acme","autoTlsCert":false,"tlsCertPem":"FAKE","tlsKeyPem":"FAKE"}`,
		Enabled:      true,
	}
	inbSelf := store.Inbound{
		NodeID:       node.ID,
		Tag:          "hy2-self",
		Name:         "JP-HY2-Self",
		Protocol:     "hysteria2",
		ListenPort:   8444,
		TLSMode:      "tls",
		SNIOrDomain:  "www.bing.com",
		EntryIPMode:  "dual_prefer_v4",
		ExitIPMode:   "dual_prefer_v4",
		SettingsJSON: `{"tlsCertSource":"self_signed","autoTlsCert":true,"certSha256":"deadbeef"}`,
		Enabled:      true,
	}
	st.DB().Create(&inbACME)
	st.DB().Create(&inbSelf)

	ovJSON, _ := json.Marshal(map[string]any{
		"explicit_selection": true,
		"selected_keys":      []string{"inb:1", "inb:2"},
		"items": map[string]any{
			"inb:1": map[string]any{"alias": "日本-正规证书专线", "multiplier": 2.5},
		},
	})
	plan := store.Plan{
		Name:                "全功能高级套餐",
		TrafficLimitBytes:   300 << 30,
		TrafficCalcMode:     "double_2x",
		MonthlyResetEnabled: true,
		ResetMode:           "fixed_day",
		ResetDay:            23,
		ExpireAction:        "disable",
		UsePlanNodeNames:    true,
		NodeOverridesJSON:   string(ovJSON),
	}
	st.DB().Create(&plan)
	user := store.User{Username: "u1", PasswordHash: "x", UUID: "11111111-1111-1111-1111-111111111111", SubToken: "tok1234567890", PlanID: plan.ID, Plan: plan, Enabled: true, SubEnabled: true}
	st.DB().Create(&user)

	irs := api.BuildUserNodesIR(ctx, st, &user)
	if len(irs) != 2 {
		t.Fatalf("expected 2 nodes from explicit plan selection, got %d", len(irs))
	}
	if irs[0].Name != "日本-正规证书专线" || irs[0].Multiplier != 2.5 {
		t.Fatalf("expected plan alias & 2.5x multiplier, got name=%q mult=%v", irs[0].Name, irs[0].Multiplier)
	}
	if !irs[0].IsValidCACert || irs[0].SkipCertVerify {
		t.Fatalf("expected ACME Hysteria2 node to have IsValidCACert=true & SkipCertVerify=false, got %+v", irs[0])
	}
	if irs[1].IsValidCACert || !irs[1].SkipCertVerify {
		t.Fatalf("expected self-signed Hysteria2 node to have SkipCertVerify=true, got %+v", irs[1])
	}

	// 5. Verify /api/plans/catalog returns both inbounds
	res, raw = doReq("GET", "/api/plans/catalog", "", "")
	if res.StatusCode != 200 || !strings.Contains(string(raw), "JP-HY2-ACME") {
		t.Fatalf("/api/plans/catalog failed: %d %s", res.StatusCode, string(raw))
	}

	// 6. Verify Gateway routes /ws/agent/update-bin to AgentWS (never falls through to ProbeStatic HTML)
	agentHit := false
	gw := gateway.NewGateway(&gateway.DomainConfig{
		PanelDomain: "",
		AdminPath:   "/admin-test",
		UserPath:    "/user-test",
	}, gateway.Handlers{
		ProbeStatic: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<!doctype html>"))
		}),
		AgentWS: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ws/agent/update-bin" {
				agentHit = true
				api.ServeHostedAgentBinary(w, r)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		}),
	})
	gwReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:39889/ws/agent/update-bin?token=invalid", nil)
	gwRec := httptest.NewRecorder()
	gw.ServeHTTP(gwRec, gwReq)
	if !agentHit || gwRec.Code != http.StatusNotFound || strings.Contains(gwRec.Body.String(), "html") {
		t.Fatalf("expected AgentWS hit + Silent404 from ServeHostedAgentBinary via gateway, got hit=%v code=%d body=%q", agentHit, gwRec.Code, gwRec.Body.String())
	}
}
