package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/internal/core"
	"w-ui/pkg/protocol"
)

func TestBillingQuotaPending(t *testing.T) {
	store, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	tracker := core.NewTrafficTracker()
	enforcer := core.NewPolicyEnforcer(tracker)
	user := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true, QuotaRemainingBytes: 100}
	enforcer.UpsertUser(user)
	check := func(want bool) {
		t.Helper()
		pending, err := store.pendingQuotaDeltas()
		if err != nil {
			t.Fatal(err)
		}
		if got := enforcer.ShouldFlushQuotaWithPending(pending); got != want {
			t.Fatalf("提前上报=%v，预期 %v", got, want)
		}
	}
	first := protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: "first", Seq: 1,
		UserDeltas: []protocol.UserTrafficDelta{{UserID: 1, InboundID: 1, DownBytes: 80}}}
	for range 2 {
		if err := store.EnqueueTrafficBatch(first); err != nil {
			t.Fatal(err)
		}
	}
	tracker.Counter(1, 2).AddUp(19)
	check(false)
	tracker.CounterFor(1, 2, true).AddDown(1)
	check(true)
	check(true)
	if err := store.AckTrafficBatch(first.BatchID); err != nil {
		t.Fatal(err)
	}
	check(false)
	if got := tracker.PendingUserBytes()[1]; got != 20 {
		t.Fatalf("额度预判改变了当前未结算流量，剩余 %d", got)
	}

	// --- 每批 50 字节按 0.29 各计 15，合并原始流量后再舍入会漏掉 1 字节 ---
	user.QuotaRule = &protocol.QuotaRule{Mode: "down_only", Multiplier: 1, Inbounds: map[uint]float64{1: 0.29}}
	user.QuotaRemainingBytes = 31
	enforcer.UpsertUser(user)
	first.UserDeltas[0].DownBytes = 50
	second := first
	second.Seq, second.BatchID = 2, "second"
	for _, batch := range []protocol.TrafficReportPayload{first, second} {
		if err := store.EnqueueTrafficBatch(batch); err != nil {
			t.Fatal(err)
		}
	}
	check(true)
	tracker.SnapshotBillingDelta()
	user.QuotaRemainingBytes = 25
	enforcer.UpsertUser(user)
	check(false)
	tracker.Counter(1, 2).AddUp(100)
	tracker.Counter(2, 2).AddDown(100)
	check(false)
	tracker.Counter(1, 2).AddDown(1)
	check(true)
	if err := store.AckTrafficBatch(second.BatchID); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestBillingQuotaCheckpoint(t *testing.T) {
	store, queue := checkpointQueue(t)
	for i := range queue {
		queue[i].UserDeltas = slices.Clone(queue[i].UserDeltas)
		queue[i].UserDeltas[0] = protocol.UserTrafficDelta{UserID: 1, InboundID: 1, UpBytes: queue[i].Seq}
	}
	if err := store.writePendingLocked(queue); err != nil {
		t.Fatal(err)
	}
	store = checkRestartedQueue(t, store.dataDir, queue)
	for i, batch := range queue {
		pending, err := store.pendingQuotaDeltas()
		if err != nil {
			t.Fatal(err)
		}
		if left := len(queue) - i; left >= replayWindowSize {
			if len(pending) != 0 {
				t.Fatal("窗口已满时不应额外缓存计费明细")
			}
		} else if len(pending) != left || pending[0][0].UpBytes != batch.Seq {
			t.Fatalf("已确认 %d 批，预判明细未随队首推进", i)
		}
		if err := store.AckTrafficBatch(batch.BatchID); err != nil {
			t.Fatal(err)
		}
	}
}

// --- 虚拟时钟驱动真实流量计数与回执处理，不依赖遥测、网卡或代理实例 ---
func TestBillingScheduleQuotaAfterReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		tracker := core.NewTrafficTracker()
		enforcer := core.NewPolicyEnforcer(tracker)
		enforcer.UpsertUser(protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true, QuotaRemainingBytes: 100})
		var schedule billingSchedule
		schedule.billingSec.Store(300)
		var reports []int64
		checks := 0
		go schedule.runBillingSchedule(ctx, func() bool {
			checks++
			return enforcer.ShouldFlushQuotaEarly()
		}, func() error {
			_, sent, _ := tracker.SnapshotBillingDelta()
			reports = append(reports, sent)
			return nil
		})
		advance := func(seconds int, want ...int64) {
			t.Helper()
			time.Sleep(time.Duration(seconds) * time.Second)
			synctest.Wait()
			if !slices.Equal(reports, want) {
				t.Fatalf("上报字节 %v，预期 %v", reports, want)
			}
		}
		advance(0, 0)
		tracker.Counter(1, 1).AddDown(20)
		advance(2, 0)
		schedule.monitorOnly.Store(true)
		schedule.billingOnline.Store(true)
		advance(2, 0)
		if checks != 0 {
			t.Fatal("断线或纯监控时仍扫描用户流量")
		}
		schedule.monitorOnly.Store(false)
		advance(2, 0)
		// --- 离线批次已入账，重复回执把余额更新到当前待上报量 ---
		_, disconnect := enforcer.ApplyQuotaAck(&protocol.TrafficAckPayload{
			OK: true, Duplicate: true, QuotaRemaining: map[uint]int64{1: 20},
		}, nil)
		disconnect()
		advance(2, 0, 20)
		tracker.Counter(1, 1).AddUp(20)
		schedule.billingSec.Store(11)
		advance(2, 0, 20, 20)
		// --- 奇数秒的常规期限不能被提前上报推迟，断线后仍需结算 ---
		schedule.billingOnline.Store(false)
		tracker.Counter(1, 1).AddUp(3)
		advance(1, 0, 20, 20, 3)
		advance(11, 0, 20, 20, 3, 0)
		cancel()
		advance(12, 0, 20, 20, 3, 0)
	})
}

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

// --- 用同名目录阻止临时文件写入，不修改数据目录权限 ---
func blockQueueWrites(t *testing.T, dir string, files ...string) func() {
	t.Helper()
	for _, file := range files {
		if err := os.Mkdir(filepath.Join(dir, file+".tmp"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		t.Helper()
		for _, file := range files {
			if err := os.Remove(filepath.Join(dir, file+".tmp")); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestBillingWriteFailureRestart(t *testing.T) {
	for _, mode := range []queueMode{queueDrained, queueShutdown} {
		store := twoBillingBatches(t)
		dir := store.dataDir
		want, err := store.PendingTrafficBatches()
		if err != nil {
			t.Fatal(err)
		}
		batch := protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "offline", BatchID: "third", Seq: 3,
			CapturedAtUnixMS: 1234, NICDeltaBytes: 75, ProxyBytes: 31, ChainBytes: 7,
			UserDeltas: []protocol.UserTrafficDelta{{UserID: 1, InboundID: 2, UpBytes: 38}}}
		restore := blockQueueWrites(t, dir, pendingTrafficFileName)
		var writer billingWriter
		err = writer.flush(store, mode, func() *protocol.TrafficReportPayload { return &batch })
		if writer.billingRetry != nil || (mode == queueShutdown && err != nil) {
			t.Fatalf("模式 %d 的批次没有交给磁盘重试文件: %v", mode, err)
		}
		if mode == queueDrained {
			if !errors.Is(err, errTrafficDeferred) {
				t.Fatalf("没有通知调度器重试合并: %v", err)
			}
			err = writer.flush(store, mode, func() *protocol.TrafficReportPayload {
				t.Fatal("主队列仍无法恢复时不能提取新流量")
				return nil
			})
			if err == nil {
				t.Fatal("未报告持续写入失败")
			}
		}
		restore()
		// --- 丢弃原写入器和索引，仅凭磁盘恢复，再次启动不应重复补入 ---
		want = append(want, batch)
		checkRestartedQueue(t, dir, want)
		checkRestartedQueue(t, dir, want)
	}
}

func TestBillingWriteFailureOfflineRetry(t *testing.T) {
	dir := queueTestDir(t)
	store, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	restoreQueue := blockQueueWrites(t, dir, pendingTrafficFileName)
	restoreRetry := blockQueueWrites(t, dir, deferredTrafficFileName)
	want := []protocol.TrafficReportPayload{
		{NodeID: 7, XrayBootID: "offline", Seq: 1, BatchID: "first", NICDeltaBytes: 100},
		{NodeID: 7, XrayBootID: "offline", Seq: 2, BatchID: "next", NICDeltaBytes: 51},
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var writer billingWriter
		var schedule billingSchedule
		schedule.billingSec.Store(300)
		attempts, captures := 0, 0
		go schedule.runBillingSchedule(ctx, func() bool { return false }, func() error {
			attempts++
			return writer.flush(store, queueDrained, func() *protocol.TrafficReportPayload {
				captures++
				return &want[captures-1]
			})
		})
		check := func(seconds, writes, samples int, memory bool) {
			t.Helper()
			time.Sleep(time.Duration(seconds) * time.Second)
			synctest.Wait()
			if attempts != writes || captures != samples || (writer.billingRetry != nil) != memory {
				t.Fatalf("尝试 %d 次，采集 %d 次，内存待重试=%v", attempts, captures, writer.billingRetry != nil)
			}
		}
		check(0, 1, 1, true)
		check(2, 2, 1, true)
		restoreRetry()
		// --- 退避期间不采集，重试位先恢复后即放弃内存副本 ---
		check(3, 2, 1, true)
		check(1, 3, 1, false)
		restoreQueue()
		check(8, 4, 2, false)
		check(60, 4, 2, false)
	})
	checkRestartedQueue(t, dir, want)
}

func TestBillingShutdownPersistFailure(t *testing.T) {
	dir := queueTestDir(t)
	store, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	restore := blockQueueWrites(t, dir, pendingTrafficFileName, deferredTrafficFileName)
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
	restore()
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
