package protocol

import (
	"bytes"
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

// ErrEntryListen 表示监听地址无法用于指定的入口模式。
var ErrEntryListen = errors.New("监听地址无效或与入口 IP 模式冲突")

// EntryListenHost 统一面板校验和节点绑定规则，空返回值表示使用默认监听地址。
func (mode IPStackMode) EntryListenHost(value any) (string, error) {
	host, ok := value.(string)
	if !ok && value != nil {
		return "", ErrEntryListen
	}
	host = strings.TrimSpace(host)
	switch mode {
	case "", IPModeDualPreferV4, IPModeDualPreferV6:
		return host, nil
	case IPModeV4Only, IPModeV6Only:
	default:
		return "", ErrEntryListen
	}
	v6 := mode == IPModeV6Only
	if strings.EqualFold(host, "localhost") {
		if v6 {
			return netip.IPv6Loopback().String(), nil
		}
		return netip.AddrFrom4([4]byte{127, 0, 0, 1}).String(), nil
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		// --- 域名由对应地址族的监听器解析，校验阶段不查询 DNS ---
		return host, nil
	}
	addr = addr.Unmap()
	// --- 切换模式时兼容旧通配符，具体地址不能被扩大为全网监听 ---
	if addr.IsUnspecified() {
		return "", nil
	}
	if addr.Is6() != v6 {
		return "", ErrEntryListen
	}
	return addr.String(), nil
}

// ErrInboundSettings 表示入站设置不是有效对象，不向外返回可能包含密钥的原文。
var ErrInboundSettings = errors.New("入站设置必须是有效的 JSON 对象")

// --- 省略监听地址时采用默认值，显式传入空值则拒绝 ---
type listenOverride struct {
	host *string
}

func (v *listenOverride) UnmarshalJSON(data []byte) error {
	if json.Unmarshal(data, &v.host) != nil || v.host == nil || strings.TrimSpace(*v.host) == "" {
		return ErrEntryListen
	}
	return nil
}

func readListenOverride(raw json.RawMessage) (string, error) {
	var opt struct {
		Listen listenOverride   `json:"listen"`
		Stream *json.RawMessage `json:"streamSettings"`
		Brutal *json.RawMessage `json:"tcpBrutal"`
	}
	// --- 旧同步帧用 null 表示未配置。对象内的重复字段必须在转成 map 前拦截 ---
	if len(raw) != 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if err := UnmarshalUniqueObject(raw, &opt); err != nil {
			if errors.Is(err, ErrEntryListen) {
				return "", err
			}
			return "", ErrInboundSettings
		}
	}
	// --- 仅检查面板会读取或改写的子对象，保留第三方扩展字段的原有语义 ---
	if opt.Stream != nil {
		var stream struct {
			TLS *json.RawMessage `json:"tlsSettings"`
		}
		if UnmarshalUniqueObject(*opt.Stream, &stream) != nil ||
			(stream.TLS != nil && UnmarshalUniqueObject(*stream.TLS, &struct{}{}) != nil) {
			return "", ErrInboundSettings
		}
	}
	if opt.Brutal != nil && UnmarshalUniqueObject(*opt.Brutal, &struct{}{}) != nil {
		return "", ErrInboundSettings
	}
	if opt.Listen.host == nil {
		return "", nil
	}
	return *opt.Listen.host, nil
}

// ValidateEntryListen 在配置写入或下发前拦截与入口模式冲突的地址。
func (inb *InboundRuntimeSpec) ValidateEntryListen() error {
	host, err := readListenOverride(inb.SettingsJSON)
	if err != nil {
		return err
	}
	_, err = inb.EntryIPMode.EntryListenHost(host)
	return err
}

// DecodeInboundSettings 统一证书生成和节点编译的监听字段，并保留其他设置的数字精度。
func DecodeInboundSettings(raw json.RawMessage) (map[string]any, error) {
	extra := map[string]any{}
	if len(raw) == 0 {
		return extra, nil
	}
	host, err := readListenOverride(raw)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&extra) != nil || extra == nil {
		return nil, ErrInboundSettings
	}
	if host != "" {
		for key := range extra {
			if key != "listen" && strings.EqualFold(key, "listen") {
				delete(extra, key)
				extra["listen"] = host
				break
			}
		}
	}
	return extra, nil
}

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
	_, ok := parseTCPForwardTarget(target)
	return ok
}

// --- 校验时顺便提取明确指向本机的端口，其他目标返回零，不做 DNS 查询 ---
func parseTCPForwardTarget(target string) (localPort int, ok bool) {
	host, port, err := net.SplitHostPort(target)
	if err != nil || host == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return 0, false
	}

	// --- IPv6 需要方括号，保留链路本地地址的接口名 ---
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is6() != (target[0] == '[') || strings.ContainsAny(ip.Zone(), " /\\@%\x00\t\r\n") {
			return 0, false
		}
		ip = ip.WithZone("").Unmap()
		if ip.IsLoopback() || ip.IsUnspecified() {
			return int(n), true
		}
		return 0, true
	}
	if target[0] == '[' {
		return 0, false
	}

	// --- 支持单标签主机名、内部服务名和带根点的完整域名 ---
	host = strings.TrimSuffix(host, ".")
	if strings.EqualFold(host, "localhost") {
		return int(n), true
	}
	if len(host) > 253 {
		return 0, false
	}
	named := false
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return 0, false
		}
		for _, r := range label {
			switch {
			case unicode.IsLetter(r) || r == '_' || r == '-':
				named = true
			case r < '0' || r > '9':
				return 0, false
			}
		}
	}
	return 0, named
}

// ValidateEndpoint 检查单条规则的监听和目标地址，index 从零开始。
func (cp CustomBrutalPort) ValidateEndpoint(index int) error {
	_, err := cp.localTargetPort(index)
	return err
}

func (cp CustomBrutalPort) localTargetPort(index int) (int, error) {
	if cp.ListenPort < 1 || cp.ListenPort > 65535 {
		return 0, fmt.Errorf("%w：第 %d 条规则的监听端口必须在 1 到 65535 之间", ErrCustomTCPConflict, index+1)
	}
	next, ok := parseTCPForwardTarget(cp.TargetAddr)
	if !ok {
		return 0, fmt.Errorf("%w：第 %d 条规则需要有效主机和 1 到 65535 的数字端口", ErrCustomTCPConflict, index+1)
	}
	return next, nil
}

// ValidateListenerPorts 在下发、应用、保存和恢复前检查节点将要使用的端口。
func (cfg *ConfigSyncPayload) ValidateListenerPorts() error {
	if cfg.MonitorOnly {
		return nil
	}
	for i := range cfg.Inbounds {
		if err := cfg.Inbounds[i].ValidateEntryListen(); err != nil {
			return fmt.Errorf("入站 %q：%w", cfg.Inbounds[i].Tag, err)
		}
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
	type hop struct{ next, visitedFrom int }
	ports := make(map[int]hop, len(cfg.CustomPorts))
	ids := make(map[string]int, len(cfg.CustomPorts))
	for i, cp := range cfg.CustomPorts {
		if !cp.Enabled {
			continue
		}
		next, err := cp.localTargetPort(i)
		if err != nil {
			return err
		}
		if _, used := ports[cp.ListenPort]; used {
			return fmt.Errorf("%w：端口 %d 重复", ErrCustomTCPConflict, cp.ListenPort)
		}
		id := cp.EffectiveID(i)
		if prev, used := ids[id]; used {
			return fmt.Errorf("%w：第 %d 和第 %d 条规则编号相同", ErrCustomTCPConflict, prev, i+1)
		}
		ports[cp.ListenPort] = hop{next: next}
		ids[id] = i + 1
	}

	// --- 每条规则只有一个出口。同一路径再次到达才是循环，汇入已查过的路径直接结束 ---
	for _, cp := range cfg.CustomPorts {
		if !cp.Enabled {
			continue
		}
		for port := cp.ListenPort; port != 0; {
			h := ports[port]
			if h.visitedFrom == cp.ListenPort {
				return fmt.Errorf("%w：端口 %d 存在本机转发循环", ErrCustomTCPConflict, port)
			}
			if h.next == 0 || h.visitedFrom != 0 {
				break
			}
			h.visitedFrom = cp.ListenPort
			ports[port] = h
			port = h.next
		}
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

// ListenerTransports 返回配置实际占用的传输协议，供向导和运行时共用。
func (inb *InboundRuntimeSpec) ListenerTransports() (tcp, udp bool) {
	tcp, udp, _ = inb.listenerNetworks()
	return tcp, udp
}

// --- TCP 接管会额外创建公开监听，纯 UDP 入站可以复用端口号 ---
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
