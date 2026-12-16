package protocol

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

// HeaderQuotaGroups 由支持共享计费规则的节点在握手时声明，缺省沿用逐用户格式。
const HeaderQuotaGroups = "X-W-UI-Quota-Groups"

// --- 分组仅存在于全量消息与快照，单用户增量始终自带完整规则 ---
type configFields ConfigSyncPayload

type configWire struct {
	configFields
	QuotaGroups   []*quotaGroup `json:"quota_groups,omitempty"`
	InboundGroups [][]int       `json:"inbound_user_groups,omitempty"`
}

type quotaGroup struct {
	Rule      *QuotaRule `json:"rule"`
	Positions []int      `json:"positions"` // 从 1 开始，避免空值意外指向首个用户
}

// WithQuotaGroups 生成只读的序列化视图。同一套餐共用一个规则指针，余额仍按用户保存。
func (cfg ConfigSyncPayload) WithQuotaGroups() configWire {
	wire := configWire{configFields: configFields(cfg)}
	// --- 首次出现时记下位置，第二次出现才复制用户切片、建立分组 ---
	groups := make(map[*QuotaRule]*quotaGroup)
	for i, u := range cfg.Users {
		rule := u.QuotaRule
		if rule == nil {
			continue
		}
		group := groups[rule]
		if group == nil {
			groups[rule] = &quotaGroup{Rule: rule, Positions: []int{i + 1}}
			continue
		}
		if len(group.Positions) == 1 {
			if len(wire.QuotaGroups) == 0 {
				wire.Users = slices.Clone(cfg.Users)
			}
			wire.Users[group.Positions[0]-1].QuotaRule = nil
			wire.QuotaGroups = append(wire.QuotaGroups, group)
		}
		group.Positions = append(group.Positions, i+1)
		wire.Users[i].QuotaRule = nil
	}
	return wire
}

// UnmarshalJSON 同时接收旧版内联规则和共享规则。整份校验通过后再替换原配置。
func (cfg *ConfigSyncPayload) UnmarshalJSON(data []byte) error {
	var wire configWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	for _, group := range wire.QuotaGroups {
		if group == nil || group.Rule == nil || len(group.Positions) == 0 {
			return errors.New("计费规则分组缺少规则或成员")
		}
		for _, pos := range group.Positions {
			if pos <= 0 || pos > len(wire.Users) || wire.Users[pos-1].QuotaRule != nil {
				return errors.New("计费规则分组成员越界或重复")
			}
			wire.Users[pos-1].QuotaRule = group.Rule
		}
	}
	if err := wire.restoreInboundGroups(); err != nil {
		return err
	}
	*cfg = ConfigSyncPayload(wire.configFields)
	return nil
}

// CloneUserPolicies 隔离回滚快照和运行配置，每份快照内只复制一次同一只读规则。
func CloneUserPolicies(users []UserPolicy) []UserPolicy {
	out := slices.Clone(users)
	copies := make(map[*QuotaRule]*QuotaRule)
	limits := make(map[*PlanLimits]*PlanLimits)
	for i, user := range users {
		if l := user.Limits; l != nil {
			if limits[l] == nil {
				cp := *l
				cp.Lines = maps.Clone(l.Lines)
				cp.Throttle = slices.Clone(l.Throttle)
				limits[l] = &cp
			}
			out[i].Limits = limits[l]
		}
		if user.LineUsed != nil {
			used := maps.Clone(*user.LineUsed)
			out[i].LineUsed = &used
		}
		rule := user.QuotaRule
		if rule == nil {
			continue
		}
		if copies[rule] == nil {
			cp := *rule
			cp.Inbounds = maps.Clone(rule.Inbounds)
			copies[rule] = &cp
		}
		out[i].QuotaRule = copies[rule]
	}
	return out
}
