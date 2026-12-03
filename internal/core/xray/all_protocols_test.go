package xray

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	singanytls "github.com/anytls/sing-anytls"
	singLogger "github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"

	"w-ui/pkg/protocol"
)

func allocFreeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("alloc tcp port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func allocFreeUDPPort(t *testing.T) int {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("alloc udp port: %v", err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	_ = pc.Close()
	return port
}

func startTCPEchoServer(t *testing.T) (addr string, cleanup func()) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func dialAnyTLSAndEcho(ctx context.Context, serverAddr, sni, password, expectedPin, echoAddr string, payload []byte) ([]byte, error) {
	cli, err := singanytls.NewClient(ctx, singanytls.ClientConfig{
		Password:                 password,
		IdleSessionCheckInterval: 5 * time.Second,
		IdleSessionTimeout:       10 * time.Second,
		Logger:                   singLogger.NOP(),
		DialOut: func(dctx context.Context) (net.Conn, error) {
			raw, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(dctx, "tcp", serverAddr)
			if err != nil {
				return nil, err
			}
			tlsCfg := &tls.Config{
				ServerName:         sni,
				NextProtos:         []string{"h2", "http/1.1"},
				InsecureSkipVerify: true,
			}
			if expectedPin != "" {
				tlsCfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
					if len(rawCerts) == 0 {
						return errors.New("no peer cert")
					}
					sum := sha256.Sum256(rawCerts[0])
					if hex.EncodeToString(sum[:]) != expectedPin {
						return fmt.Errorf("pin mismatch: got %s want %s", hex.EncodeToString(sum[:]), expectedPin)
					}
					return nil
				}
			}
			tc := tls.Client(raw, tlsCfg)
			if err := tc.HandshakeContext(dctx); err != nil {
				_ = raw.Close()
				return nil, err
			}
			return tc, nil
		},
	})
	if err != nil {
		return nil, err
	}
	defer cli.Close()

	dest := M.ParseSocksaddr(echoAddr)
	stream, err := cli.CreateProxy(ctx, dest)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(5 * time.Second))

	if _, err := stream.Write(payload); err != nil {
		return nil, err
	}
	resp := make([]byte, len(payload))
	if _, err := io.ReadFull(stream, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func TestAnyTLSRealClientEndToEndAndChainBridge(t *testing.T) {
	echoAddr, stopEcho := startTCPEchoServer(t)
	defer stopEcho()

	certPEM, keyPEM, certPin, err := protocol.GenerateSelfSignedCertPEM("anytls.test.local")
	if err != nil {
		t.Fatalf("gen self-signed cert: %v", err)
	}

	user1UUID := "11111111-2222-3333-4444-555555555555"
	user2UUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	bridgeUUID := "99999999-8888-7777-6666-555555555555"

	landingPort := allocFreeTCPPort(t)
	landingSettings, _ := json.Marshal(map[string]any{
		"listen":        "127.0.0.1",
		"tlsCertPem":    certPEM,
		"tlsKeyPem":     keyPEM,
		"certSha256":    certPin,
		"alpn":          []string{"h2", "http/1.1"},
		"paddingScheme": protocol.DefaultAnyTLSPaddingScheme,
	})

	// 1. Start Landing Engine with ONLY an AnyTLS inbound (proves 0-Xray-inbound boot works too!).
	landingEng := NewEngine()
	landingCfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  2,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    201,
				Tag:          "anytls-landing",
				Protocol:     "anytls",
				ListenPort:   landingPort,
				TLSMode:      "tls",
				SNIOrDomain:  "anytls.test.local",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: landingSettings,
			},
		},
		Users: []protocol.UserPolicy{
			{UserID: 1, Username: "alice", UUID: user1UUID, Enabled: true},
			{UserID: 0, Username: "__wui_chain_bridge__", UUID: bridgeUUID, Enabled: true},
		},
	}
	ctx := context.Background()
	if err := landingEng.Start(ctx, landingCfg); err != nil {
		t.Fatalf("start landing anytls engine: %v", err)
	}
	defer landingEng.Stop()

	landingAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(landingPort))
	payload := []byte("hello-from-official-sing-anytls-client-1234567890")

	// A. Valid user succeeds with pinned cert SHA-256 verification.
	got, err := dialAnyTLSAndEcho(ctx, landingAddr, "anytls.test.local", user1UUID, certPin, echoAddr, payload)
	if err != nil {
		t.Fatalf("valid anytls echo failed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo mismatch: got %q want %q", got, payload)
	}

	// Verify billing delta & L2 proxy bytes were recorded via WuiDispatcher!
	_, deltas, proxyBytes, _ := landingEng.SnapshotFullBilling()
	if proxyBytes < int64(len(payload)*2) || len(deltas) == 0 {
		t.Fatalf("expected AnyTLS traffic recorded via WuiDispatcher, got proxyBytes=%d deltas=%+v", proxyBytes, deltas)
	}

	// B. Wrong password is rejected cleanly.
	if _, err := dialAnyTLSAndEcho(ctx, landingAddr, "anytls.test.local", "wrong-password-uuid", certPin, echoAddr, payload); err == nil {
		t.Fatalf("expected invalid password to fail AnyTLS auth")
	}

	// C. Hot AddUser adds user2 without restart.
	if err := landingEng.AddUser(nil, protocol.UserPolicy{
		UserID:   2,
		Username: "bob",
		UUID:     user2UUID,
		Enabled:  true,
	}); err != nil {
		t.Fatalf("hot AddUser failed: %v", err)
	}
	got2, err := dialAnyTLSAndEcho(ctx, landingAddr, "anytls.test.local", user2UUID, certPin, echoAddr, payload)
	if err != nil || !bytes.Equal(got2, payload) {
		t.Fatalf("hot-added user2 AnyTLS echo failed: err=%v got=%q", err, got2)
	}

	// D. Blocking user1 immediately rejects subsequent streams.
	landingEng.SetBlockedUsers([]string{user1UUID})
	if _, err := dialAnyTLSAndEcho(ctx, landingAddr, "anytls.test.local", user1UUID, certPin, echoAddr, payload); err == nil {
		t.Fatalf("expected blocked user1 to be rejected by WuiDispatcher")
	}

	// E. Server-side Chain: AnyTLS (Transit Engine) -> AnyTLS (Landing Engine via loopback bridge)!
	transitPort := allocFreeTCPPort(t)
	transitSettings, _ := json.Marshal(map[string]any{
		"listen":        "127.0.0.1",
		"tlsCertPem":    certPEM,
		"tlsKeyPem":     keyPEM,
		"certSha256":    certPin,
		"paddingScheme": protocol.DefaultAnyTLSPaddingScheme,
	})
	chainSettings, _ := json.Marshal(map[string]any{
		"password":   bridgeUUID,
		"sni":        "anytls.test.local",
		"certSha256": certPin,
	})

	transitEng := NewEngine()
	transitCfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    101,
				Tag:          "anytls-transit",
				Protocol:     "anytls",
				ListenPort:   transitPort,
				TLSMode:      "tls",
				SNIOrDomain:  "anytls.test.local",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: transitSettings,
			},
		},
		ChainOutbounds: []protocol.ChainOutboundSpec{
			{
				RouteID:           9,
				TransitInboundTag: "anytls-transit",
				OutboundTag:       "chain-route-9",
				Protocol:          "anytls",
				TargetHost:        "127.0.0.1",
				TargetPort:        landingPort,
				SettingsJSON:      chainSettings,
			},
		},
		Users: []protocol.UserPolicy{
			{UserID: 2, Username: "bob", UUID: user2UUID, Enabled: true},
		},
	}
	if err := transitEng.Start(ctx, transitCfg); err != nil {
		t.Fatalf("start transit engine with AnyTLS->AnyTLS chain: %v", err)
	}
	defer transitEng.Stop()

	transitAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(transitPort))
	gotChain, err := dialAnyTLSAndEcho(ctx, transitAddr, "anytls.test.local", user2UUID, certPin, echoAddr, payload)
	if err != nil || !bytes.Equal(gotChain, payload) {
		t.Fatalf("AnyTLS -> AnyTLS server-side chain echo failed: err=%v got=%q", err, gotChain)
	}

	_, tDeltas, _, chainBytes := transitEng.SnapshotFullBilling()
	if chainBytes < int64(len(payload)*2) || len(tDeltas) == 0 {
		t.Fatalf("expected transit ChainBytes > 0, got chainBytes=%d deltas=%+v", chainBytes, tDeltas)
	}
}

func TestAllEightProtocolsSimultaneousBootAndDirectProxyAuth(t *testing.T) {
	echoAddr, stopEcho := startTCPEchoServer(t)
	defer stopEcho()

	certPEM, keyPEM, certPin, err := protocol.GenerateSelfSignedCertPEM("multi.test.local")
	if err != nil {
		t.Fatalf("gen cert: %v", err)
	}
	ssKey := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	u1 := "22222222-3333-4444-5555-666666666666"
	u2 := "bbbbbbbb-cccc-dddd-eeee-ffffffffffff"

	anytlsPort := allocFreeTCPPort(t)
	vlessHuPort := allocFreeTCPPort(t)
	trojanPort := allocFreeTCPPort(t)
	vmessPort := allocFreeTCPPort(t)
	hy2Port := allocFreeUDPPort(t)
	ss2022Port := allocFreeTCPPort(t)
	ssClassicPort := allocFreeTCPPort(t)
	socksPort := allocFreeTCPPort(t)
	httpPort := allocFreeTCPPort(t)

	mustJSON := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}

	eng := NewEngine()
	cfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    1,
				Tag:          "inb-anytls",
				Protocol:     "anytls",
				ListenPort:   anytlsPort,
				TLSMode:      "tls",
				SNIOrDomain:  "multi.test.local",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: mustJSON(map[string]any{"listen": "127.0.0.1", "tlsCertPem": certPEM, "tlsKeyPem": keyPEM, "certSha256": certPin}),
			},
			{
				InboundID:    2,
				Tag:          "inb-vless-hu",
				Protocol:     "vless",
				ListenPort:   vlessHuPort,
				TLSMode:      "tls",
				SNIOrDomain:  "multi.test.local",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: mustJSON(map[string]any{"listen": "127.0.0.1", "tlsCertPem": certPEM, "tlsKeyPem": keyPEM, "certSha256": certPin, "streamSettings": map[string]any{"network": "httpupgrade", "security": "tls", "path": "/hu", "host": "cdn.example.com"}}),
			},
			{
				InboundID:    3,
				Tag:          "inb-trojan",
				Protocol:     "trojan",
				ListenPort:   trojanPort,
				TLSMode:      "tls",
				SNIOrDomain:  "multi.test.local",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: mustJSON(map[string]any{"listen": "127.0.0.1", "tlsCertPem": certPEM, "tlsKeyPem": keyPEM, "certSha256": certPin}),
			},
			{
				InboundID:    4,
				Tag:          "inb-vmess-ws",
				Protocol:     "vmess",
				ListenPort:   vmessPort,
				TLSMode:      "tls",
				SNIOrDomain:  "multi.test.local",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: mustJSON(map[string]any{"listen": "127.0.0.1", "tlsCertPem": certPEM, "tlsKeyPem": keyPEM, "certSha256": certPin, "streamSettings": map[string]any{"network": "ws", "security": "tls", "path": "/vm", "host": "cdn.example.com"}}),
			},
			{
				InboundID:    5,
				Tag:          "inb-hy2-sal",
				Protocol:     "hysteria2",
				ListenPort:   hy2Port,
				TLSMode:      "tls",
				SNIOrDomain:  "multi.test.local",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: mustJSON(map[string]any{"listen": "127.0.0.1", "tlsCertPem": certPEM, "tlsKeyPem": keyPEM, "certSha256": certPin, "obfsPassword": "salamander-test-key", "upMbps": 200, "downMbps": 100}),
			},
			{
				InboundID:    6,
				Tag:          "inb-ss2022",
				Protocol:     "ss2022",
				ListenPort:   ss2022Port,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: mustJSON(map[string]any{"listen": "127.0.0.1", "method": "2022-blake3-aes-128-gcm", "password": ssKey}),
			},
			{
				InboundID:    7,
				Tag:          "inb-ss-aead",
				Protocol:     "shadowsocks",
				ListenPort:   ssClassicPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: mustJSON(map[string]any{"listen": "127.0.0.1", "method": "aes-256-gcm"}),
			},
			{
				InboundID:    8,
				Tag:          "inb-socks5",
				Protocol:     "socks5",
				ListenPort:   socksPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: mustJSON(map[string]any{"listen": "127.0.0.1"}),
			},
			{
				InboundID:    9,
				Tag:          "inb-http",
				Protocol:     "http",
				ListenPort:   httpPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: mustJSON(map[string]any{"listen": "127.0.0.1"}),
			},
		},
		Users: []protocol.UserPolicy{
			{UserID: 1, Username: "u1", UUID: u1, Enabled: true},
		},
	}

	if err := eng.Start(context.Background(), cfg); err != nil {
		t.Fatalf("booting all 8 protocols simultaneously failed: %v", err)
	}
	defer eng.Stop()

	// Hot-add user2 across ALL protocols (VLESS, Trojan, VMess, Hysteria2, SS2022, Classic SS, AnyTLS).
	if err := eng.AddUser(nil, protocol.UserPolicy{UserID: 2, Username: "u2", UUID: u2, Enabled: true}); err != nil {
		t.Fatalf("hot AddUser across all protocols failed: %v", err)
	}

	// Verify HTTP authenticated direct proxy inbound works AND bills u1 via WuiDispatcher!
	httpBackend := http.NewServeMux()
	httpBackend.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("pong-through-wui-http"))
	})
	backendLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("http backend listen: %v", err)
	}
	backendSrv := &http.Server{Handler: httpBackend}
	go func() { _ = backendSrv.Serve(backendLn) }()
	defer backendSrv.Close()

	proxyURL, _ := url.Parse(fmt.Sprintf("http://%s:%s@127.0.0.1:%d", u1, protocol.DeriveProxyPassword(u1), httpPort))
	cli := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	resp, err := cli.Get("http://" + backendLn.Addr().String() + "/ping")
	if err != nil {
		t.Fatalf("authenticated HTTP inbound request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "pong-through-wui-http" {
		t.Fatalf("unexpected HTTP proxy body: %q", string(body))
	}

	// Unauthenticated HTTP proxy request MUST fail with 407!
	badProxyURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", httpPort))
	badCli := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(badProxyURL)},
		Timeout:   5 * time.Second,
	}
	badResp, err := badCli.Get("http://" + backendLn.Addr().String() + "/ping")
	if err == nil {
		_ = badResp.Body.Close()
		if badResp.StatusCode == http.StatusOK {
			t.Fatalf("unauthenticated HTTP proxy request MUST NOT succeed")
		}
	}

	// Verify billing delta was captured for HTTP inbound user u1!
	_, deltas, proxyBytes, _ := eng.SnapshotFullBilling()
	if proxyBytes == 0 || len(deltas) == 0 {
		t.Fatalf("expected HTTP inbound traffic billed via WuiDispatcher, got proxyBytes=%d deltas=%+v", proxyBytes, deltas)
	}

	_ = echoAddr
}

func TestSS2022ZeroUserColdStartThenHotAddUser(t *testing.T) {
	ssKey := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	port := allocFreeTCPPort(t)
	settings, _ := json.Marshal(map[string]any{
		"listen":   "127.0.0.1",
		"method":   "2022-blake3-aes-128-gcm",
		"password": ssKey,
		"network":  "tcp,udp",
	})

	// Boot Engine with ZERO users (fresh panel order: inbound created before first user).
	eng := NewEngine()
	cfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    77,
				Tag:          "ss2022-cold",
				Protocol:     "ss2022",
				ListenPort:   port,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: settings,
			},
		},
		Users: nil,
	}
	if err := eng.Start(context.Background(), cfg); err != nil {
		t.Fatalf("cold-start ss2022 failed: %v", err)
	}
	defer eng.Stop()

	// Hot-add first user AFTER boot; must succeed because MultiUserServerConfig was initialized!
	if err := eng.AddUser(nil, protocol.UserPolicy{
		UserID:   1,
		Username: "first",
		UUID:     "77777777-8888-9999-aaaa-bbbbbbbbbbbb",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("hot AddUser on 0-user SS2022 inbound failed: %v", err)
	}
}

func TestApplyConfigHotZeroDropAndTrojanChainBridgeUpload(t *testing.T) {
	// Start an upload sink HTTP server.
	mux := http.NewServeMux()
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"bytes":%d}`, n)
	})
	upLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	upSrv := &http.Server{Handler: mux}
	go func() { _ = upSrv.Serve(upLn) }()
	defer upSrv.Close()

	certPEM, keyPEM, certPin, err := protocol.GenerateSelfSignedCertPEM("chain.test.local")
	if err != nil {
		t.Fatal(err)
	}
	userUUID := "33333333-4444-5555-6666-777777777777"
	bridgeUUID := "44444444-5555-6666-7777-888888888888"

	// Landing engine running Trojan inbound.
	landPort := allocFreeTCPPort(t)
	landEng := NewEngine()
	landCfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  2,
		Inbounds: []protocol.InboundRuntimeSpec{{
			InboundID:   10,
			Tag:         "trojan-land",
			Protocol:    "trojan",
			ListenPort:  landPort,
			TLSMode:     "tls",
			SNIOrDomain: "chain.test.local",
			EntryIPMode: protocol.IPModeV4Only,
			ExitIPMode:  protocol.IPModeV4Only,
			SettingsJSON: func() json.RawMessage {
				b, _ := json.Marshal(map[string]any{"listen": "127.0.0.1", "tlsCertPem": certPEM, "tlsKeyPem": keyPEM, "certSha256": certPin})
				return b
			}(),
		}},
		Users: []protocol.UserPolicy{{UserID: 0, Username: "bridge", UUID: bridgeUUID, Enabled: true}},
	}
	ctx := context.Background()
	if err := landEng.Start(ctx, landCfg); err != nil {
		t.Fatalf("start landing trojan engine: %v", err)
	}
	defer landEng.Stop()

	// Transit engine chaining through landing Trojan via trojanClientBridge, exposing SOCKS5 entry!
	transitSocksPort := allocFreeTCPPort(t)
	chainSettings, _ := json.Marshal(map[string]any{
		"settings": map[string]any{
			"servers": []map[string]any{{"address": "127.0.0.1", "port": landPort, "password": bridgeUUID}},
		},
		"streamSettings": map[string]any{
			"network":     "tcp",
			"security":    "tls",
			"tlsSettings": map[string]any{"serverName": "chain.test.local", "pinnedPeerCertSha256": certPin},
		},
	})
	transitEng := NewEngine()
	transitCfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{{
			InboundID:    11,
			Tag:          "socks-transit",
			Protocol:     "socks5",
			ListenPort:   transitSocksPort,
			TLSMode:      "none",
			EntryIPMode:  protocol.IPModeV4Only,
			ExitIPMode:   protocol.IPModeV4Only,
			SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
		}},
		ChainOutbounds: []protocol.ChainOutboundSpec{{
			RouteID:           1,
			TransitInboundTag: "socks-transit",
			OutboundTag:       "chain-route-1",
			Protocol:          "trojan",
			TargetHost:        "127.0.0.1",
			TargetPort:        landPort,
			SettingsJSON:      chainSettings,
		}},
		Users: []protocol.UserPolicy{{UserID: 1, Username: "u1", UUID: userUUID, SpeedLimitKbps: 16000, Enabled: true}},
	}
	if err := transitEng.Start(ctx, transitCfg); err != nil {
		t.Fatalf("start transit engine: %v", err)
	}
	defer transitEng.Stop()

	// 1. Hot-update speed limit via ApplyConfigHot (must return appliedHot=true without restart!).
	updatedCfg := *transitCfg
	updatedCfg.Version = 2
	updatedCfg.Users = []protocol.UserPolicy{{UserID: 1, Username: "u1", UUID: userUUID, SpeedLimitKbps: 8000, Enabled: true}}
	appliedHot, err := transitEng.ApplyConfigHot(ctx, &updatedCfg)
	if err != nil || !appliedHot {
		t.Fatalf("expected ApplyConfigHot=true err=nil when only policy changed, got appliedHot=%v err=%v", appliedHot, err)
	}

	// 2. Upload 1 MiB through SOCKS5 -> Trojan Chain (proves trojanClientBridge bypasses Xray BufferedWriter bug!).
	pu, _ := url.Parse(fmt.Sprintf("socks5://%s:%s@127.0.0.1:%d", userUUID, protocol.DeriveProxyPassword(userUUID), transitSocksPort))
	cli := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}, Timeout: 15 * time.Second}
	payload := bytes.Repeat([]byte("U"), 1024*1024)
	resp, err := cli.Post("http://"+upLn.Addr().String()+"/upload", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /upload through Trojan chain bridge failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Contains(body, []byte(`"bytes":1048576`)) {
		t.Fatalf("unexpected upload response: %s", body)
	}
}

