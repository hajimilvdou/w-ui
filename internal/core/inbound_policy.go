package core

import (
	"slices"

	"w-ui/pkg/protocol"
)

// --- 每个入站只保存有序用户 ID，按二分查找校验会话，不复制账号和计费规则 ---
type inboundAccess map[uint][]uint

// EnabledUserIDs 将旧配置的全员权限展开成显式列表。无人启用时也保留空列表。
func EnabledUserIDs(users []protocol.UserPolicy) []uint {
	ids := make([]uint, 0, len(users))
	for _, user := range users {
		if user.Enabled {
			ids = append(ids, user.UserID)
		}
	}
	return ids
}

func buildInboundAccess(cfg *protocol.ConfigSyncPayload) inboundAccess {
	acl := make(inboundAccess, len(cfg.Inbounds))
	// --- 分组下发的多个入站可以共享同一段只读名单，只复制和排序一次 ---
	type listKey struct {
		first *uint
		size  int
	}
	sorted := make(map[listKey][]uint)
	var legacy []uint
	for _, spec := range cfg.Inbounds {
		ids := spec.UserIDs
		// --- 旧配置的 nil 代表所有启用用户；显式空列表始终拒绝全部用户 ---
		if ids == nil {
			if legacy == nil {
				legacy = EnabledUserIDs(cfg.Users)
			}
			ids = legacy
		}
		if len(ids) == 0 {
			acl[spec.InboundID] = nil
			continue
		}
		key := listKey{&ids[0], len(ids)}
		if _, ok := sorted[key]; !ok {
			list := slices.Clone(ids)
			slices.Sort(list)
			sorted[key] = slices.Compact(list)
		}
		acl[spec.InboundID] = sorted[key]
	}
	return acl
}

func (acl inboundAccess) allows(inboundID, userID uint) bool {
	if acl == nil {
		return true
	}
	_, ok := slices.BinarySearch(acl[inboundID], userID)
	return ok
}

func (acl inboundAccess) set(inboundID, userID uint, allow bool) {
	ids, exists := acl[inboundID]
	if !exists {
		return
	}
	i, ok := slices.BinarySearch(ids, userID)
	if ok == allow {
		return
	}
	// --- 仅改动目标入站，禁止原地移动共享名单中的元素 ---
	if allow {
		acl[inboundID] = slices.Concat(ids[:i], []uint{userID}, ids[i:])
	} else {
		acl[inboundID] = slices.Concat(ids[:i], ids[i+1:])
	}
}

// ApplyInboundConfig 同步用户与入站权限。调用方释放引擎锁后执行返回的断开操作。
func (e *PolicyEnforcer) ApplyInboundConfig(cfg *protocol.ConfigSyncPayload) func() {
	return e.syncUsers(cfg.Users, cfg.BlockedUsers, buildInboundAccess(cfg))
}

// ApplyInboundUser 按完整授权范围更新单个用户，nil 表示全部入站，空集合表示无授权。
func (e *PolicyEnforcer) ApplyInboundUser(u protocol.UserPolicy, allowed map[uint]struct{}) func() {
	e.mu.Lock()
	for id := range e.access {
		_, listed := allowed[id]
		e.access.set(id, u.UserID, u.Enabled && (allowed == nil || listed))
	}
	toClose := e.upsertUserLocked(u)
	e.mu.Unlock()
	return func() { closeSessions(toClose) }
}
