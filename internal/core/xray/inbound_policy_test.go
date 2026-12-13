package xray

import (
	"slices"
	"testing"

	"w-ui/internal/core"
	"w-ui/pkg/protocol"
)

func assertInboundCallbackUnlocked(t *testing.T, e *Engine) {
	t.Helper()
	if !e.mu.TryLock() {
		t.Error("断开回调仍持有引擎锁")
		return
	}
	e.mu.Unlock()
}

// --- 空实例只模拟已装入的认证名单。所有会话都在内存中，不创建监听器 ---
func TestOfflineInboundPolicyHotSync(t *testing.T) {
	u := protocol.UserPolicy{UserID: 1, UUID: "member", Enabled: true}
	cfg := &protocol.ConfigSyncPayload{
		Users: []protocol.UserPolicy{u},
		Inbounds: []protocol.InboundRuntimeSpec{
			{Tag: "kept", InboundID: 10, Protocol: "http", UserIDs: nil},
			{Tag: "revoked", InboundID: 20, Protocol: "http", UserIDs: []uint{1}},
		},
	}
	e := offlineQuotaEngine(cfg)
	for _, spec := range cfg.Inbounds {
		e.inbMeta[spec.Tag] = spec
		e.appliedInboundUsers[spec.Tag] = map[string]struct{}{u.UUID: {}}
	}
	acquire := func(id uint, close func()) *core.SessionHandle {
		t.Helper()
		h, err := e.enforcer.AcquireSession(u.UUID, id, "", false, close)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Release)
		return h
	}
	denied := func() {
		t.Helper()
		if h, err := e.enforcer.AcquireSession(u.UUID, 20, "", false, nil); err != core.ErrUserBlocked {
			if h != nil {
				h.Release()
			}
			t.Fatalf("入站授权已收回，仍能创建新会话: %v", err)
		}
	}
	stable := acquire(10, nil)
	closed := 0
	onClose := func() {
		closed++
		assertInboundCallbackUnlocked(t, e)
	}
	old := acquire(20, onClose)
	// --- 模拟认证名单已更新，但旧会话仍驻留。完整策略也应独立校验会话归属 ---
	cfg.Inbounds[1].UserIDs = []uint{}
	delete(e.appliedInboundUsers["revoked"], u.UUID)
	if hot, err := e.ApplyConfigHot(t.Context(), cfg); err != nil || !hot {
		t.Fatalf("热更新失败: %v", err)
	}
	if old.Err() == nil || stable.Err() != nil || closed != 1 {
		t.Errorf("撤权后旧会话未正确关闭: %d", closed)
	}
	denied()
	e.ApplyQuotaAck(&protocol.TrafficAckPayload{OK: true, QuotaRemaining: map[uint]int64{1: 100}}, false)
	denied()
	if err := e.AddUser([]string{"revoked", "kept"}, u); err != nil {
		t.Fatal(err)
	}
	resumed := acquire(20, onClose)
	if err := e.RemoveUserByUUID([]string{"revoked"}, u.UserID, u.UUID); err != nil {
		t.Fatal(err)
	}
	if resumed.Err() == nil || stable.Err() != nil || closed != 2 {
		t.Fatal("增量撤权影响了其他入站或遗漏当前入站")
	}
	denied()
	if err := e.AddUser([]string{"kept"}, u); err != nil {
		t.Fatal(err)
	}
	denied()
	if err := e.AddUser([]string{"revoked", "missing"}, u); err == nil {
		t.Fatal("入站列表不完整时不应放行")
	}
	denied()
	if stable.Err() != nil {
		t.Fatal("更新失败导致正常会话被关闭")
	}
}

func TestOfflineInboundPolicyStaticGrant(t *testing.T) {
	for _, kind := range []string{"socks5", "socks", " HTTP "} {
		t.Run(kind, func(t *testing.T) {
			user := protocol.UserPolicy{UserID: 1, UUID: "member", Enabled: true}
			spec := protocol.InboundRuntimeSpec{Tag: "entry", InboundID: 1, Protocol: kind, UserIDs: []uint{}}
			cfg := &protocol.ConfigSyncPayload{Users: []protocol.UserPolicy{user}, Inbounds: []protocol.InboundRuntimeSpec{spec}}
			e := offlineQuotaEngine(cfg)
			e.inbMeta[spec.Tag] = spec
			e.enforcer.ApplyInboundConfig(cfg)()
			delta := protocol.UserDeltaPayload{Action: protocol.UserDeltaUpsert, User: user}
			for _, tags := range [][]string{nil, {spec.Tag}} {
				delta.InboundTags = tags
				snap, err := e.ApplyUserDeltaWithSnapshot(delta, func(*protocol.ConfigSyncPayload) {
					t.Error("尚未装入的静态账号写入了快照")
				})
				if err == nil || snap != nil {
					t.Fatal("静态账号缺失时应要求主控补发完整配置")
				}
				if session, err := e.enforcer.AcquireSession(user.UUID, spec.InboundID, "", false, nil); err != core.ErrUserBlocked {
					if session != nil {
						session.Release()
					}
					t.Fatal("静态账号缺失时提前放行了新会话")
				}
			}
			// --- 模拟完整加载后更新同一账号，仅改限速不要求再次加载 ---
			e.appliedInboundUsers[spec.Tag] = map[string]struct{}{user.UUID: {}}
			delta.User.SpeedLimitKbps = 512
			snap, err := e.ApplyUserDeltaWithSnapshot(delta, func(next *protocol.ConfigSyncPayload) {
				next.Users[0] = delta.User
				next.Inbounds[0].UserIDs = []uint{user.UserID}
			})
			if err != nil || snap == nil || snap.Users[0].SpeedLimitKbps != 512 {
				t.Fatalf("已装入的静态账号更新失败 %v", err)
			}
		})
	}
}

func TestOfflineInboundPolicySharedLists(t *testing.T) {
	u := protocol.UserPolicy{UserID: 1, UUID: "member", Enabled: true}
	shared := []uint{7, 1, 1}
	cfg := &protocol.ConfigSyncPayload{
		Users: []protocol.UserPolicy{u},
		Inbounds: []protocol.InboundRuntimeSpec{
			{Tag: "a", InboundID: 10, Protocol: "http", UserIDs: shared},
			{Tag: "b", InboundID: 20, Protocol: "http", UserIDs: shared},
		},
	}
	e := offlineQuotaEngine(cfg)
	e.enforcer.ApplyInboundConfig(cfg)()
	for _, spec := range cfg.Inbounds {
		e.inbMeta[spec.Tag] = spec
	}
	assertAccess := func(id uint, want bool) {
		t.Helper()
		h, err := e.enforcer.AcquireSession(u.UUID, id, "", false, nil)
		if h != nil {
			h.Release()
		}
		if (want && err != nil) || (!want && err != core.ErrUserBlocked) {
			t.Fatalf("入站 %d 预期授权 %t，实际错误 %v", id, want, err)
		}
	}
	assertAccess(99, false)
	assertAccess(10, true)
	assertAccess(20, true)
	expectDisconnect := func(id uint, delta protocol.UserDeltaPayload) {
		t.Helper()
		closed := false
		h, err := e.enforcer.AcquireSession(u.UUID, id, "", false, func() {
			closed = true
			assertInboundCallbackUnlocked(t, e)
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Release)
		if err := e.ApplyUserDelta(delta); err != nil || !closed {
			t.Fatalf("增量 %s 未正确关闭会话: %v", delta.Action, err)
		}
		assertAccess(id, false)
	}
	expectDisconnect(10, protocol.UserDeltaPayload{Action: protocol.UserDeltaUpsert, InboundTags: []string{"b"}, User: u})
	assertAccess(20, true)
	expectDisconnect(20, protocol.UserDeltaPayload{Action: protocol.UserDeltaBlock, QuotaOnly: true, User: u})
	e.ApplyQuotaAck(&protocol.TrafficAckPayload{OK: true, QuotaRemaining: map[uint]int64{1: 100}}, false)
	assertAccess(10, false)
	assertAccess(20, true)
	expectDisconnect(20, protocol.UserDeltaPayload{Action: protocol.UserDeltaRemove, User: u})
	if !slices.Equal(shared, []uint{7, 1, 1}) {
		t.Fatal("共享原始名单被改写")
	}
}
