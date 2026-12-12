package hub

import (
	"context"
	"errors"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

// --- 只模拟已占用的发送通道，不建立网络连接 ---
func TestDeltaFailureRequestsBoundedConfigRepair(t *testing.T) {
	h := NewHub(nil)
	h.pushTimeout = 40 * time.Millisecond
	ac := &agentConn{nodeID: 1, writeGate: make(chan struct{}, 1), done: make(chan struct{})}
	ac.writeGate <- struct{}{}
	h.agents[1] = ac
	h.liveStates[1] = &NodeLiveState{}
	for _, success := range []bool{true, false} {
		env, err := protocol.NewEnvelope(protocol.MsgUserDeltaAck, "delta", protocol.UserDeltaAckPayload{
			UserID: 2, OK: success, Error: "write failed",
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		err = h.handleCurrentAgentFrame(ctx, ac, env)
		cancel()
		if success && err != nil {
			t.Fatalf("增量成功后不应补发: %v", err)
		}
		if !success && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("增量失败后应尝试限时补发，实际返回 %v", err)
		}
	}
	if h.liveStates[1].LastConfigError == "" {
		t.Fatal("未记录节点同步失败")
	}
}

func TestDeltaFailureCoalescesUntilMatchingAck(t *testing.T) {
	h := NewHub(nil)
	ac := &agentConn{nodeID: 1}
	h.agents[1] = ac
	st := &NodeLiveState{}
	h.liveStates[1] = st
	ack := func(id string, success bool) {
		t.Helper()
		env, err := protocol.NewEnvelope(protocol.MsgConfigAck, id, protocol.ConfigAckPayload{
			OK: success, Error: "apply failed",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.handleCurrentAgentFrame(t.Context(), ac, env); err != nil {
			t.Fatal(err)
		}
	}
	id := h.beginDeltaRepair(ac)
	if id == "" || h.beginDeltaRepair(ac) != "" {
		t.Fatal("未合并同批失败回执")
	}
	ack("older", true)
	if st.LastConfigError == "" || h.beginDeltaRepair(ac) != "" {
		t.Fatal("旧配置回执提前结束了修复")
	}
	ack(id, false)
	if st.LastConfigError != "apply failed" || ac.deltaRepairID != "" {
		t.Fatal("完整配置失败应记录错误并停止本次修复")
	}
	id = h.beginDeltaRepair(ac)
	ack(id, true)
	if id == "" || st.LastConfigError != "" || ac.deltaRepairID != "" {
		t.Fatal("补发成功后未清理同步状态")
	}
	h.beginDeltaRepair(ac)
	ac.deltaRepairUntil = time.Now().Add(-time.Second)
	if h.beginDeltaRepair(ac) == "" {
		t.Fatal("丢失回执后无法再次修复")
	}
	h.agents[1] = &agentConn{nodeID: 1}
	st.LastConfigError = ""
	ac.deltaRepairID = ""
	if h.beginDeltaRepair(ac) != "" || st.LastConfigError != "" {
		t.Fatal("旧连接不应影响新连接")
	}
}
