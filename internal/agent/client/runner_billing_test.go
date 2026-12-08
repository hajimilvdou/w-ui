package client

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestBillingRetryOnPersistErrorAndAckOKGuard(t *testing.T) {
	dir := t.TempDir()
	r, err := NewRunner(RunnerConfig{
		DataDir:      dir,
		MasterWSURL:  "ws://127.0.0.1:1/ws/agent",
		TelemetrySec: 1,
		BillingSec:   10,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	r.nodeID = 42

	// 1. Simulate disk enqueue failure by placing a directory at the tmp file path used by atomicWriteFile.
	tmpBlocker := filepath.Join(dir, pendingTrafficFileName+".tmp")
	if err := os.Mkdir(tmpBlocker, 0o700); err != nil {
		t.Fatalf("mkdir blocker: %v", err)
	}
	r.nicAccum.Store(4096)
	r.nicRxAccum.Store(1024)
	r.nicTxAccum.Store(3072)

	r.snapshotBillingToQueue(42)
	if r.billingRetry == nil {
		t.Fatal("expected failed EnqueueTrafficBatch to preserve batch in billingRetry")
	}
	firstBatchID := r.billingRetry.BatchID
	firstSeq := r.billingRetry.Seq
	if r.billingRetry.NICDeltaBytes != 4096 {
		t.Fatalf("expected NICDeltaBytes=4096 in retry slot, got %d", r.billingRetry.NICDeltaBytes)
	}

	// Accumulate fresh traffic while first batch is still pending retry; it must stay in counters until retry succeeds.
	r.nicAccum.Store(2048)
	r.snapshotBillingToQueue(42)
	if r.billingRetry == nil || r.billingRetry.BatchID != firstBatchID || r.billingRetry.Seq != firstSeq {
		t.Fatalf("expected retry slot unchanged while disk still failing")
	}
	if r.nicAccum.Load() != 2048 {
		t.Fatalf("expected new counter delta preserved while retry failing, got %d", r.nicAccum.Load())
	}

	// Restore disk writability: next snapshot must persist the original batch with same BatchID/Seq AND enqueue fresh delta.
	if err := os.Remove(tmpBlocker); err != nil {
		t.Fatalf("remove blocker: %v", err)
	}
	r.snapshotBillingToQueue(42)
	if r.billingRetry != nil {
		t.Fatalf("expected billingRetry cleared after successful retry")
	}
	pending, err := r.snapStore.PendingTrafficBatches()
	if err != nil {
		t.Fatalf("PendingTrafficBatches: %v", err)
	}
	if len(pending) != 2 {
		t.Fatalf("expected 2 persisted batches (retried + fresh), got %d", len(pending))
	}
	if pending[0].BatchID != firstBatchID || pending[0].Seq != firstSeq || pending[0].NICDeltaBytes != 4096 {
		t.Fatalf("unexpected retried batch: %+v", pending[0])
	}
	if pending[1].NICDeltaBytes != 2048 {
		t.Fatalf("unexpected fresh batch: %+v", pending[1])
	}

	// 2. MsgTrafficAck with OK=false must NOT ack pending batches or wipe existing blocked users!
	r.engine.SetBlockedUsers([]string{"uuid-blocked-1"})
	if !r.engine.IsUserBlocked("uuid-blocked-1") {
		t.Fatal("expected uuid-blocked-1 initially blocked")
	}
	failAckEnv, _ := protocol.NewEnvelope(protocol.MsgTrafficAck, "id-1", protocol.TrafficAckPayload{
		BatchID:        firstBatchID,
		OK:             false,
		BlockedClients: nil,
	})
	r.handleMasterFrame(context.Background(), failAckEnv, func(*protocol.Envelope) error { return nil })
	if !r.engine.IsUserBlocked("uuid-blocked-1") {
		t.Fatal("failed TrafficAck (OK=false) must NOT clear local blocked users")
	}
	pendingAfterFail, _ := r.snapStore.PendingTrafficBatches()
	if len(pendingAfterFail) != 2 {
		t.Fatalf("failed TrafficAck must NOT remove pending batch, got %d", len(pendingAfterFail))
	}

	// 3. MsgTrafficAck with OK=true must ack the batch AND apply the authoritative empty blocklist.
	okAckEnv, _ := protocol.NewEnvelope(protocol.MsgTrafficAck, "id-2", protocol.TrafficAckPayload{
		BatchID:        firstBatchID,
		OK:             true,
		BlockedClients: []string{},
	})
	r.handleMasterFrame(context.Background(), okAckEnv, func(*protocol.Envelope) error { return nil })
	if r.engine.IsUserBlocked("uuid-blocked-1") {
		t.Fatal("successful TrafficAck (OK=true) with empty BlockedClients must unblock user")
	}
	pendingAfterOK, _ := r.snapStore.PendingTrafficBatches()
	if len(pendingAfterOK) != 1 || pendingAfterOK[0].BatchID != pending[1].BatchID {
		t.Fatalf("expected only second batch left pending, got %+v", pendingAfterOK)
	}

	// 4. billingLoop must immediately flush already-persisted pending batches even when fresh traffic delta is 0.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sentCh := make(chan protocol.TrafficReportPayload, 4)
	go r.billingLoop(ctx, 42, func(env *protocol.Envelope) error {
		if env.Type == protocol.MsgTrafficReport {
			var p protocol.TrafficReportPayload
			if err := json.Unmarshal(env.Payload, &p); err == nil {
				sentCh <- p
			}
		}
		return nil
	})
	select {
	case got := <-sentCh:
		if got.BatchID != pending[1].BatchID || got.NICDeltaBytes != 2048 {
			t.Fatalf("unexpected flushed pending batch: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected billingLoop to flush persisted pending batch even with zero fresh traffic")
	}
}
