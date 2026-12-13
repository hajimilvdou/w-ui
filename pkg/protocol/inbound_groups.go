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

func listKey(ids []uint) inboundListKey {
	if len(ids) == 0 {
		return inboundListKey{}
	}
	return inboundListKey{&ids[0], len(ids)}
}

// CloneRollbackInbounds 为内部回滚缓存复制入站。返回的用户名单只读，不能交给可写回调。
// 全量配置按原始切片分组，增量更新可传入只读旧缓存，逐一核对名单后复用。
func CloneRollbackInbounds(src, previous []InboundRuntimeSpec) []InboundRuntimeSpec {
	out := slices.Clone(src)
	groups := make(map[inboundListKey][]uint)
	for i := range out {
		out[i].SettingsJSON = slices.Clone(src[i].SettingsJSON)
		ids := src[i].UserIDs
		if len(ids) == 0 {
			// --- 保留 nil 全员和显式空名单的区别，释放原切片的底层存储 ---
			out[i].UserIDs = slices.Clone(ids)
			continue
		}
		key := listKey(ids)
		if i < len(previous) {
			old := previous[i].UserIDs
			if slices.Equal(ids, old) {
				out[i].UserIDs = old
				continue
			}
			// --- 同一旧组可能只撤销部分入站，不能仅按旧组复用新名单 ---
			key = listKey(old)
		}
		clone := groups[key]
		if clone == nil || (previous != nil && !slices.Equal(ids, clone)) {
			clone = slices.Clip(slices.Clone(ids))
			groups[key] = clone
		}
		out[i].UserIDs = clone
	}
	return out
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
		key := listKey(ids)
		groups[key] = append(groups[key], i+1)
	}
	// --- 按原始入站顺序输出，保证相同配置生成稳定的摘要 ---
	for i, spec := range wire.Inbounds {
		ids := spec.UserIDs
		if len(ids) == 0 {
			continue
		}
		group := groups[listKey(ids)]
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
