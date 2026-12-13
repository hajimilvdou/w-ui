package hub

import (
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func liveTestHub(t testing.TB, nodes, users int) (*Hub, []store.Node) {
	t.Helper()
	h := NewHub(nil)
	list := make([]store.Node, nodes)
	for i := range list {
		id := uint(i + 1)
		list[i].ID = id
		ac := &agentConn{nodeID: id, done: make(chan struct{})}
		h.agents[id] = ac
		tp := protocol.TelemetryPushPayload{NodeID: id, AgentVersion: "test", OnlineUsers: users, ActiveConns: users,
			NetUpBps: int64(id), NetDownBps: int64(id * 10), Carriers: []protocol.CarrierSample{{TargetID: 1, RTTMs: 20}}}
		for uid := 1; uid <= users; uid++ {
			tp.UserSpeeds = append(tp.UserSpeeds, protocol.UserLiveSpeed{UserID: uint(uid), ActiveConns: 1, OnlineIPs: 1})
		}
		h.recordTelemetry(t.Context(), ac, tp)
	}
	return h, list
}

func TestLiveTelemetryParts(t *testing.T) {
	h, _ := liveTestHub(t, 1, 1)
	ac := h.agents[1]
	const count = 180000
	tp := protocol.TelemetryPushPayload{NodeID: 1, OnlineUsers: count, ActiveConns: count, UserSpeeds: make([]protocol.UserLiveSpeed, count)}
	for i := range tp.UserSpeeds {
		tp.UserSpeeds[i] = protocol.UserLiveSpeed{UserID: uint(count - i), UpBps: 1 << 50, DownBps: 1 << 49, ActiveConns: 1, OnlineIPs: 1}
	}
	env, omitted, err := tp.LiveEnvelope(true)
	if err != nil || omitted || len(env.Payload) <= protocol.ControlMessageLimit {
		t.Fatalf("未构造超限遥测 %v", err)
	}
	parts, maxSize := 0, 0
	err = env.WriteFrames(true, func(part *protocol.Envelope) error {
		if parts == 0 {
			if h.handleCurrentAgentFrame(t.Context(), ac, part) == nil {
				t.Fatal("未协商时接收了分段")
			}
			ac.liveSpeeds = true
		}
		parts++
		raw, err := json.Marshal(part)
		if err != nil {
			return err
		}
		maxSize = max(maxSize, len(raw)+1)
		if err := h.handleCurrentAgentFrame(t.Context(), ac, part); err != nil {
			return err
		}
		if ac.incoming.Pending() && len(h.liveStates[1].UserSpeeds) != 1 {
			t.Fatal("半包提前替换上一次完整统计")
		}
		return nil
	})
	t.Logf("180000 用户分为 %d 段，最大消息 %d 字节", parts, maxSize)
	if err != nil || parts < 2 || maxSize > protocol.ControlMessageLimit || ac.incoming.Pending() {
		t.Fatalf("遥测分段异常 %v", err)
	}
	st := h.liveStates[1]
	if len(st.UserSpeeds) != count || st.LastTelemetry.UserSpeeds != nil || st.LastTelemetry.PackedSpeeds != nil {
		t.Fatal("完整统计未发布或仍持有重复的传输明细")
	}
	full, _ := h.LiveSummarySnapshot(false)
	if !slices.Equal(full[1].LastTelemetry.UserSpeeds, tp.UserSpeeds) {
		t.Fatal("按需恢复的详细快照与上报不符")
	}
	h.recordTelemetry(t.Context(), ac, protocol.TelemetryPushPayload{NodeID: 1, PackedSpeeds: []byte{1}})
	if len(st.UserSpeeds) != count {
		t.Fatal("异常遥测覆盖了完整统计")
	}
	h.recordTelemetry(t.Context(), ac, protocol.TelemetryPushPayload{NodeID: 1})
	if st.UserSpeeds != nil || st.userOrder != nil {
		t.Fatal("空帧未清理旧用户索引")
	}
}

func TestLiveStaggeredReports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _ := liveTestHub(t, 2, 0)
		start := time.Now().Unix()
		// --- 每个节点两秒一次，错开一秒后全局每秒有一条上报 ---
		for i := 1; i <= 125; i++ {
			time.Sleep(time.Second)
			id := uint(i%2 + 1)
			h.recordTelemetry(t.Context(), h.agents[id], protocol.TelemetryPushPayload{NodeID: id, NetUpBps: int64(i)})
		}
		_, series := h.LiveSnapshot()
		if len(series) != maxSpeedHistoryPoints {
			t.Fatalf("连续上报后仅保留 %d 个全局采样点", len(series))
		}
		for i, pt := range series {
			offset := int64(6 + 2*i)
			if pt.Timestamp != start+offset || pt.UpBps != 2*offset+1 {
				t.Fatalf("第 %d 个采样点时间或速率错误: %+v", i, pt)
			}
		}
	})
}

func TestLiveDisconnectClearsCurrentSpeeds(t *testing.T) {
	h, _ := liveTestHub(t, 2, 3)
	h.mu.Lock()
	h.detachAgentLocked(h.agents[2], time.Now())
	h.mu.Unlock()
	nodes, series := h.LiveSnapshot()
	st := nodes[2]
	last := st.LastTelemetry
	if st.Online || last.NetUpBps != 0 || last.NetDownBps != 0 || last.ActiveConns != 0 ||
		last.OnlineUsers != 0 || len(last.UserSpeeds) != 0 || len(st.UserSpeeds) != 0 {
		t.Error("离线节点保留了实时速率或用户数据")
	}
	if last.AgentVersion != "test" || len(st.SpeedHistory) != 1 || st.SpeedHistory[0].UpBps != 2 {
		t.Error("断连时不应丢失版本和历史曲线")
	}
	if point := series[len(series)-1]; point.UpBps != 1 || point.DownBps != 10 {
		t.Errorf("全局曲线仍包含离线流量: %+v", point)
	}
}

func TestLiveSnapshotsAreIndependent(t *testing.T) {
	h, _ := liveTestHub(t, 1, 1)
	for _, snapshot := range []func() (map[uint]*NodeLiveState, []LiveSpeedPoint){
		h.LiveSnapshot, func() (map[uint]*NodeLiveState, []LiveSpeedPoint) { return h.LiveSummarySnapshot(true) },
	} {
		nodes, series := snapshot()
		nodes[1].LastTelemetry.UserSpeeds[0].ActiveConns = 99
		nodes[1].LastTelemetry.Carriers[0].RTTMs = 99
		delete(nodes[1].UserSpeeds, 1)
		series[0].UpBps = 99
		next, again := snapshot()
		if next[1].LastTelemetry.UserSpeeds[0].ActiveConns != 1 || next[1].LastTelemetry.Carriers[0].RTTMs != 20 ||
			len(next[1].UserSpeeds) != 1 || again[0].UpBps != 1 {
			t.Fatal("外部修改影响了后续快照")
		}
	}
}

func TestLiveNodeHistoryAndList(t *testing.T) {
	h, _ := liveTestHub(t, 1, 100)
	list := h.LiveNodeSnapshot(false)[1]
	if len(list.SpeedHistory) != 0 || len(list.UserSpeeds) != 0 || len(list.LastTelemetry.UserSpeeds) != 0 ||
		len(list.LastTelemetry.Carriers) != 0 || list.LastTelemetry.OnlineUsers != 100 {
		t.Fatal("节点列表不应复制用户、延迟明细和历史曲线")
	}
	card := h.LiveNodeSnapshot(true)[1]
	if len(card.SpeedHistory) != 1 || card.SpeedHistory[0].DownBps != 10 || len(card.UserSpeeds) != 0 {
		t.Fatal("服务器卡片缺少历史曲线或携带多余明细")
	}
	card.SpeedHistory[0].DownBps = 99
	if h.LiveNodeSnapshot(true)[1].SpeedHistory[0].DownBps != 10 {
		t.Fatal("服务器历史曲线发生共享写入")
	}
}

func TestLiveDashboardDistinctUsers(t *testing.T) {
	h, nodes := liveTestHub(t, 5, 2)
	// --- 节点 1 与 2 上用户 1 重复，用户 3 仅有在线 IP，用户 4 仅有尾流 ---
	h.recordTelemetry(t.Context(), h.agents[2], protocol.TelemetryPushPayload{
		NodeID: 2, OnlineUsers: 2, ActiveConns: 1, NetDownBps: 20, NetUpBps: 2,
		UserSpeeds: []protocol.UserLiveSpeed{
			{UserID: 1, ActiveConns: 1}, {UserID: 3, OnlineIPs: 1}, {UserID: 4, UpBps: 123},
		},
	})
	// --- 节点 3 只报总数，节点 4 已断开，节点 5 不在仪表盘的节点列表中 ---
	h.recordTelemetry(t.Context(), h.agents[3], protocol.TelemetryPushPayload{NodeID: 3, OnlineUsers: 4, ActiveConns: 7})
	h.mu.Lock()
	h.detachAgentLocked(h.agents[4], time.Now())
	h.mu.Unlock()
	got := h.LiveDashboardSnapshot(nodes[:4])
	if got.OnlineUsers != 7 || got.ActiveConns != 10 || got.OnlineIPs != 3 {
		t.Fatalf("人数=%d 连接=%d IP=%d", got.OnlineUsers, got.ActiveConns, got.OnlineIPs)
	}
	if _, online := got.OnlineDownBps[3]; !online || len(got.OnlineDownBps) != 3 || got.UpBps != 3 || got.DownBps != 30 {
		t.Fatal("在线节点或总速率汇总错误")
	}
}

func TestLiveConcurrentDashboardFrames(t *testing.T) {
	h, nodes := liveTestHub(t, 1, 1)
	ac := h.agents[1]
	ctx := t.Context()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 1; i <= 2000; i++ {
			// --- 每帧使用不同的用户 ID，方便检查历史用户有没有被留下 ---
			h.recordTelemetry(ctx, ac, protocol.TelemetryPushPayload{
				NodeID: 1, OnlineUsers: 1, ActiveConns: i, NetUpBps: int64(i),
				UserSpeeds: []protocol.UserLiveSpeed{{UserID: uint(i), ActiveConns: i, OnlineIPs: i}},
			})
		}
	}()
	for range 2000 {
		totals := h.LiveUserTotals()
		if len(totals) != 1 {
			t.Fatal("并发刷新混入多次上报的速率")
		}
		for id, row := range totals {
			if id != row.UserID || row.ActiveConns != row.OnlineIPs {
				t.Fatal("用户汇总未读取同一次上报的连接和 IP 数")
			}
		}
		got := h.LiveDashboardSnapshot(nodes)
		if got.OnlineUsers != 1 || got.ActiveConns != got.OnlineIPs || int64(got.OnlineIPs) != got.UpBps ||
			got.SpeedHistory[len(got.SpeedHistory)-1].UpBps != got.UpBps {
			t.Error("同一次快照混入不同上报帧")
			break
		}
	}
	<-done
	last := h.LiveNodeSnapshot(true)[1]
	if len(last.SpeedHistory) != maxSpeedHistoryPoints || last.SpeedHistory[maxSpeedHistoryPoints-1].UpBps != 2000 {
		t.Fatal("连续上报后曲线没有保留最新的固定数量采样")
	}
	if users := h.LiveUserTotals(); len(users) != 1 || users[2000].ActiveConns != 2000 {
		t.Fatal("实时用户表残留旧数据")
	}
}

func BenchmarkLiveNodeList(b *testing.B) {
	h, _ := liveTestHub(b, 12, 2000)
	b.ReportAllocs()
	for b.Loop() {
		nodes := h.LiveNodeSnapshot(false)
		if len(nodes) != 12 {
			b.Fatal("节点数量错误")
		}
	}
}
