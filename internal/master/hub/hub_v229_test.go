package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestW01SendCommandRejectsSelfUpdateOnStandaloneNode(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_w01.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{
		Name:         "local-standalone",
		Secret:       "standalone-secret",
		IsStandalone: true,
		HasIPv4:      true,
	}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}

	h := NewHub(st)
	// Attach a placeholder online agentConn (conn == nil); W01 must reject BEFORE attempting to send.
	h.mu.Lock()
	h.agents[node.ID] = &agentConn{nodeID: node.ID}
	h.mu.Unlock()

	_, err = h.SendCommand(ctx, node.ID, "self_update", map[string]any{
		"download_url": "https://example.com/w-ui-agent",
		"sha256":       strings.Repeat("a", 64),
	})
	if err == nil {
		t.Fatal("expected SendCommand(self_update) on standalone node to fail")
	}
	if !strings.Contains(err.Error(), "内嵌 Agent") {
		t.Fatalf("expected embedded agent rejection message, got: %v", err)
	}
}

func TestW04ReRegisterRetiresOldSessionAndRejectsOldHMAC(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_w04.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	oldSecret := "old-agent-secret-0123456789"
	reinstallToken := "one-time-reregister-token-v229"
	node := store.Node{
		Name:             "remote-w04",
		Secret:           oldSecret,
		SecretHash:       protocol.HashToken(oldSecret),
		InstallTokenHash: protocol.HashToken(reinstallToken),
		HasIPv4:          true,
	}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"
	dialWithSecret := func(secret string) (*websocket.Conn, *http.Response, error) {
		tsInt := time.Now().UTC().Unix()
		sig := protocol.SignHandshake(node.ID, tsInt, secret)
		hdr := http.Header{}
		hdr.Set(protocol.HeaderNodeID, stringUint(node.ID))
		hdr.Set(protocol.HeaderTimestamp, stringInt64(tsInt))
		hdr.Set(protocol.HeaderSignature, sig)
		dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	}

	// 1. Old agent connects and goes online.
	oldConn, _, err := dialWithSecret(oldSecret)
	if err != nil {
		t.Fatalf("old agent dial failed: %v", err)
	}
	defer func() { _ = oldConn.CloseNow() }()

	deadline := time.Now().Add(3 * time.Second)
	for !h.IsNodeOnline(node.ID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !h.IsNodeOnline(node.ID) {
		t.Fatal("expected old agent to be online")
	}

	// 2. Failed re-registration with wrong token must NOT disconnect existing agent.
	badPayload, _ := json.Marshal(protocol.RegisterRequest{InstallToken: "wrong-token"})
	badResp, err := http.Post(srv.URL+"/ws/agent/register", "application/json", bytes.NewReader(badPayload))
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on bad token, got %d", badResp.StatusCode)
	}
	if !h.IsNodeOnline(node.ID) {
		t.Fatal("failed re-registration must keep existing agent online")
	}

	// Start reading from oldConn so we detect immediate server-side close after re-registration.
	oldClosedCh := make(chan error, 1)
	go func() {
		for {
			_, _, rerr := oldConn.Read(ctx)
			if rerr != nil {
				oldClosedCh <- rerr
				return
			}
		}
	}()

	// 3. Valid re-registration rotates secret AND immediately retires old session.
	goodPayload, _ := json.Marshal(protocol.RegisterRequest{InstallToken: reinstallToken, HasIPv4: true})
	goodResp, err := http.Post(srv.URL+"/ws/agent/register", "application/json", bytes.NewReader(goodPayload))
	if err != nil {
		t.Fatal(err)
	}
	var reply protocol.RegisterResponse
	if err := json.NewDecoder(goodResp.Body).Decode(&reply); err != nil {
		_ = goodResp.Body.Close()
		t.Fatal(err)
	}
	_ = goodResp.Body.Close()
	if goodResp.StatusCode != http.StatusOK || reply.NodeSecret == "" || reply.NodeSecret == oldSecret {
		t.Fatalf("unexpected register response: status=%d reply=%+v", goodResp.StatusCode, reply)
	}

	select {
	case rerr := <-oldClosedCh:
		if rerr == nil {
			t.Fatal("expected non-nil read error when old WSS session is retired")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("old agent WSS connection was NOT closed after re-registration")
	}

	if h.IsNodeOnline(node.ID) {
		t.Fatal("node should be offline immediately after old session retired and before new agent connects")
	}

	// 4. Old secret can no longer handshake.
	if c, resp, err := dialWithSecret(oldSecret); err == nil {
		_ = c.CloseNow()
		t.Fatal("old secret handshake should be rejected after re-registration")
	} else if resp != nil && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for old secret handshake, got %d", resp.StatusCode)
	}

	// 5. New secret connects cleanly.
	newConn, _, err := dialWithSecret(reply.NodeSecret)
	if err != nil {
		t.Fatalf("new agent dial failed: %v", err)
	}
	defer func() { _ = newConn.CloseNow() }()

	deadline = time.Now().Add(3 * time.Second)
	for !h.IsNodeOnline(node.ID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !h.IsNodeOnline(node.ID) {
		t.Fatal("expected new agent to come online with rotated secret")
	}
}

func stringUint(v uint) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func stringInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestO01BuildNodeConfigShortCircuitsMonitorOnlyAndProbeDisabled(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_o01.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	monitorNode := store.Node{Name: "probe-only-node", Secret: "sec-m", MonitorOnly: true, HasIPv4: true}
	proxyNode := store.Node{Name: "proxy-node", Secret: "sec-p", MonitorOnly: false, HasIPv4: true}
	monitorNode.BrutalConfigJSON = `{"enabled":true,"custom_ports":[{"id":"legacy","enabled":true,"listen_port":9090,"target_addr":"service.invalid:8080"}]}`
	proxyNode.BrutalConfigJSON = monitorNode.BrutalConfigJSON
	st.DB().Create(&monitorNode)
	st.DB().Create(&proxyNode)
	st.DB().Create(&store.Inbound{NodeID: proxyNode.ID, Tag: "inb-p1", Name: "P1", Protocol: "vless", ListenPort: 20443, Enabled: true})
	plan := store.Plan{Name: "All"}
	st.DB().Create(&plan)
	st.DB().Create(&store.User{Username: "u-o01", PasswordHash: "x", UUID: "uuid-o01", SubToken: "tok-o01", PlanID: plan.ID, Enabled: true})
	st.DB().Create(&store.ProbeTarget{Name: "CT", HostPort: "1.1.1.1:443", ProbeType: "tcping", IntervalSec: 15, Enabled: true})

	var mu sync.Mutex
	counts := make(map[string]int)
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test_o01_count", func(db *gorm.DB) {
		tbl := db.Statement.Table
		if tbl == "" && db.Statement.Schema != nil {
			tbl = db.Statement.Schema.Table
		}
		mu.Lock()
		counts[tbl]++
		mu.Unlock()
	}); err != nil {
		t.Fatalf("register gorm callback: %v", err)
	}
	resetCounts := func() {
		mu.Lock()
		clear(counts)
		mu.Unlock()
	}
	getCount := func(tbl string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[tbl]
	}

	// Case 1: MonitorOnly=true, probe enabled -> queries nodes & probe_targets ONLY; skips users/inbounds/chain_routes.
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")
	resetCounts()
	cfg1, err := BuildNodeConfig(ctx, st, monitorNode.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig monitor+probe: %v", err)
	}
	if !cfg1.MonitorOnly || len(cfg1.ProbeTargets) == 0 {
		t.Fatalf("expected MonitorOnly=true and non-empty ProbeTargets, got %+v", cfg1)
	}
	if len(cfg1.Inbounds) != 0 || len(cfg1.Users) != 0 || len(cfg1.ChainOutbounds) != 0 || len(cfg1.BlockedUsers) != 0 {
		t.Fatalf("expected empty proxy fields on MonitorOnly node, got %+v", cfg1)
	}
	if getCount("users") != 0 || getCount("inbounds") != 0 || getCount("chain_routes") != 0 {
		t.Fatalf("MonitorOnly must skip proxy/user queries, got counts=%v", counts)
	}
	if getCount("probe_targets") == 0 {
		t.Fatalf("expected probe_targets queried when probe enabled, got counts=%v", counts)
	}

	// Case 2: MonitorOnly=true, probe disabled -> skips probe_targets AND proxy/user queries.
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "false")
	resetCounts()
	cfg2, err := BuildNodeConfig(ctx, st, monitorNode.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig monitor+probe-disabled: %v", err)
	}
	if cfg2.TelemetrySec != 10 || len(cfg2.ProbeTargets) != 0 {
		t.Fatalf("expected TelemetrySec=10 and empty ProbeTargets, got %+v", cfg2)
	}
	if getCount("probe_targets") != 0 || getCount("users") != 0 || getCount("inbounds") != 0 || getCount("chain_routes") != 0 {
		t.Fatalf("MonitorOnly+probe-disabled must skip probe_targets & proxy tables, got counts=%v", counts)
	}

	// Case 3: MonitorOnly=false, probe disabled -> skips probe_targets, still compiles inbounds & users.
	resetCounts()
	cfg3, err := BuildNodeConfig(ctx, st, proxyNode.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig proxy+probe-disabled: %v", err)
	}
	if getCount("probe_targets") != 0 {
		t.Fatalf("probe-disabled proxy node must skip probe_targets, got counts=%v", counts)
	}
	if cfg1.BrutalConfig != nil || cfg2.BrutalConfig != nil {
		t.Error("纯监控节点不应收到自定义转发规则")
	}
	if cfg3.BrutalConfig == nil || len(cfg3.BrutalConfig.CustomPorts) != 1 || !cfg3.BrutalConfig.CustomPorts[0].Enabled {
		t.Error("普通节点应保留自定义转发规则")
	}
	if len(cfg3.Inbounds) != 1 || len(cfg3.Users) != 1 {
		t.Fatalf("expected 1 inbound and 1 user on proxy node, got inbounds=%d users=%d", len(cfg3.Inbounds), len(cfg3.Users))
	}
}

func TestO02LiveArchitecturesReturnsOnlyNonEmptyValues(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_o02_arch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	h := NewHub(st)
	h.mu.Lock()
	h.liveStates[1] = &NodeLiveState{Online: true, LastTelemetry: protocol.TelemetryPushPayload{Arch: "aarch64"}}
	h.liveStates[2] = &NodeLiveState{Online: true, LastTelemetry: protocol.TelemetryPushPayload{Arch: ""}}
	h.liveStates[3] = &NodeLiveState{Online: false, LastTelemetry: protocol.TelemetryPushPayload{Arch: "amd64"}}
	h.mu.Unlock()

	got := h.LiveArchitectures()
	if len(got) != 2 || got[1] != "aarch64" || got[3] != "amd64" {
		t.Fatalf("unexpected LiveArchitectures map: %#v", got)
	}
	if _, exists := got[2]; exists {
		t.Fatalf("empty arch entry should be omitted, got %#v", got)
	}
}
