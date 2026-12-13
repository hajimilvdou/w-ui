package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"w-ui/internal/agent/probe"
	"w-ui/internal/core/xray"
	"w-ui/pkg/protocol"
)

// --- 只推进模拟累计读数，是否结算、何时清空都由正式的采集器决定 ---
type offlineNIC struct {
	mu     sync.Mutex
	rx, tx int64
	reads  int
}

func installOfflineNIC(r *Runner) *offlineNIC {
	n := &offlineNIC{}
	r.collector = probe.NewCollectorWithNICSource(func() ([]byte, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.reads++
		return fmt.Appendf(nil, "test0: %d 0 0 0 0 0 0 0 %d 0 0 0 0 0 0 0\n", n.rx, n.tx), nil
	})
	r.collector.SetNICFilter("test0")
	return n
}

func (n *offlineNIC) add(rx, tx int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.rx += rx
	n.tx += tx
}

func TestOfflineBillingRestartAfterQueueFull(t *testing.T) {
	dir := queueTestDir(t)
	r := &Runner{engine: xray.NewEngine(), snapStore: fullTrafficQueue(t, dir), processBootID: "before"}
	nic := installOfflineNIC(r)
	nic.add(70, 30)
	r.snapshotBillingToQueue(7)
	nic.add(12, 0)
	r.snapshotBillingToQueue(7)
	if nic.reads != 2 || r.reportSeq.Load() != 1 {
		t.Fatal("队列已满时重复提取了新流量")
	}

	// --- 重新构造进程状态，只允许通过持久化文件找回原批次 ---
	store, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	r = &Runner{engine: xray.NewEngine(), snapStore: store, processBootID: "after"}
	nic = installOfflineNIC(r)
	nic.add(23, 0)
	r.snapshotBillingToQueue(7)
	if nic.reads != 1 || r.reportSeq.Load() != 0 {
		t.Error("重启后新流量抢占了旧批次的位置")
	}
	ack := func(id string) {
		t.Helper()
		env, err := protocol.NewEnvelope(protocol.MsgTrafficAck, id, protocol.TrafficAckPayload{BatchID: id, OK: true})
		if err != nil {
			t.Fatal(err)
		}
		r.handleMasterFrame(t.Context(), env, func(*protocol.Envelope) error { return nil })
	}
	ack("1")
	ack("1")
	pending, err := store.PendingTrafficBatches()
	if err != nil || len(pending) != maxPendingBatches || pending[0].BatchID != "2" {
		t.Fatalf("恢复后队列异常: %d, %v", len(pending), err)
	}
	last := pending[len(pending)-1]
	if last.XrayBootID != "before" || last.Seq != 1 || last.NICDeltaBytes != 100 || last.NICRxDeltaBytes != 70 || last.NICTxDeltaBytes != 30 {
		t.Fatal("重启前的待重试批次没有按原始数据恢复")
	}
	ack("2")
	r.snapshotBillingToQueue(7)
	pending, err = store.PendingTrafficBatches()
	if err != nil || len(pending) != maxPendingBatches {
		t.Fatalf("新批次未正常入队: %v", err)
	}
	tail := pending[len(pending)-1]
	if tail.XrayBootID != "after" || tail.Seq != 1 || tail.NICDeltaBytes != 23 || pending[len(pending)-2].BatchID != last.BatchID {
		t.Fatal("重启后批次顺序或累计流量错误")
	}
}

func TestBillingRetryOnPersistErrorAndAckOKGuard(t *testing.T) {
	dir := queueTestDir(t)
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
	nic := installOfflineNIC(r)
	nic.add(1024, 3072)

	r.snapshotBillingToQueue(42)
	if r.billingRetry == nil {
		t.Fatal("expected failed EnqueueTrafficBatch to preserve batch in billingRetry")
	}
	firstBatchID := r.billingRetry.BatchID
	firstSeq := r.billingRetry.Seq
	if r.billingRetry.NICDeltaBytes != 4096 || r.billingRetry.NICRxDeltaBytes != 1024 || r.billingRetry.NICTxDeltaBytes != 3072 {
		t.Fatalf("unexpected NIC values in retry slot: %+v", r.billingRetry)
	}

	// Accumulate fresh traffic while first batch is still pending retry; it must stay in counters until retry succeeds.
	nic.add(512, 1536)
	r.snapshotBillingToQueue(42)
	if r.billingRetry == nil || r.billingRetry.BatchID != firstBatchID || r.billingRetry.Seq != firstSeq {
		t.Fatalf("expected retry slot unchanged while disk still failing")
	}
	if nic.reads != 2 {
		t.Fatal("持久化重试失败时不应再提取新流量")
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
	if pending[1].NICDeltaBytes != 2048 || pending[1].NICRxDeltaBytes != 512 || pending[1].NICTxDeltaBytes != 1536 {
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

	// 4. replayBilling must immediately flush already-persisted pending batches even when fresh traffic delta is 0.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sentCh := make(chan protocol.TrafficReportPayload, 4)
	go replayBilling(ctx, r.snapStore, r.trafficReady, func(env *protocol.Envelope) error {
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
		t.Fatal("expected replayBilling to flush persisted pending batch even with zero fresh traffic")
	}
}

func TestOfflineBillingQueueFullConcurrentNICAndDuplicateAckNoRewrite(t *testing.T) {
	dir := queueTestDir(t)
	r, err := NewRunner(RunnerConfig{
		DataDir:      dir,
		MasterWSURL:  "ws://127.0.0.1:1/ws/agent",
		TelemetrySec: 1,
		BillingSec:   10,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	r.nodeID = 7

	// 1. Concurrent NIC sampling and billing snapshot must always produce NICDeltaBytes == Rx + Tx.
	nic := installOfflineNIC(r)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			nic.add(100, 250)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			r.snapshotBillingToQueue(7)
		}
	}()
	wg.Wait()
	r.snapshotBillingToQueue(7)

	batches, err := r.snapStore.PendingTrafficBatches()
	if err != nil {
		t.Fatalf("PendingTrafficBatches: %v", err)
	}
	var sumRx, sumTx, sumTotal int64
	for _, b := range batches {
		if b.NICDeltaBytes != b.NICRxDeltaBytes+b.NICTxDeltaBytes {
			t.Fatalf("inconsistent NIC totals in batch %s: total=%d rx=%d tx=%d", b.BatchID, b.NICDeltaBytes, b.NICRxDeltaBytes, b.NICTxDeltaBytes)
		}
		sumRx += b.NICRxDeltaBytes
		sumTx += b.NICTxDeltaBytes
		sumTotal += b.NICDeltaBytes
	}
	if sumRx != 4000 || sumTx != 10000 || sumTotal != 14000 {
		t.Fatalf("expected rx=4000 tx=10000 total=14000, got rx=%d tx=%d total=%d", sumRx, sumTx, sumTotal)
	}

	// 2. O02: Duplicate ACK on a missing/already-acked batch must skip rewriting pending_traffic.json.
	pendingPath := filepath.Join(dir, pendingTrafficFileName)
	firstID := batches[0].BatchID
	if err := r.snapStore.AckTrafficBatch(firstID); err != nil {
		t.Fatalf("first AckTrafficBatch: %v", err)
	}
	oldMod := time.Now().Add(-5 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(pendingPath, oldMod, oldMod); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	if err := r.snapStore.AckTrafficBatch(firstID); err != nil {
		t.Fatalf("duplicate AckTrafficBatch: %v", err)
	}
	stAfter, err := os.Stat(pendingPath)
	if err != nil {
		t.Fatalf("Stat pending_traffic.json: %v", err)
	}
	if !stAfter.ModTime().Equal(oldMod) {
		t.Fatalf("duplicate AckTrafficBatch rewrote pending_traffic.json: got modtime %v want %v", stAfter.ModTime(), oldMod)
	}

	// 3. R02: Queue full must return errTrafficQueueFull and preserve the oldest un-ACKed batch.
	snap2, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatalf("NewSnapshotStore: %v", err)
	}
	for i := 0; i < maxPendingBatches; i++ {
		if err := snap2.EnqueueTrafficBatch(protocol.TrafficReportPayload{
			NodeID:  7,
			Seq:     int64(i + 1),
			BatchID: "batch-" + string(rune('a'+(i%26))) + "-" + time.Duration(i).String(),
		}); err != nil {
			t.Fatalf("enqueue #%d failed: %v", i, err)
		}
	}
	beforeFull, _ := snap2.PendingTrafficBatches()
	oldestID := beforeFull[0].BatchID
	err = snap2.EnqueueTrafficBatch(protocol.TrafficReportPayload{NodeID: 7, Seq: 999, BatchID: "overflow"})
	if !errors.Is(err, errTrafficQueueFull) {
		t.Fatalf("expected errTrafficQueueFull, got %v", err)
	}
	afterFull, _ := snap2.PendingTrafficBatches()
	if len(afterFull) != maxPendingBatches || afterFull[0].BatchID != oldestID {
		t.Fatalf("expected oldest batch %q preserved when queue full, got len=%d first=%q", oldestID, len(afterFull), afterFull[0].BatchID)
	}
}

func TestPerformAgentSelfUpdateRequiresValidSHA256(t *testing.T) {
	if _, _, err := performAgentSelfUpdate(context.Background(), "https://127.0.0.1:1/w-ui-agent", ""); err == nil {
		t.Fatal("expected empty SHA-256 to be rejected before downloading")
	}
	if _, _, err := performAgentSelfUpdate(context.Background(), "https://127.0.0.1:1/w-ui-agent", "not-a-valid-sha"); err == nil {
		t.Fatal("expected malformed SHA-256 to be rejected before downloading")
	}
}
