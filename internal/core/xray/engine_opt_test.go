package xray

import (
	"context"
	"encoding/json"
	"testing"

	"w-ui/internal/agent/brutal"
	"w-ui/pkg/protocol"
)

func TestCompileConfigDeduplicatesChainOutboundsWithBrutalSSCompanion(t *testing.T) {
	ssSettings, _ := json.Marshal(map[string]any{
		"listen":  "127.0.0.1",
		"method":  "aes-128-gcm",
		"network": "tcp,udp",
		"tcpBrutal": map[string]any{
			"enabled": true,
		},
	})
	chainSettings, _ := json.Marshal(map[string]any{
		"settings": map[string]any{
			"servers": []map[string]any{
				{"address": "127.0.0.1", "port": 10808},
			},
		},
	})

	cfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Users: []protocol.UserPolicy{
			{UserID: 1, Username: "alice", UUID: "11111111-2222-3333-4444-555555555555", Enabled: true},
		},
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    11,
				Tag:          "ss-brutal-chain",
				Protocol:     "shadowsocks",
				ListenPort:   24501,
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(ssSettings),
			},
		},
		ChainOutbounds: []protocol.ChainOutboundSpec{
			{
				RouteID:           1,
				TransitInboundTag: "ss-brutal-chain",
				OutboundTag:       "chain-exit-1",
				Protocol:          "socks",
				TargetHost:        "127.0.0.1",
				TargetPort:        10808,
				SettingsJSON:      json.RawMessage(chainSettings),
			},
			// Duplicate chain outbound tag should be deduplicated rather than crashing Xray protobuf compilation.
			{
				RouteID:           2,
				TransitInboundTag: "ss-brutal-chain",
				OutboundTag:       "chain-exit-1",
				Protocol:          "socks",
				TargetHost:        "127.0.0.1",
				TargetPort:        10808,
				SettingsJSON:      json.RawMessage(chainSettings),
			},
		},
	}

	compiled, err := CompileConfig(cfg)
	if err != nil {
		t.Fatalf("CompileConfig failed with duplicate ChainOutbound: %v", err)
	}
	if compiled == nil || compiled.ProtoConfig == nil {
		t.Fatal("expected non-nil compiled config")
	}

	var raw struct {
		Outbounds []struct {
			Tag string `json:"tag"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal(compiled.RawJSON, &raw); err != nil {
		t.Fatalf("unmarshal compiled raw JSON: %v", err)
	}
	count := 0
	for _, ob := range raw.Outbounds {
		if ob.Tag == "chain-exit-1" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 chain-exit-1 outbound, got %d", count)
	}
}

func TestApplyConfigHotReAddsUserAfterRemoveUserByUUID(t *testing.T) {
	vlessPort, err := allocLoopbackTCPPort()
	if err != nil {
		t.Fatalf("alloc port: %v", err)
	}
	settings, _ := json.Marshal(map[string]any{"listen": "127.0.0.1"})

	ctrl := brutal.NewController()
	defer ctrl.Stop()

	eng := NewEngine()
	eng.SetBrutalController(ctrl)
	defer func() { _ = eng.Stop() }()

	user := protocol.UserPolicy{
		UserID:   42,
		Username: "alice",
		UUID:     "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		Enabled:  true,
	}
	cfg := &protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Users:   []protocol.UserPolicy{user},
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    100,
				Tag:          "vless-hot",
				Protocol:     "vless",
				ListenPort:   vlessPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(settings),
			},
		},
	}

	ctx := context.Background()
	if err := eng.Reload(ctx, cfg); err != nil {
		t.Fatalf("initial Reload failed: %v", err)
	}

	// Simulate an out-of-band RemoveUserByUUID (e.g., quota/expiry enforcement).
	if err := eng.RemoveUserByUUID([]string{"vless-hot"}, user.UserID, user.UUID); err != nil {
		t.Fatalf("RemoveUserByUUID failed: %v", err)
	}

	// Verify authoritative appliedInboundUsers reflects the removal.
	eng.mu.Lock()
	_, stillPresent := eng.appliedInboundUsers["vless-hot"][user.UUID]
	eng.mu.Unlock()
	if stillPresent {
		t.Fatal("expected RemoveUserByUUID to remove user from appliedInboundUsers")
	}

	// Now hot-apply a config containing the same user again (e.g., admin re-enabled or added quota).
	// ApplyConfigHot MUST detect the user is missing from Xray and re-add without full restart!
	cfg2 := &protocol.ConfigSyncPayload{
		Version:  2,
		NodeID:   1,
		Users:    []protocol.UserPolicy{user},
		Inbounds: cfg.Inbounds,
	}
	appliedHot, err := eng.ApplyConfigHot(ctx, cfg2)
	if err != nil {
		t.Fatalf("ApplyConfigHot failed: %v", err)
	}
	if !appliedHot {
		t.Fatal("expected ApplyConfigHot to succeed hot without full engine restart")
	}

	eng.mu.Lock()
	_, reAdded := eng.appliedInboundUsers["vless-hot"][user.UUID]
	eng.mu.Unlock()
	if !reAdded {
		t.Fatal("expected ApplyConfigHot to re-add previously removed user into appliedInboundUsers")
	}
}
