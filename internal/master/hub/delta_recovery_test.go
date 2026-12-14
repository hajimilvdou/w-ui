package hub

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func (h *Hub) configFrame(ac *agentConn, id string, cfg *protocol.ConfigSyncPayload) (*protocol.Envelope, error) {
	return h.prepareConfigFrame(ac, id, cfg, nil, "")
}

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

func TestOfflineConfigAckOrdering(t *testing.T) {
	h := NewHub(nil)
	ac := &agentConn{nodeID: 1}
	st := &NodeLiveState{LastConfigError: "上次失败"}
	h.agents[1], h.liveStates[1] = ac, st
	ack := func(id string, version int64, ok bool) {
		t.Helper()
		env, err := protocol.NewEnvelope(protocol.MsgConfigAck, id, protocol.ConfigAckPayload{Version: version, OK: ok})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.handleCurrentAgentFrame(t.Context(), ac, env); err != nil {
			t.Fatal(err)
		}
	}
	ack("unknown", 1, true)
	if st.LastConfigError == "" {
		t.Error("尚未下发配置时不应接受成功回执")
	}
	cfg := &protocol.ConfigSyncPayload{NodeID: 1, Version: 2}
	if _, err := h.configFrame(ac, "next", cfg); err != nil {
		t.Fatal(err)
	}
	st.LastConfigError = "上次失败"
	ack("next", 1, true)
	if st.LastConfigError == "" || st.AppliedConfigVersion != 0 {
		t.Error("版本不匹配的回执清除了同步错误或推进了已应用版本")
	}
	// --- 分段重组失败时无法读取版本，仍应按消息编号报告失败 ---
	ack("next", 0, false)
	if st.LastConfigError == "" || st.AppliedConfigVersion != 0 {
		t.Error("缺少错误详情时应显示默认提示且不能标记已应用")
	}
	ack("next", 2, true)
	if st.LastConfigError == "" || st.AppliedConfigVersion != 0 {
		t.Error("重复回执覆盖了已确认的失败")
	}
	if _, err := h.configFrame(ac, "applied-v3", &protocol.ConfigSyncPayload{NodeID: 1, Version: 3}); err != nil {
		t.Fatal(err)
	}
	ack("applied-v3", 3, true)
	if st.LastConfigError != "" || st.AppliedConfigVersion != 3 {
		t.Fatalf("匹配版本的成功回执应记录已应用版本 3，实际 err=%q ver=%d", st.LastConfigError, st.AppliedConfigVersion)
	}
	snap := h.LiveNodeSnapshot(false)[1]
	if snap == nil || snap.AppliedConfigVersion != 3 {
		t.Fatalf("节点快照未暴露已应用配置版本: %+v", snap)
	}
}

// --- 用内存库与模拟时钟走完整的补发决策，不创建网络连接 ---
func TestOfflineConfigAckRetry(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	node := store.Node{Name: "retry", ConfigVersion: 5, MonitorOnly: true}
	if err := db.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHub(db)
	ac := &agentConn{nodeID: node.ID}
	st := &NodeLiveState{Online: true}
	h.agents[node.ID], h.liveStates[node.ID] = ac, st
	build := func(id, previous string, want int64) {
		t.Helper()
		frame, err := h.buildConfigFrame(t.Context(), ac, id, previous)
		if err != nil || frame == nil || frame.ID != id {
			t.Fatalf("无法生成配置 %s: %v", id, err)
		}
		var cfg protocol.ConfigSyncPayload
		if err := json.Unmarshal(frame.Payload, &cfg); err != nil || cfg.Version != want {
			t.Fatalf("补发版本 %d，预期 %d，错误 %v", cfg.Version, want, err)
		}
	}
	ack := func(id string, version int64, ok bool) {
		t.Helper()
		if err := h.recordConfigAck(ac, id, protocol.ConfigAckPayload{Version: version, OK: ok}); err != nil {
			t.Fatal(err)
		}
	}
	due := func(want string) {
		t.Helper()
		if got := h.dueConfigRetry(ac, time.Now().Add(time.Hour)); got != want {
			t.Fatalf("补发目标 %q，预期 %q", got, want)
		}
	}
	build("first", "", 5)
	if h.dueConfigRetry(ac, time.Now()) != "" || st.LastConfigError != "" {
		t.Fatal("未到期就触发补发")
	}
	due("first")
	due("")
	if st.LastConfigError == "" {
		t.Fatal("丢失回执后面板未报告超时")
	}
	ack("first", 5, true)
	if frame, err := h.buildConfigFrame(t.Context(), ac, "late", "first"); err != nil || frame != nil || st.LastConfigError != "" {
		t.Fatal("迟到的成功回执未取消排队中的补发")
	}
	build("second", "", 5)
	ack("second", 5, false)
	due("second")
	if err := db.DB().Model(&node).Update("config_version", 6).Error; err != nil {
		t.Fatal(err)
	}
	build("retry", "second", 6)
	ack("second", 5, true)
	due("")
	if st.LastConfigError == "" {
		t.Fatal("旧成功回执清除了补发超时")
	}
	ack("retry", 6, true)
	if st.LastConfigError != "" {
		t.Fatal("补发确认后仍显示错误")
	}
	build("third", "", 6)
	due("third")
	build("manual", "", 6)
	if frame, err := h.prepareConfigFrame(ac, "stale", nil, errors.New("旧构建失败"), "third"); err != nil || frame != nil || ac.latestConfigID != "manual" {
		t.Fatal("补发覆盖了更新的手动推送")
	}
	// --- 读库失败也应取代旧回执，补发失败后停止自动重试 ---
	if _, err := h.prepareConfigFrame(ac, "broken", nil, errors.New("模拟读库失败"), ""); err == nil {
		t.Fatal("未报告构建失败")
	}
	ack("manual", 6, true)
	if st.LastConfigError == "" {
		t.Fatal("旧回执覆盖了构建错误")
	}
	due("broken")
	build("again", "broken", 6)
	ack("again", 6, false)
	due("")
	build("reconnect", "", 6)
	h.agents[node.ID] = &agentConn{nodeID: node.ID}
	due("")
	if err := h.recordConfigAck(ac, "reconnect", protocol.ConfigAckPayload{OK: true, Version: 6}); !errors.Is(err, errAgentRetired) || st.LastConfigError == "" {
		t.Fatal("已退役连接覆盖了新会话状态")
	}
}

func TestOfflineConfigAckBusyQueue(t *testing.T) {
	// --- 占住发送锁，确认补发会限时退出，迟到的回执仍能结束等待 ---
	h := NewHub(nil)
	h.pushTimeout = 20 * time.Millisecond
	ac := &agentConn{nodeID: 1, writeGate: make(chan struct{}, 1)}
	ac.writeGate <- struct{}{}
	st := &NodeLiveState{}
	h.agents[1], h.liveStates[1] = ac, st
	if _, err := h.configFrame(ac, "busy", &protocol.ConfigSyncPayload{NodeID: 1, Version: 2}); err != nil {
		t.Fatal(err)
	}
	ac.checkAt = time.Now().Add(-time.Second)
	h.retryPendingConfig(t.Context(), ac)
	if st.LastConfigError == "" || ac.retryQueued || !ac.waiting || h.dueConfigRetry(ac, time.Now().Add(time.Hour)) != "" {
		t.Fatal("发送锁超时后重复排队或丢失原回执")
	}
	if err := h.recordConfigAck(ac, "busy", protocol.ConfigAckPayload{OK: true, Version: 2}); err != nil || st.LastConfigError != "" {
		t.Fatal("排队超时后未接受原配置的成功回执")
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
	if _, err := h.configFrame(ac, id, &protocol.ConfigSyncPayload{NodeID: 1}); err != nil {
		t.Fatal(err)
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
	if _, err := h.configFrame(ac, id, &protocol.ConfigSyncPayload{NodeID: 1}); err != nil {
		t.Fatal(err)
	}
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
