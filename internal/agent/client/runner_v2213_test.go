package client

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestA02QuotaBlockUnblockViaTrafficAckAndOfflineRestart(t *testing.T) {
	echoPort, stopEcho := startLoopbackEcho(t)
	defer stopEcho()

	dataDir := t.TempDir()
	r, err := NewRunner(RunnerConfig{DataDir: dataDir, MonitorOnly: false})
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

	vlessPort := allocFreeLoopbackPort(t)
	socksPort := allocFreeLoopbackPort(t)
	u1 := protocol.UserPolicy{
		UserID:              1,
		Username:            "alice-a02",
		UUID:                "11111111-2222-3333-4444-5555555555a2",
		Enabled:             true,
		QuotaRemainingBytes: 4096,
	}
	u2 := protocol.UserPolicy{
		UserID:              2,
		Username:            "bob-a02",
		UUID:                "22222222-3333-4444-5555-6666666666a2",
		Enabled:             true,
		QuotaRemainingBytes: 4096,
	}

	initCfg := protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    11,
				Tag:          "vless-a02",
				Protocol:     "vless",
				ListenPort:   vlessPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
				UserIDs:      []uint{u1.UserID, u2.UserID},
			},
			{
				InboundID:    12,
				Tag:          "socks5-a02",
				Protocol:     "socks5",
				ListenPort:   socksPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
				UserIDs:      []uint{u1.UserID, u2.UserID},
			},
		},
		Users: []protocol.UserPolicy{u1, u2},
	}

	sendConfig := func(cfg protocol.ConfigSyncPayload) protocol.ConfigAckPayload {
		t.Helper()
		env, merr := protocol.NewEnvelope(protocol.MsgConfigSync, "sync-a02", cfg)
		if merr != nil {
			t.Fatal(merr)
		}
		var ack protocol.ConfigAckPayload
		r.handleMasterFrame(ctx, env, func(reply *protocol.Envelope) error {
			return json.Unmarshal(reply.Payload, &ack)
		})
		return ack
	}

	if ack := sendConfig(initCfg); !ack.OK {
		t.Fatalf("initial sync failed: %+v", ack)
	}
	if !probeVLESSForward(vlessPort, u1.UUID, echoPort) || !probeSocks5Forward(socksPort, u1.UUID, protocol.DeriveProxyPassword(u1.UUID), echoPort) {
		t.Fatal("u1 should forward traffic on both VLESS and SOCKS5 initially")
	}
	bootBefore, _, _, _ := r.engine.SnapshotFullBilling()

	// 1. Quota-only UserDeltaBlock MUST block u1 immediately on VLESS + SOCKS5 while keeping
	//    u1's inbound credentials & Enabled=true in local snapshot, leaving u2 undisturbed.
	deltaQuotaBlock, _ := protocol.NewEnvelope(protocol.MsgUserDelta, "delta-a02-q", protocol.UserDeltaPayload{
		Action:    protocol.UserDeltaBlock,
		QuotaOnly: true,
		User: protocol.UserPolicy{
			UserID:   u1.UserID,
			UUID:     u1.UUID,
			Username: u1.Username,
			Enabled:  true,
		},
	})
	var dAck protocol.UserDeltaAckPayload
	r.handleMasterFrame(ctx, deltaQuotaBlock, func(reply *protocol.Envelope) error {
		return json.Unmarshal(reply.Payload, &dAck)
	})
	if !dAck.OK {
		t.Fatalf("QuotaOnly UserDeltaBlock failed: %+v", dAck)
	}
	if probeVLESSForward(vlessPort, u1.UUID, echoPort) || probeSocks5Forward(socksPort, u1.UUID, protocol.DeriveProxyPassword(u1.UUID), echoPort) {
		t.Fatal("A02 failed: u1 MUST be blocked on VLESS and SOCKS5 after QuotaOnly block")
	}
	if !probeVLESSForward(vlessPort, u2.UUID, echoPort) {
		t.Fatal("u2 should stay unaffected when u1 is quota-blocked")
	}

	// Verify persisted snapshot keeps u1.Enabled==true, u1 in Inbounds.UserIDs, and u1.UUID in BlockedUsers.
	snapAfterBlock, err := r.snapStore.LoadConfig()
	if err != nil || snapAfterBlock == nil {
		t.Fatalf("expected persisted snapshot after quota block, err=%v", err)
	}
	if !slices.Contains(snapAfterBlock.BlockedUsers, u1.UUID) {
		t.Fatalf("A02 failed: persisted snapshot missing u1 in BlockedUsers: %+v", snapAfterBlock.BlockedUsers)
	}
	for _, u := range snapAfterBlock.Users {
		if u.UserID == u1.UserID && (!u.Enabled || u.QuotaRemainingBytes >= 0) {
			t.Fatalf("A02 failed: expected u1 Enabled=true & QuotaRemainingBytes<0 in snapshot, got %+v", u)
		}
	}
	for _, inb := range snapAfterBlock.Inbounds {
		if !slices.Contains(inb.UserIDs, u1.UserID) {
			t.Fatalf("A02 failed: inbound %s dropped u1 from UserIDs on quota-only block: %+v", inb.Tag, inb.UserIDs)
		}
	}

	// 2. Simulate offline restart from persisted snapshot: u1 MUST STILL be blocked!
	if err := r.engine.Stop(); err != nil {
		t.Fatal(err)
	}
	rOffline, err := NewRunner(RunnerConfig{DataDir: dataDir, MonitorOnly: false})
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer func() {
		cancel2()
		_ = rOffline.engine.Stop()
	}()
	rOffline.mu.Lock()
	rOffline.runCtx = ctx2
	rOffline.mu.Unlock()
	loadedSnap, err := rOffline.snapStore.LoadConfig()
	if err != nil || loadedSnap == nil {
		t.Fatalf("load offline snapshot failed: %v", err)
	}
	if err := rOffline.engine.Start(ctx2, loadedSnap); err != nil {
		t.Fatalf("offline engine start failed: %v", err)
	}
	bootOffline, _, _, _ := rOffline.engine.SnapshotFullBilling()
	if probeVLESSForward(vlessPort, u1.UUID, echoPort) || probeSocks5Forward(socksPort, u1.UUID, protocol.DeriveProxyPassword(u1.UUID), echoPort) {
		t.Fatal("A02 failed: u1 MUST remain blocked after offline restart from snapshot")
	}

	// 3. Deliver ONLY MsgTrafficAck clearing BlockedClients (NO ConfigSync!):
	//    u1 MUST immediately recover on BOTH VLESS and static SOCKS5 with ZERO Xray restart!
	unblockAck, _ := protocol.NewEnvelope(protocol.MsgTrafficAck, "tack-a02-unblock", protocol.TrafficAckPayload{
		BatchID:        "batch-a02-unblock",
		OK:             true,
		BlockedClients: []string{},
		QuotaRemaining: map[uint]int64{u1.UserID: 4096, u2.UserID: 4096},
	})
	rOffline.handleMasterFrame(ctx2, unblockAck, func(*protocol.Envelope) error { return nil })
	if !probeVLESSForward(vlessPort, u1.UUID, echoPort) {
		t.Fatal("A02 failed: u1 did NOT recover on VLESS after TrafficAck cleared BlockedClients")
	}
	if !probeSocks5Forward(socksPort, u1.UUID, protocol.DeriveProxyPassword(u1.UUID), echoPort) {
		t.Fatal("A02 failed: u1 did NOT recover on static SOCKS5 after TrafficAck cleared BlockedClients")
	}
	bootAfterUnblock, _, _, _ := rOffline.engine.SnapshotFullBilling()
	if bootAfterUnblock != bootOffline {
		t.Fatalf("expected zero restart on TrafficAck unblock (boot %q != %q)", bootAfterUnblock, bootOffline)
	}
	_ = bootBefore

	// Verify persisted snapshot cleared u1 from BlockedUsers and cleared negative QuotaRemainingBytes.
	snapAfterUnblock, err := rOffline.snapStore.LoadConfig()
	if err != nil || snapAfterUnblock == nil {
		t.Fatalf("load snapshot after unblock failed: %v", err)
	}
	if slices.Contains(snapAfterUnblock.BlockedUsers, u1.UUID) {
		t.Fatalf("A02 failed: snapshot still had u1 in BlockedUsers after TrafficAck unblock: %+v", snapAfterUnblock.BlockedUsers)
	}

	// 4. Steady-state TrafficAck with unchanged BlockedClients MUST NOT rewrite snapshot file on disk.
	snapPath := filepath.Join(dataDir, snapshotFileName)
	infoBefore, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("stat snapshot failed: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	steadyAck, _ := protocol.NewEnvelope(protocol.MsgTrafficAck, "tack-a02-steady", protocol.TrafficAckPayload{
		BatchID:        "batch-a02-steady",
		OK:             true,
		BlockedClients: []string{},
		QuotaRemaining: map[uint]int64{u1.UserID: 3000, u2.UserID: 4096},
	})
	rOffline.handleMasterFrame(ctx2, steadyAck, func(*protocol.Envelope) error { return nil })
	infoAfter, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("stat snapshot after steady ack failed: %v", err)
	}
	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		t.Fatalf("steady-state TrafficAck unexpectedly rewrote snapshot file (before=%v after=%v)", infoBefore.ModTime(), infoAfter.ModTime())
	}

	// 5. Non-quota UserDeltaBlock (account disabled/expired) MUST revoke credentials so TrafficAck alone CANNOT restore u1!
	fullBlock, _ := protocol.NewEnvelope(protocol.MsgUserDelta, "delta-a02-disable", protocol.UserDeltaPayload{
		Action:    protocol.UserDeltaBlock,
		QuotaOnly: false,
		User:      protocol.UserPolicy{UserID: u1.UserID, UUID: u1.UUID, Username: u1.Username, Enabled: false},
	})
	rOffline.handleMasterFrame(ctx2, fullBlock, func(*protocol.Envelope) error { return nil })
	rOffline.handleMasterFrame(ctx2, unblockAck, func(*protocol.Envelope) error { return nil })
	if probeVLESSForward(vlessPort, u1.UUID, echoPort) {
		t.Fatal("disabled user MUST stay rejected even after TrafficAck clears BlockedClients")
	}
}

func TestA11SameProxyConfigUpdatesSnapshotForLaterUserDelta(t *testing.T) {
	dataDir := t.TempDir()
	r, err := NewRunner(RunnerConfig{DataDir: dataDir, MonitorOnly: false})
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
		UserID:   1,
		Username: "alice-a11",
		UUID:     "11111111-2222-3333-4444-555555555a11",
		Enabled:  true,
	}
	u2 := protocol.UserPolicy{
		UserID:   2,
		Username: "bob-a11",
		UUID:     "22222222-3333-4444-5555-666666666a11",
		Enabled:  true,
	}

	cfgV1 := protocol.ConfigSyncPayload{
		Version:      1,
		NodeID:       1,
		TelemetrySec: 2,
		ProbeTargets: []protocol.ProbeTargetSpec{
			{TargetID: 100, Name: "T1", HostPort: "1.1.1.1:443", ProbeType: "tcping", IntervalSec: 30},
		},
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    1,
				Tag:          "vless-a11",
				Protocol:     "vless",
				ListenPort:   port,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
				UserIDs:      []uint{u1.UserID},
			},
		},
		Users: []protocol.UserPolicy{u1},
	}

	sendConfig := func(cfg protocol.ConfigSyncPayload) protocol.ConfigAckPayload {
		env, _ := protocol.NewEnvelope(protocol.MsgConfigSync, "sync-a11", cfg)
		var ack protocol.ConfigAckPayload
		r.handleMasterFrame(ctx, env, func(reply *protocol.Envelope) error {
			return json.Unmarshal(reply.Payload, &ack)
		})
		return ack
	}

	if ack := sendConfig(cfgV1); !ack.OK {
		t.Fatalf("v1 sync failed: %+v", ack)
	}
	bootV1, _, _, _ := r.engine.SnapshotFullBilling()

	// v2 has identical proxy topology & users, only Version/TelemetrySec/ProbeTargets changed -> sameProxyCfg == true!
	cfgV2 := cfgV1
	cfgV2.Version = 2
	cfgV2.TelemetrySec = 7
	cfgV2.ProbeTargets = []protocol.ProbeTargetSpec{
		{TargetID: 100, Name: "T1", HostPort: "1.1.1.1:443", ProbeType: "tcping", IntervalSec: 30},
		{TargetID: 200, Name: "T2", HostPort: "8.8.8.8:443", ProbeType: "tcping", IntervalSec: 15},
	}
	if ack := sendConfig(cfgV2); !ack.OK {
		t.Fatalf("v2 sync failed: %+v", ack)
	}
	bootV2, _, _, _ := r.engine.SnapshotFullBilling()
	if bootV2 != bootV1 {
		t.Fatalf("expected sameProxyCfg to skip Xray restart (boot %q != %q)", bootV2, bootV1)
	}

	// Now apply MsgUserDelta adding u2 -> persisted snapshot MUST retain v2 Version/TelemetrySec/ProbeTargets!
	deltaAdd, _ := protocol.NewEnvelope(protocol.MsgUserDelta, "delta-a11-u2", protocol.UserDeltaPayload{
		Action:      protocol.UserDeltaUpsert,
		InboundTags: []string{"vless-a11"},
		User:        u2,
	})
	var dAck protocol.UserDeltaAckPayload
	r.handleMasterFrame(ctx, deltaAdd, func(reply *protocol.Envelope) error {
		return json.Unmarshal(reply.Payload, &dAck)
	})
	if !dAck.OK {
		t.Fatalf("user delta failed: %+v", dAck)
	}

	snap, err := r.snapStore.LoadConfig()
	if err != nil || snap == nil {
		t.Fatalf("load snapshot failed: %v", err)
	}
	if snap.Version != 2 || snap.TelemetrySec != 7 || len(snap.ProbeTargets) != 2 || snap.ProbeTargets[1].TargetID != 200 {
		t.Fatalf("A11 failed: UserDelta regressed non-proxy snapshot fields back to v1: version=%d telSec=%d targets=%+v",
			snap.Version, snap.TelemetrySec, snap.ProbeTargets)
	}
	if len(snap.Users) != 2 {
		t.Fatalf("expected 2 users in persisted snapshot, got %+v", snap.Users)
	}
}
