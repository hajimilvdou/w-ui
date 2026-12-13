package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"w-ui/internal/core"
	"w-ui/pkg/protocol"
)

// --- 旧批次、重试位和停机批次必须按序保留，重复启动不能无限扩容 ---
func TestBillingShutdownFullQueue(t *testing.T) {
	dir := queueTestDir(t)
	store := fullTrafficQueue(t, dir)
	var writer billingWriter
	older := protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "older", Seq: maxPendingBatches + 1, BatchID: "deferred", NICDeltaBytes: 90}
	if err := writer.flush(store, queueDrained, func() *protocol.TrafficReportPayload { return &older }); err != nil {
		t.Fatal(err)
	}
	tracker := core.NewTrafficTracker()
	counter := tracker.Counter(8, 3)
	counter.AddUp(100)
	calls := 0
	capture := func() *protocol.TrafficReportPayload {
		calls++
		rows, proxy, chain := tracker.SnapshotBillingDelta()
		if len(rows) != 1 || rows[0].UpBytes != 100 || rows[0].DownBytes != 40 || proxy != 140 || chain != 0 {
			t.Fatalf("停机流量明细不完整: %+v", rows)
		}
		return &protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "older", Seq: older.Seq + 1, BatchID: "final", ProxyBytes: proxy,
			UserDeltas: []protocol.UserTrafficDelta{{UserID: 8, InboundID: 3, UpBytes: rows[0].UpBytes, DownBytes: rows[0].DownBytes}}}
	}
	if err := writer.flush(store, queueDrained, capture); err != nil || calls != 0 {
		t.Fatalf("常规计费不应越过满队列: %v", err)
	}
	err := finishBilling(func() error {
		counter.AddDown(40)
		return nil
	}, func() error { return writer.flush(store, queueShutdown, capture) })
	if err != nil || calls != 1 || writer.billingRetry != nil {
		t.Fatalf("停机结算错误: %v, 次数 %d", err, calls)
	}

	store, err = NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	overflow := older
	overflow.Seq += 2
	overflow.BatchID = "overflow"
	if err := store.enqueueTrafficBatch(overflow, queueShutdown); !errors.Is(err, errTrafficQueueFull) {
		t.Fatalf("第二次停机不应覆盖尚未确认的批次: %v", err)
	}
	pending, err := store.PendingTrafficBatches()
	if err != nil || len(pending) != maxPendingBatches+1 || pending[0].BatchID != "1" || !reflect.DeepEqual(pending[len(pending)-1], older) {
		t.Fatalf("重启后队列有误: %d, %v", len(pending), err)
	}
	if err := store.AckTrafficBatch("1"); err != nil {
		t.Fatal(err)
	}
	pending, err = store.PendingTrafficBatches()
	if err != nil || len(pending) != maxPendingBatches+1 || pending[0].BatchID != "2" || !reflect.DeepEqual(pending[len(pending)-2], older) {
		t.Fatalf("回执后队列有误: %d, %v", len(pending), err)
	}
	last := pending[len(pending)-1]
	if last.BatchID != "final" || last.Seq != older.Seq+1 || last.ProxyBytes != 140 || len(last.UserDeltas) != 1 || last.UserDeltas[0].DownBytes != 40 {
		t.Fatalf("重启后停机批次有误: %+v", last)
	}
}

func TestBillingShutdownInterruptedPromotion(t *testing.T) {
	dir := queueTestDir(t)
	store := fullTrafficQueue(t, dir)
	old := protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "test", Seq: 1, BatchID: "old"}
	last := protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "test", Seq: 2, BatchID: "last"}
	if err := store.enqueueTrafficBatch(old, queueDrained); err != nil {
		t.Fatal(err)
	}
	// --- 模拟主文件已提交，但最后一批无法替换重试文件 ---
	blocker := filepath.Join(dir, deferredTrafficFileName+".tmp")
	if err := os.Mkdir(blocker, 0700); err != nil {
		t.Fatal(err)
	}
	if err := store.enqueueTrafficBatch(last, queueShutdown); err == nil {
		t.Fatal("尾批次落盘失败却返回成功")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := reopened.enqueueTrafficBatch(last, queueShutdown); err != nil {
			t.Fatal(err)
		}
	}
	conflict := last
	conflict.ProxyBytes++
	if err := reopened.enqueueTrafficBatch(conflict, queueShutdown); err == nil {
		t.Fatal("同一标识不能对应两份不同数据")
	}
	if err := reopened.AckTrafficBatch("1"); err != nil {
		t.Fatal(err)
	}
	queue, err := reopened.PendingTrafficBatches()
	if err != nil || len(queue) != maxPendingBatches+1 || !reflect.DeepEqual(queue[len(queue)-2:], []protocol.TrafficReportPayload{old, last}) {
		t.Fatalf("中断恢复造成重复或丢失: %d, %v", len(queue), err)
	}
}

func TestBillingShutdownPersistFailure(t *testing.T) {
	dir := queueTestDir(t)
	store, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, pendingTrafficFileName+".tmp")
	if err := os.Mkdir(blocker, 0700); err != nil {
		t.Fatal(err)
	}
	var writer billingWriter
	stopErr := errors.New("模拟关闭失败")
	batch := &protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "offline", Seq: 1, BatchID: "failed"}
	calls := 0
	err = finishBilling(func() error { return stopErr }, func() error {
		return writer.flush(store, queueShutdown, func() *protocol.TrafficReportPayload {
			calls++
			return batch
		})
	})
	var fileErr *os.PathError
	if !errors.Is(err, stopErr) || !errors.As(err, &fileErr) || calls != 1 || writer.billingRetry != batch {
		t.Fatalf("关闭或落盘错误丢失，或重复提取: %v, %d", err, calls)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := writer.flush(store, queueShutdown, func() *protocol.TrafficReportPayload { return nil }); err != nil {
		t.Fatal(err)
	}
	got, err := store.PendingTrafficBatches()
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], *batch) || writer.billingRetry != nil {
		t.Fatalf("重试批次不一致: %v", err)
	}
}

func TestBillingShutdownUpdateReply(t *testing.T) {
	for _, tc := range []struct {
		ok      bool
		path    string
		sendErr error
		restart bool
	}{
		{true, "local-binary", nil, true},
		{true, "local-binary", errors.New("模拟回执中断"), true},
		{false, "", nil, false},
		{true, "", nil, false},
	} {
		ctx, cancel := context.WithCancelCause(t.Context())
		res := commandResult{CmdResultPayload: protocol.CmdResultPayload{CmdID: "test", OK: tc.ok}, restartPath: tc.path}
		sent := false
		res.deliver(func(env *protocol.Envelope) error {
			var got protocol.CmdResultPayload
			if ctx.Err() != nil || env.ID != "test" || env.Type != protocol.MsgCmdResult || bytes.Contains(env.Payload, []byte("local-binary")) || json.Unmarshal(env.Payload, &got) != nil || !reflect.DeepEqual(got, res.CmdResultPayload) {
				t.Fatal("回执未完成已重启，或回执内容发生变化")
			}
			sent = true
			return tc.sendErr
		}, cancel)
		path, restart := context.Cause(ctx).(agentRestart)
		cancel(nil)
		if !sent || restart != tc.restart || string(path) != tc.path {
			t.Fatalf("更新通知错误: %v", restart)
		}
	}
}
