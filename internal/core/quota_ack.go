package core

import (
	"maps"
	"slices"

	"w-ui/pkg/protocol"
)

func blockedSet(keys []string) map[string]struct{} {
	blocked := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if key != "" {
			blocked[key] = struct{}{}
		}
	}
	return blocked
}

// ApplyQuotaAck 原子替换运行策略并同步调用方独占的回滚配置。
// 返回是否需要持久化阻断变更，以及调用方释放外层锁后必须执行的断开操作。
func (e *PolicyEnforcer) ApplyQuotaAck(ack *protocol.TrafficAckPayload, cfg *protocol.ConfigSyncPayload) (bool, func()) {
	blocked := blockedSet(ack.BlockedClients)
	changed := cfg != nil && syncQuotaSnapshot(cfg, ack, blocked)
	e.mu.Lock()
	e.blockedUUIDs = blocked
	toClose := e.updateBalancesLocked(ack, blocked)
	e.mu.Unlock()
	return changed, func() { closeSessions(toClose) }
}

// --- 名单或负余额任一表示阻断时，使用统一的耗尽标记，忽略残留的正计费余额 ---
func quotaBalance(ack *protocol.TrafficAckPayload, blocked map[string]struct{}, u *protocol.UserPolicy) (int64, int64) {
	raw := ack.QuotaRemaining[u.UserID]
	if _, listed := blocked[u.UUID]; listed || raw < 0 {
		return -1, 0
	}
	return raw, ack.QuotaBilled[u.UserID]
}

func (e *PolicyEnforcer) updateBalancesLocked(ack *protocol.TrafficAckPayload, blocked map[string]struct{}) []*SessionHandle {
	var toClose []*SessionHandle
	for _, st := range e.usersByID {
		raw, billed := quotaBalance(ack, blocked, &st.policy)
		e.setQuotaLocked(st, raw, billed)
		if blocked != nil && st.policy.Limits != nil {
			st.policy.LineUsed = ack.LineUsed[st.policy.UserID]
			if raw >= 0 && st.policy.LineUsed != nil {
				st.mu.Lock()
				for h := st.first; h != nil; h = h.next {
					if lineRemaining(&st.policy, h.inboundID) < 0 {
						toClose = append(toClose, h)
					}
				}
				st.mu.Unlock()
			}
		}
		if raw < 0 {
			st.mu.Lock()
			toClose = st.appendSessionsLocked(toClose)
			st.mu.Unlock()
		}
	}
	return toClose
}

func syncQuotaSnapshot(cfg *protocol.ConfigSyncPayload, ack *protocol.TrafficAckPayload, blocked map[string]struct{}) bool {
	changed := false
	for i := range cfg.Users {
		u := &cfg.Users[i]
		if u.Enabled {
			raw, billed := quotaBalance(ack, blocked, u)
			// 阻断解除或旧快照残留正计费余额时，需要将修正后的状态落盘。
			if raw < 0 {
				changed = changed || u.QuotaRemainingBytes != raw || u.QuotaBilledBytes != 0
			} else if u.QuotaRemainingBytes < 0 {
				changed = true
			}
			u.QuotaRemainingBytes, u.QuotaBilledBytes = raw, billed
			if u.Limits != nil {
				prev := *u
				u.LineUsed = ack.LineUsed[u.UserID]
				for id := range u.Limits.Lines {
					if (lineRemaining(&prev, id) < 0) != (lineRemaining(u, id) < 0) {
						changed = true
						break
					}
				}
			}
		}
		if u.UUID != "" && (!u.Enabled || u.QuotaRemainingBytes < 0) {
			blocked[u.UUID] = struct{}{}
		}
	}
	// --- 稳定期只比对集合，名单变化时才生成有序切片 ---
	if !sameBlockedSet(cfg.BlockedUsers, blocked) {
		cfg.BlockedUsers = slices.Sorted(maps.Keys(blocked))
		changed = true
	}
	return changed
}

func sameBlockedSet(previous []string, next map[string]struct{}) bool {
	if len(previous) != len(next) {
		return false
	}
	for i, key := range previous {
		if _, found := next[key]; !found {
			return false
		}
		if i > 0 && previous[i-1] >= key {
			return maps.Equal(blockedSet(previous), next)
		}
	}
	return true
}
