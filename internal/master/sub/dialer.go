package sub

import "strings"

func (n *ProxyNodeIR) requiresDialer() bool {
	return n.DialerKey != "" || n.DialerProxy != ""
}

// IsProxyProtocol 只允许真正的代理协议，阻止外部订阅把 direct / reject / 未知出站混充为代理节点。
func IsProxyProtocol(proto string) bool {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "vless", "vmess", "trojan", "anytls", "hysteria2", "ss", "ss2022", "shadowsocks", "socks", "socks5", "http":
		return true
	default:
		return false
	}
}

func isProxyProtocol(proto string) bool { return IsProxyProtocol(proto) }

// --- 节点和链路入口按协议与传输层共同检查，不能把非代理出站、核心不支持的传输或 TLS SOCKS 降级成普通连接 ---
func (format ClientFormat) supportsNode(n *ProxyNodeIR) bool {
	if n == nil {
		return false
	}
	proto := strings.ToLower(strings.TrimSpace(n.Protocol))
	if !isProxyProtocol(proto) {
		return false
	}
	netType := strings.ToLower(strings.TrimSpace(n.Network))
	switch format {
	case FormatSurge:
		return isSurgeSupportedNode(n)
	case FormatSingBox:
		if n.TLS && (proto == "socks" || proto == "socks5") {
			return false
		}
		switch netType {
		case "", "tcp", "ws", "httpupgrade", "grpc":
			return true
		default:
			return false
		}
	case FormatClash:
		switch netType {
		case "", "tcp", "ws", "httpupgrade", "grpc":
			return true
		case "xhttp":
			// Mihomo 仅对 VLESS 支持 XHTTP 传输层
			return proto == "vless"
		default:
			return false
		}
	case FormatURI:
		return !n.TLS || !(proto == "socks" || proto == "socks5")
	default:
		return true
	}
}

// CountSupportedNodes 返回按目标格式过滤协议、传输层与链路依赖后实际可导出的逻辑节点数量。
func CountSupportedNodes(nodes []ProxyNodeIR, format ClientFormat) int {
	return checkAvailability(nodes, format, nil)
}

// Availability 只包含逻辑线路数量和跳过原因，绝不返回节点凭据。
type Availability struct {
	Count   int      `json:"count"`
	Skipped []string `json:"skipped,omitempty"`
}

// ClientAvailability 复用实际编译器的协议、前置依赖和双栈解析规则。
func ClientAvailability(nodes []ProxyNodeIR) map[ClientFormat]Availability {
	result := make(map[ClientFormat]Availability, 4)
	for _, format := range []ClientFormat{FormatClash, FormatSurge, FormatSingBox, FormatURI} {
		var a Availability
		a.Count = checkAvailability(nodes, format, func(name, reason string) { a.Skipped = append(a.Skipped, name+" · "+reason) })
		result[format] = a
	}
	return result
}

func checkAvailability(nodes []ProxyNodeIR, format ClientFormat, exclude func(string, string)) int {
	if len(nodes) == 0 {
		return 0
	}
	var missing func(string)
	if exclude != nil {
		missing = func(name string) { exclude(name, "前置线路不可用") }
	}
	prepared, names := prepareForClient(nodes, RenderOptions{Format: format}, missing)
	count := 0
	for i := range prepared {
		n := &prepared[i]
		reason := ""
		switch {
		case !format.supportsNode(n):
			reason = "此格式不支持该协议或传输方式"
		case format == FormatURI && n.requiresDialer():
			reason = "普通链接无法包含前置线路"
		default:
			if endpoints, _ := names.expand(*n); len(endpoints) > 0 {
				count++
				continue
			}
			reason = "没有可用的入口地址"
		}
		if exclude != nil {
			exclude(n.Name, reason)
		}
	}
	return count
}

// ResolveDialers 原地绑定当前列表中的前置节点，移除依赖缺失、重名不明或成环的链路。
// 外部来源在应用套餐别名前单独调用一次，筛选授权节点后再次检查完整依赖。
func ResolveDialers(nodes []ProxyNodeIR) []ProxyNodeIR {
	return resolveDialers(nodes, nodes, "", nil)
}

func resolveDialers(original, out []ProxyNodeIR, format ClientFormat, missing func(string)) []ProxyNodeIR {
	if !hasDialers(out) {
		return out
	}
	queue, children := dialerDependencies(original, out)
	// --- 从没有前置依赖的节点向后遍历，每条边最多处理一次，环和断链均不可达 ---
	ready := make([]bool, len(out))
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
		} else if missing != nil {
			missing(out[i].Name)
		}
	}
	clear(out[len(kept):])
	return kept
}

func hasDialers(out []ProxyNodeIR) bool {
	for i := range out {
		if out[i].requiresDialer() {
			return true
		}
	}
	return false
}

// DialerDependencies 按来源内的原始名称或引用返回入口下标及各自的直接下游。
// 从入口遍历时不会进入断链或环，适合在不修改节点顺序的情况下核对历史引用。
func DialerDependencies(nodes []ProxyNodeIR) ([]int, map[int][]int) {
	if !hasDialers(nodes) {
		roots := make([]int, len(nodes))
		for i := range roots {
			roots[i] = i
		}
		return roots, nil
	}
	return dialerDependencies(nodes, nodes)
}

func dialerDependencies(original, out []ProxyNodeIR) ([]int, map[int][]int) {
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

	children := make(map[int][]int)
	queue := make([]int, 0, len(out))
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
	return queue, children
}
