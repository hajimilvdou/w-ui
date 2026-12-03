package api_test

import (
	"context"
	"encoding/json"
	"io"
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

func TestWizardPreflightCheckTaskBatchUsersAndSurgeSub(t *testing.T) {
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

	adminAPI := api.NewAdminRouter(api.AdminDeps{
		Store:   st,
		Hub:     h,
		Auth:    auth,
		Skins:   skinMgr,
		DataDir: dir,
	})
	gw := gateway.NewGateway(&gateway.DomainConfig{
		AdminPath: adminPath,
		UserPath:  userPath,
	}, gateway.Handlers{
		ProbeStatic:   http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}),
		ProbeSnapshot: http.HandlerFunc(h.HandleProbeSnapshot),
		ProbeWS:       http.HandlerFunc(h.HandleProbeWS),
		UserAPI:       api.NewUserRouter(st, h, auth),
		AdminAPI:      adminAPI,
		SubHandler:    api.NewSubHandler(st, auth),
		AgentWS:       http.HandlerFunc(h.ServeAgentHTTP),
	})

	srv := httptest.NewServer(gw)
	defer srv.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	postJSON := func(path, payload string) (int, map[string]any) {
		t.Helper()
		resp, err := client.Post(srv.URL+path, "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// Setup admin
	code, _ := postJSON(adminPath+"/api/auth/setup", `{"username":"admin","password":"password123"}`)
	if code != 200 {
		t.Fatalf("admin setup failed: %d", code)
	}

	// Create a standalone-like node + an inbound on 20443 + a plan
	code, nodeOut := postJSON(adminPath+"/api/nodes", `{"name":"us-local","region_code":"US","public_host":"1.2.3.4","public_ipv4":"1.2.3.4"}`)
	if code != 201 {
		t.Fatalf("create node: %d %+v", code, nodeOut)
	}
	nodeID := uint(nodeOut["node"].(map[string]any)["ID"].(float64))
	_ = st.DB().Model(&store.Node{}).Where("id = ?", nodeID).Update("is_standalone", true).Error

	code, _ = postJSON(adminPath+"/api/inbounds", `{"NodeID":`+itoaUint(nodeID)+`,"Tag":"us-anytls","Name":"US-AnyTLS","Protocol":"anytls","ListenPort":20443,"TLSMode":"tls","SNIOrDomain":"www.bing.com","Enabled":true}`)
	if code != 201 {
		t.Fatalf("create inbound: %d", code)
	}

	// 1. Test /api/wizard/preflight (skip SNI network call in offline unit test)
	code, pre := postJSON(adminPath+"/api/wizard/preflight", `{"node_id":`+itoaUint(nodeID)+`,"check_sni":false,"port_count":8}`)
	if code != 200 {
		t.Fatalf("preflight failed: %d %+v", code, pre)
	}
	portMap, _ := pre["suggested_port_map"].(map[string]any)
	if len(portMap) < 8 {
		t.Fatalf("expected suggested_port_map for all 8 protocols, got %+v", portMap)
	}
	for proto, rawPort := range portMap {
		if int(rawPort.(float64)) == 20443 {
			t.Fatalf("suggested port for %s collided with existing DB inbound port 20443", proto)
		}
	}

	// 2. Test /api/wizard/check-task: offline agent check + free port check + invalid domain check
	code, chk := postJSON(adminPath+"/api/wizard/check-task", `{"task":"check_agent_online","node_id":`+itoaUint(nodeID)+`}`)
	if code != 200 || chk["passed"].(bool) {
		t.Fatalf("expected offline node check to return passed=false: %d %+v", code, chk)
	}

	code, chkPort := postJSON(adminPath+"/api/wizard/check-task", `{"task":"check_port","node_id":`+itoaUint(nodeID)+`,"port":39443,"protocol":"udp"}`)
	if code != 200 || !chkPort["passed"].(bool) {
		t.Fatalf("expected free UDP port check to pass: %d %+v", code, chkPort)
	}

	code, chkDNS := postJSON(adminPath+"/api/wizard/check-task", `{"task":"check_dns","domain":""}`)
	if code != 200 || chkDNS["passed"].(bool) {
		t.Fatalf("expected empty domain check to fail gracefully: %d %+v", code, chkDNS)
	}

	// 3. Test /api/users/batch atomic creation & collision avoidance
	code, planOut := postJSON(adminPath+"/api/plans", `{"Name":"发车套餐","TrafficLimitBytes":107374182400,"SpeedLimitKbps":100000,"MaxOnlineIPs":2,"MaxConnections":200,"DefaultExpireDays":30}`)
	if code != 201 {
		t.Fatalf("create plan: %d %+v", code, planOut)
	}
	planID := uint(planOut["ID"].(float64))

	code, batch1 := postJSON(adminPath+"/api/users/batch", `{"plan_id":`+itoaUint(planID)+`,"prefix":"friend","count":3,"expire_days":30}`)
	if code != 201 || int(batch1["count"].(float64)) != 3 {
		t.Fatalf("batch create #1 failed: %d %+v", code, batch1)
	}
	users1 := batch1["users"].([]any)
	firstUser := users1[0].(map[string]any)
	if firstUser["username"] != "friend01" {
		t.Fatalf("expected friend01, got %v", firstUser["username"])
	}
	for _, k := range []string{"password", "sub_url", "clash_url", "surge_url", "singbox_url", "base64_url", "user_portal_url"} {
		if s, _ := firstUser[k].(string); s == "" {
			t.Fatalf("missing field %q in batch user response: %+v", k, firstUser)
		}
	}

	// Second batch with same prefix must continue seamlessly without username collision (friend04, friend05).
	code, batch2 := postJSON(adminPath+"/api/users/batch", `{"plan_id":`+itoaUint(planID)+`,"prefix":"friend","count":2}`)
	if code != 201 {
		t.Fatalf("batch create #2 failed: %d %+v", code, batch2)
	}
	users2 := batch2["users"].([]any)
	if users2[0].(map[string]any)["username"] != "friend04" || users2[1].(map[string]any)["username"] != "friend05" {
		t.Fatalf("expected friend04 & friend05, got %+v", users2)
	}

	// ExactSingle mode for solo users
	code, solo := postJSON(adminPath+"/api/users/batch", `{"plan_id":`+itoaUint(planID)+`,"prefix":"me","count":1,"exact_single":true}`)
	if code != 201 || solo["users"].([]any)[0].(map[string]any)["username"] != "me" {
		t.Fatalf("exact_single batch failed: %d %+v", code, solo)
	}

	// 4. Verify live Surge ?t=surge HTTP subscription output from newly created batch user!
	surgeURL := firstUser["surge_url"].(string)
	resp, err := http.Get(surgeURL)
	if err != nil {
		t.Fatalf("GET surge_url failed: %v", err)
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(resp.Body)
	bodyStr := string(bodyBytes)
	if resp.StatusCode != 200 {
		t.Fatalf("GET surge_url status=%d body=%s", resp.StatusCode, bodyStr)
	}
	for _, want := range []string{"#!MANAGED-CONFIG", "?t=surge", "[Proxy]", "US-AnyTLS = anytls, 1.2.3.4, 20443", "[Proxy Group]", "[Rule]"} {
		if !strings.Contains(bodyStr, want) {
			t.Fatalf("Surge HTTP subscription missing %q:\n%s", want, bodyStr)
		}
	}
}
