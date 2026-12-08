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

func TestB01TrafficAckSnapshotFailureRetriesAndPreservesBillingQueue(t *testing.T) {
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
	u1 := protocol.UserPolicy{
		UserID:              1,
		Username:            "alice-b01",
		UUID:                "11111111-2222-3333-4444-5555555555b1",
		Enabled:             true,
		QuotaRemainingBytes: 4096,
	}
	initCfg := protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    21,
				Tag:          "vless-b01",
				Protocol:     "vless",
				ListenPort:   vlessPort,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
				UserIDs:      []uint{u1.UserID},
			},
		},
		Users: []protocol.UserPolicy{u1},
	}

	envSync, err := protocol.NewEnvelope(protocol.MsgConfigSync, "sync-b01", initCfg)
	if err != nil {
		t.Fatal(err)
	}
	var syncAck protocol.ConfigAckPayload
	r.handleMasterFrame(ctx, envSync, func(reply *protocol.Envelope) error {
		return json.Unmarshal(reply.Payload, &syncAck)
	})
	if !syncAck.OK {
		t.Fatalf("initial ConfigSync failed: %+v", syncAck)
	}

	snapPath := filepath.Join(dataDir, snapshotFileName)
	snapTmpPath := snapPath + ".tmp"
	sendTrafficAck := func(batchID string, blocked []string, rem map[uint]int64) {
		t.Helper()
		ackEnv, merr := protocol.NewEnvelope(protocol.MsgTrafficAck, batchID, protocol.TrafficAckPayload{
			BatchID:        batchID,
			OK:             true,
			BlockedClients: blocked,
			QuotaRemaining: rem,
		})
		if merr != nil {
			t.Fatal(merr)
		}
		r.handleMasterFrame(ctx, ackEnv, func(*protocol.Envelope) error { return nil })
	}

	// 1. Enqueue billing batch-1 and inject snapshot.json write failure (directory at snapshot.json.tmp).
	b1 := protocol.TrafficReportPayload{
		NodeID: 1, XrayBootID: "boot-b01", Seq: 1, BatchID: "batch-b01-1", StatDate: "2026-12-08",
	}
	if err := r.snapStore.EnqueueTrafficBatch(b1); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(snapTmpPath, 0o700); err != nil {
		t.Fatal(err)
	}

	sendTrafficAck(b1.BatchID, []string{u1.UUID}, map[uint]int64{u1.UserID: -1})
	if !r.engine.IsUserBlocked(u1.UUID) {
		t.Fatal("B01 failed: online block must take effect immediately even when snapshot save fails")
	}
	if !r.snapshotDirty {
		t.Fatal("B01 failed: snapshotDirty must be set when snapshot save fails")
	}
	pending, err := r.snapStore.PendingTrafficBatches()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].BatchID != b1.BatchID {
		t.Fatalf("B01 failed: billing batch must remain queued when snapshot save fails, got %+v", pending)
	}

	// Recover disk and replay TrafficAck for the SAME batch and SAME blocked list.
	if err := os.Remove(snapTmpPath); err != nil {
		t.Fatal(err)
	}
	sendTrafficAck(b1.BatchID, []string{u1.UUID}, map[uint]int64{u1.UserID: -1})
	if r.snapshotDirty {
		t.Fatal("B01 failed: snapshotDirty should clear once snapshot retry succeeds")
	}
	pending, err = r.snapStore.PendingTrafficBatches()
	if err != nil || len(pending) != 0 {
		t.Fatalf("B01 failed: billing batch should dequeue after snapshot succeeds, err=%v pending=%+v", err, pending)
	}
	diskSnap, err := r.snapStore.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(diskSnap.BlockedUsers, u1.UUID) || diskSnap.Users[0].QuotaRemainingBytes != -1 || !diskSnap.Users[0].Enabled {
		t.Fatalf("B01 failed: disk snapshot after retry mismatch: blocked=%+v user=%+v", diskSnap.BlockedUsers, diskSnap.Users[0])
	}

	// Steady-state unchanged TrafficAck with snapshotDirty==false must NOT rewrite snapshot.json.
	oldTime := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(snapPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	sendTrafficAck("batch-b01-noop", []string{u1.UUID}, map[uint]int64{u1.UserID: -1})
	fi, err := os.Stat(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(oldTime) {
		t.Fatalf("steady-state unchanged TrafficAck should skip disk write, mtime changed from %v to %v", oldTime, fi.ModTime())
	}

	// 2. Unblock case: fail snapshot write on unblock, recover disk, replay -> disk clears block!
	b2 := protocol.TrafficReportPayload{
		NodeID: 1, XrayBootID: "boot-b01", Seq: 2, BatchID: "batch-b01-2", StatDate: "2026-12-08",
	}
	if err := r.snapStore.EnqueueTrafficBatch(b2); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(snapTmpPath, 0o700); err != nil {
		t.Fatal(err)
	}
	sendTrafficAck(b2.BatchID, nil, map[uint]int64{u1.UserID: 4096})
	if r.engine.IsUserBlocked(u1.UUID) {
		t.Fatal("B01 failed: online unblock must take effect immediately even if snapshot save fails")
	}
	if !r.snapshotDirty {
		t.Fatal("B01 failed: snapshotDirty must be true after failed unblock save")
	}
	pending, _ = r.snapStore.PendingTrafficBatches()
	if len(pending) != 1 || pending[0].BatchID != b2.BatchID {
		t.Fatalf("B01 failed: unblock billing batch must remain queued, got %+v", pending)
	}

	if err := os.Remove(snapTmpPath); err != nil {
		t.Fatal(err)
	}
	sendTrafficAck(b2.BatchID, nil, map[uint]int64{u1.UserID: 4096})
	if r.snapshotDirty {
		t.Fatal("B01 failed: snapshotDirty should clear after unblock retry")
	}
	pending, _ = r.snapStore.PendingTrafficBatches()
	if len(pending) != 0 {
		t.Fatalf("B01 failed: batch-2 should dequeue after unblock save succeeded, got %+v", pending)
	}
	diskSnap, err = r.snapStore.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(diskSnap.BlockedUsers) != 0 || diskSnap.Users[0].QuotaRemainingBytes < 0 {
		t.Fatalf("B01 failed: disk snapshot after unblock retry should clear block, got blocked=%+v user=%+v", diskSnap.BlockedUsers, diskSnap.Users[0])
	}

	// 3. QuotaOnly UserDelta whose snapshot save fails -> next TrafficAck with same blocked set persists it!
	if err := os.Mkdir(snapTmpPath, 0o700); err != nil {
		t.Fatal(err)
	}
	deltaEnv, err := protocol.NewEnvelope(protocol.MsgUserDelta, "delta-b01", protocol.UserDeltaPayload{
		Action:    protocol.UserDeltaBlock,
		QuotaOnly: true,
		User:      u1,
	})
	if err != nil {
		t.Fatal(err)
	}
	var deltaAck protocol.UserDeltaAckPayload
	r.handleMasterFrame(ctx, deltaEnv, func(reply *protocol.Envelope) error {
		return json.Unmarshal(reply.Payload, &deltaAck)
	})
	if deltaAck.OK || !r.snapshotDirty {
		t.Fatalf("expected QuotaOnly delta snapshot failure to set snapshotDirty=true and ack.OK=false, ack=%+v dirty=%v", deltaAck, r.snapshotDirty)
	}

	if err := os.Remove(snapTmpPath); err != nil {
		t.Fatal(err)
	}
	sendTrafficAck("batch-b01-3", []string{u1.UUID}, map[uint]int64{u1.UserID: -1})
	if r.snapshotDirty {
		t.Fatal("B01 failed: TrafficAck must flush dirty snapshot from prior QuotaOnly UserDelta")
	}
	diskSnap, err = r.snapStore.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(diskSnap.BlockedUsers, u1.UUID) || diskSnap.Users[0].QuotaRemainingBytes != -1 {
		t.Fatalf("B01 failed: offline snapshot missing QuotaOnly block after retry: blocked=%+v user=%+v", diskSnap.BlockedUsers, diskSnap.Users[0])
	}
}

func TestB10SnapshotBillingToQueueCapturesConsistentDateAndMillis(t *testing.T) {
	r, err := NewRunner(RunnerConfig{DataDir: t.TempDir(), MonitorOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	r.nicBillingMu.Lock()
	r.nicRxAccum = 1024
	r.nicTxAccum = 2048
	r.nicBillingMu.Unlock()

	before := time.Now().UTC().UnixMilli()
	r.snapshotBillingToQueue(7)
	after := time.Now().UTC().UnixMilli()

	pending, err := r.snapStore.PendingTrafficBatches()
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected 1 queued billing batch, err=%v len=%d", err, len(pending))
	}
	got := pending[0]
	if got.CapturedAtUnixMS < before || got.CapturedAtUnixMS > after {
		t.Fatalf("B10 failed: CapturedAtUnixMS=%d outside [%d, %d]", got.CapturedAtUnixMS, before, after)
	}
	wantDate := time.UnixMilli(got.CapturedAtUnixMS).UTC().Format(time.DateOnly)
	if got.StatDate != wantDate {
		t.Fatalf("B10 failed: StatDate=%q does not match CapturedAtUnixMS date %q", got.StatDate, wantDate)
	}
}
