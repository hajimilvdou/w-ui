package protocol

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// ErrPortHopRange 可直接返回给面板，不回显用户输入的原始内容。
var ErrPortHopRange = errors.New("跳跃端口范围应为 1 到 65535 之间的两个递增整数，例如 20000-29999，留空可关闭")

// ErrPortHopTarget 表示跳跃规则指向的入站监听端口无效。
var ErrPortHopTarget = errors.New("跳跃目标端口必须在 1 到 65535 之间")

// ErrPortHopConflict 表示同一地址族的跳跃规则会截走其他入站的 UDP 流量。
var ErrPortHopConflict = errors.New("跳跃端口冲突")

// ParsePortHopRange 解析非空的十进制端口区间，允许分隔符两侧有空格。
func ParsePortHopRange(spec string) (int, int, error) {
	left, right, ok := strings.Cut(spec, "-")
	if !ok {
		return 0, 0, ErrPortHopRange
	}
	start, err := strconv.ParseUint(strings.TrimSpace(left), 10, 16)
	if err != nil || start == 0 {
		return 0, 0, ErrPortHopRange
	}
	end, err := strconv.ParseUint(strings.TrimSpace(right), 10, 16)
	if err != nil || start >= end {
		return 0, 0, ErrPortHopRange
	}
	return int(start), int(end), nil
}

// PortHopPorts 返回生效的跳跃端口区间。零值表示此入站无需跳跃规则。
func (inb *InboundRuntimeSpec) PortHopPorts() (int, int, error) {
	if strings.TrimSpace(inb.PortHopRange) == "" {
		return 0, 0, nil
	}
	switch strings.ToLower(strings.TrimSpace(inb.Protocol)) {
	case "hysteria", "hysteria2":
	default:
		return 0, 0, nil
	}
	start, end, err := ParsePortHopRange(inb.PortHopRange)
	if err != nil {
		return 0, 0, fmt.Errorf("入站 %q 的%w", inb.Tag, err)
	}
	if inb.ListenPort < 1 || inb.ListenPort > 65535 {
		return 0, 0, fmt.Errorf("入站 %q 的%w", inb.Tag, ErrPortHopTarget)
	}
	return start, end, nil
}

// PortHopFamilies 返回跳跃规则覆盖的地址族，双栈偏好不限制入口。
func (mode IPStackMode) PortHopFamilies() (ipv4, ipv6 bool) {
	return mode != IPModeV6Only, mode != IPModeV4Only
}

type hopSpan struct {
	start, end int
	owner      *InboundRuntimeSpec
}

// ValidatePortHopping 在下发、应用和恢复之前检查整批入站，避免部分生效。
func (cfg *ConfigSyncPayload) ValidatePortHopping() error {
	if cfg.MonitorOnly {
		return nil
	}
	var v4, v6 []hopSpan
	for i := range cfg.Inbounds {
		inb := &cfg.Inbounds[i]
		start, end, err := inb.PortHopPorts()
		if err != nil {
			return err
		}
		if start == 0 {
			continue
		}
		span := hopSpan{start, end, inb}
		use4, use6 := inb.EntryIPMode.PortHopFamilies()
		if use4 {
			v4 = append(v4, span)
		}
		if use6 {
			v6 = append(v6, span)
		}
	}
	if err := cfg.checkHopSpans(v4, false); err != nil {
		return err
	}
	return cfg.checkHopSpans(v6, true)
}

// --- 闭区间排序后只需检查相邻范围，普通监听端口用二分查找，不展开整段端口 ---
func (cfg *ConfigSyncPayload) checkHopSpans(spans []hopSpan, ipv6 bool) error {
	if len(spans) == 0 {
		return nil
	}
	conflict := func(port int, a, b *InboundRuntimeSpec) error {
		family := "IPv4"
		if ipv6 {
			family = "IPv6"
		}
		return fmt.Errorf("%w：入站 %q 和 %q 同时使用 %s UDP %d", ErrPortHopConflict, a.Tag, b.Tag, family, port)
	}
	slices.SortFunc(spans, func(a, b hopSpan) int { return cmp.Compare(a.start, b.start) })
	for i := 1; i < len(spans); i++ {
		prev, next := spans[i-1], spans[i]
		if next.start <= prev.end {
			return conflict(next.start, prev.owner, next.owner)
		}
	}
	for i := range cfg.Inbounds {
		inb := &cfg.Inbounds[i]
		j := sort.Search(len(spans), func(j int) bool { return spans[j].end >= inb.ListenPort })
		if j == len(spans) || spans[j].start > inb.ListenPort || spans[j].owner == inb {
			continue
		}
		if inb.listensOnUDP(ipv6) {
			return conflict(inb.ListenPort, spans[j].owner, inb)
		}
	}
	return nil
}

// --- 仅在监听端口落入别人的范围时解析设置。与内核编译器的协议默认值保持一致 ---
func (inb *InboundRuntimeSpec) listensOnUDP(ipv6 bool) bool {
	var opt struct {
		Listen  string `json:"listen"`
		Network string `json:"network"`
		UDP     bool   `json:"udp"`
		Stream  struct {
			Network string `json:"network"`
		} `json:"streamSettings"`
	}
	if len(inb.SettingsJSON) > 0 {
		_ = json.Unmarshal(inb.SettingsJSON, &opt)
	}
	v4, v6 := inb.EntryIPMode.PortHopFamilies()
	if addr, err := netip.ParseAddr(strings.TrimSpace(opt.Listen)); err == nil {
		addr = addr.Unmap()
		if addr.IsLoopback() {
			return false
		}
		if addr != netip.IPv6Unspecified() {
			v4, v6 = addr.Is4(), addr.Is6()
		}
	}
	if ipv6 && !v6 || !ipv6 && !v4 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(inb.Protocol)) {
	case "hysteria2", "hysteria":
		return true
	case "ss", "ss2022", "shadowsocks", "shadowsocks2022":
		return strings.TrimSpace(opt.Network) == "" || strings.Contains(strings.ToLower(opt.Network), "udp")
	case "socks", "socks5":
		return opt.UDP
	case "vless", "vmess", "trojan":
		switch strings.ToLower(strings.TrimSpace(opt.Stream.Network)) {
		case "kcp", "mkcp", "quic", "hysteria":
			return true
		}
	}
	return false
}
