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
		if isReservedPolicyName(format, name) {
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
	groups     []GroupSpec
	targets    map[string]string
	groupIndex map[string]int
	hasProxy   []bool
	proxyNodes map[string]bool
	format     ClientFormat
}

// targetHasProxy 判断已解析的规则目标是否包含真实代理（按实体类型区分策略组、真实代理节点与精确内置动作）。
func (c compiledGroups) targetHasProxy(dest string) bool {
	if dest == "" {
		return false
	}
	if idx, ok := c.groupIndex[dest]; ok {
		return c.hasProxy[idx]
	}
	if c.proxyNodes[dest] {
		return true
	}
	if isExactBuiltinAction(c.format, dest) {
		return false
	}
	return true
}

func (c compiledGroups) lookup(name string) string {
	name = c.format.label(name)
	switch {
	case name == "DIRECT" || (c.format == FormatSingBox && name == "direct"):
		if c.format == FormatSingBox {
			return "direct"
		}
		return "DIRECT"
	case strings.EqualFold(name, "REJECT"):
		return "REJECT"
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
	nonProxyNode := make(map[string]bool)
	proxyNodes := make(map[string]bool, len(nodes)+len(names.endpoints))
	// --- 倍率标签或保留字重命名会改变显示名；原名仅在唯一且非精确内置动作时保留向后兼容映射 ---
	for i := range nodes {
		name := nodes[i].Name
		if nodes[i].Protocol != "" && !isProxyProtocol(nodes[i].Protocol) {
			nonProxyNode[name] = true
		} else if name != "" {
			proxyNodes[name] = true
		}
		if source := names.sources[name]; source != "" && !isExactBuiltinAction(format, source) && !isRejectReservedName(format, source) {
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
		proxyNodes[endpoint] = true
	}
	targets["DIRECT"] = "DIRECT"
	targets["REJECT"] = "REJECT"
	groups := make([]GroupSpec, len(specs))
	// userGroupIndex 仅索引用户声明的模板策略组（0..len(specs)-1），避免内部隐藏副本索引越界或污染固定成员检查。
	userGroupIndex := make(map[string]int, len(specs))
	groupIndex := make(map[string]int, len(specs))
	hasProxy := make([]bool, len(specs))
	hasDirect := make([]bool, len(specs))
	defaultIsDirect := make([]bool, len(specs))
	isExplicitNonProxy := make([]bool, len(specs))
	droppedLeadingReject := make([]bool, len(specs))
	compiled := compiledGroups{groups: groups, targets: targets, groupIndex: groupIndex, hasProxy: hasProxy, proxyNodes: proxyNodes, format: format}
	for i, g := range specs {
		g.Name = format.label(g.Name)
		userGroupIndex[g.Name] = i
		groupIndex[g.Name] = i
		delete(targets, g.Name)
		delete(proxyNodes, g.Name)
		g.Proxies = nil
		groups[i] = g
	}
	isDirectToken := func(name string) bool {
		trimmed := strings.TrimSpace(name)
		return trimmed == "DIRECT" || (format == FormatSingBox && trimmed == "direct")
	}
	isRejectToken := func(name string) bool {
		return strings.EqualFold(strings.TrimSpace(name), "REJECT")
	}
	isBuiltinDirect := func(member string) bool {
		if proxyNodes[member] {
			return false
		}
		return member == "DIRECT" || (format == FormatSingBox && member == "direct")
	}
	isBuiltinReject := func(member string) bool {
		return !proxyNodes[member] && strings.EqualFold(member, "REJECT")
	}
	memberDefaultIsDirect := func(member string) bool {
		if isBuiltinDirect(member) {
			return true
		}
		if childIdx, ok := groupIndex[member]; ok {
			return defaultIsDirect[childIdx]
		}
		return false
	}
	isProxyTarget := func(member string) bool {
		if member == "" || nonProxyNode[member] {
			return false
		}
		if childIdx, ok := groupIndex[member]; ok {
			return hasProxy[childIdx]
		}
		if proxyNodes[member] {
			return true
		}
		if isBuiltinDirect(member) || isBuiltinReject(member) {
			return false
		}
		return true
	}
	isAutoGroupType := func(t string) bool {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "url-test", "fallback", "load-balance":
			return true
		}
		return false
	}

	// --- 自动组引用含直连选项的混合子组时，递归生成隐藏的仅代理副本，避免自动调度或历史缓存落回直连，同时不破坏共享手选子组 ---
	var extraGroups []GroupSpec
	proxyClone := make(map[int]string)
	var ensureProxyOnlyClone func(origIdx int) string
	ensureProxyOnlyClone = func(origIdx int) string {
		if name, ok := proxyClone[origIdx]; ok {
			return name
		}
		orig := groups[origIdx]
		clone := GroupSpec{
			Name:      names.claim(format.label(orig.Name + " [仅代理]")),
			Type:      orig.Type,
			URL:       orig.URL,
			Interval:  orig.Interval,
			Tolerance: orig.Tolerance,
			Hidden:    true,
		}
		seen := make(map[string]bool, len(orig.Proxies))
		for _, m := range orig.Proxies {
			if isBuiltinDirect(m) {
				continue
			}
			if subIdx, ok := groupIndex[m]; ok {
				if hasDirect[subIdx] {
					if !hasProxy[subIdx] {
						// 拒绝优先但含直连的子组（如 [REJECT, DIRECT]）在副本中折叠为字面 REJECT，保持拒绝语义同时移除直连
						if !defaultIsDirect[subIdx] && format != FormatSingBox {
							m = "REJECT"
						} else {
							continue
						}
					} else {
						m = ensureProxyOnlyClone(subIdx)
					}
				}
			}
			if m != "" && !seen[m] {
				clone.Proxies = append(clone.Proxies, m)
				seen[m] = true
			}
		}
		cloneIdx := len(specs) + len(extraGroups)
		extraGroups = append(extraGroups, clone)
		groupIndex[clone.Name] = cloneIdx
		hasProxy = append(hasProxy, true)
		hasDirect = append(hasDirect, false)
		defaultIsDirect = append(defaultIsDirect, false)
		// 内部副本仅通过返回值交给自动组，不登记到用户显式查找表 targets，避免接住失效的旧自定义规则目标
		proxyClone[origIdx] = clone.Name
		return clone.Name
	}

	for _, i := range order {
		g := &groups[i]
		seen := make(map[string]bool)
		add := func(name string) {
			if name != "" && !seen[name] {
				g.Proxies = append(g.Proxies, name)
				seen[name] = true
				if isProxyTarget(name) {
					hasProxy[i] = true
				}
				if isBuiltinDirect(name) {
					hasDirect[i] = true
				} else if childIdx, ok := groupIndex[name]; ok && hasDirect[childIdx] {
					hasDirect[i] = true
				}
			}
		}
		hasNonDirectFixed := false
		hasExplicitNonProxyMember := false
		for _, fixed := range specs[i].Proxies {
			if strings.TrimSpace(fixed) == "" {
				continue
			}
			if isDirectToken(fixed) || isRejectToken(fixed) {
				hasExplicitNonProxyMember = true
				continue
			}
			// 仅当子组是用户明确声明的非空纯策略组（纯直连/纯拒绝/无代理混合组）时不算“要求代理”；
			// 空壳子组、仅写排除项的空组、或原本声明代理但本次全失的子组，均将代理要求逐层传给父组，禁止把 DIRECT 变成唯一出口。
			if childIdx, ok := userGroupIndex[format.label(fixed)]; ok && isExplicitNonProxy[childIdx] {
				hasExplicitNonProxyMember = true
				continue
			}
			hasNonDirectFixed = true
			break
		}
		// --- 只要策略组或其子组声明了代理匹配或非显式纯策略成员，就不允许在零代理时退化为仅直连 ---
		expectsProxy := specs[i].IncludeAll || specs[i].Filter != "" || specs[i].IncludeType != "" || specs[i].OnlySelfHost || specs[i].OnlyExternal || hasNonDirectFixed
		isExplicitNonProxy[i] = !expectsProxy && hasExplicitNonProxyMember
		isAutoGroup := isAutoGroupType(g.Type)
		// sing-box 仅把 url-test 转为 urltest；select / fallback / load-balance 均导出为按首项作默认值的 selector。
		isOrderedGroup := !strings.EqualFold(strings.TrimSpace(g.Type), "url-test")
		var deferredDirect []string
		seenFirstFixed := false
		for _, fixed := range specs[i].Proxies {
			fixedLabel := format.label(fixed)
			isFirstFixed := false
			if fixedLabel != "" && !seenFirstFixed {
				seenFirstFixed = true
				isFirstFixed = true
			}
			member := compiled.lookup(fixed)
			// sing-box 的 reject 只能用作路由动作，不能用作出站标签；
			// 1) 任意组类型模板显式以 REJECT（或拒优先子组）打头；或
			// 2) selector 类组（select / fallback / load-balance）在过滤失效前置或延后直连后首个生效成员为 REJECT，
			// 均记录 droppedLeadingReject，防止默认拒绝静默变成代理转发或仅直连。
			if format == FormatSingBox {
				isLeading := isFirstFixed || (isOrderedGroup && len(g.Proxies) == 0)
				if isBuiltinReject(member) {
					if isLeading {
						droppedLeadingReject[i] = true
					}
					continue
				}
				if member == "" && isLeading {
					if childIdx, ok := userGroupIndex[fixedLabel]; ok && droppedLeadingReject[childIdx] {
						droppedLeadingReject[i] = true
					}
				}
			}
			if expectsProxy && member != "" {
				if isAutoGroup {
					if isBuiltinDirect(member) {
						continue
					}
					if childIdx, ok := groupIndex[member]; ok && hasDirect[childIdx] {
						if !hasProxy[childIdx] {
							continue
						}
						member = ensureProxyOnlyClone(childIdx)
					}
				} else if memberDefaultIsDirect(member) {
					// 手选组仅延后默认路径为直连的成员（字面 DIRECT、纯直连子组、DIRECT 排首位的混合子组），保留 REJECT 与拒绝优先子组的原顺序
					deferredDirect = append(deferredDirect, member)
					continue
				}
			}
			add(member)
		}
		matchGroupNodes(*g, nodes, add)
		// 要求代理但零代理的父组不得保留任何可达直连的子组（防止拒绝优先混合子组因客户端历史选择恢复直连）；
		// 将这类子组折叠为字面 REJECT（sing-box 中移除以触发空组 503），同时保持原独立子组不受影响。
		if expectsProxy && !isAutoGroup && !hasProxy[i] && hasDirect[i] {
			filtered := make([]string, 0, len(g.Proxies))
			seenFiltered := make(map[string]bool, len(g.Proxies))
			for _, m := range g.Proxies {
				if childIdx, ok := groupIndex[m]; ok && hasDirect[childIdx] {
					if !defaultIsDirect[childIdx] && format != FormatSingBox {
						m = "REJECT"
					} else {
						continue
					}
				}
				if m != "" && !seenFiltered[m] {
					filtered = append(filtered, m)
					seenFiltered[m] = true
				}
			}
			g.Proxies = filtered
			hasDirect[i] = false
		}
		// 自动调度组（url-test / fallback / load-balance）不保留直连备选；手选组在有可用代理时将延后直连附在末尾
		if hasProxy[i] && !isAutoGroup {
			for _, member := range deferredDirect {
				add(member)
			}
		}
		if len(g.Proxies) > 0 {
			if isAutoGroup {
				defaultIsDirect[i] = hasDirect[i]
			} else {
				defaultIsDirect[i] = memberDefaultIsDirect(g.Proxies[0])
			}
			// sing-box 跳过首位 REJECT 后无法在 selector 内表达默认拒绝（无论剩余成员是 direct 还是代理），
			// 清空该组：主组将返回 ErrNoGroupMembers (503)，子组不生成误转发/误直连选择器且引用它的规则自动走 action: reject。
			if format == FormatSingBox && droppedLeadingReject[i] {
				g.Proxies = nil
				hasProxy[i] = false
				hasDirect[i] = false
				defaultIsDirect[i] = false
				continue
			}
			targets[g.Name] = g.Name
		}
	}
	if len(extraGroups) > 0 {
		groups = append(groups, extraGroups...)
		compiled.groups = groups
		compiled.hasProxy = hasProxy
	}
	// --- 空的子组从候选中移除，不允许它变成优先直连路径 ---
	if len(groups[0].Proxies) == 0 {
		if format == FormatSingBox {
			if droppedLeadingReject[0] {
				return compiledGroups{}, fmt.Errorf("%w: sing-box 策略组不支持将 REJECT 作为默认成员", ErrNoGroupMembers)
			}
			return compiledGroups{}, ErrNoGroupMembers
		}
		groups[0].Type = "select"
		groups[0].Proxies = []string{"REJECT"}
		targets[groups[0].Name] = groups[0].Name
	}
	return compiled, nil
}
