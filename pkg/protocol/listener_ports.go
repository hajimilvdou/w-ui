package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
)

// ErrCustomTCPConflict 表示启用的自定义转发规则无法同时生效。
var ErrCustomTCPConflict = errors.New("自定义 TCP 转发冲突")

// EffectiveID 为未指定编号的旧规则生成与节点一致的标识，index 从零开始。
func (cp CustomBrutalPort) EffectiveID(index int) string {
	if id := strings.TrimSpace(cp.ID); id != "" {
		return id
	}
	return fmt.Sprintf("custom-%d-%d", cp.ListenPort, index+1)
}

// SameListener 判断同一编号的规则能否沿用原监听，仅策略变化时支持热更新。
func (cp CustomBrutalPort) SameListener(other CustomBrutalPort) bool {
	return cp.ListenPort == other.ListenPort && cp.TargetAddr == other.TargetAddr && cp.ProxyProtocol == other.ProxyProtocol
}

// ValidTCPForwardTarget 仅检查转发目标格式，不在面板或节点上解析域名。
func ValidTCPForwardTarget(target string) bool {
	host, port, err := net.SplitHostPort(target)
	if err != nil || host == "" {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return false
	}

	// --- IPv6 需要方括号，保留链路本地地址的接口名 ---
	if target[0] == '[' {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is6() && !strings.ContainsAny(ip.Zone(), " /\\@%\x00\t\r\n")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Is4()
	}

	// --- 支持单标签主机名、内部服务名和带根点的完整域名 ---
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 {
		return false
	}
	named := false
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			switch {
			case unicode.IsLetter(r) || r == '_' || r == '-':
				named = true
			case r < '0' || r > '9':
				return false
			}
		}
	}
	return named
}

// ValidateEndpoint 检查单条规则的监听和目标地址，index 从零开始。
func (cp CustomBrutalPort) ValidateEndpoint(index int) error {
	if cp.ListenPort < 1 || cp.ListenPort > 65535 {
		return fmt.Errorf("%w：第 %d 条规则的监听端口必须在 1 到 65535 之间", ErrCustomTCPConflict, index+1)
	}
	if !ValidTCPForwardTarget(cp.TargetAddr) {
		return fmt.Errorf("%w：第 %d 条规则需要有效主机和 1 到 65535 的数字端口", ErrCustomTCPConflict, index+1)
	}
	return nil
}

// ValidateListenerPorts 在下发、应用、保存和恢复前检查节点将要使用的端口。
func (cfg *ConfigSyncPayload) ValidateListenerPorts() error {
	if cfg.MonitorOnly {
		return nil
	}
	if err := cfg.ValidatePortHopping(); err != nil {
		return err
	}
	return cfg.BrutalConfig.ValidateCustomTCPPorts(cfg.Inbounds)
}

// ValidateCustomTCPPorts 按实际启用的规则检查端口与标识，避免同名规则被节点覆盖。
func (cfg *NodeBrutalConfig) ValidateCustomTCPPorts(inbounds []InboundRuntimeSpec) error {
	if cfg == nil || len(cfg.CustomPorts) == 0 {
		return nil
	}
	ports := make(map[int]struct{}, len(cfg.CustomPorts))
	ids := make(map[string]int, len(cfg.CustomPorts))
	for i, cp := range cfg.CustomPorts {
		if !cp.Enabled {
			continue
		}
		if err := cp.ValidateEndpoint(i); err != nil {
			return err
		}
		if _, used := ports[cp.ListenPort]; used {
			return fmt.Errorf("%w：端口 %d 重复", ErrCustomTCPConflict, cp.ListenPort)
		}
		id := cp.EffectiveID(i)
		if prev, used := ids[id]; used {
			return fmt.Errorf("%w：第 %d 和第 %d 条规则编号相同", ErrCustomTCPConflict, prev, i+1)
		}
		ports[cp.ListenPort] = struct{}{}
		ids[id] = i + 1
	}
	for i := range inbounds {
		inb := &inbounds[i]
		if _, used := ports[inb.ListenPort]; used {
			if err := inb.CheckTCPPortAvailable(); err != nil {
				return err
			}
		}
	}
	return nil
}

// UsesTCPListener 判断入站是否需要 TCP 监听，包括额外的 TCP 接管。
func (inb *InboundRuntimeSpec) UsesTCPListener() bool {
	tcp, _, _ := inb.listenerNetworks()
	return tcp
}

// CheckTCPPortAvailable 判断当前入站的同号端口是否仍可用于自定义 TCP 转发。
func (inb *InboundRuntimeSpec) CheckTCPPortAvailable() error {
	if !inb.UsesTCPListener() {
		return nil
	}
	return fmt.Errorf("%w：入站 %q 已使用 TCP 端口 %d", ErrCustomTCPConflict, inb.Tag, inb.ListenPort)
}

// --- 仅在端口相同时解析配置。TCP 接管会额外创建公开监听，纯 UDP 入站可以复用端口号 ---
func (inb *InboundRuntimeSpec) listenerNetworks() (tcp, udp bool, listen string) {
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
	listen = strings.TrimSpace(opt.Listen)
	switch strings.ToLower(strings.TrimSpace(inb.Protocol)) {
	case "hysteria2", "hysteria":
		return false, true, listen
	case "ss", "ss2022", "shadowsocks", "shadowsocks2022":
		network := strings.ToLower(strings.TrimSpace(opt.Network))
		tcp = network != "udp" || ParseInboundBrutalSpec(inb.SettingsJSON).Enabled
		return tcp, network == "" || strings.Contains(network, "udp"), listen
	case "socks", "socks5":
		return true, opt.UDP, listen
	case "vless", "vmess", "trojan":
		switch strings.ToLower(strings.TrimSpace(opt.Stream.Network)) {
		case "kcp", "mkcp", "quic", "hysteria":
			return ParseInboundBrutalSpec(inb.SettingsJSON).Enabled, true, listen
		}
	}
	return true, false, listen
}
