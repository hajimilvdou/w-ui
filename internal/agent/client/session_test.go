package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/pkg/protocol"
)

func TestControlSessionConfigReadDeadline(t *testing.T) {
	s := newControlSession(t.Context(), nil)
	defer s.stop()
	check := func(pending bool) {
		t.Helper()
		ctx, cancel := s.readContext()
		defer cancel()
		if _, ok := ctx.Deadline(); ok != pending {
			t.Fatalf("配置等待时限不符 %v", pending)
		}
	}
	check(false)
	env := &protocol.Envelope{ID: "offline", Type: protocol.MsgConfigSync, Payload: make([]byte, protocol.ControlMessageLimit+1)}
	err := env.WriteFrames(true, func(part *protocol.Envelope) error {
		got, err := s.incoming.Accept(part)
		if err == nil {
			check(got == nil)
		}
		return err
	})
	if err != nil || s.incoming.Pending() {
		t.Fatalf("分段传输未结束 %v", err)
	}
}

func TestControlSessionConfigFailureAck(t *testing.T) {
	var replies []*protocol.Envelope
	s := newControlSession(t.Context(), func(_ context.Context, frame *protocol.Envelope) error {
		replies = append(replies, frame)
		return nil
	})
	defer s.stop()
	bad := &protocol.Envelope{Type: protocol.MsgConfigPart, ID: "offline", Payload: json.RawMessage("{}")}
	if s.receive(bad) != nil || len(replies) != 1 || replies[0].Type != protocol.MsgConfigAck || replies[0].ID != bad.ID {
		t.Fatal("无效配置段未返回对应失败回执")
	}
	var ack protocol.ConfigAckPayload
	if err := json.Unmarshal(replies[0].Payload, &ack); err != nil || ack.OK || ack.Error == "" {
		t.Fatal("分段错误未传给主控")
	}
	next := &protocol.Envelope{Type: protocol.MsgConfigSync, ID: "next"}
	if s.receive(next) != next || len(replies) != 1 {
		t.Fatal("前一条配置异常影响新配置")
	}
}

func TestControlSessionLiveParts(t *testing.T) {
	var assembled protocol.MessageAssembler
	parts, delivered := 0, 0
	s := newControlSession(t.Context(), func(_ context.Context, frame *protocol.Envelope) error {
		if frame.Type != protocol.MsgTelemetryPart {
			t.Fatal("发送了超限的普通遥测消息")
		}
		parts++
		full, err := assembled.Accept(frame)
		if full != nil {
			if full.Type != protocol.MsgTelemetryPush {
				t.Fatal("遥测误入其他消息通道")
			}
			delivered++
		}
		return err
	})
	defer s.stop()
	// --- 遥测能力与计费分段能力独立协商 ---
	s.liveSpeeds = true
	env := &protocol.Envelope{Type: protocol.MsgTelemetryPush, ID: "offline", Payload: make([]byte, protocol.ControlMessageLimit+1)}
	if err := s.send(env); err != nil || parts < 2 || delivered != 1 || assembled.Pending() {
		t.Fatalf("遥测分段发送异常 %v", err)
	}
}

func TestControlSessionTrafficReplay(t *testing.T) {
	store, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	first := protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: "large", Seq: 1, UserDeltas: make([]protocol.UserTrafficDelta, 75000)}
	for i := range first.UserDeltas {
		first.UserDeltas[i] = protocol.UserTrafficDelta{UserID: uint(i + 1), InboundID: 1, UpBytes: 2}
	}
	for _, batch := range []protocol.TrafficReportPayload{first, {NodeID: 1, XrayBootID: "offline", BatchID: "next", Seq: 2}} {
		if err := store.EnqueueTrafficBatch(batch); err != nil {
			t.Fatal(err)
		}
	}
	// --- 旧主控不能收分段时，不跳过大批次，不中断其他控制消息 ---
	writes := 0
	legacy := newControlSession(t.Context(), func(context.Context, *protocol.Envelope) error {
		writes++
		return nil
	})
	defer legacy.stop()
	new(replayWindow).flushPendingTraffic(legacy.ctx, store, legacy.send)
	if writes != 0 || legacy.ctx.Err() != nil {
		t.Fatal("未协商时发送了超限批次、跳过队首或取消了会话")
	}
	// --- 第二段写入失败，重连后必须从同一批次的首段重放 ---
	failure := errors.New("模拟计费写入中断")
	broken := newControlSession(t.Context(), func(_ context.Context, frame *protocol.Envelope) error {
		writes++
		if frame.Type != protocol.MsgTrafficReportPart || frame.ID != first.BatchID {
			t.Fatal("未完成首批时写入了其他批次")
		}
		if writes == 2 {
			return failure
		}
		return nil
	})
	defer broken.stop()
	broken.trafficParts = true
	new(replayWindow).flushPendingTraffic(broken.ctx, store, broken.send)
	if writes != 2 || !errors.Is(context.Cause(broken.ctx), failure) {
		t.Fatal("分段写入失败后未立即停止")
	}
	var assembler protocol.MessageAssembler
	var delivered []string
	retry := newControlSession(t.Context(), func(_ context.Context, frame *protocol.Envelope) error {
		full, err := assembler.Accept(frame)
		if err != nil || full == nil {
			return err
		}
		delivered = append(delivered, full.ID)
		return nil
	})
	defer retry.stop()
	retry.trafficParts = true
	var window replayWindow
	window.flushPendingTraffic(retry.ctx, store, retry.send)
	pending, err := store.PendingTrafficBatches()
	if err != nil || !slices.Equal(delivered, []string{"large"}) || len(pending) != 2 || pending[0].Seq != 1 || pending[1].Seq != 2 {
		t.Fatalf("重放顺序错误或回执前提前清理 %v %v", delivered, err)
	}
	if err := store.AckTrafficBatch(first.BatchID); err != nil {
		t.Fatal(err)
	}
	window.flushPendingTraffic(retry.ctx, store, retry.send)
	if !slices.Equal(delivered, []string{"large", "next"}) {
		t.Fatalf("分段批次确认后未继续重放: %v", delivered)
	}
}

func TestControlSessionTrafficAckInterrupted(t *testing.T) {
	s := newControlSession(t.Context(), nil)
	defer s.stop()
	s.trafficParts = true
	ack := &protocol.Envelope{Type: protocol.MsgTrafficAck, ID: "offline", Payload: make([]byte, protocol.ControlMessageLimit+1)}
	stop := errors.New("模拟只收到第一段")
	err := ack.WriteFrames(true, func(frame *protocol.Envelope) error {
		if s.receive(frame) != nil || !s.incoming.Pending() {
			t.Fatal("不完整的回执进入余额更新流程")
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if s.receive(&protocol.Envelope{Type: protocol.MsgTrafficAck, ID: "next"}) != nil || s.ctx.Err() == nil || s.incoming.Pending() {
		t.Fatal("回执被中断后未清理缓存并停止会话")
	}
}

func TestPendingAfterSendPreservesNewerSamples(t *testing.T) {
	sent := []protocol.CarrierSample{{TargetID: 1}, {TargetID: 2, RTTMs: 12}}
	pending := []protocol.CarrierSample{{TargetID: 1}, {TargetID: 2, RTTMs: 15}, {TargetID: 3}}
	want := slices.Clone(pending[1:])
	if got := pendingAfterSend(pending, sent); !slices.Equal(got, want) {
		t.Fatalf("写入期间的新样本被清空: %v", got)
	}
	if got := pendingAfterSend(sent, sent); len(got) != 0 {
		t.Fatalf("成功发送的旧样本未清空: %v", got)
	}
}

func TestControlSessionStopsWorkersOnWriteFailure(t *testing.T) {
	failure := errors.New("write failed")
	writes := 0
	s := newControlSession(t.Context(), func(ctx context.Context, env *protocol.Envelope) error {
		writes++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("写入没有超时限制")
		}
		return failure
	})
	exited := false
	s.workers.Go(func() {
		<-s.ctx.Done()
		exited = true
	})
	for range 2 {
		if err := s.send(&protocol.Envelope{}); !errors.Is(err, failure) {
			t.Fatalf("丢失第一次写入错误: %v", err)
		}
	}
	s.stop()
	if !exited || writes != 1 || !errors.Is(context.Cause(s.ctx), failure) || t.Context().Err() != nil {
		t.Fatalf("会话退出异常: 已退出=%v，写入次数=%d", exited, writes)
	}
}

// --- 主控暂未确认，反复触发紧急计费也不应整队重发 ---
func TestReplayBillingSlowMaster(t *testing.T) {
	store := fullTrafficQueue(t, queueTestDir(t))
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ready := make(chan struct{}, 1)
		var sent []string
		go replayBilling(ctx, store, ready, func(env *protocol.Envelope) error {
			sent = append(sent, env.ID)
			return nil
		})
		synctest.Wait()
		initial := len(sent)
		for range 3 {
			time.Sleep(2 * time.Second)
			ready <- struct{}{}
			synctest.Wait()
		}
		if !slices.Equal(sent, []string{"1", "2", "3", "4"}) {
			t.Fatalf("未收到回执，初次发送 %d 批，三次通知后共发送 %d 批", initial, len(sent))
		}
		// --- 余下时间没有新流量和回执，重试仍须按首次发送时刻触发 ---
		time.Sleep(replayRetryDelay - 6*time.Second)
		synctest.Wait()
		if !slices.Equal(sent, []string{"1", "2", "3", "4", "1"}) {
			t.Fatalf("等待超时只能重试队首: %v", sent)
		}
		// --- 乱序确认第二批，先补入第五批；随后两次确认应继续推进 ---
		for _, id := range []string{"2", "1", "3"} {
			if err := store.ackTrafficBatch(id, ready); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		if !slices.Equal(sent, []string{"1", "2", "3", "4", "1", "5", "6", "7"}) {
			t.Fatalf("乱序回执导致漏发或重复: %v", sent)
		}
		cancel()
		synctest.Wait()
		// --- 未确认批次仍在磁盘，重连无需等旧会话超时 ---
		var replayed []string
		new(replayWindow).flushPendingTraffic(t.Context(), store, func(env *protocol.Envelope) error {
			replayed = append(replayed, env.ID)
			return nil
		})
		if !slices.Equal(replayed, []string{"4", "5", "6", "7"}) {
			t.Fatalf("重连时的未确认队列异常: %v", replayed)
		}
	})
}

// --- 满队列、重试位和停机预留位一起恢复。仅靠回执唤醒，不能依赖新的计费定时器 ---
func TestReplayBillingDrainFullQueue(t *testing.T) {
	dir := queueTestDir(t)
	store := fullTrafficQueue(t, dir)
	for i, mode := range []queueMode{queueDrained, queueShutdown} {
		n := maxPendingBatches + i + 1
		batch := protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "older", Seq: int64(n), BatchID: strconv.Itoa(n)}
		if err := store.enqueueTrafficBatch(batch, mode); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ready := make(chan struct{}, 1)
	sent := 0
	replayBilling(ctx, store, ready, func(env *protocol.Envelope) error {
		sent++
		if env.ID != strconv.Itoa(sent) {
			t.Fatalf("第 %d 批实际收到 %s", sent, env.ID)
		}
		if err := store.ackTrafficBatch(env.ID, ready); err != nil {
			t.Fatal(err)
		}
		if sent == maxPendingBatches+2 {
			cancel()
		}
		return nil
	})
	if sent != maxPendingBatches+2 {
		t.Fatalf("仅发送 %d 批", sent)
	}
	checkRestartedQueue(t, dir, []protocol.TrafficReportPayload{})
}

func TestReplayBillingAckProgress(t *testing.T) {
	store, _ := checkpointQueue(t)
	ready := make(chan struct{}, 1)
	blocker := filepath.Join(store.dataDir, trafficAckFileName+".tmp")
	if err := os.Mkdir(blocker, 0700); err != nil {
		t.Fatal(err)
	}
	if err := store.ackTrafficBatch("1", ready); err == nil || len(ready) != 0 {
		t.Fatal("确认进度写入失败却释放了位置")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1", "2", "3"} {
		if err := store.ackTrafficBatch(id, ready); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-ready:
	default:
		t.Fatal("确认成功没有唤醒重放任务")
	}
	if err := store.ackTrafficBatch("2", ready); err != nil || len(ready) != 0 {
		t.Fatalf("重复回执错误触发重放: %v", err)
	}
}

func TestReplayBillingByteBudget(t *testing.T) {
	const limit = protocol.ControlMessageLimit
	for _, tc := range []struct {
		sizes     []int
		want      int
		canAppend bool
	}{
		{nil, 0, true},
		{[]int{1, 2, 3}, 3, true},
		{[]int{1, 2, 3, 4, 5}, 4, false},
		{[]int{limit - 1, 1}, 2, false},
		{[]int{limit - 1, 1, 1}, 2, false},
		{[]int{1, limit}, 1, false},
		{[]int{limit + 1}, 1, false},
		{[]int{limit + 1, 1}, 1, false},
	} {
		queue := make([]trafficRecord, len(tc.sizes))
		for i, n := range tc.sizes {
			queue[i].size = n
		}
		if got, room := replayPrefix(queue); len(got) != tc.want || room != tc.canAppend {
			t.Errorf("载荷 %v 应发 %d 批，可追加=%v，实际 %d 批，可追加=%v", tc.sizes, tc.want, tc.canAppend, len(got), room)
		}
	}
}

func TestReplayBillingReconnectCoalescesPendingSignal(t *testing.T) {
	store, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: "first", Seq: 1}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ready := make(chan struct{}, 1)
		ready <- struct{}{}
		var sent []string
		go replayBilling(ctx, store, ready, func(env *protocol.Envelope) error {
			sent = append(sent, env.ID)
			return nil
		})
		synctest.Wait()
		if !slices.Equal(sent, []string{"first"}) {
			t.Errorf("离线积压通知导致重复重放: %v", sent)
		}
		// --- 计费通知与回执超时重合也只能重试一次 ---
		time.Sleep(replayRetryDelay)
		ready <- struct{}{}
		synctest.Wait()
		if !slices.Equal(sent, []string{"first", "first"}) {
			t.Errorf("未正常重试未确认批次: %v", sent)
		}
	})
}

func twoBillingBatches(t *testing.T) *SnapshotStore {
	t.Helper()
	store, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"first", "second"} {
		if err := store.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: id, Seq: int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

// --- 首次读盘和回执超时后的读盘都可能失败，恢复不能依赖新的计费通知 ---
func TestReplayBillingReadRetry(t *testing.T) {
	for _, firstRead := range []bool{true, false} {
		name := "等待回执"
		if firstRead {
			name = "首次读取"
		}
		t.Run(name, func(t *testing.T) {
			store := twoBillingBatches(t)
			blocker := filepath.Join(store.dataDir, deferredTrafficFileName)
			block := func() {
				t.Helper()
				if err := os.Mkdir(blocker, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if firstRead {
				block()
			}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var sent []string
				go replayBilling(ctx, store, nil, func(env *protocol.Envelope) error {
					sent = append(sent, env.ID)
					return nil
				})
				synctest.Wait()
				var want []string
				if !firstRead {
					want = []string{"first", "second"}
					block()
					time.Sleep(replayRetryDelay)
					synctest.Wait()
				}
				if err := os.Remove(blocker); err != nil {
					t.Fatal(err)
				}
				time.Sleep(replayRetryDelay - time.Second)
				synctest.Wait()
				if !slices.Equal(sent, want) {
					t.Fatalf("读盘失败时跳过队首或提前发送 %v", sent)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				want = append(want, "first")
				if firstRead {
					want = append(want, "second")
				}
				if !slices.Equal(sent, want) {
					t.Fatalf("读盘恢复后重放 %v，期望 %v", sent, want)
				}
			})
		})
	}
}

// --- 模拟索引读取成功后首批内容暂时无法核对，后续批次不能抢先发送 ---
func TestReplayBillingPayloadRetry(t *testing.T) {
	store := twoBillingBatches(t)
	index, err := store.replayIndex()
	if err != nil {
		t.Fatal(err)
	}
	stale := slices.Clone(index)
	stale[0].digest[0] ^= 1
	synctest.Test(t, func(t *testing.T) {
		var window replayWindow
		var sent []string
		send := func(env *protocol.Envelope) error {
			sent = append(sent, env.ID)
			return nil
		}
		deadline := time.Now().Add(replayRetryDelay)
		window.sendPending(t.Context(), store, stale, send)
		time.Sleep(time.Second)
		window.sendPending(t.Context(), store, stale, send)
		if window.retryAt != deadline || len(sent) != 0 {
			t.Fatal("读盘重试被其他通知推迟，或错误跳过队首")
		}
		time.Sleep(time.Until(deadline))
		window.flushPendingTraffic(t.Context(), store, send)
		if !slices.Equal(sent, []string{"first", "second"}) || window.retryAt != time.Now().Add(replayRetryDelay) {
			t.Fatal("恢复后应顺序重放并重新等待回执")
		}
		window.sendPending(t.Context(), store, nil, send)
		if !window.retryAt.IsZero() {
			t.Fatal("清空队列后不应继续重试")
		}
	})
}

func TestReplayBillingSilentRetry(t *testing.T) {
	store := twoBillingBatches(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ready := make(chan struct{}, 1)
		var sent []string
		go replayBilling(ctx, store, ready, func(env *protocol.Envelope) error {
			sent = append(sent, env.ID)
			return nil
		})
		check := func(want ...string) {
			t.Helper()
			synctest.Wait()
			if !slices.Equal(sent, want) {
				t.Fatalf("重放顺序 %v，预期 %v", sent, want)
			}
		}
		ack := func(id string) {
			t.Helper()
			if err := store.ackTrafficBatch(id, ready); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		check("first", "second")
		// --- 临近超时收到队首回执，第二批应从接替队首时重新等待 ---
		time.Sleep(replayRetryDelay - time.Second)
		ack("first")
		time.Sleep(time.Second)
		check("first", "second")
		time.Sleep(replayRetryDelay - time.Second)
		check("first", "second", "second")
		time.Sleep(replayRetryDelay)
		check("first", "second", "second", "second")
		ack("second")
		time.Sleep(3 * replayRetryDelay)
		check("first", "second", "second", "second")
	})
}

func TestReplayBillingIndexMovesDuringSend(t *testing.T) {
	store, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	appendBatch := func(id string, seq int64) {
		t.Helper()
		if err := store.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: id, Seq: seq}); err != nil {
			t.Fatal(err)
		}
	}
	appendBatch("first", 1)
	appendBatch("second", 2)
	appendBatch("third", 3)
	var sent []string
	new(replayWindow).flushPendingTraffic(t.Context(), store, func(env *protocol.Envelope) error {
		var batch protocol.TrafficReportPayload
		if err := json.Unmarshal(env.Payload, &batch); err != nil || batch.BatchID != env.ID {
			t.Fatalf("批次与信封不一致: %v", err)
		}
		sent = append(sent, env.ID)
		if env.ID == "first" {
			// --- 乱序回执使第三批连续前移，新入队的第四批留给下轮 ---
			for _, id := range []string{"second", "first"} {
				if err := store.AckTrafficBatch(id); err != nil {
					t.Fatal(err)
				}
			}
			appendBatch("fourth", 4)
		}
		return nil
	})
	if !slices.Equal(sent, []string{"first", "third"}) {
		t.Fatalf("重放顺序错误: %v", sent)
	}
	reopened, err := NewSnapshotStore(store.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.PendingTrafficBatches()
	if err != nil || len(got) != 2 || got[0].BatchID != "third" || got[1].BatchID != "fourth" {
		t.Fatalf("重启后批次错误: %+v, %v", got, err)
	}
}

func TestReplayBillingIndexLegacyQueue(t *testing.T) {
	store, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.dataDir, pendingTrafficFileName)
	data := []byte(`[ {"batch_id":"one","seq":1},
		{ "batch_id":"two", "seq":2, "extra":true, "proxy_bytes":42 } ]`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.AckTrafficBatch("one"); err != nil {
		t.Fatal(err)
	}
	sent := 0
	new(replayWindow).flushPendingTraffic(t.Context(), store, func(env *protocol.Envelope) error {
		sent++
		var batch protocol.TrafficReportPayload
		if err := json.Unmarshal(env.Payload, &batch); err != nil || batch.BatchID != "two" ||
			batch.ProxyBytes != 42 || bytes.Contains(env.Payload, []byte("extra")) {
			t.Fatalf("旧批次编码不符合协议: %v", err)
		}
		return nil
	})
	if sent != 1 {
		t.Fatalf("重放了 %d 批", sent)
	}
}

// --- 每批 1000 条明细。初始化和首次读取不计入稳态耗时 ---
func BenchmarkTrafficQueue(b *testing.B) {
	for _, op := range []string{"duplicate", "rotate", "first", "replay", "drain", "append"} {
		b.Run(op, func(b *testing.B) {
			s, err := NewSnapshotStore(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			rows := make([]protocol.UserTrafficDelta, 1000)
			for i := range rows {
				rows[i] = protocol.UserTrafficDelta{UserID: uint(i + 1), InboundID: 1, UpBytes: 21, DownBytes: 34}
			}
			batch := func(i int) protocol.TrafficReportPayload {
				return protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: strconv.Itoa(i), Seq: int64(i), UserDeltas: rows}
			}
			size := 32
			if op == "append" {
				size = 128
			}
			queue := make([]protocol.TrafficReportPayload, size)
			for i := range queue {
				queue[i] = batch(i + 1)
			}
			prepare := func() {
				b.Helper()
				if err := s.writePendingLocked(queue); err != nil {
					b.Fatal(err)
				}
				if err := s.AckTrafficBatch("absent"); err != nil {
					b.Fatal(err)
				}
			}
			prepare()
			n := 0
			var written int64
			b.ReportAllocs()
			for b.Loop() {
				n++
				switch op {
				case "append":
					if len(s.queue.records) == maxPendingBatches {
						b.StopTimer()
						prepare()
						b.StartTimer()
					}
					if err := s.EnqueueTrafficBatch(batch(n + len(queue))); err != nil {
						b.Fatal(err)
					}
					written += s.queue.info.Size()
				case "drain":
					if n > 1 {
						b.StopTimer()
						prepare()
						b.StartTimer()
					}
					for _, report := range queue {
						if err := s.AckTrafficBatch(report.BatchID); err != nil {
							b.Fatal(err)
						}
						// --- 统计每次原子替换的文件长度，不含文件系统元数据 ---
						info, err := os.Stat(filepath.Join(s.dataDir, trafficAckFileName))
						if errors.Is(err, os.ErrNotExist) {
							info = s.queue.info
						} else if err != nil {
							b.Fatal(err)
						}
						written += info.Size()
					}
					if len(s.queue.records) != 0 {
						b.Fatal("仍有未确认批次")
					}
				case "duplicate":
					if err := s.AckTrafficBatch("absent"); err != nil {
						b.Fatal(err)
					}
				case "rotate":
					if err := s.AckTrafficBatch(strconv.Itoa(n)); err != nil {
						b.Fatal(err)
					}
					if err := s.EnqueueTrafficBatch(batch(n + len(queue))); err != nil {
						b.Fatal(err)
					}
				default:
					sent := 0
					ctx, cancel := context.WithCancel(b.Context())
					index, err := s.replayIndex()
					if err != nil {
						b.Fatal(err)
					}
					var window replayWindow
					for chunk := range slices.Chunk(index, replayWindowSize) {
						window.sendPending(ctx, s, chunk, func(env *protocol.Envelope) error {
							sent++
							if op == "first" {
								cancel()
							}
							return nil
						})
						if ctx.Err() != nil {
							break
						}
					}
					cancel()
					if (op == "first" && sent != 1) || (op == "replay" && sent != len(queue)) {
						b.Fatal(sent)
					}
				}
			}
			if op == "drain" {
				b.ReportMetric(float64(written)/float64(n), "file-B/op")
			} else if op == "append" {
				b.ReportMetric(float64(written)/float64(n), "queue-B/op")
			}
		})
	}
}

func TestReplayBillingStopsBetweenBatches(t *testing.T) {
	store := twoBillingBatches(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var sent []string
	replayBilling(ctx, store, nil, func(env *protocol.Envelope) error {
		sent = append(sent, env.ID)
		cancel()
		return nil
	})
	pending, err := store.PendingTrafficBatches()
	if !slices.Equal(sent, []string{"first"}) || err != nil || len(pending) != 2 {
		t.Fatalf("取消后重放状态异常: 发送=%v，待确认=%d，错误=%v", sent, len(pending), err)
	}
}
