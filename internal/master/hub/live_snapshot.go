package hub

import (
	"maps"
	"slices"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 全局速率按两秒合并。窗口起点固定，交错上报只刷新窗口内的值 ---
// 调用方持有 h.mu 写锁。
func (h *Hub) updateGlobalSpeedLocked(nowUnix int64) {
	point := LiveSpeedPoint{Timestamp: nowUnix}
	for _, state := range h.liveStates {
		if state.Online {
			point.UpBps += state.LastTelemetry.NetUpBps
			point.DownBps += state.LastTelemetry.NetDownBps
		}
	}
	if n := len(h.globalSpeedBuf); n > 0 {
		last := &h.globalSpeedBuf[n-1]
		if nowUnix-last.Timestamp < 2 {
			last.UpBps, last.DownBps = point.UpBps, point.DownBps
			return
		}
	}
	h.globalSpeedBuf = appendBounded(h.globalSpeedBuf, maxSpeedHistoryPoints, point)
}

// --- 快照不向调用方暴露内部切片和映射，列表按需省略逐用户明细 ---
func (st *NodeLiveState) summary(withDetails bool) *NodeLiveState {
	cp := &NodeLiveState{
		Online: st.Online, LastUpdated: st.LastUpdated,
		AppliedConfigVersion: st.AppliedConfigVersion,
		LastTelemetry:        st.LastTelemetry, LastConfigError: st.LastConfigError,
	}
	if st.OfflineSince != nil {
		t := *st.OfflineSince
		cp.OfflineSince = &t
	}
	if withDetails {
		if len(st.userOrder) > 0 {
			cp.LastTelemetry.UserSpeeds = make([]protocol.UserLiveSpeed, len(st.userOrder))
			for i, id := range st.userOrder {
				cp.LastTelemetry.UserSpeeds[i] = st.UserSpeeds[id]
			}
		} else {
			cp.LastTelemetry.UserSpeeds = slices.Clone(st.LastTelemetry.UserSpeeds)
		}
		cp.LastTelemetry.Carriers = slices.Clone(st.LastTelemetry.Carriers)
		cp.UserSpeeds = maps.Clone(st.UserSpeeds)
	} else {
		cp.LastTelemetry.UserSpeeds = nil
		cp.LastTelemetry.Carriers = nil
	}
	return cp
}

// LiveNodeSnapshot 返回管理端的节点状态，可选附带独立的历史曲线。
func (h *Hub) LiveNodeSnapshot(includeSpeedHistory bool) map[uint]*NodeLiveState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[uint]*NodeLiveState, len(h.liveStates))
	for id, st := range h.liveStates {
		cp := st.summary(false)
		if includeSpeedHistory {
			cp.SpeedHistory = slices.Clone(st.SpeedHistory)
		}
		out[id] = cp
	}
	return out
}

// DashboardLive 汇总当前节点列表的在线状态和全局速率曲线。
type DashboardLive struct {
	OnlineDownBps                       map[uint]int64
	SpeedHistory                        []LiveSpeedPoint
	UpBps, DownBps                      int64
	ActiveConns, OnlineUsers, OnlineIPs int
}

// LiveDashboardSnapshot 按用户 ID 跨节点去重，连接数和在线 IP 数沿用各节点上报的合计。
func (h *Hub) LiveDashboardSnapshot(nodes []store.Node) DashboardLive {
	type nodeUsers struct {
		reported int
		speeds   map[uint]protocol.UserLiveSpeed
	}
	live := DashboardLive{OnlineDownBps: make(map[uint]int64, len(nodes))}
	users := make([]nodeUsers, 0, len(nodes))
	h.mu.RLock()
	live.SpeedHistory = slices.Clone(h.globalSpeedBuf)
	for i := range nodes {
		id := nodes[i].ID
		st := h.liveStates[id]
		if st == nil || !st.Online {
			continue
		}
		tp := &st.LastTelemetry
		live.OnlineDownBps[id] = tp.NetDownBps
		live.UpBps += tp.NetUpBps
		live.DownBps += tp.NetDownBps
		live.ActiveConns += tp.ActiveConns
		users = append(users, nodeUsers{tp.OnlineUsers, st.UserSpeeds})
	}
	h.mu.RUnlock()

	// --- 用户索引发布后只读，可在锁外去重。仅剩尾流的用户不算在线 ---
	seen := make(map[uint]struct{})
	for _, node := range users {
		known := 0
		for id, sample := range node.speeds {
			live.OnlineIPs += sample.OnlineIPs
			if id != 0 && (sample.ActiveConns > 0 || sample.OnlineIPs > 0) {
				seen[id] = struct{}{}
				known++
			}
		}
		// 兼容只上报总数或部分明细的旧版 Agent。
		live.OnlineUsers += max(node.reported-known, 0)
	}
	live.OnlineUsers += len(seen)
	return live
}
