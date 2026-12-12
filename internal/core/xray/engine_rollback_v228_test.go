package xray

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"testing"

	"w-ui/pkg/protocol"
)

func TestCloneProxyConfigIsolatesNestedSettings(t *testing.T) {
	policy := protocol.DefaultNodeBrutalConfig()
	policy.CustomPorts = []protocol.CustomBrutalPort{{Name: "original"}}
	cfg := &protocol.ConfigSyncPayload{
		Inbounds:       []protocol.InboundRuntimeSpec{{SettingsJSON: json.RawMessage(`{"n":1}`)}},
		ChainOutbounds: []protocol.ChainOutboundSpec{{SettingsJSON: json.RawMessage(`{"n":2}`)}},
		BrutalConfig:   &policy,
	}
	snap := cloneProxyConfig(cfg)
	cfg.Inbounds[0].SettingsJSON[5] = '3'
	snap.ChainOutbounds[0].SettingsJSON[5] = '4'
	*snap.BrutalConfig.AutoProtect = false
	snap.BrutalConfig.CustomPorts[0].Name = "modified"
	if string(snap.Inbounds[0].SettingsJSON) != `{"n":1}` || string(cfg.ChainOutbounds[0].SettingsJSON) != `{"n":2}` {
		t.Error("回滚配置与输入共享 JSON 缓冲区")
	}
	if !policy.AutoProtectEnabled() || policy.CustomPorts[0].Name != "original" {
		t.Error("回滚配置与输入共享端口或开关")
	}
}

func TestCloneProxyConfigPreservesEmptyVsNilUserIDs(t *testing.T) {
	orig := &protocol.ConfigSyncPayload{
		Version: 1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{Tag: "empty-acl", UserIDs: []uint{}},
			{Tag: "legacy-nil", UserIDs: nil},
			{Tag: "explicit-users", UserIDs: []uint{10, 20}},
		},
	}
	cp := cloneProxyConfig(orig)
	if cp.Inbounds[0].UserIDs == nil || len(cp.Inbounds[0].UserIDs) != 0 {
		t.Fatalf("expected non-nil empty UserIDs slice preserved, got %#v", cp.Inbounds[0].UserIDs)
	}
	if cp.Inbounds[1].UserIDs != nil {
		t.Fatalf("expected nil UserIDs slice preserved, got %#v", cp.Inbounds[1].UserIDs)
	}
	if !slices.Equal(cp.Inbounds[2].UserIDs, []uint{10, 20}) {
		t.Fatalf("expected [10 20], got %#v", cp.Inbounds[2].UserIDs)
	}
	cp.Inbounds[2].UserIDs[0] = 999
	if orig.Inbounds[2].UserIDs[0] != 10 {
		t.Fatal("mutating clone affected original UserIDs")
	}
}

func TestUpdateRollbackUsersAndReloadRollbackPreservesRevokedAuth(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine()
	defer func() { _ = eng.Stop() }()

	// Allocate a free loopback port for initial inbound.
	ln1, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port1 := ln1.Addr().(*net.TCPAddr).Port
	_ = ln1.Close()

	// Occupy a second loopback port to force Reload bind failure later.
	busyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busyLn.Close() }()
	busyPort := busyLn.Addr().(*net.TCPAddr).Port

	u1 := protocol.UserPolicy{UserID: 1, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Enabled: true}
	u2 := protocol.UserPolicy{UserID: 2, Username: "bob", UUID: "22222222-2222-2222-2222-222222222222", Enabled: true}

	// Start with legacy UserIDs == nil on inb-legacy and explicit empty UserIDs == []uint{} on inb-empty.
	lnEmpty, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	portEmpty := lnEmpty.Addr().(*net.TCPAddr).Port
	_ = lnEmpty.Close()

	cfg1 := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    1,
				Tag:          "inb-legacy",
				Protocol:     "vless",
				ListenPort:   port1,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
				UserIDs:      nil, // Legacy allow-all
			},
			{
				InboundID:    2,
				Tag:          "inb-empty",
				Protocol:     "vless",
				ListenPort:   portEmpty,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
				UserIDs:      []uint{}, // Explicit zero authorized users
			},
		},
		Users: []protocol.UserPolicy{u1, u2},
	}
	if err := eng.Start(ctx, cfg1); err != nil {
		t.Fatalf("Engine.Start: %v", err)
	}

	// Hot-remove user 2 from inb-legacy and advance rollback config via UpdateRollbackUsers.
	if err := eng.RemoveUserByUUID([]string{"inb-legacy"}, u2.UserID, u2.UUID); err != nil {
		t.Fatalf("RemoveUserByUUID: %v", err)
	}
	snap := eng.UpdateRollbackUsers(func(next *protocol.ConfigSyncPayload) {
		for i := range next.Inbounds {
			if next.Inbounds[i].Tag == "inb-legacy" {
				next.Inbounds[i].UserIDs = slices.DeleteFunc(next.Inbounds[i].UserIDs, func(id uint) bool {
					return id == u2.UserID
				})
			}
		}
	})
	if snap == nil {
		t.Fatal("expected non-nil rollback snapshot")
	}
	if !slices.Equal(snap.Inbounds[0].UserIDs, []uint{1}) {
		t.Fatalf("expected legacy inbound materialized to [1], got %#v", snap.Inbounds[0].UserIDs)
	}
	if snap.Inbounds[1].UserIDs == nil || len(snap.Inbounds[1].UserIDs) != 0 {
		t.Fatalf("expected inb-empty to stay non-nil empty slice, got %#v", snap.Inbounds[1].UserIDs)
	}

	// Trigger Reload failure by attempting to bind occupied busyPort.
	badCfg := cloneProxyConfig(snap)
	badCfg.Version = 2
	badCfg.Inbounds[0].ListenPort = busyPort
	if err := eng.Reload(ctx, badCfg); err == nil {
		t.Fatal("expected Reload bind failure on occupied port")
	}

	// Verify Engine rolled back cleanly with post-delta auth (u2 still revoked on inb-legacy, inb-empty still has 0 users).
	eng.mu.Lock()
	defer eng.mu.Unlock()
	if eng.instance == nil {
		t.Fatal("expected Engine instance restored after rollback")
	}
	if _, ok := eng.appliedInboundUsers["inb-legacy"][u1.UUID]; !ok {
		t.Fatal("expected u1 still authorized on inb-legacy after rollback")
	}
	if _, ok := eng.appliedInboundUsers["inb-legacy"][u2.UUID]; ok {
		t.Fatal("revoked user u2 must NOT be restored on inb-legacy after rollback")
	}
	if len(eng.appliedInboundUsers["inb-empty"]) != 0 {
		t.Fatalf("inb-empty must still have 0 authorized users after rollback, got %#v", eng.appliedInboundUsers["inb-empty"])
	}
}
