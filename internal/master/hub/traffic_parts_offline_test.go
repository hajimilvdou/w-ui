package hub

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestOfflineTrafficRejectForeignNode(t *testing.T) {
	env, err := protocol.NewEnvelope(protocol.MsgTrafficReport, "foreign", protocol.TrafficReportPayload{NodeID: 8, XrayBootID: "test", Seq: 1, BatchID: "foreign"})
	if err != nil {
		t.Fatal(err)
	}
	// --- 在查询账本、分配回执或写连接前就应拒绝 ---
	if err := (&Hub{}).handleTrafficReport(t.Context(), &agentConn{nodeID: 7}, env); err == nil || err.Error() != "计费批次不属于当前节点" {
		t.Fatalf("错发批次未被拒绝: %v", err)
	}
}

// --- 全部计费数据只进入内存库，不创建连接。重复入站用于独立核算预期扣量 ---
func TestOfflineTrafficReportParts(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node := store.Node{Name: "offline", TrafficMultiplier: 2}
	plan := store.Plan{Name: "offline", TrafficLimitBytes: 1000000}
	for _, row := range []any{&node, &plan} {
		if err := st.DB().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	user := store.User{PlanID: plan.ID, Username: "member", UUID: t.Name(), SubToken: t.Name()}
	if err := st.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHub(st)
	ac := &agentConn{nodeID: node.ID}
	h.agents[node.ID] = ac
	const count = 80000
	report := protocol.TrafficReportPayload{NodeID: node.ID, XrayBootID: "offline", Seq: 1, BatchID: "first", ProxyBytes: count * 3, UserDeltas: make([]protocol.UserTrafficDelta, count)}
	for i := range report.UserDeltas {
		report.UserDeltas[i] = protocol.UserTrafficDelta{UserID: user.ID, InboundID: uint(i%4 + 1), UpBytes: 1, DownBytes: 2}
	}
	env, err := protocol.NewEnvelope(protocol.MsgTrafficReport, report.BatchID, report)
	if err != nil {
		t.Fatal(err)
	}
	var parts []*protocol.Envelope
	err = env.WriteFrames(true, func(part *protocol.Envelope) error {
		parts = append(parts, part)
		return nil
	})
	if err != nil || len(parts) < 2 || parts[0].Type != protocol.MsgTrafficReportPart {
		t.Fatalf("大批次未分段 %v", err)
	}
	t.Logf("上报 %d 条明细，正文 %d 字节，分为 %d 段", count, len(env.Payload), len(parts))
	if err := h.handleCurrentAgentFrame(t.Context(), ac, parts[0]); err == nil || ac.incoming.Pending() {
		t.Fatal("未协商时接收了计费分段")
	}
	ac.trafficParts = true
	if err := h.handleCurrentAgentFrame(t.Context(), ac, parts[0]); err != nil || !ac.incoming.Pending() {
		t.Fatalf("首段处理异常 %v", err)
	}
	next, err := protocol.NewEnvelope(protocol.MsgTrafficReport, "next", protocol.TrafficReportPayload{Seq: 2, BatchID: "next", XrayBootID: "offline"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.handleCurrentAgentFrame(t.Context(), ac, next); err == nil || ac.incoming.Pending() {
		t.Fatal("未完整上报时允许后续批次先入账")
	}
	var rows int64
	if err := st.DB().Model(&store.AgentReportBootState{}).Count(&rows).Error; err != nil || rows != 0 {
		t.Fatal("半个批次推进了计费序号")
	}
	for _, duplicate := range []bool{false, true} {
		for _, part := range parts[:len(parts)-1] {
			if err := h.handleCurrentAgentFrame(t.Context(), ac, part); err != nil {
				t.Fatal(err)
			}
		}
		// 末段在内存中交给同一账本，避免真实 WebSocket 回写。
		full, err := ac.incoming.Accept(parts[len(parts)-1])
		if err != nil || full == nil || full.ID != env.ID || full.Type != protocol.MsgTrafficReport {
			t.Fatalf("末段未还原 %v", err)
		}
		var got protocol.TrafficReportPayload
		if err := json.Unmarshal(full.Payload, &got); err != nil || !reflect.DeepEqual(got, report) {
			t.Fatalf("计费明细还原不一致 %v", err)
		}
		res, err := st.IngestTrafficReport(t.Context(), got, time.Now().UTC())
		if err != nil || res.Duplicate != duplicate || res.QuotaRemaining[user.ID] != (1000000-6*count)/2 {
			t.Fatalf("批次入账或重复扣量异常 %v", err)
		}
	}
}

func TestOfflineTrafficAckParts(t *testing.T) {
	ac := &agentConn{nodeID: 1, configParts: true}
	ack := protocol.TrafficAckPayload{BatchID: "first", OK: true, BlockedClients: []string{"blocked"}, QuotaRemaining: make(map[uint]int64), QuotaBilled: make(map[uint]int64)}
	for uid := uint(1); uid <= 110000; uid++ {
		ack.QuotaRemaining[uid] = 1000000000000 + int64(uid)
		ack.QuotaBilled[uid] = ack.QuotaRemaining[uid] * 2
	}
	legacy, err := ac.trafficAckFrame("reply", ack)
	if err != nil {
		t.Fatal(err)
	}
	var negative protocol.TrafficAckPayload
	if err := json.Unmarshal(legacy.Payload, &negative); err != nil || negative.OK || negative.BatchID != ack.BatchID {
		t.Fatal("旧节点收到缺失余额的成功回执")
	}
	ac.trafficParts = true
	frame, err := ac.trafficAckFrame("reply", ack)
	if err != nil {
		t.Fatal(err)
	}
	var incoming protocol.MessageAssembler
	var got protocol.TrafficAckPayload
	received, segments := 0, 0
	err = frame.WriteFrames(true, func(part *protocol.Envelope) error {
		segments++
		if part.Type != protocol.MsgTrafficAckPart || len(part.Payload) >= protocol.ControlMessageLimit {
			return errors.New("计费回执分段类型或尺寸不符")
		}
		full, err := incoming.Accept(part)
		if err != nil || full == nil {
			return err
		}
		received++
		if full.Type != protocol.MsgTrafficAck || full.ID != frame.ID {
			return errors.New("回执类型或标识改变")
		}
		return json.Unmarshal(full.Payload, &got)
	})
	t.Logf("回执正文 %d 字节，分为 %d 段", len(frame.Payload), segments)
	if err != nil || received != 1 || !reflect.DeepEqual(ack, got) {
		t.Fatalf("完整回执未被一次性交付 %v", err)
	}
}
