package xray

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	xcore "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"

	"w-ui/pkg/protocol"
)

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestCompileDualStackAndProtocols(t *testing.T) {
	ssKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 16))
	u1Key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 16))

	cfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Users: []protocol.UserPolicy{
			{
				UserID:   1,
				Username: "alice",
				UUID:     "a2a7b178-3c56-44a7-aea3-f4166e14ae41",
				Password: u1Key,
				Enabled:  true,
			},
		},
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    10,
				Tag:          "vless-dual-v4in-v6out",
				Protocol:     "vless",
				ListenPort:   44301,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeDualPreferV4, // listen ::
				ExitIPMode:   protocol.IPModeDualPreferV6, // route -> direct-v6v4 (clean V6 exit, V4 fallback)
				SettingsJSON: json.RawMessage(`{"streamSettings":{"network":"tcp"}}`),
			},
			{
				InboundID:    11,
				Tag:          "vless-xhttp-v4only",
				Protocol:     "vless",
				ListenPort:   44302,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only, // listen 0.0.0.0
				ExitIPMode:   protocol.IPModeV4Only, // route -> direct-v4
				SettingsJSON: json.RawMessage(`{"streamSettings":{"network":"xhttp","xhttpSettings":{"path":"/api/stream"}}}`),
			},
			{
				InboundID:    12,
				Tag:          "hy2-dual",
				Protocol:     "hysteria2",
				ListenPort:   44303,
				EntryIPMode:  protocol.IPModeDualPreferV6,
				ExitIPMode:   protocol.IPModeV6Only, // route -> direct-v6
				SettingsJSON: json.RawMessage(`{"streamSettings":{"network":"hysteria"}}`),
			},
			{
				InboundID:    13,
				Tag:          "ss2022-multi",
				Protocol:     "ss2022",
				ListenPort:   44304,
				EntryIPMode:  protocol.IPModeDualPreferV4,
				ExitIPMode:   protocol.IPModeDualPreferV4,
				SettingsJSON: json.RawMessage(`{"method":"2022-blake3-aes-128-gcm","password":"` + ssKey + `"}`),
			},
		},
		ChainOutbounds: []protocol.ChainOutboundSpec{
			{
				RouteID:           99,
				TransitInboundTag: "ss2022-multi",
				OutboundTag:       "chain-to-jp",
				Protocol:          "freedom",
				SettingsJSON:      json.RawMessage(`{"settings":{"domainStrategy":"UseIPv4v6"}}`),
			},
		},
	}

	compiled, err := CompileConfig(cfg)
	if err != nil {
		t.Fatalf("CompileConfig failed: %v", err)
	}
	if len(compiled.ProtoConfig.Inbound) != 4 {
		t.Fatalf("expected 4 compiled inbounds, got %d", len(compiled.ProtoConfig.Inbound))
	}
	raw := string(compiled.RawJSON)
	for _, mustContain := range []string{
		`"domainStrategy":"UseIPv4"`,
		`"domainStrategy":"UseIPv6"`,
		`"domainStrategy":"UseIPv4v6"`,
		`"domainStrategy":"UseIPv6v4"`,
		`"outboundTag":"direct-v6v4"`,
		`"outboundTag":"direct-v4"`,
		`"outboundTag":"direct-v6"`,
		`"outboundTag":"chain-to-jp"`,
		`"listen":"0.0.0.0"`,
		`"listen":"::"`,
	} {
		if !strings.Contains(raw, mustContain) {
			t.Fatalf("expected compiled Xray JSON to contain %s", mustContain)
		}
	}
	if !compiled.TagMeta["ss2022-multi"].IsChain {
		t.Fatal("expected ss2022-multi to be marked IsChain=true")
	}
	if compiled.TagMeta["vless-dual-v4in-v6out"].IsChain {
		t.Fatal("expected vless-dual-v4in-v6out to have IsChain=false")
	}
}

func TestEmbeddedXrayEndToEndTrafficRateLimitHotUserAndBlock(t *testing.T) {
	// 1. Start a local TCP echo target server on 127.0.0.1.
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	echoAddr := echoLn.Addr().(*net.TCPAddr)
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	// 2. Start W-UI embedded Xray-core server on 127.0.0.1 with alice (2000 Kbps = 250 KB/s).
	vlessPort := freeTCPPort(t)
	aliceUUID := "11111111-2222-3333-4444-555555555555"
	charlieUUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

	eng := NewEngine()
	err = eng.Start(context.Background(), &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Users: []protocol.UserPolicy{
			{
				UserID:         1,
				Username:       "alice",
				UUID:           aliceUUID,
				SpeedLimitKbps: 2000, // 250 KB/s (burst 62.5 KB)
				MaxConnections: 4,
				MaxOnlineIPs:   2,
				Enabled:        true,
			},
		},
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    101,
				Tag:          "vless-test",
				Protocol:     "vless",
				ListenPort:   vlessPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1","streamSettings":{"network":"tcp"}}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("embedded xray Start failed: %v", err)
	}
	defer func() { _ = eng.Stop() }()

	// Helper to spin up a lightweight Xray VLESS client exposing local SOCKS5 for a given UUID.
	startClient := func(userUUID string) (int, func()) {
		socksPort := freeTCPPort(t)
		clientJSON := map[string]any{
			"log": map[string]any{"loglevel": "error"},
			"inbounds": []map[string]any{
				{"listen": "127.0.0.1", "port": socksPort, "protocol": "socks", "settings": map[string]any{"auth": "noauth"}},
			},
			"outbounds": []map[string]any{
				{
					"protocol": "vless",
					"settings": map[string]any{
						"vnext": []map[string]any{
							{
								"address": "127.0.0.1",
								"port":    vlessPort,
								"users":   []map[string]any{{"id": userUUID, "encryption": "none"}},
							},
						},
					},
				},
			},
		}
		b, _ := json.Marshal(clientJSON)
		var jc conf.Config
		if err := json.Unmarshal(b, &jc); err != nil {
			t.Fatal(err)
		}
		pb, err := jc.Build()
		if err != nil {
			t.Fatal(err)
		}
		ci, err := xcore.New(pb)
		if err != nil {
			t.Fatal(err)
		}
		if err := ci.Start(); err != nil {
			t.Fatal(err)
		}
		return socksPort, func() { _ = ci.Close() }
	}

	// 3. Proxy 128 KiB through real embedded Xray-core as alice and assert smooth rate limit + byte counting.
	aliceSocks, stopAlice := startClient(aliceUUID)
	defer stopAlice()

	conn := dialSocks5(t, aliceSocks, "127.0.0.1", echoAddr.Port)
	payload := bytes.Repeat([]byte("W"), 128*1024) // 128 KiB
	start := time.Now()
	errCh := make(chan error, 1)
	go func() {
		_, err := conn.Write(payload)
		errCh <- err
	}()
	echoed := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, echoed); err != nil {
		t.Fatalf("read echoed bytes through embedded Xray failed: %v", err)
	}
	if werr := <-errCh; werr != nil {
		t.Fatalf("write through embedded Xray failed: %v", werr)
	}
	elapsed := time.Since(start)
	_ = conn.Close()

	if !bytes.Equal(payload, echoed) {
		t.Fatal("proxied payload mismatch")
	}
	// At 250 KB/s (62.5 KB burst), 128 KiB takes ~260ms+. Assert pacing actually engaged (>= 150ms).
	if elapsed < 150*time.Millisecond {
		t.Fatalf("expected embedded Xray rate limiting >= 150ms for 128KiB at 2000Kbps, got %v", elapsed)
	}

	// Assert exact lock-free traffic attribution to alice (UserID=1, InboundID=101).
	bootID, deltas, proxyBytes, _ := eng.SnapshotFullBilling()
	if bootID == "" || len(deltas) != 1 {
		t.Fatalf("expected bootID and 1 user delta, got bootID=%q deltas=%+v", bootID, deltas)
	}
	if deltas[0].UserID != 1 || deltas[0].InboundID != 101 || deltas[0].UpBytes < 128*1024 || deltas[0].DownBytes < 128*1024 {
		t.Fatalf("unexpected alice traffic delta: %+v", deltas[0])
	}
	if proxyBytes < 256*1024 {
		t.Fatalf("expected node proxyBytes >= 256KiB, got %d", proxyBytes)
	}

	// 4. Hot AddUser (charlie) WITHOUT restarting Xray!
	if err := eng.AddUser([]string{"vless-test"}, protocol.UserPolicy{
		UserID:   2,
		Username: "charlie",
		UUID:     charlieUUID,
		Enabled:  true,
	}); err != nil {
		t.Fatalf("hot AddUser failed: %v", err)
	}

	charlieSocks, stopCharlie := startClient(charlieUUID)
	defer stopCharlie()

	cConn := dialSocks5(t, charlieSocks, "127.0.0.1", echoAddr.Port)
	msg := []byte("hello-hot-user-w-ui")
	if _, err := cConn.Write(msg); err != nil {
		t.Fatalf("charlie write failed: %v", err)
	}
	reply := make([]byte, len(msg))
	if _, err := io.ReadFull(cConn, reply); err != nil {
		t.Fatalf("charlie read failed: %v", err)
	}
	_ = cConn.Close()
	if !bytes.Equal(msg, reply) {
		t.Fatalf("charlie echo mismatch: got %q", reply)
	}

	// 5. Block charlie via authoritative blocked_clients fallback -> subsequent proxied transfer MUST fail!
	eng.SetBlockedUsers([]string{charlieUUID})
	blockedConn := dialSocks5(t, charlieSocks, "127.0.0.1", echoAddr.Port)
	_ = blockedConn.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = blockedConn.Write([]byte("should-be-dropped"))
	buf := make([]byte, 32)
	if n, err := blockedConn.Read(buf); err == nil && n > 0 {
		t.Fatalf("expected blocked user charlie to be rejected, but read %d bytes", n)
	}
	_ = blockedConn.Close()
}

func dialSocks5(t *testing.T, socksPort int, targetIP string, targetPort int) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(socksPort)), 3*time.Second)
	if err != nil {
		t.Fatalf("dial socks5: %v", err)
	}
	// Greeting: VER=5, NMETHODS=1, METHOD=0 (no auth)
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(conn, resp); err != nil || resp[0] != 0x05 || resp[1] != 0x00 {
		t.Fatalf("socks5 auth failed: resp=%v err=%v", resp, err)
	}
	// CONNECT IPv4 target
	ip4 := net.ParseIP(targetIP).To4()
	req := []byte{0x05, 0x01, 0x00, 0x01, ip4[0], ip4[1], ip4[2], ip4[3], 0, 0}
	binary.BigEndian.PutUint16(req[8:10], uint16(targetPort))
	if _, err := conn.Write(req); err != nil {
		t.Fatal(err)
	}
	hdr := make([]byte, 10)
	if _, err := io.ReadFull(conn, hdr); err != nil || hdr[1] != 0x00 {
		t.Fatalf("socks5 connect failed: hdr=%v err=%v", hdr, err)
	}
	return conn
}
