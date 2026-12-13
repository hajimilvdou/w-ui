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
		got, err := s.config.Accept(part)
		if err == nil {
			check(got == nil)
		}
		return err
	})
	if err != nil || s.config.Pending() {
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
