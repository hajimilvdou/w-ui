package protocol

import (
	"errors"
	"slices"
)

// HeaderInboundGroups 表示节点可以还原全量配置中的共享入站授权列表。
const HeaderInboundGroups = "X-W-UI-Inbound-Groups"

// --- 主控已按授权组合复用只读切片。起点和长度必须同时一致 ---
type inboundListKey struct {
	first *uint
	size  int
}

// ForAgent 按连接声明的能力独立选择两类分组。离线快照仍保存完整授权列表。
func (cfg ConfigSyncPayload) ForAgent(shareQuota, shareInbounds bool) configWire {
	wire := configWire{configFields: configFields(cfg)}
	if shareQuota {
		wire = cfg.WithQuotaGroups()
	}
	if !shareInbounds {
		return wire
	}
	// --- 位置从 1 开始，首项保留完整列表，后续成员显式置空 ---
	groups := make(map[inboundListKey][]int)
	for i, spec := range wire.Inbounds {
		ids := spec.UserIDs
		if len(ids) == 0 {
			continue
		}
		key := inboundListKey{&ids[0], len(ids)}
		groups[key] = append(groups[key], i+1)
	}
	// --- 按原始入站顺序输出，保证相同配置生成稳定的摘要 ---
	for i, spec := range wire.Inbounds {
		ids := spec.UserIDs
		if len(ids) == 0 {
			continue
		}
		group := groups[inboundListKey{&ids[0], len(ids)}]
		if len(group) < 2 || group[0] != i+1 {
			continue
		}
		if len(wire.InboundGroups) == 0 {
			wire.Inbounds = slices.Clone(wire.Inbounds)
		}
		wire.InboundGroups = append(wire.InboundGroups, group)
		for _, pos := range group[1:] {
			wire.Inbounds[pos-1].UserIDs = []uint{}
		}
	}
	return wire
}

func (wire *configWire) restoreInboundGroups() error {
	if len(wire.InboundGroups) == 0 {
		return nil
	}
	seen := make([]bool, len(wire.Inbounds))
	for _, group := range wire.InboundGroups {
		if len(group) < 2 {
			return errors.New("入站授权分组缺少来源或成员")
		}
		var source []uint
		prev := 0
		for _, pos := range group {
			if pos <= prev || pos > len(wire.Inbounds) || seen[pos-1] {
				return errors.New("入站授权分组位置无效或重复")
			}
			spec := &wire.Inbounds[pos-1]
			if prev == 0 {
				if len(spec.UserIDs) == 0 {
					return errors.New("入站授权分组来源为空")
				}
				source = spec.UserIDs[:len(spec.UserIDs):len(spec.UserIDs)]
				spec.UserIDs = source
			} else {
				if spec.UserIDs == nil || len(spec.UserIDs) != 0 {
					return errors.New("入站授权分组与原授权列表冲突")
				}
				spec.UserIDs = source
			}
			seen[pos-1] = true
			prev = pos
		}
	}
	return nil
}
