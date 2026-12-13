package xray

import "w-ui/pkg/protocol"

// --- 索引只在本次配置处理期间使用，多个入站共用只读策略，避免逐个复制整份策略 ---
type inboundUserIndex struct {
	all  []protocol.UserPolicy
	byID map[uint]*protocol.UserPolicy
}

func indexInboundUsers(users []protocol.UserPolicy) inboundUserIndex {
	idx := inboundUserIndex{all: users, byID: make(map[uint]*protocol.UserPolicy, len(users))}
	for i := range users {
		u := &users[i]
		if u.Enabled && u.UUID != "" {
			idx.byID[u.UserID] = u
		}
	}
	return idx
}

type inboundMembership struct {
	ordered []*protocol.UserPolicy
	uuids   map[string]struct{}
}

// --- 编译保留首次出现的顺序，运行时只按唯一 UUID 判断成员变化 ---
func (idx inboundUserIndex) resolve(ids []uint) inboundMembership {
	size := min(len(ids), len(idx.byID))
	if ids == nil {
		size = len(idx.byID)
	}
	result := inboundMembership{
		ordered: make([]*protocol.UserPolicy, 0, size),
		uuids:   make(map[string]struct{}, size),
	}
	add := func(u *protocol.UserPolicy) {
		if u == nil || !u.Enabled || u.UUID == "" {
			return
		}
		if _, exists := result.uuids[u.UUID]; !exists {
			result.uuids[u.UUID] = struct{}{}
			result.ordered = append(result.ordered, u)
		}
	}
	// --- 旧版 nil 代表全部启用账号，显式空列表代表无人获准 ---
	if ids == nil {
		for i := range idx.all {
			add(&idx.all[i])
		}
	} else {
		for _, id := range ids {
			add(idx.byID[id])
		}
	}
	return result
}
