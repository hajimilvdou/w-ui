package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"w-ui/internal/core/xray"
	"w-ui/pkg/protocol"
)

func TestUserDeltaIdentityAck(t *testing.T) {
	// --- 仅走消息分发和内存策略，不创建监听器或离线快照 ---
	r := &Runner{engine: xray.NewEngine(), lastProxyHash: "previous"}
	r.monitorOnly.Store(true)
	user := protocol.UserPolicy{UserID: 1, UUID: "current", Enabled: true}
	if err := r.engine.AddUser(nil, user); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []uint{2, 1} {
		delta := protocol.UserDeltaPayload{
			Action: protocol.UserDeltaBlock, QuotaOnly: true,
			User: protocol.UserPolicy{UserID: uid, UUID: user.UUID},
		}
		env, err := protocol.NewEnvelope(protocol.MsgUserDelta, t.Name(), delta)
		if err != nil {
			t.Fatal(err)
		}
		var ack protocol.UserDeltaAckPayload
		r.handleMasterFrame(t.Context(), env, func(reply *protocol.Envelope) error {
			if reply.Type != protocol.MsgUserDeltaAck || reply.ID != env.ID {
				t.Fatal("增量回执与请求不匹配")
			}
			if err := json.Unmarshal(reply.Payload, &ack); err != nil {
				t.Fatal(err)
			}
			return nil
		})
		matches := uid == user.UserID
		if ack.UserID != uid || ack.OK != matches || (ack.Error == "") != matches || r.engine.IsUserBlocked(user.UUID) != matches || r.lastProxyHash != "" {
			t.Fatalf("用户 %d 的回执与策略状态不一致: %+v", uid, ack)
		}
	}
}

func allocFreeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("alloc free port: %v", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestStaticAuthSocks5ReloadAfterUserDeltaAndConfigSync(t *testing.T) {
	dir := t.TempDir()
	r, err := NewRunner(RunnerConfig{
		DataDir:     dir,
		MonitorOnly: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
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
	noopSend := func(*protocol.Envelope) error { return nil }

	// 1. Initial ConfigSync: SOCKS5 inbound exists with zero users (__wui_locked__).
	cfg1 := protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    1,
				Tag:          "socks5-test",
				Protocol:     "socks5",
				ListenPort:   port,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
				UserIDs:      []uint{},
			},
		},
		Users:        []protocol.UserPolicy{},
		BlockedUsers: []string{},
	}
	env1, err := protocol.NewEnvelope(protocol.MsgConfigSync, "sync-1", cfg1)
	if err != nil {
		t.Fatalf("envelope cfg1: %v", err)
	}
	r.handleMasterFrame(ctx, env1, noopSend)

	// 2. Master creates a user and sends MsgUserDelta FIRST, followed by syncNodesWithStaticAuthInbounds ConfigSync.
	u := protocol.UserPolicy{
		UserID:   1,
		Username: "alice",
		UUID:     "11111111-2222-3333-4444-555555555555",
		Password: protocol.DeriveSS2022UserKey("11111111-2222-3333-4444-555555555555", "128"),
		Enabled:  true,
	}
	envDelta, err := protocol.NewEnvelope(protocol.MsgUserDelta, "delta-1", protocol.UserDeltaPayload{
		Action:      protocol.UserDeltaUpsert,
		InboundTags: []string{"socks5-test"},
		User:        u,
	})
	if err != nil {
		t.Fatalf("envelope delta: %v", err)
	}
	r.handleMasterFrame(ctx, envDelta, noopSend)

	cfg2 := cfg1
	cfg2.Version = 2
	cfg2.Inbounds = []protocol.InboundRuntimeSpec{cfg1.Inbounds[0]}
	cfg2.Inbounds[0].UserIDs = []uint{1}
	cfg2.Users = []protocol.UserPolicy{u}

	env2, err := protocol.NewEnvelope(protocol.MsgConfigSync, "sync-2", cfg2)
	if err != nil {
		t.Fatalf("envelope cfg2: %v", err)
	}
	r.handleMasterFrame(ctx, env2, noopSend)

	// 3. Verify live Xray SOCKS5 accepts the newly created user's credentials (RFC 1929 auth returns 0x01 0x00).
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 3*time.Second)
	if err != nil {
		t.Fatalf("dial socks5: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	if _, err := conn.Write([]byte{0x05, 0x01, 0x02}); err != nil {
		t.Fatalf("write greeting: %v", err)
	}
	rep := make([]byte, 2)
	if _, err := conn.Read(rep); err != nil {
		t.Fatalf("read greeting: %v", err)
	}
	if rep[0] != 0x05 || rep[1] != 0x02 {
		t.Fatalf("unexpected method reply: %v", rep)
	}

	user := u.UUID
	pass := protocol.DeriveProxyPassword(u.UUID)
	authReq := make([]byte, 0, 3+len(user)+len(pass))
	authReq = append(authReq, 0x01, byte(len(user)))
	authReq = append(authReq, []byte(user)...)
	authReq = append(authReq, byte(len(pass)))
	authReq = append(authReq, []byte(pass)...)
	if _, err := conn.Write(authReq); err != nil {
		t.Fatalf("write auth: %v", err)
	}
	authRep := make([]byte, 2)
	if _, err := conn.Read(authRep); err != nil {
		t.Fatalf("read auth: %v", err)
	}
	if authRep[0] != 0x01 || authRep[1] != 0x00 {
		t.Fatalf("expected SOCKS5 auth success [1 0] after MsgUserDelta+MsgConfigSync, got %v", authRep)
	}
}
