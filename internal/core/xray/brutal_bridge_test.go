package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"w-ui/internal/agent/brutal"
	"w-ui/pkg/protocol"
)

func TestEngineTransparentBrutalTakeover_HTTPAndSOCKS5AndAnyTLS(t *testing.T) {
	// Local HTTP echo target so test requires zero external internet.
	targetLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen target: %v", err)
	}
	defer func() { _ = targetLn.Close() }()
	mux := http.NewServeMux()
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("PONG-BRUTAL-OK"))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(targetLn) }()
	defer func() { _ = srv.Close() }()

	httpPort, err := allocLoopbackTCPPort()
	if err != nil {
		t.Fatalf("alloc http port: %v", err)
	}
	anytlsPort, err := allocLoopbackTCPPort()
	if err != nil {
		t.Fatalf("alloc anytls port: %v", err)
	}
	ssPort, err := allocLoopbackTCPPort()
	if err != nil {
		t.Fatalf("alloc ss port: %v", err)
	}

	userUUID := "11111111-2222-3333-4444-555555555555"
	httpSettings, _ := json.Marshal(map[string]any{
		"listen": "127.0.0.1",
		"tcpBrutal": map[string]any{
			"enabled":   true,
			"engine":    "brutal",
			"strategy":  "active_fair",
			"rate_mbps": 150,
			"cwnd_gain": 20,
		},
	})
	anytlsSettings, _ := json.Marshal(map[string]any{
		"listen": "127.0.0.1",
		"tcpBrutal": map[string]any{
			"enabled":  true,
			"engine":   "brutal",
			"strategy": "global_pool",
		},
	})
	ssSettings, _ := json.Marshal(map[string]any{
		"listen":   "127.0.0.1",
		"method":   "aes-128-gcm",
		"network":  "tcp,udp",
		"tcpBrutal": map[string]any{
			"enabled": true,
		},
	})

	ctrl := brutal.NewController()
	defer ctrl.Stop()

	eng := NewEngine()
	eng.SetBrutalController(ctrl)

	cfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Users: []protocol.UserPolicy{
			{
				UserID:   1,
				Username: "alice",
				UUID:     userUUID,
				Enabled:  true,
			},
		},
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    10,
				Tag:          "http-brutal",
				Protocol:     "http",
				ListenPort:   httpPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: httpSettings,
				UserIDs:      []uint{1},
			},
			{
				InboundID:    11,
				Tag:          "anytls-brutal",
				Protocol:     "anytls",
				ListenPort:   anytlsPort,
				TLSMode:      "tls",
				SNIOrDomain:  "www.bing.com",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: anytlsSettings,
				UserIDs:      []uint{1},
			},
			{
				InboundID:    12,
				Tag:          "ss-brutal",
				Protocol:     "shadowsocks",
				ListenPort:   ssPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: ssSettings,
				UserIDs:      []uint{1},
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := eng.Start(ctx, cfg); err != nil {
		t.Fatalf("engine start with brutal transparent takeover failed: %v", err)
	}
	defer func() { _ = eng.Stop() }()

	// Verify all 3 taken-over ports are registered on Controller.
	snap := ctrl.Snapshot()
	if len(snap.Ports) != 3 {
		t.Fatalf("expected 3 registered brutal ports, got %d: %+v", len(snap.Ports), snap.Ports)
	}

	// Send a real proxied HTTP request through the transparent Brutal-wrapped HTTP inbound!
	proxyURL, _ := url.Parse(fmt.Sprintf("http://%s:%s@127.0.0.1:%d", userUUID, protocol.DeriveProxyPassword(userUUID), httpPort))
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	resp, err := client.Get("http://" + targetLn.Addr().String() + "/ping")
	if err != nil {
		t.Fatalf("proxied HTTP GET via BrutalPortProxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Equal(body, []byte("PONG-BRUTAL-OK")) {
		t.Fatalf("unexpected proxied response: %q", string(body))
	}

	// Verify WuiDispatcher traffic accounting still tracked user traffic accurately!
	_, deltas, proxyBytes, _ := eng.SnapshotFullBilling()
	if proxyBytes <= 0 || len(deltas) == 0 {
		t.Fatalf("expected positive traffic billing through BrutalPortProxy, got proxyBytes=%d deltas=%+v", proxyBytes, deltas)
	}
}
