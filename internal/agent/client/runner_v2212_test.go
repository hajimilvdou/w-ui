package client

import (
	"context"
	"encoding/json"
	"testing"

	"w-ui/pkg/protocol"
)

func TestZ03TrafficAckUnblocksTempQuotaWithoutConfigSync(t *testing.T) {
	echoPort, stopEcho := startLoopbackEcho(t)
	defer stopEcho()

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
	uEnabled := protocol.UserPolicy{
		UserID:              1,
		Username:            "alice-z03",
		UUID:                "11111111-2222-3333-4444-555555555521",
		Enabled:             true,
		QuotaRemainingBytes: 4096,
	}
	uDisabled := protocol.UserPolicy{
		UserID:   2,
		Username: "bob-disabled-z03",
		UUID:     "11111111-2222-3333-4444-555555555522",
		Enabled:  false,
	}
	cfg := protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    1,
				Tag:          "vless-z03",
				Protocol:     "vless",
				ListenPort:   port,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
				UserIDs:      []uint{1, 2},
			},
		},
		Users:        []protocol.UserPolicy{uEnabled, uDisabled},
		BlockedUsers: []string{uDisabled.UUID},
	}

	syncEnv, err := protocol.NewEnvelope(protocol.MsgConfigSync, "sync-z03", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var syncAck protocol.ConfigAckPayload
	r.handleMasterFrame(ctx, syncEnv, func(reply *protocol.Envelope) error {
		return json.Unmarshal(reply.Payload, &syncAck)
	})
	if !syncAck.OK {
		t.Fatalf("initial config sync failed: %+v", syncAck)
	}

	// 1. Enabled user forwards real VLESS traffic; formally disabled user is rejected.
	if !probeVLESSForward(port, uEnabled.UUID, echoPort) {
		t.Fatal("expected enabled user to forward VLESS traffic initially")
	}
	if probeVLESSForward(port, uDisabled.UUID, echoPort) {
		t.Fatal("expected formally disabled user to be rejected initially")
	}

	// 2. TrafficAck temporarily blocks uEnabled with negative quota_remaining.
	blockAckEnv, err := protocol.NewEnvelope(protocol.MsgTrafficAck, "ack-z03-block", protocol.TrafficAckPayload{
		BatchID:        "b-z03-1",
		OK:             true,
		BlockedClients: []string{uEnabled.UUID, uDisabled.UUID},
		QuotaRemaining: map[uint]int64{uEnabled.UserID: -1},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.handleMasterFrame(ctx, blockAckEnv, func(*protocol.Envelope) error { return nil })

	if probeVLESSForward(port, uEnabled.UUID, echoPort) {
		t.Fatal("Z03: expected uEnabled blocked after negative quota TrafficAck")
	}

	// 3. Follow-up TrafficAck clears BlockedClients and QuotaRemaining (no ConfigSync, no UserDelta!).
	//    uEnabled MUST recover immediately; uDisabled (formally Enabled=false) MUST stay rejected!
	clearAckEnv, err := protocol.NewEnvelope(protocol.MsgTrafficAck, "ack-z03-clear", protocol.TrafficAckPayload{
		BatchID:        "b-z03-2",
		OK:             true,
		BlockedClients: nil,
		QuotaRemaining: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.handleMasterFrame(ctx, clearAckEnv, func(*protocol.Envelope) error { return nil })

	if !probeVLESSForward(port, uEnabled.UUID, echoPort) {
		t.Fatal("Z03 failed: enabled user did not recover via TrafficAck unblock alone")
	}
	if probeVLESSForward(port, uDisabled.UUID, echoPort) {
		t.Fatal("Z03 failed: formally disabled user was re-enabled by empty TrafficAck")
	}
}
