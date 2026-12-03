package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestBrutalConfigAPIAndPortCollisionGuard(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "wui.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	h := hub.NewHub(st)
	auth, err := NewAuthService(st)
	if err != nil {
		t.Fatalf("new auth: %v", err)
	}
	srv := httptest.NewServer(NewAdminRouter(AdminDeps{Store: st, Hub: h, Auth: auth, DataDir: dir}))
	defer srv.Close()

	doJSON := func(method, path string, cookie *http.Cookie, body any) (*http.Response, []byte) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, raw
	}

	setupResp, _ := doJSON("POST", "/api/auth/setup", nil, map[string]any{"username": "admin", "password": "Password123!"})
	if setupResp.StatusCode != 200 || len(setupResp.Cookies()) == 0 {
		t.Fatalf("setup failed: %d", setupResp.StatusCode)
	}
	cookie := setupResp.Cookies()[0]

	node := store.Node{Name: "TestNode-S1", PublicHost: "1.2.3.4"}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	vlessInb := store.Inbound{NodeID: node.ID, Tag: "vless-443", Name: "VLESS", Protocol: "vless", ListenPort: 443, Enabled: true, SettingsJSON: `{}`}
	hy2Inb := store.Inbound{NodeID: node.ID, Tag: "hy2-8443", Name: "Hy2", Protocol: "hysteria2", ListenPort: 8443, Enabled: true, SettingsJSON: `{}`}
	_ = st.DB().Create(&vlessInb).Error
	_ = st.DB().Create(&hy2Inb).Error

	// 1. Collision guard: custom port 443 conflicts with VLESS inbound :443 -> must reject 400.
	resp, raw := doJSON("POST", fmt.Sprintf("/api/nodes/%d/brutal/config", node.ID), cookie, map[string]any{
		"config": map[string]any{
			"enabled":         true,
			"total_rate_mbps": 300,
			"cwnd_gain":       25,
			"custom_ports": []map[string]any{
				{"id": "cp1", "name": "Conflict", "enabled": true, "listen_port": 443, "target_addr": "127.0.0.1:9000"},
			},
		},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on custom port collision with inbound :443, got %d: %s", resp.StatusCode, string(raw))
	}

	// 2. Valid atomic save + toggle_all_tcp=true: enables VLESS tcpBrutal, skips Hysteria2, persists custom port :2443.
	resp, raw = doJSON("POST", fmt.Sprintf("/api/nodes/%d/brutal/config", node.ID), cookie, map[string]any{
		"config": map[string]any{
			"enabled":         true,
			"default_engine":  "brutal",
			"strategy":        "extreme_auto",
			"total_rate_mbps": 350,
			"cwnd_gain":       25,
			"kernel_profile":  "extreme",
			"custom_ports": []map[string]any{
				{"id": "cp1", "name": "ExtPort", "enabled": true, "listen_port": 2443, "target_addr": "127.0.0.1:9000", "proxy_protocol": true},
			},
		},
		"toggle_all_tcp": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 saving brutal config, got %d: %s", resp.StatusCode, string(raw))
	}

	var gotVless, gotHy2 store.Inbound
	_ = st.DB().First(&gotVless, vlessInb.ID).Error
	_ = st.DB().First(&gotHy2, hy2Inb.ID).Error
	if !protocol.ParseInboundBrutalSpec(json.RawMessage(gotVless.SettingsJSON)).Enabled {
		t.Fatalf("expected VLESS inbound to have tcpBrutal.enabled=true, got %s", gotVless.SettingsJSON)
	}
	if protocol.ParseInboundBrutalSpec(json.RawMessage(gotHy2.SettingsJSON)).Enabled {
		t.Fatalf("expected Hysteria2 inbound to be skipped from TCP brutal takeover, got %s", gotHy2.SettingsJSON)
	}

	// 3. Verify BuildNodeConfig emits normalized BrutalConfig (legacy extreme_auto -> smart_auto) to Agent.
	cfgSync, err := hub.BuildNodeConfig(t.Context(), st, node.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig: %v", err)
	}
	if cfgSync.BrutalConfig == nil || cfgSync.BrutalConfig.TotalRateMbps != 350 || len(cfgSync.BrutalConfig.CustomPorts) != 1 {
		t.Fatalf("unexpected synced BrutalConfig: %+v", cfgSync.BrutalConfig)
	}
	if cfgSync.BrutalConfig.Strategy != protocol.BrutalStrategySmartAuto {
		t.Fatalf("expected legacy extreme_auto normalized to smart_auto, got %q", cfgSync.BrutalConfig.Strategy)
	}
}
