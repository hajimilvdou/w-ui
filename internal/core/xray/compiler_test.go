package xray

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"testing"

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

func TestCompileAndStartAllProtocols(t *testing.T) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	privB64 := base64.RawURLEncoding.EncodeToString(priv.Bytes())
	ss128 := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	ss256 := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

	cfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Users: []protocol.UserPolicy{
			{UserID: 1, Username: "alice", UUID: "11111111-2222-3333-4444-555555555555", Enabled: true},
			{UserID: 2, Username: "bob", UUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", Enabled: true},
		},
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    1,
				Tag:          "vless-reality",
				Protocol:     "vless",
				ListenPort:   freePort(t),
				TLSMode:      "reality",
				SNIOrDomain:  "www.apple.com",
				EntryIPMode:  protocol.IPModeDualPreferV4,
				ExitIPMode:   protocol.IPModeDualPreferV6,
				SettingsJSON: json.RawMessage(`{"flow":"xtls-rprx-vision","privateKey":"` + privB64 + `","shortId":"1234abcd","streamSettings":{"network":"tcp","security":"reality"}}`),
			},
			{
				InboundID:    2,
				Tag:          "vless-xhttp-reality",
				Protocol:     "vless",
				ListenPort:   freePort(t),
				TLSMode:      "reality",
				SNIOrDomain:  "www.microsoft.com",
				EntryIPMode:  protocol.IPModeDualPreferV4,
				ExitIPMode:   protocol.IPModeDualPreferV4,
				SettingsJSON: json.RawMessage(`{"privateKey":"` + privB64 + `","streamSettings":{"network":"xhttp","security":"reality","path":"/w-stream"}}`),
			},
			{
				InboundID:    3,
				Tag:          "hy2-auto-tls",
				Protocol:     "hysteria2",
				ListenPort:   freePort(t),
				TLSMode:      "tls",
				SNIOrDomain:  "www.bing.com",
				EntryIPMode:  protocol.IPModeDualPreferV4,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"version":2}`),
			},
			{
				InboundID:    4,
				Tag:          "ss2022-128",
				Protocol:     "ss2022",
				ListenPort:   freePort(t),
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeDualPreferV4,
				ExitIPMode:   protocol.IPModeDualPreferV4,
				SettingsJSON: json.RawMessage(`{"method":"2022-blake3-aes-128-gcm","serverKey":"` + ss128 + `"}`),
			},
			{
				InboundID:    5,
				Tag:          "ss2022-256",
				Protocol:     "ss2022",
				ListenPort:   freePort(t),
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeDualPreferV4,
				ExitIPMode:   protocol.IPModeDualPreferV4,
				SettingsJSON: json.RawMessage(`{"method":"2022-blake3-aes-256-gcm","password":"` + ss256 + `"}`),
			},
		},
	}

	eng := NewEngine()
	if err := eng.Start(context.Background(), cfg); err != nil {
		t.Fatalf("Engine.Start failed for multi-protocol suite: %v", err)
	}
	defer func() { _ = eng.Stop() }()

	// Also verify hot AddUser works across ALL 5 protocols (including VLESS Vision flow, Hysteria2, SS2022-128, SS2022-256)!
	if err := eng.AddUser(nil, protocol.UserPolicy{
		UserID:   3,
		Username: "charlie",
		UUID:     "99999999-8888-7777-6666-555555555555",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("hot AddUser across all 5 protocols failed: %v", err)
	}
}

func TestExitOutboundTagWithEgress(t *testing.T) {
	v4Only := EgressCapabilities{HasIPv4: true, HasIPv6: false}
	v6Only := EgressCapabilities{HasIPv4: false, HasIPv6: true}
	dual := EgressCapabilities{HasIPv4: true, HasIPv6: true}

	cases := []struct {
		name string
		mode protocol.IPStackMode
		cap  EgressCapabilities
		want string
	}{
		{"dual_v6_on_v4only_vps_fails_over_to_v4", protocol.IPModeDualPreferV6, v4Only, OutboundDirectV4},
		{"dual_v4_on_v6only_vps_fails_over_to_v6", protocol.IPModeDualPreferV4, v6Only, OutboundDirectV6},
		{"dual_v6_on_dual_vps_preserves_v6v4", protocol.IPModeDualPreferV6, dual, OutboundDirectV6V4},
		{"dual_v4_on_dual_vps_preserves_v4v6", protocol.IPModeDualPreferV4, dual, OutboundDirectV4V6},
		{"strict_v6_only_never_silently_downgrades", protocol.IPModeV6Only, v4Only, OutboundDirectV6},
		{"strict_v4_only_never_silently_downgrades", protocol.IPModeV4Only, v6Only, OutboundDirectV4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExitOutboundTagWithEgress(tc.mode, tc.cap); got != tc.want {
				t.Fatalf("ExitOutboundTagWithEgress(%q, %+v) = %q, want %q", tc.mode, tc.cap, got, tc.want)
			}
		})
	}
}

func TestCompileEditSNIOverridesRealityTarget(t *testing.T) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	privB64 := base64.RawURLEncoding.EncodeToString(priv.Bytes())

	cfg := &protocol.ConfigSyncPayload{
		Version: 2,
		NodeID:  1,
		Users: []protocol.UserPolicy{
			{UserID: 1, Username: "alice", UUID: "11111111-2222-3333-4444-555555555555", Enabled: true},
		},
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:   1,
				Tag:         "vless-edit-sni",
				Protocol:    "vless",
				ListenPort:  freePort(t),
				TLSMode:     "reality",
				SNIOrDomain: "aws.amazon.com",
				EntryIPMode: protocol.IPModeDualPreferV4,
				ExitIPMode:  protocol.IPModeDualPreferV6,
				// Simulate stale SettingsJSON still carrying old target/serverNames before EditInbound
				SettingsJSON: json.RawMessage(`{"flow":"xtls-rprx-vision","privateKey":"` + privB64 + `","shortId":"abcd1234","streamSettings":{"network":"tcp","security":"reality","realitySettings":{"target":"www.microsoft.com:443","serverNames":["www.microsoft.com"],"privateKey":"` + privB64 + `","shortIds":["abcd1234"]}}}`),
			},
		},
	}

	compiled, err := CompileConfigWithEgress(cfg, EgressCapabilities{HasIPv4: true, HasIPv6: false})
	if err != nil {
		t.Fatalf("CompileConfigWithEgress failed: %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(compiled.RawJSON, &root); err != nil {
		t.Fatal(err)
	}
	inbs := root["inbounds"].([]any)
	inb0 := inbs[0].(map[string]any)
	ss := inb0["streamSettings"].(map[string]any)
	rs := ss["realitySettings"].(map[string]any)
	if rs["target"] != "aws.amazon.com:443" {
		t.Fatalf("expected reality target aws.amazon.com:443, got %v", rs["target"])
	}
	rules := root["routing"].(map[string]any)["rules"].([]any)
	rule0 := rules[0].(map[string]any)
	if rule0["outboundTag"] != OutboundDirectV4 {
		t.Fatalf("expected IPv4-only failover outboundTag %q, got %v", OutboundDirectV4, rule0["outboundTag"])
	}
	if _, ok := rs["limitFallbackUpload"]; !ok {
		t.Fatalf("expected limitFallbackUpload anti-theft protection in realitySettings")
	}
	if _, ok := rs["limitFallbackDownload"]; !ok {
		t.Fatalf("expected limitFallbackDownload anti-theft protection in realitySettings")
	}
}

func TestCompileSocks5AndHTTPChainOutbounds(t *testing.T) {
	cfg := &protocol.ConfigSyncPayload{
		Version: 3,
		NodeID:  1,
		Users: []protocol.UserPolicy{
			{UserID: 1, Username: "alice", UUID: "11111111-2222-3333-4444-555555555555", Enabled: true},
		},
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    10,
				Tag:          "in-socks-chain",
				Protocol:     "ss2022",
				ListenPort:   freePort(t),
				TLSMode:      "none",
				SettingsJSON: json.RawMessage(`{"method":"2022-blake3-aes-128-gcm","password":"` + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef")) + `"}`),
			},
			{
				InboundID:    11,
				Tag:          "in-http-chain",
				Protocol:     "ss2022",
				ListenPort:   freePort(t),
				TLSMode:      "none",
				SettingsJSON: json.RawMessage(`{"method":"2022-blake3-aes-128-gcm","password":"` + base64.StdEncoding.EncodeToString([]byte("fedcba9876543210")) + `"}`),
			},
		},
		ChainOutbounds: []protocol.ChainOutboundSpec{
			{
				RouteID:           1,
				TransitInboundTag: "in-socks-chain",
				OutboundTag:       "chain-route-1",
				Protocol:          "socks5",
				TargetHost:        "198.51.100.21",
				TargetPort:        39605,
				SettingsJSON:      json.RawMessage(`{"settings":{"servers":[{"address":"198.51.100.21","port":39605,"users":[{"user":"u1","pass":"p1"}]}]}}`),
			},
			{
				RouteID:           2,
				TransitInboundTag: "in-http-chain",
				OutboundTag:       "chain-route-2",
				Protocol:          "http",
				TargetHost:        "198.51.100.21",
				TargetPort:        39608,
				SettingsJSON:      json.RawMessage(`{"settings":{"servers":[{"address":"198.51.100.21","port":39608,"users":[{"user":"u2","pass":"p2"}]}]}}`),
			},
		},
	}

	eng := NewEngine()
	if err := eng.Start(context.Background(), cfg); err != nil {
		t.Fatalf("Engine.Start with socks5 + http chain outbounds failed: %v", err)
	}
	defer func() { _ = eng.Stop() }()
}
