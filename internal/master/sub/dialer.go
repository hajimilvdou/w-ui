package sub

import "strings"

func (n *ProxyNodeIR) requiresDialer() bool {
	return n.DialerKey != "" || n.DialerProxy != ""
}

// --- 节点和链路入口按相同条件检查，不能把要求 TLS 的 SOCKS 降级成普通连接 ---
func (format ClientFormat) supportsNode(n *ProxyNodeIR) bool {
	switch format {
	case FormatSurge:
		return isSurgeSupportedProtocol(n.Protocol)
	case FormatSingBox, FormatURI:
		return !n.TLS || !(strings.EqualFold(n.Protocol, "socks") || strings.EqualFold(n.Protocol, "socks5"))
	default:
		return true
	}
}

// ResolveDialers 原地绑定当前列表中的前置节点，移除依赖缺失、重名不明或成环的链路。
// 外部来源在应用套餐别名前单独调用一次，筛选授权节点后再次检查完整依赖。
func ResolveDialers(nodes []ProxyNodeIR) []ProxyNodeIR {
	return resolveDialers(nodes, nodes, "")
}

func resolveDialers(original, out []ProxyNodeIR, format ClientFormat) []ProxyNodeIR {
	hasLinks := false
	for i := range out {
		if out[i].requiresDialer() {
			hasLinks = true
			break
		}
	}
	if !hasLinks {
		return out
	}

	// --- 只允许唯一引用。已绑定的目录项即使缺失，也不能按同名节点替代 ---
	byKey := make(map[string]int)
	byName := make(map[string]int)
	index := func(items map[string]int, key string, i int) {
		if key == "" {
			return
		}
		if _, exists := items[key]; exists {
			i = -1
		}
		items[key] = i
	}
	for i := range original {
		index(byKey, original[i].NodeKey, i)
		index(byName, strings.TrimSpace(original[i].Name), i)
	}

	// --- 从没有前置依赖的节点向后遍历，每条边最多处理一次，环和断链均不可达 ---
	children := make(map[int][]int)
	queue := make([]int, 0, len(out))
	ready := make([]bool, len(out))
	for i := range out {
		n := &out[i]
		if !n.requiresDialer() {
			queue = append(queue, i)
			continue
		}
		var parent int
		var ok bool
		if n.DialerKey != "" {
			parent, ok = byKey[n.DialerKey]
		} else {
			parent, ok = byName[strings.TrimSpace(n.DialerProxy)]
		}
		if ok && parent >= 0 {
			children[parent] = append(children[parent], i)
		}
	}
	for head := 0; head < len(queue); head++ {
		i := queue[head]
		ready[i] = true
		if len(children[i]) == 0 || !format.supportsNode(&out[i]) {
			continue
		}
		if endpoints, _ := out[i].ExpandDualStackEntry(); len(endpoints) == 0 {
			continue
		}
		for _, child := range children[i] {
			out[child].DialerKey = out[i].NodeKey
			out[child].DialerProxy = out[i].Name
			queue = append(queue, child)
		}
	}

	kept := out[:0]
	for i, valid := range ready {
		if valid {
			kept = append(kept, out[i])
		}
	}
	clear(out[len(kept):])
	return kept
}
