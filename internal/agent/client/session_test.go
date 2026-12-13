package client

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"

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
	store, err := NewSnapshotStore(t.TempDir())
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
	flushPendingTraffic(legacy.ctx, store, legacy.send)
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
	flushPendingTraffic(broken.ctx, store, broken.send)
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
	flushPendingTraffic(retry.ctx, store, retry.send)
	pending, err := store.PendingTrafficBatches()
	if err != nil || !slices.Equal(delivered, []string{"large", "next"}) || len(pending) != 2 || pending[0].Seq != 1 || pending[1].Seq != 2 {
		t.Fatalf("重放顺序错误或回执前提前清理 %v %v", delivered, err)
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

func TestReplayBillingReconnectCoalescesPendingSignal(t *testing.T) {
	store, err := NewSnapshotStore(t.TempDir())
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
		// --- 同一批未收到确认时，下一次周期仍应重试 ---
		ready <- struct{}{}
		synctest.Wait()
		if !slices.Equal(sent, []string{"first", "first"}) {
			t.Errorf("未正常重试未确认批次: %v", sent)
		}
	})
}

func TestReplayBillingStopsBetweenBatches(t *testing.T) {
	store, err := NewSnapshotStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"first", "second"} {
		if err := store.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: id, Seq: int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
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
