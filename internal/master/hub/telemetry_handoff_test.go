package hub

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 只阻塞首个连接的历史查询，后到的连接先完成初始化。全部消息和数据库均在内存中 ---
func TestTelemetryHandoffLateRegistration(t *testing.T) {
	for _, detached := range []bool{false, true} {
		name := "active"
		if detached {
			name = "detached"
		}
		t.Run(name, func(t *testing.T) {
			h, node := metricsTestHub(t)
			waiting, resume, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var paused atomic.Bool
			if err := h.store.ReadDB().Callback().Query().Before("gorm:query").Register("test:stall_history", func(tx *gorm.DB) {
				if tx.Statement.Table == "probe_targets" && paused.CompareAndSwap(false, true) {
					close(waiting)
					<-resume
				}
			}); err != nil {
				t.Fatal(err)
			}
			older := &agentConn{nodeID: node.ID, done: make(chan struct{})}
			newer := &agentConn{nodeID: node.ID, done: make(chan struct{})}
			go func() {
				defer close(finished)
				h.registerAgent(t.Context(), older, node)
			}()
			release := sync.OnceFunc(func() {
				close(resume)
				<-finished
			})
			defer release()
			select {
			case <-waiting:
			case <-finished:
				t.Fatal("首个连接未执行测点查询")
			case <-time.After(5 * time.Second):
				t.Fatal("等待首个连接加载超时")
			}
			if !h.registerAgent(t.Context(), newer, node) {
				t.Fatal("新连接未接管节点")
			}
			h.recordTelemetry(t.Context(), newer, protocol.TelemetryPushPayload{NodeID: node.ID, AgentVersion: "current", OnlineUsers: 3})
			if detached {
				h.mu.Lock()
				h.detachAgentLocked(newer, time.Now().UTC())
				h.mu.Unlock()
			}
			release()
			st := h.liveStates[node.ID]
			if st.Online == detached || st.LastTelemetry.AgentVersion != "current" || h.isCurrentAgent(older) {
				t.Fatal("迟到的旧连接覆盖了新会话")
			}
			if !detached && (!h.isCurrentAgent(newer) || st.LastTelemetry.OnlineUsers != 3) {
				t.Fatal("新连接的实时状态被清空")
			}
			select {
			case <-older.done:
			default:
				t.Fatal("旧连接未退役")
			}
		})
	}
}

func TestTelemetryHandoffCanceled(t *testing.T) {
	h, node := metricsTestHub(t)
	seen := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if err := h.store.DB().Model(&node).Update("last_seen_at", seen).Error; err != nil {
		t.Fatal(err)
	}
	current := &agentConn{nodeID: node.ID, done: make(chan struct{})}
	if !h.registerAgent(t.Context(), current, node) {
		t.Fatal("现有连接初始化失败")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if h.registerAgent(ctx, &agentConn{nodeID: node.ID}, node) || !h.isCurrentAgent(current) {
		t.Fatal("取消的连接不应接管节点")
	}
	var after store.Node
	if err := h.store.ReadDB().First(&after, node.ID).Error; err != nil || after.LastSeenAt == nil || !after.LastSeenAt.Equal(seen) {
		t.Fatalf("最近连接时间发生倒退: %v", err)
	}
}

func TestTelemetryHandoffRetainsHistory(t *testing.T) {
	h, node := metricsTestHub(t)
	var targets []store.ProbeTarget
	if err := h.store.ReadDB().Where("enabled = ?", true).Find(&targets).Error; err != nil || len(targets) == 0 {
		t.Fatalf("测点读取失败: %v", err)
	}
	for _, target := range targets {
		if err := h.store.DB().Create(&store.NodeLatencyLog{NodeID: node.ID, TargetID: target.ID, RTTMs: 13, SampledAt: time.Now().UTC()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	h.registerAgent(t.Context(), &agentConn{nodeID: node.ID}, node)
	delete(h.liveStates[node.ID].CarrierHistory, targets[0].ID)
	var reads int
	if err := h.store.ReadDB().Callback().Query().Before("gorm:query").Register("test:missing_history", func(tx *gorm.DB) {
		if tx.Statement.Table == "node_latency_logs" {
			reads++
		}
	}); err != nil {
		t.Fatal(err)
	}
	h.registerAgent(t.Context(), &agentConn{nodeID: node.ID}, node)
	h.registerAgent(t.Context(), &agentConn{nodeID: node.ID}, node)
	if reads != 1 {
		t.Errorf("重连只需补一条缺失曲线，实际查询 %d 次", reads)
	}
	st := h.liveStates[node.ID]
	for _, target := range targets {
		if hist := st.CarrierHistory[target.ID]; len(hist) != 1 || hist[0] != 13 || len(st.CarrierHistoryTS[target.ID]) != 1 {
			t.Fatal("曲线丢失或重复")
		}
	}
}

func TestTelemetryHandoffWrongNode(t *testing.T) {
	h, _ := liveTestHub(t, 2, 1)
	ac := h.agents[1]
	frame, err := protocol.NewEnvelope(protocol.MsgTelemetryPush, "foreign", protocol.TelemetryPushPayload{NodeID: 2, NetUpBps: 500, OnlineUsers: 7})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.handleCurrentAgentFrame(t.Context(), ac, frame); err == nil {
		t.Error("未拒绝跨节点遥测")
	}
	for id, st := range h.liveStates {
		if st.LastTelemetry.NetUpBps != int64(id) || st.LastTelemetry.OnlineUsers != 1 || len(st.SpeedHistory) != 1 {
			t.Errorf("跨节点上报污染了节点 %d", id)
		}
	}
	legacy, err := protocol.NewEnvelope(protocol.MsgTelemetryPush, "legacy", protocol.TelemetryPushPayload{OnlineUsers: 5})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.handleCurrentAgentFrame(t.Context(), ac, legacy); err != nil || h.liveStates[1].LastTelemetry.OnlineUsers != 5 || h.liveStates[1].LastTelemetry.NodeID != 1 {
		t.Fatalf("遗漏编号的旧版遥测应按连接身份接收: %v", err)
	}
}
