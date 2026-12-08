package xray

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	"w-ui/pkg/protocol"
)

func allocFreeLoopbackTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestB05ApplyConfigHotFallbackOnFailureAndMissingCompanionHandler(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine()
	defer func() { _ = eng.Stop() }()

	port1 := allocFreeLoopbackTCPPort(t)
	port2 := allocFreeLoopbackTCPPort(t)
	u1 := protocol.UserPolicy{
		UserID:         1,
		Username:       "u1-b05",
		UUID:           "11111111-2222-3333-4444-5555555555b5",
		SpeedLimitKbps: 1000,
		Enabled:        true,
	}
	u2 := protocol.UserPolicy{
		UserID:         2,
		Username:       "u2-b05",
		UUID:           "22222222-3333-4444-5555-6666666666b5",
		SpeedLimitKbps: 2000,
		Enabled:        true,
	}

	makeCfg := func(ver int64, users []protocol.UserPolicy, inb1Users, inb2Users []uint) *protocol.ConfigSyncPayload {
		return &protocol.ConfigSyncPayload{
			Version: ver,
			NodeID:  1,
			Inbounds: []protocol.InboundRuntimeSpec{
				{
					InboundID:    1,
					Tag:          "vless-b05-1",
					Protocol:     "vless",
					ListenPort:   port1,
					TLSMode:      "none",
					EntryIPMode:  protocol.IPModeV4Only,
					ExitIPMode:   protocol.IPModeV4Only,
					SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
					UserIDs:      inb1Users,
				},
				{
					InboundID:    2,
					Tag:          "vless-b05-2",
					Protocol:     "vless",
					ListenPort:   port2,
					TLSMode:      "none",
					EntryIPMode:  protocol.IPModeV4Only,
					ExitIPMode:   protocol.IPModeV4Only,
					SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
					UserIDs:      inb2Users,
				},
			},
			Users: users,
		}
	}

	cfg1 := makeCfg(1, []protocol.UserPolicy{u1, u2}, []uint{u1.UserID}, []uint{u1.UserID})
	if err := eng.Start(ctx, cfg1); err != nil {
		t.Fatalf("Engine.Start failed: %v", err)
	}

	// 1. Speed-limit-only update MUST still succeed hot without touching handlers.
	u1Fast := u1
	u1Fast.SpeedLimitKbps = 5000
	cfgSpeed := makeCfg(2, []protocol.UserPolicy{u1Fast, u2}, []uint{u1.UserID}, []uint{u1.UserID})
	if hot, err := eng.ApplyConfigHot(ctx, cfgSpeed); err != nil || !hot {
		t.Fatalf("speed-only hot apply expected (true, nil), got (%v, %v)", hot, err)
	}

	// 2. Normal dynamic user add MUST succeed hot.
	cfgAdd := makeCfg(3, []protocol.UserPolicy{u1Fast, u2}, []uint{u1.UserID, u2.UserID}, []uint{u1.UserID})
	if hot, err := eng.ApplyConfigHot(ctx, cfgAdd); err != nil || !hot {
		t.Fatalf("normal dynamic user add expected (true, nil), got (%v, %v)", hot, err)
	}

	// 3. Simulate a missing companion handler on inbound 2 while inbound 1 also changes user set.
	//    ApplyConfigHot MUST fall back (false, nil), mark aclNeedsReload=true, and NOT record cfgFail as lastCfg!
	eng.mu.Lock()
	eng.companionTags["vless-b05-2"] = []string{"vless-b05-2__udp"}
	eng.mu.Unlock()

	cfgFail := makeCfg(4, []protocol.UserPolicy{u1Fast, u2}, []uint{u1.UserID}, []uint{u1.UserID, u2.UserID})
	hot, err := eng.ApplyConfigHot(ctx, cfgFail)
	if err != nil || hot {
		t.Fatalf("B05 failed: missing companion handler must fall back (false, nil), got (%v, %v)", hot, err)
	}
	eng.mu.Lock()
	needsReload := eng.aclNeedsReload
	lastVer := eng.lastCfg.Version
	_, inb2HasU2 := eng.appliedInboundUsers["vless-b05-2"][u2.UUID]
	eng.mu.Unlock()
	if !needsReload {
		t.Fatal("B05 failed: aclNeedsReload must be true after hot-apply fallback")
	}
	if lastVer != 3 {
		t.Fatalf("B05 failed: lastCfg must remain version 3 after failed hot apply, got %d", lastVer)
	}
	if inb2HasU2 {
		t.Fatal("B05 failed: failed inbound must NOT be marked as having applied u2")
	}

	// 4. Subsequent ApplyConfigHot (even with identical speed-only payload) MUST keep returning false
	//    until a full Reload succeeds and clears aclNeedsReload!
	if hotAgain, errAgain := eng.ApplyConfigHot(ctx, cfgAdd); errAgain != nil || hotAgain {
		t.Fatalf("B05 failed: ApplyConfigHot while aclNeedsReload=true must return (false, nil), got (%v, %v)", hotAgain, errAgain)
	}

	// 5. Full Reload succeeds -> clears aclNeedsReload -> hot apply works again!
	if err := eng.Reload(ctx, cfgFail); err != nil {
		t.Fatalf("Reload after hot-apply fallback failed: %v", err)
	}
	eng.mu.Lock()
	if eng.aclNeedsReload {
		eng.mu.Unlock()
		t.Fatal("B05 failed: startLocked must clear aclNeedsReload on successful Reload")
	}
	eng.mu.Unlock()

	// 6. Verify UserManager RemoveUser error (removing a UUID absent from Xray's live UserManager) triggers fallback!
	eng.mu.Lock()
	eng.appliedInboundUsers["vless-b05-1"]["99999999-aaaa-bbbb-cccc-dddddddddddd"] = struct{}{}
	eng.mu.Unlock()

	hotRm, errRm := eng.ApplyConfigHot(ctx, cfgFail)
	if errRm != nil || hotRm {
		t.Fatalf("B05 failed: RemoveUser error must trigger fallback (false, nil), got (%v, %v)", hotRm, errRm)
	}
	if err := eng.Reload(ctx, cfgFail); err != nil {
		t.Fatalf("Reload recovery after RemoveUser failure failed: %v", err)
	}

	// 7. Verify AnyTLS missing inbound returns false from SyncInboundUsers -> triggers fallback!
	if eng.anytlsMgr.SyncInboundUsers("nonexistent-anytls", []protocol.UserPolicy{u1}) {
		t.Fatal("B05 failed: SyncInboundUsers on missing AnyTLS inbound must return false")
	}
}
