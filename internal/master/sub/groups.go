package sub

import (
	"errors"
	"fmt"
	"strings"
)

// ErrNoGroupMembers 表示主策略组为空，且目标格式不能用拒绝策略代替出站。
var ErrNoGroupMembers = errors.New("sing-box 主策略组没有可用成员")

// --- 名称按客户端最终写入的形式比较，避免清理字符后出现重名或自引用 ---
func (format ClientFormat) label(name string) string {
	if format == FormatSurge {
		return sanitizeSurgeName(name)
	}
	return strings.TrimSpace(name)
}

// groupOrder 先处理被引用组。只排序计算顺序，最终输出仍按模板排列。
func groupOrder(groups []GroupSpec, format ClientFormat) ([]int, error) {
	byName := make(map[string]int, len(groups))
	for i, g := range groups {
		name := format.label(g.Name)
		if name == "" {
			return nil, fmt.Errorf("第 %d 个策略组缺少名称", i+1)
		}
		if strings.EqualFold(name, "DIRECT") || strings.EqualFold(name, "REJECT") {
			return nil, fmt.Errorf("第 %d 个策略组与内置策略重名", i+1)
		}
		if _, exists := byName[name]; exists {
			return nil, fmt.Errorf("第 %d 个策略组的名称重复", i+1)
		}
		byName[name] = i
	}
	pending := make([]int, len(groups))
	parents := make([][]int, len(groups))
	order := make([]int, 0, len(groups))
	for i, g := range groups {
		for _, fixed := range g.Proxies {
			if child, ok := byName[format.label(fixed)]; ok {
				pending[i]++
				parents[child] = append(parents[child], i)
			}
		}
		if pending[i] == 0 {
			order = append(order, i)
		}
	}
	for head := 0; head < len(order); head++ {
		for _, parent := range parents[order[head]] {
			pending[parent]--
			if pending[parent] == 0 {
				order = append(order, parent)
			}
		}
	}
	if len(order) != len(groups) {
		return nil, errors.New("策略组存在循环引用，请检查固定成员")
	}
	return order, nil
}

type compiledGroups struct {
	groups  []GroupSpec
	targets map[string]string
	format  ClientFormat
}

func (c compiledGroups) lookup(name string) string {
	name = c.format.label(name)
	if c.format == FormatSingBox {
		switch {
		case strings.EqualFold(name, "DIRECT"):
			return "direct"
		case strings.EqualFold(name, "REJECT"):
			return "REJECT"
		}
	}
	return c.targets[name]
}

// --- 自定义规则和内置规则共用目标检查。失效的明确目标不能意外落到直连 ---
func (c compiledGroups) target(role, custom string) string {
	if target := c.lookup(resolveRoleTarget(role, custom, c.groups)); target != "" {
		return target
	}
	return "REJECT"
}

func (names displayNames) compileGroups(opts RenderOptions, nodes []ProxyNodeIR) (compiledGroups, error) {
	format := opts.Format
	specs := opts.groupSpecs()
	order, err := groupOrder(specs, format)
	if err != nil {
		return compiledGroups{}, err
	}
	targets := make(map[string]string, len(nodes)+len(specs))
	// --- 倍率会改变显示名。原名仅在唯一且节点实际可用时生效 ---
	for i := range nodes {
		name := nodes[i].Name
		if source := names.sources[name]; source != "" {
			if _, exists := targets[source]; exists {
				targets[source] = ""
			} else {
				targets[source] = name
			}
		}
	}
	for i := range nodes {
		targets[nodes[i].Name] = nodes[i].Name
	}
	for _, endpoint := range names.endpoints {
		targets[endpoint] = endpoint
	}
	targets["DIRECT"] = "DIRECT"
	targets["REJECT"] = "REJECT"
	groups := make([]GroupSpec, len(specs))
	compiled := compiledGroups{groups: groups, targets: targets, format: format}
	for i, g := range specs {
		g.Name = format.label(g.Name)
		delete(targets, g.Name)
		g.Proxies = nil
		groups[i] = g
	}
	for _, i := range order {
		g := &groups[i]
		seen := make(map[string]bool)
		add := func(name string) {
			if name != "" && !seen[name] {
				g.Proxies = append(g.Proxies, name)
				seen[name] = true
			}
		}
		for _, fixed := range specs[i].Proxies {
			// --- 空订阅不自动加入默认直连，模板中显式配置的直连仍然有效 ---
			if fixed == "DIRECT" && len(opts.Groups) == 0 && len(nodes) == 0 {
				continue
			}
			member := compiled.lookup(fixed)
			// sing-box 的 reject 只能用作路由动作，不能用作出站标签。
			if format == FormatSingBox && member == "REJECT" {
				continue
			}
			add(member)
		}
		matchGroupNodes(*g, nodes, add)
		if len(g.Proxies) > 0 {
			targets[g.Name] = g.Name
		}
	}
	// --- 空的子组从候选中移除，不允许它变成优先直连路径 ---
	if len(groups[0].Proxies) == 0 {
		if format == FormatSingBox {
			return compiledGroups{}, ErrNoGroupMembers
		}
		groups[0].Type = "select"
		groups[0].Proxies = []string{"REJECT"}
		targets[groups[0].Name] = groups[0].Name
	}
	return compiled, nil
}
