package hub_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentclient "w-ui/internal/agent/client"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return p
}

func startTestRunner(t *testing.T, ctx context.Context, cancel context.CancelFunc, runner *agentclient.Runner) func() {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runner.Run(ctx)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("timed out waiting for agent runner to exit")
		}
	}
}

func TestMasterHubAgentEndToEndRegistrationTelemetryAndCommands(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(filepath.Join(t.TempDir(), "master.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// Seed a plan, user, and one unregistered node with a one-time install token.
	plan := store.Plan{Name: "Standard", TrafficLimitBytes: 100 << 30, SpeedLimitKbps: 50000}
	st.DB().Create(&plan)
	user := store.User{Username: "alice", PasswordHash: "x", UUID: "11111111-2222-3333-4444-555555555555", SubToken: "tok-alice-32", PlanID: plan.ID, Enabled: true}
	st.DB().Create(&user)

	installToken := "one-time-install-token-secret"
	node := store.Node{
		Name:             "jp-osaka-01",
		GroupName:        "Default",
		RegionCode:       "JP",
		PublicIPv4:       "203.0.113.42", // Must NEVER appear in public probe snapshot!
		BillingCurrency:  "USD",
		BillingAmount:    5.0,
		BillingCycle:     "monthly",
		PublicVisible:    true,
		InstallTokenHash: protocol.HashToken(installToken),
	}
	st.DB().Create(&node)

	vlessPort := freePort(t)
	inb := store.Inbound{
		NodeID:       node.ID,
		Tag:          "vless-local",
		Name:         "JP VLESS",
		Protocol:     "vless",
		ListenPort:   vlessPort,
		EntryIPMode:  "ipv4_only",
		ExitIPMode:   "dual_prefer_v6",
		SettingsJSON: `{"listen":"127.0.0.1","streamSettings":{"network":"tcp"}}`,
		Enabled:      true,
	}
	st.DB().Create(&inb)

	// Explicitly enable optional public probe module for this snapshot E2E test (default is OFF).
	if err := st.SetSetting(ctx, store.SettingProbeEnabled, "true"); err != nil {
		t.Fatal(err)
	}

	// Start Master HTTP server exposing /ws/agent, /ws/agent/register, and /api/probe/snapshot.
	h := hub.NewHub(st)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/agent", h.ServeAgentHTTP)
	mux.HandleFunc("/ws/agent/register", h.ServeAgentHTTP)
	mux.HandleFunc("/api/probe/snapshot", h.HandleProbeSnapshot)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"
	agentDir := t.TempDir()
	runner, err := agentclient.NewRunner(agentclient.RunnerConfig{
		DataDir:      agentDir,
		MasterWSURL:  wsURL,
		InstallToken: installToken,
		TelemetrySec: 1,
		BillingSec:   1,
		AgentVersion: "1.0.0-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer startTestRunner(t, ctx, cancel, runner)()

	// Wait up to 6s for Agent to register, connect WSS, boot Xray, and send telemetry.
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if h.IsNodeOnline(node.ID) {
			if _, err := os.Stat(filepath.Join(agentDir, "snapshot.json")); err == nil {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !h.IsNodeOnline(node.ID) {
		t.Fatal("expected Agent to register and come online over WSS")
	}

	// Verify one-time install token was cleared in DB.
	var updatedNode store.Node
	st.DB().First(&updatedNode, node.ID)
	if updatedNode.InstallTokenHash != "" || updatedNode.Secret == "" {
		t.Fatalf("expected one-time install token cleared and secret persisted, got hash=%q", updatedNode.InstallTokenHash)
	}

	// Wait up to 6s for the first hardware telemetry frame (default probe WS interval is 2s).
	var snap protocol.ProbeSnapshot
	telDeadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(telDeadline) {
		resp, err := http.Get(srv.URL + "/api/probe/snapshot")
		if err != nil {
			t.Fatal(err)
		}
		var cur protocol.ProbeSnapshot
		decErr := json.NewDecoder(resp.Body).Decode(&cur)
		_ = resp.Body.Close()
		if decErr != nil {
			t.Fatal(decErr)
		}
		snap = cur
		if snap.OnlineCount == 1 && len(snap.Nodes) == 1 && snap.Nodes[0].CPUCores > 0 {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}

	rawSnap, _ := json.Marshal(snap)
	if strings.Contains(string(rawSnap), "203.0.113.42") {
		t.Fatal("SECURITY VIOLATION: real server IP leaked into public probe snapshot!")
	}
	if snap.OnlineCount != 1 || len(snap.Nodes) != 1 || snap.Nodes[0].CPUCores <= 0 {
		t.Fatalf("expected 1 online node with real CPU readings, got %+v", snap)
	}
	if snap.BillingVisible || snap.TotalAssetCNY != nil || snap.Nodes[0].Billing != nil {
		t.Fatalf("expected billing hidden by default, got %+v", snap)
	}

	// 2. Toggle probe_show_billing=true and update builtin probe skin, verify live snapshot reflects both!
	_ = st.SetSetting(ctx, store.SettingProbeShowBilling, "true")
	_ = st.SetSetting(ctx, store.SettingProbeTheme, "liquid-latte")
	_ = st.SetSetting(ctx, store.SettingProbeNight, "false")
	snap2 := h.BuildPublicProbeSnapshot(ctx)
	if !snap2.BillingVisible || snap2.TotalAssetCNY == nil || *snap2.TotalAssetCNY <= 0 || snap2.Nodes[0].Billing == nil {
		t.Fatalf("expected billing & FX total when enabled, got %+v", snap2)
	}
	if snap2.BuiltinTheme != "liquid-latte" || snap2.BuiltinNight == nil || *snap2.BuiltinNight != false {
		t.Fatalf("expected builtin_theme=liquid-latte & builtin_night=false, got theme=%q night=%v", snap2.BuiltinTheme, snap2.BuiltinNight)
	}

	// 3. Execute remote maintenance command (detect_network) over WSS RPC.
	cmdRes, err := h.SendCommand(ctx, node.ID, "detect_network", nil)
	if err != nil || !cmdRes.OK {
		t.Fatalf("SendCommand(detect_network) failed: res=%+v err=%v", cmdRes, err)
	}

	// 4. Verify REALITY X25519 keygen produces valid base64url keys.
	kp, err := hub.GenerateRealityKeyPair()
	if err != nil || len(kp.PrivateKey) < 40 || len(kp.PublicKey) < 40 {
		t.Fatalf("invalid Reality keypair: %+v err=%v", kp, err)
	}
}

func TestProbeCarrierHistoryTimestampsAndHydration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(filepath.Join(t.TempDir(), "master.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")

	// Seed two ordered probe targets + a public node with historical latency rows in SQLite.
	var targets []store.ProbeTarget
	st.DB().Order("sort_order asc, id asc").Find(&targets)
	if len(targets) < 2 {
		t.Fatalf("expected default probe targets seeded, got %d", len(targets))
	}

	installToken := "hydrate-token-secret"
	node := store.Node{
		Name:             "us-hydrate-01",
		GroupName:        "Default",
		RegionCode:       "US",
		PublicVisible:    true,
		InstallTokenHash: protocol.HashToken(installToken),
	}
	st.DB().Create(&node)

	baseTime := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	for i := 0; i < 4; i++ {
		st.DB().Create(&store.NodeLatencyLog{
			NodeID:    node.ID,
			TargetID:  targets[0].ID,
			RTTMs:     float64(120 + i*10),
			LossRate:  0,
			SampledAt: baseTime.Add(time.Duration(i*30) * time.Second),
		})
		st.DB().Create(&store.NodeLatencyLog{
			NodeID:    node.ID,
			TargetID:  targets[1].ID,
			RTTMs:     float64(80 + i*5),
			LossRate:  0,
			SampledAt: baseTime.Add(time.Duration(i*30) * time.Second),
		})
	}

	h := hub.NewHub(st)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/agent", h.ServeAgentHTTP)
	mux.HandleFunc("/ws/agent/register", h.ServeAgentHTTP)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"
	runner, err := agentclient.NewRunner(agentclient.RunnerConfig{
		DataDir:      t.TempDir(),
		MasterWSURL:  wsURL,
		InstallToken: installToken,
		TelemetrySec: 1,
		BillingSec:   5,
		AgentVersion: "1.6.2-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer startTestRunner(t, ctx, cancel, runner)()

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) && !h.IsNodeOnline(node.ID) {
		time.Sleep(100 * time.Millisecond)
	}
	if !h.IsNodeOnline(node.ID) {
		t.Fatal("agent failed to come online")
	}

	snap := h.BuildPublicProbeSnapshot(ctx)
	if len(snap.Nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(snap.Nodes))
	}
	carriers := snap.Nodes[0].Carriers
	if len(carriers) < 2 {
		t.Fatalf("expected hydrated carriers >= 2, got %+v", carriers)
	}
	if carriers[0].Name != targets[0].Name || carriers[1].Name != targets[1].Name {
		t.Fatalf("expected deterministic sort order [%s, %s], got [%s, %s]", targets[0].Name, targets[1].Name, carriers[0].Name, carriers[1].Name)
	}
	for _, c := range carriers[:2] {
		if len(c.HistoryMs) < 4 || len(c.HistoryTS) != len(c.HistoryMs) {
			t.Fatalf("carrier %s expected aligned HistoryMs/HistoryTS >= 4, got ms=%d ts=%d", c.Name, len(c.HistoryMs), len(c.HistoryTS))
		}
		if c.IntervalSec <= 0 {
			t.Fatalf("carrier %s expected positive IntervalSec, got %d", c.Name, c.IntervalSec)
		}
		for i := 1; i < len(c.HistoryTS); i++ {
			if c.HistoryTS[i] < c.HistoryTS[i-1] {
				t.Fatalf("carrier %s timestamps not chronological: %v", c.Name, c.HistoryTS)
			}
		}
	}
}

func TestProbeTargetSyncBadgeSummaryAndManifest(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// Create a public monitor-only node with an internal secret remark & IP that must NEVER leak.
	node := store.Node{
		Name:          "nas-home-01",
		GroupName:     "HomeLab",
		RegionCode:    "JP",
		PublicIPv4:    "198.51.100.42",
		Remark:        "SECRET_INTERNAL_REMARK_NEVER_EXPOSE",
		MonitorOnly:   true,
		PublicVisible: true,
	}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}

	h := hub.NewHub(st)

	// Verify MonitorOnly node receives empty Inbounds/Users in BuildNodeConfig.
	cfg, err := hub.BuildNodeConfig(ctx, st, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.MonitorOnly || len(cfg.Inbounds) != 0 || len(cfg.Users) != 0 {
		t.Fatalf("expected monitor-only config with 0 inbounds/users, got %+v", cfg)
	}

	// Verify deleting a ProbeTarget immediately removes it from BuildPublicProbeSnapshot.
	var targets []store.ProbeTarget
	st.DB().Order("sort_order asc, id asc").Find(&targets)
	deletedName := targets[0].Name
	st.DB().Delete(&store.ProbeTarget{}, targets[0].ID)
	h.PruneStaleCarriers(ctx)

	snap := h.BuildPublicProbeSnapshot(ctx)
	if len(snap.Nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(snap.Nodes))
	}
	for _, c := range snap.Nodes[0].Carriers {
		if c.Name == deletedName {
			t.Fatalf("deleted probe target %q leaked into public probe snapshot!", deletedName)
		}
	}

	// Verify per-node CustomTargetsJSON overrides global targets 1-to-1.
	customJSON := `[{"name":"自定义线路A","host_port":"1.1.1.1:443","probe_type":"tcping"}]`
	st.DB().Model(&store.Node{}).Where("id = ?", node.ID).Update("custom_targets_json", customJSON)
	h.PruneStaleCarriers(ctx)
	snapCustom := h.BuildPublicProbeSnapshot(ctx)
	if len(snapCustom.Nodes[0].Carriers) != 1 || snapCustom.Nodes[0].Carriers[0].Name != "自定义线路A" {
		t.Fatalf("expected per-node custom target override, got %+v", snapCustom.Nodes[0].Carriers)
	}

	// Verify default-off Probe mode blocks public badge/summary/manifest with 404 and emits zero ProbeTargets.
	if st.IsProbeEnabled(ctx) {
		t.Fatal("expected probe_enabled to default to false on fresh store")
	}
	cfgOff, err := hub.BuildNodeConfig(ctx, st, node.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig (probe off) failed: %v", err)
	}
	if len(cfgOff.ProbeTargets) != 0 || cfgOff.TelemetrySec != 10 {
		t.Fatalf("expected 0 probe targets and 10s heartbeat when probe disabled, got targets=%d tel=%d", len(cfgOff.ProbeTargets), cfgOff.TelemetrySec)
	}
	offRec := httptest.NewRecorder()
	h.HandleProbeSummary(offRec, httptest.NewRequest(http.MethodGet, "/api/probe/summary", nil))
	if offRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on /api/probe/summary when probe disabled, got %d", offRec.Code)
	}

	// Enable optional probe module and verify SVG Badge, Summary JSON, and PWA Manifest endpoints & zero secret leaks.
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")

	badgeRec := httptest.NewRecorder()
	badgeReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/probe/badge/%d.svg", node.ID), nil)
	h.HandleProbeBadgeSVG(badgeRec, badgeReq)
	if badgeRec.Code != http.StatusOK || !strings.Contains(badgeRec.Header().Get("Content-Type"), "image/svg+xml") {
		t.Fatalf("unexpected badge response: code=%d ct=%s", badgeRec.Code, badgeRec.Header().Get("Content-Type"))
	}
	if !strings.Contains(badgeRec.Body.String(), "nas-home-01") || strings.Contains(badgeRec.Body.String(), "SECRET_INTERNAL_REMARK") || strings.Contains(badgeRec.Body.String(), "198.51.100.42") {
		t.Fatalf("badge body invalid or leaked secrets: %s", badgeRec.Body.String())
	}

	sumRec := httptest.NewRecorder()
	sumReq := httptest.NewRequest(http.MethodGet, "/api/probe/summary", nil)
	h.HandleProbeSummary(sumRec, sumReq)
	if sumRec.Code != http.StatusOK || strings.Contains(sumRec.Body.String(), "SECRET_INTERNAL_REMARK") || strings.Contains(sumRec.Body.String(), "198.51.100.42") {
		t.Fatalf("summary response invalid or leaked secrets: code=%d body=%s", sumRec.Code, sumRec.Body.String())
	}

	manRec := httptest.NewRecorder()
	manReq := httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil)
	h.HandleProbeManifest(manRec, manReq)
	if manRec.Code != http.StatusOK || !strings.Contains(manRec.Header().Get("Content-Type"), "manifest+json") || strings.Contains(strings.ToLower(manRec.Body.String()), "w-ui") {
		t.Fatalf("manifest response invalid or leaked brand: code=%d body=%s", manRec.Code, manRec.Body.String())
	}
}

func TestConcurrentAgentRegistrationConsumesTokenOnce(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg_race.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	tok := "single-use-race-token-12345"
	node := store.Node{
		Name:             "race-node",
		PublicVisible:    true,
		InstallTokenHash: protocol.HashToken(tok),
	}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}

	h := hub.NewHub(st)
	const workers = 16
	start := make(chan struct{})
	type outcome struct {
		code   int
		secret string
	}
	results := make(chan outcome, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			body := fmt.Sprintf(`{"install_token":%q,"has_ipv4":true}`, tok)
			req := httptest.NewRequest(http.MethodPost, "/ws/agent/register", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeAgentHTTP(rec, req)
			var resp protocol.RegisterResponse
			if rec.Code == http.StatusOK {
				_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			}
			results <- outcome{code: rec.Code, secret: resp.NodeSecret}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	okCount := 0
	var winningSecret string
	for r := range results {
		switch r.code {
		case http.StatusOK:
			okCount++
			winningSecret = r.secret
		case http.StatusNotFound:
		default:
			t.Fatalf("unexpected HTTP status during concurrent register: %d", r.code)
		}
	}
	if okCount != 1 {
		t.Fatalf("expected exactly 1 winning registration, got %d", okCount)
	}
	var reloaded store.Node
	if err := st.ReadDB().First(&reloaded, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloaded.InstallTokenHash != "" {
		t.Fatalf("expected install_token_hash cleared, got %q", reloaded.InstallTokenHash)
	}
	if reloaded.Secret != winningSecret || winningSecret == "" {
		t.Fatalf("DB secret mismatch with winning response: db=%q resp=%q", reloaded.Secret, winningSecret)
	}
}
