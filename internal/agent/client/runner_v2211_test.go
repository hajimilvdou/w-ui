package client

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func startLoopbackEcho(t *testing.T) (int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				buf := make([]byte, 64)
				n, err := conn.Read(buf)
				if err == nil && n > 0 {
					_, _ = conn.Write(buf[:n])
				}
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, func() { _ = ln.Close() }
}

func probeVLESSForward(port int, uuidStr string, targetPort int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", intToStr(port)), 2*time.Second)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	rawUUID, err := hex.DecodeString(strings.ReplaceAll(uuidStr, "-", ""))
	if err != nil || len(rawUUID) != 16 {
		return false
	}
	// VLESS v0 request: ver(1)=0 | uuid(16) | addonsLen(1)=0 | cmd(1)=1(TCP) | port(2 BE) | atyp(1)=1(IPv4) | 127.0.0.1 | payload
	pkt := make([]byte, 0, 32)
	pkt = append(pkt, 0x00)
	pkt = append(pkt, rawUUID...)
	pkt = append(pkt, 0x00, 0x01)
	var pbuf [2]byte
	binary.BigEndian.PutUint16(pbuf[:], uint16(targetPort))
	pkt = append(pkt, pbuf[:]...)
	pkt = append(pkt, 0x01, 127, 0, 0, 1)
	pkt = append(pkt, []byte("ping")...)
	if _, err := conn.Write(pkt); err != nil {
		return false
	}
	// VLESS response: ver(1)=0 | addonsLen(1)=0 | echoed "ping"
	resp := make([]byte, 6)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return false
	}
	return resp[0] == 0x00 && resp[1] == 0x00 && string(resp[2:]) == "ping"
}

func probeSocks5Forward(port int, username, password string, targetPort int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", intToStr(port)), 2*time.Second)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	// Greeting: VER=5, NMETHODS=1, METHOD=2 (username/password)
	if _, err := conn.Write([]byte{0x05, 0x01, 0x02}); err != nil {
		return false
	}
	greet := make([]byte, 2)
	if _, err := io.ReadFull(conn, greet); err != nil || greet[0] != 0x05 || greet[1] != 0x02 {
		return false
	}

	// RFC 1929 auth
	auth := make([]byte, 0, 3+len(username)+len(password))
	auth = append(auth, 0x01, byte(len(username)))
	auth = append(auth, username...)
	auth = append(auth, byte(len(password)))
	auth = append(auth, password...)
	if _, err := conn.Write(auth); err != nil {
		return false
	}
	authResp := make([]byte, 2)
	if _, err := io.ReadFull(conn, authResp); err != nil || authResp[0] != 0x01 || authResp[1] != 0x00 {
		return false
	}

	// CONNECT 127.0.0.1:targetPort
	var pbuf [2]byte
	binary.BigEndian.PutUint16(pbuf[:], uint16(targetPort))
	req := []byte{0x05, 0x01, 0x00, 0x01, 127, 0, 0, 1, pbuf[0], pbuf[1]}
	if _, err := conn.Write(req); err != nil {
		return false
	}
	rep := make([]byte, 10)
	if _, err := io.ReadFull(conn, rep); err != nil || rep[1] != 0x00 {
		return false
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		return false
	}
	echo := make([]byte, 4)
	if _, err := io.ReadFull(conn, echo); err != nil {
		return false
	}
	return string(echo) == "ping"
}

func intToStr(n int) string {
	return net.JoinHostPort("", string([]byte{
		byte('0' + (n/10000)%10),
		byte('0' + (n/1000)%10),
		byte('0' + (n/100)%10),
		byte('0' + (n/10)%10),
		byte('0' + n%10),
	}))[1:]
}

func TestY01UserDeltaAndTrafficAckInvalidateProxyConfigHash(t *testing.T) {
	echoPort, stopEcho := startLoopbackEcho(t)
	defer stopEcho()

	t.Run("dynamic_inbound_hot_reauthorizes_without_restart", func(t *testing.T) {
		r, err := NewRunner(RunnerConfig{DataDir: t.TempDir(), MonitorOnly: false})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer func() {
			cancel()
			_ = r.engine.Stop()
		}()
		r.mu.Lock()
		r.runCtx = ctx
		r.mu.Unlock()

		port := allocFreeLoopbackPort(t)
		u1 := protocol.UserPolicy{
			UserID:              1,
			Username:            "alice",
			UUID:                "11111111-2222-3333-4444-555555555511",
			Enabled:             true,
			QuotaRemainingBytes: 4096,
		}
		cfg := protocol.ConfigSyncPayload{
			Version: 1,
			NodeID:  1,
			Inbounds: []protocol.InboundRuntimeSpec{
				{
					InboundID:    1,
					Tag:          "vless-y01",
					Protocol:     "vless",
					ListenPort:   port,
					TLSMode:      "none",
					EntryIPMode:  protocol.IPModeV4Only,
					ExitIPMode:   protocol.IPModeV4Only,
					SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
					UserIDs:      []uint{1},
				},
			},
			Users: []protocol.UserPolicy{u1},
		}

		// Pre-marshal the exact ConfigSync envelope once so replay is byte-identical.
		initialEnv, err := protocol.NewEnvelope(protocol.MsgConfigSync, "sync-y01-initial", cfg)
		if err != nil {
			t.Fatal(err)
		}

		sendConfig := func(env *protocol.Envelope) protocol.ConfigAckPayload {
			var ack protocol.ConfigAckPayload
			r.handleMasterFrame(ctx, env, func(reply *protocol.Envelope) error {
				return json.Unmarshal(reply.Payload, &ack)
			})
			return ack
		}

		// 1. Apply initial healthy config -> real VLESS traffic succeeds.
		if ack := sendConfig(initialEnv); !ack.OK {
			t.Fatalf("initial sync failed: %+v", ack)
		}
		if !probeVLESSForward(port, u1.UUID, echoPort) {
			t.Fatal("u1 VLESS forwarding should succeed after initial config")
		}
		bootBefore, _, _, _ := r.engine.SnapshotFullBilling()

		// 2. Over-quota MsgTrafficAck blocks user in runtime and MUST invalidate lastProxyHash.
		tAckEnv, err := protocol.NewEnvelope(protocol.MsgTrafficAck, "tack-y01-1", protocol.TrafficAckPayload{
			BatchID:        "batch-y01-1",
			OK:             true,
			BlockedClients: []string{u1.UUID},
			QuotaRemaining: map[uint]int64{u1.UserID: -1},
		})
		if err != nil {
			t.Fatal(err)
		}
		r.handleMasterFrame(ctx, tAckEnv, func(*protocol.Envelope) error { return nil })
		if !r.engine.IsUserBlocked(u1.UUID) || probeVLESSForward(port, u1.UUID, echoPort) {
			t.Fatal("expected user blocked on data plane after over-quota TrafficAck")
		}
		r.mu.RLock()
		hashAfterTrafficAck := r.lastProxyHash
		r.mu.RUnlock()
		if hashAfterTrafficAck != "" {
			t.Fatalf("Y01 failed: TrafficAck must clear lastProxyHash, got %q", hashAfterTrafficAck)
		}

		// 3. Replay byte-identical initial ConfigSync -> MUST un-block user and hot-apply without restart!
		if ack := sendConfig(initialEnv); !ack.OK {
			t.Fatalf("replay sync after TrafficAck failed: %+v", ack)
		}
		if r.engine.IsUserBlocked(u1.UUID) || !probeVLESSForward(port, u1.UUID, echoPort) {
			t.Fatal("Y01 failed: user remained blocked after byte-identical ConfigSync replay post-TrafficAck")
		}
		bootAfterTrafficAck, _, _, _ := r.engine.SnapshotFullBilling()
		if bootAfterTrafficAck != bootBefore {
			t.Fatalf("expected dynamic inbound hot-apply without restart (boot %q != %q)", bootAfterTrafficAck, bootBefore)
		}

		// 4. MsgUserDelta block removes user from VLESS + PolicyEnforcer and MUST invalidate lastProxyHash.
		var dAck protocol.UserDeltaAckPayload
		deltaEnv, err := protocol.NewEnvelope(protocol.MsgUserDelta, "delta-y01-1", protocol.UserDeltaPayload{
			Action: protocol.UserDeltaBlock,
			User:   u1,
		})
		if err != nil {
			t.Fatal(err)
		}
		r.handleMasterFrame(ctx, deltaEnv, func(reply *protocol.Envelope) error {
			return json.Unmarshal(reply.Payload, &dAck)
		})
		if !dAck.OK {
			t.Fatalf("UserDeltaBlock failed: %+v", dAck)
		}
		if probeVLESSForward(port, u1.UUID, echoPort) {
			t.Fatal("expected user rejected on VLESS data plane after UserDeltaBlock")
		}
		r.mu.RLock()
		hashAfterDelta := r.lastProxyHash
		r.mu.RUnlock()
		if hashAfterDelta != "" {
			t.Fatalf("Y01 failed: UserDelta must clear lastProxyHash, got %q", hashAfterDelta)
		}

		// 5. Replay byte-identical initial ConfigSync -> user re-authorized via hot-apply (still zero restart).
		if ack := sendConfig(initialEnv); !ack.OK {
			t.Fatalf("replay sync after UserDeltaBlock failed: %+v", ack)
		}
		if !probeVLESSForward(port, u1.UUID, echoPort) {
			t.Fatal("Y01 failed: user remained rejected after byte-identical ConfigSync replay post-UserDeltaBlock")
		}
		bootAfterDelta, _, _, _ := r.engine.SnapshotFullBilling()
		if bootAfterDelta != bootBefore {
			t.Fatalf("expected dynamic inbound hot-apply without restart after UserDelta (boot %q != %q)", bootAfterDelta, bootBefore)
		}
	})

	t.Run("static_auth_socks5_inbound_resyncs_accounts_and_unblocks", func(t *testing.T) {
		r, err := NewRunner(RunnerConfig{DataDir: t.TempDir(), MonitorOnly: false})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer func() {
			cancel()
			_ = r.engine.Stop()
		}()
		r.mu.Lock()
		r.runCtx = ctx
		r.mu.Unlock()

		socksPort := allocFreeLoopbackPort(t)
		u1 := protocol.UserPolicy{
			UserID:              1,
			Username:            "alice",
			UUID:                "11111111-2222-3333-4444-555555555521",
			Enabled:             true,
			QuotaRemainingBytes: 4096,
		}
		u2 := protocol.UserPolicy{
			UserID:              2,
			Username:            "bob",
			UUID:                "22222222-3333-4444-5555-666666666622",
			Enabled:             true,
			QuotaRemainingBytes: 4096,
		}

		initialCfg := protocol.ConfigSyncPayload{
			Version: 1,
			NodeID:  1,
			Inbounds: []protocol.InboundRuntimeSpec{
				{
					InboundID:    10,
					Tag:          "socks5-y01",
					Protocol:     "socks5",
					ListenPort:   socksPort,
					TLSMode:      "none",
					EntryIPMode:  protocol.IPModeV4Only,
					ExitIPMode:   protocol.IPModeV4Only,
					SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
					UserIDs:      []uint{1},
				},
			},
			Users: []protocol.UserPolicy{u1},
		}
		initialEnv, err := protocol.NewEnvelope(protocol.MsgConfigSync, "sync-socks-init", initialCfg)
		if err != nil {
			t.Fatal(err)
		}

		sendConfig := func(env *protocol.Envelope) protocol.ConfigAckPayload {
			var ack protocol.ConfigAckPayload
			r.handleMasterFrame(ctx, env, func(reply *protocol.Envelope) error {
				return json.Unmarshal(reply.Payload, &ack)
			})
			return ack
		}

		// 1. Start with u1 authorized on SOCKS5 -> u1 forwards traffic, u2 rejected.
		if ack := sendConfig(initialEnv); !ack.OK {
			t.Fatalf("initial socks5 sync failed: %+v", ack)
		}
		if !probeSocks5Forward(socksPort, u1.UUID, protocol.DeriveProxyPassword(u1.UUID), echoPort) {
			t.Fatal("u1 SOCKS5 forwarding should succeed initially")
		}
		if probeSocks5Forward(socksPort, u2.UUID, protocol.DeriveProxyPassword(u2.UUID), echoPort) {
			t.Fatal("u2 SOCKS5 forwarding should fail before authorization")
		}

		// 2. Block u1 via UserDeltaBlock (previously persistUserDeltaToSnapshot kept lastProxyHash on static-auth nodes!).
		deltaBlock, _ := protocol.NewEnvelope(protocol.MsgUserDelta, "delta-socks-block", protocol.UserDeltaPayload{
			Action: protocol.UserDeltaBlock,
			User:   u1,
		})
		r.handleMasterFrame(ctx, deltaBlock, func(*protocol.Envelope) error { return nil })
		if probeSocks5Forward(socksPort, u1.UUID, protocol.DeriveProxyPassword(u1.UUID), echoPort) {
			t.Fatal("expected u1 SOCKS5 forwarding rejected after UserDeltaBlock")
		}
		r.mu.RLock()
		hashAfterBlock := r.lastProxyHash
		r.mu.RUnlock()
		if hashAfterBlock != "" {
			t.Fatalf("Y01 failed: static-auth node MUST clear lastProxyHash after UserDeltaBlock, got %q", hashAfterBlock)
		}

		// 3. Replay byte-identical initial ConfigSync -> u1 MUST be re-authorized and pass SOCKS5 forwarding.
		if ack := sendConfig(initialEnv); !ack.OK {
			t.Fatalf("replay socks5 sync after block failed: %+v", ack)
		}
		if !probeSocks5Forward(socksPort, u1.UUID, protocol.DeriveProxyPassword(u1.UUID), echoPort) {
			t.Fatal("Y01 failed: u1 stayed blocked on static-auth node after byte-identical ConfigSync replay")
		}

		// 4. Add u2 via UserDeltaUpsert then send ConfigSync with [u1, u2] -> static SOCKS5 accounts MUST sync u2!
		deltaUpsert, _ := protocol.NewEnvelope(protocol.MsgUserDelta, "delta-socks-upsert", protocol.UserDeltaPayload{
			Action:      protocol.UserDeltaUpsert,
			InboundTags: []string{"socks5-y01"},
			User:        u2,
		})
		r.handleMasterFrame(ctx, deltaUpsert, func(*protocol.Envelope) error { return nil })

		cfgWithU2 := initialCfg
		cfgWithU2.Version = 2
		cfgWithU2.Inbounds = []protocol.InboundRuntimeSpec{initialCfg.Inbounds[0]}
		cfgWithU2.Inbounds[0].UserIDs = []uint{1, 2}
		cfgWithU2.Users = []protocol.UserPolicy{u1, u2}
		envWithU2, _ := protocol.NewEnvelope(protocol.MsgConfigSync, "sync-socks-u2", cfgWithU2)
		if ack := sendConfig(envWithU2); !ack.OK {
			t.Fatalf("socks5 sync with u2 failed: %+v", ack)
		}
		if !probeSocks5Forward(socksPort, u2.UUID, protocol.DeriveProxyPassword(u2.UUID), echoPort) {
			t.Fatal("Y01 failed: u2 static SOCKS5 account was not synchronized after ConfigSync")
		}

		// 5. Over-quota TrafficAck blocks u1 on static-auth node -> replay byte-identical cfgWithU2 unblocks u1!
		tAckEnv, _ := protocol.NewEnvelope(protocol.MsgTrafficAck, "tack-socks-1", protocol.TrafficAckPayload{
			BatchID:        "batch-socks-1",
			OK:             true,
			BlockedClients: []string{u1.UUID},
			QuotaRemaining: map[uint]int64{u1.UserID: -1},
		})
		r.handleMasterFrame(ctx, tAckEnv, func(*protocol.Envelope) error { return nil })
		if probeSocks5Forward(socksPort, u1.UUID, protocol.DeriveProxyPassword(u1.UUID), echoPort) {
			t.Fatal("expected u1 blocked on SOCKS5 after over-quota TrafficAck")
		}
		if ack := sendConfig(envWithU2); !ack.OK {
			t.Fatalf("replay socks5 sync after TrafficAck failed: %+v", ack)
		}
		if !probeSocks5Forward(socksPort, u1.UUID, protocol.DeriveProxyPassword(u1.UUID), echoPort) {
			t.Fatal("Y01 failed: u1 stayed blocked after byte-identical ConfigSync replay post-TrafficAck on static-auth node")
		}
	})
}
