package hub

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestOfflinePortHopConfig(t *testing.T) {
	h := NewHub(nil)
	ac := &agentConn{nodeID: 1}
	st := &NodeLiveState{Online: true}
	h.agents[1], h.liveStates[1] = ac, st
	cfg := &protocol.ConfigSyncPayload{NodeID: 1, Inbounds: []protocol.InboundRuntimeSpec{
		{Tag: "legacy", Protocol: "hysteria2", ListenPort: 8443, PortHopRange: "9-1"},
	}}
	frame, err := h.configFrame(ac, "bad", cfg)
	if frame != nil || !errors.Is(err, protocol.ErrPortHopRange) || st.LastConfigError == "" || ac.latestConfigID != "bad" {
		t.Fatalf("未拦截或记录旧配置错误: %v", err)
	}
	cfg.Inbounds[0].PortHopRange = "20000-20010"
	cfg.Inbounds = append(cfg.Inbounds, protocol.InboundRuntimeSpec{Tag: "other", Protocol: "hysteria2", ListenPort: 20010})
	frame, err = h.configFrame(ac, "conflict", cfg)
	if frame != nil || !errors.Is(err, protocol.ErrPortHopConflict) || st.LastConfigError != err.Error() || ac.latestConfigID != "conflict" {
		t.Fatalf("主控未拦截监听端口冲突: %v", err)
	}
	cfg.Inbounds[0].PortHopRange = ""
	if frame, err := h.configFrame(ac, "fixed", cfg); err != nil || frame == nil || frame.ID != "fixed" {
		t.Fatalf("未恢复配置下发: %v", err)
	}
}

func TestOfflineCustomTCPConfig(t *testing.T) {
	h := NewHub(nil)
	ac := &agentConn{nodeID: 1}
	st := &NodeLiveState{Online: true}
	h.agents[1], h.liveStates[1] = ac, st
	cfg := &protocol.ConfigSyncPayload{NodeID: 1, Inbounds: []protocol.InboundRuntimeSpec{{Tag: "public", Protocol: "http", ListenPort: 15001}},
		BrutalConfig: &protocol.NodeBrutalConfig{CustomPorts: []protocol.CustomBrutalPort{
			{Enabled: true, ListenPort: 15001, TargetAddr: "service.invalid:443"},
		}},
	}
	frame, err := h.configFrame(ac, "conflict", cfg)
	if frame != nil || !errors.Is(err, protocol.ErrCustomTCPConflict) || st.LastConfigError != err.Error() {
		t.Fatalf("主控未拦截 TCP 冲突: %v", err)
	}
	cfg.Inbounds[0].Protocol = "hysteria2"
	port := &cfg.BrutalConfig.CustomPorts[0]
	port.TargetAddr = "localhost:15001"
	if frame, err := h.configFrame(ac, "cycle", cfg); frame != nil || !errors.Is(err, protocol.ErrCustomTCPConflict) || st.LastConfigError != err.Error() {
		t.Fatalf("主控未拦截本机转发循环: %v", err)
	}
	port.TargetAddr = "service.invalid:15001"
	if frame, err := h.configFrame(ac, "fixed", cfg); err != nil || frame == nil {
		t.Fatalf("修复后仍无法下发: %v", err)
	}
}

func TestOfflineLargeConfigRecovery(t *testing.T) {
	// --- 300 个各自不同的授权列表，不能用共享分组缩小 ---
	cfg := &protocol.ConfigSyncPayload{NodeID: 1, Version: 42}
	for i := 1; i <= 300; i++ {
		ids := make([]uint, 3000)
		for j := range ids {
			ids[j] = uint(i + j)
		}
		cfg.Inbounds = append(cfg.Inbounds, protocol.InboundRuntimeSpec{
			InboundID: uint(i), UserIDs: ids, SettingsJSON: json.RawMessage("{}"),
		})
	}
	h := NewHub(nil)
	ac := &agentConn{nodeID: 1, quotaGroups: true, inboundGroups: true}
	st := &NodeLiveState{Online: true}
	h.agents[1], h.liveStates[1] = ac, st
	if frame, err := h.configFrame(ac, "old", cfg); !errors.Is(err, protocol.ErrConfigTooLarge) || frame != nil || st.LastConfigError == "" || !st.Online {
		t.Fatalf("旧节点没有在发送前报告超限 %v", err)
	}
	ack := func(id string) {
		t.Helper()
		reply, err := protocol.NewEnvelope(protocol.MsgConfigAck, id, protocol.ConfigAckPayload{OK: true, Version: cfg.Version})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.handleCurrentAgentFrame(t.Context(), ac, reply); err != nil {
			t.Fatal(err)
		}
	}
	ack("earlier")
	if st.LastConfigError == "" {
		t.Fatal("旧回执清除了新的超限错误")
	}
	ac.configParts = true
	id := h.beginDeltaRepair(ac)
	frame, err := h.configFrame(ac, id, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var assembler protocol.ConfigAssembler
	var restored protocol.ConfigSyncPayload
	count, applied, largest := 0, 0, 0
	err = frame.WriteFrames(ac.configParts, func(part *protocol.Envelope) error {
		count++
		raw, err := json.Marshal(part)
		if err != nil {
			return err
		}
		largest = max(largest, len(raw)+1)
		config, err := assembler.Accept(part)
		if err != nil || config == nil {
			return err
		}
		if config.ID != id || config.Type != protocol.MsgConfigSync {
			t.Fatal("配置标识或类型改变")
		}
		applied++
		return json.Unmarshal(config.Payload, &restored)
	})
	t.Logf("正文 %d 字节，分为 %d 段，最大消息 %d 字节", len(frame.Payload), count, largest)
	if err != nil || count < 2 || largest > protocol.ControlMessageLimit || applied != 1 || !reflect.DeepEqual(cfg, &restored) {
		t.Fatalf("大配置未完整还原 %v", err)
	}
	ack(id)
	if st.LastConfigError != "" || ac.deltaRepairID != "" {
		t.Fatal("新配置回执未完成增量恢复")
	}
}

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
