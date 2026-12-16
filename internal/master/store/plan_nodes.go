package store

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
)

// PlanNodeOverride 保存套餐对单个节点的显示和计费设置。
type PlanNodeOverride struct {
	Alias      string   `json:"alias"`
	Multiplier *float64 `json:"multiplier"`
	SpeedMbps  float64  `json:"speed_mbps"`
	MaxConns   int      `json:"max_conns"`
	QuotaGB    float64  `json:"quota_gb"`
}

// PlanNodePolicy 是订阅输出、全量配置和增量授权共用的已校验规则。
type PlanNodePolicy struct {
	Rules        *PlanRules
	Explicit     bool
	SelectedKeys []string
	Items        map[string]PlanNodeOverride
	InboundIDs   map[uint]bool
	SourceIDs    map[uint]bool
	ExternalKeys map[string]bool
	tags         map[string]bool
}

var errPlanNodes = errors.New("套餐节点权限格式错误，请检查选择方式、节点标识和标签")

// NodePolicy 拒绝关联丢失的套餐，避免将空结构体当成不限节点的套餐。
func (u *User) NodePolicy() (*PlanNodePolicy, error) {
	if (u.ID != 0 && u.PlanID == 0) || (u.PlanID != 0 && u.Plan.ID != u.PlanID) {
		return nil, errors.New("用户关联的套餐不存在")
	}
	return u.Plan.NodePolicy()
}

// NodePolicy 兼容旧版仅有 selected_keys 的套餐，损坏的配置不参与授权。
func (p *Plan) NodePolicy() (*PlanNodePolicy, error) {
	policy := &PlanNodePolicy{}
	if p.EnforceRules {
		rules, err := p.compileRules()
		if err != nil {
			return nil, err
		}
		policy.Rules = rules
	}
	if p.ID != 0 && (p.NodeOverridesJSON == "" || p.NodeTagsJSON == "") {
		return nil, errPlanNodes
	}
	if raw := p.NodeOverridesJSON; raw != "" && raw != "{}" {
		if !policy.readSelection(raw) {
			return nil, errPlanNodes
		}
	}
	if raw := p.NodeTagsJSON; raw != "" && raw != "[]" {
		var tags []string
		if json.Unmarshal([]byte(raw), &tags) != nil || tags == nil {
			return nil, errPlanNodes
		}
		policy.tags = make(map[string]bool, len(tags))
		for _, tag := range tags {
			tag = strings.ToLower(strings.TrimSpace(tag))
			if tag == "" {
				return nil, errPlanNodes
			}
			policy.tags[tag] = true
		}
	}
	return policy, nil
}

// --- 单遍逐字段读取，验证闭合与 EOF，防止重复字段覆盖、拼错字段或 null 被解释为默认全选 ---
func (p *PlanNodePolicy) readSelection(raw string) bool {
	dec := json.NewDecoder(strings.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	var explicit *bool
	seen := make(map[string]bool, 3)
	for dec.More() {
		tok, err := dec.Token()
		name, ok := tok.(string)
		if err != nil || !ok || seen[name] {
			return false
		}
		seen[name] = true
		switch name {
		case "explicit_selection":
			if dec.Decode(&explicit) != nil || explicit == nil {
				return false
			}
		case "selected_keys":
			if dec.Decode(&p.SelectedKeys) != nil || p.SelectedKeys == nil {
				return false
			}
		case "items":
			if dec.Decode(&p.Items) != nil {
				return false
			}
		default:
			return false
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	p.Explicit = len(p.SelectedKeys) > 0
	if explicit != nil {
		p.Explicit = *explicit
	}
	if len(p.SelectedKeys) == 0 {
		return true
	}
	p.InboundIDs = make(map[uint]bool)
	for _, key := range p.SelectedKeys {
		kind, rest, _ := strings.Cut(key, ":")
		number, ref, hasRef := strings.Cut(rest, ":")
		id, err := strconv.ParseUint(number, 10, strconv.IntSize)
		if err != nil || id == 0 || number[0] == '0' {
			return false
		}
		switch kind {
		case "inb":
			if hasRef {
				return false
			}
			p.InboundIDs[uint(id)] = true
		case "ext":
			if ref == "" || strings.ContainsAny(ref, ": \t\r\n") {
				return false
			}
			if p.SourceIDs == nil {
				p.SourceIDs = make(map[uint]bool)
				p.ExternalKeys = make(map[string]bool)
			}
			p.SourceIDs[uint(id)] = true
			p.ExternalKeys[key] = true
		default:
			return false
		}
	}
	return true
}

// MatchesTags 匹配订阅的自动分配规则，未限制标签时跳过节点标签解析。
func (p *PlanNodePolicy) MatchesTags(raw, name string) bool {
	if p == nil || p.Explicit {
		return false
	}
	return len(p.tags) == 0 || p.matchesLowerTags(LowerNodeTags(raw), strings.ToLower(name))
}

func (p *PlanNodePolicy) matchesLowerTags(tagsLower []string, nameLower string) bool {
	if len(p.tags) == 0 || p.tags[nameLower] {
		return true
	}
	for _, tag := range tagsLower {
		if p.tags[tag] {
			return true
		}
	}
	return false
}

// AllowsInbound 判断入站是否可用。空策略表示套餐解析失败。
func (p *PlanNodePolicy) AllowsInbound(id uint, tagsLower []string, nameLower string) bool {
	if p == nil || !p.Rules.allowsEntry(id) {
		return false
	}
	if p.Explicit {
		return p.InboundIDs[id]
	}
	return p.matchesLowerTags(tagsLower, nameLower)
}

// LowerNodeTags 将节点的标签列表标准化，无法解析的列表不匹配任何标签。
func LowerNodeTags(raw string) []string {
	if raw == "" || raw == "[]" {
		return nil
	}
	var tags []string
	if json.Unmarshal([]byte(raw), &tags) != nil {
		return nil
	}
	for i, tag := range tags {
		tags[i] = strings.ToLower(strings.TrimSpace(tag))
	}
	return tags
}
