package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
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

func parseListenOverrideValue(data json.RawMessage) (string, error) {
	var host *string
	if json.Unmarshal(data, &host) != nil || host == nil || strings.TrimSpace(*host) == "" {
		return "", ErrEntryListen
	}
	return *host, nil
}

// --- 仅校验面板会读取或改写的子对象结构，保留第三方扩展字段语义 ---
func validateStreamSettingsObject(raw json.RawMessage) bool {
	seen := make(map[string]struct{})
	return validObjectFields(raw, func(name string, value json.RawMessage) bool {
		key := foldFieldKey(name)
		if _, exists := seen[key]; exists {
			return false
		}
		seen[key] = struct{}{}
		if strings.EqualFold(name, "tlsSettings") {
			if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return true
			}
			return UnmarshalUniqueObject(value, &struct{}{}) == nil
		}
		return true
	})
}

func validateNestedSettingsField(name string, value json.RawMessage) bool {
	trimmed := bytes.TrimSpace(value)
	switch {
	case strings.EqualFold(name, "streamSettings"):
		if bytes.Equal(trimmed, []byte("null")) {
			return true
		}
		return validateStreamSettingsObject(trimmed)
	case strings.EqualFold(name, "tcpBrutal"):
		if bytes.Equal(trimmed, []byte("null")) {
			return true
		}
		return UnmarshalUniqueObject(trimmed, &struct{}{}) == nil
	default:
		return true
	}
}

// ValidateInboundSettingsObject 校验入站设置对象结构（含受控子对象）并提取可选监听地址覆盖。
// allowNull 仅用于兼容旧同步帧中的 null；管理接口必须传 false。
func ValidateInboundSettingsObject(raw json.RawMessage, allowNull bool) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if allowNull {
			return "", nil
		}
		return "", ErrInboundSettings
	}
	if bytes.Equal(trimmed, []byte("null")) {
		if allowNull {
			return "", nil
		}
		return "", ErrInboundSettings
	}
	seen := make(map[string]struct{})
	var listenHost string
	var listenErr error
	ok := validObjectFields(trimmed, func(name string, value json.RawMessage) bool {
		key := foldFieldKey(name)
		if _, exists := seen[key]; exists {
			if key == "LISTEN" {
				listenErr = ErrEntryListen
			}
			return false
		}
		seen[key] = struct{}{}
		if strings.EqualFold(name, "listen") {
			host, err := parseListenOverrideValue(value)
			if err != nil {
				listenErr = err
				return false
			}
			listenHost = host
			return true
		}
		return validateNestedSettingsField(name, value)
	})
	if !ok {
		if listenErr != nil {
			return "", listenErr
		}
		return "", ErrInboundSettings
	}
	return listenHost, nil
}

// ValidateEntryListen 在配置写入或下发前拦截与入口模式冲突的地址。
func (inb *InboundRuntimeSpec) ValidateEntryListen() error {
	host, err := ValidateInboundSettingsObject(inb.SettingsJSON, true)
	if err != nil {
		return err
	}
	_, err = inb.EntryIPMode.EntryListenHost(host)
	return err
}

// DecodeInboundSettings 单遍校验入站设置并保留数字精度，同时规范化监听字段大小写。
func DecodeInboundSettings(raw json.RawMessage) (map[string]any, error) {
	extra := map[string]any{}
	if len(raw) == 0 {
		return extra, nil
	}
	if !utf8.Valid(raw) {
		return nil, ErrInboundSettings
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, ErrInboundSettings
	}
	seen := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		name, ok := tok.(string)
		if err != nil || !ok {
			return nil, ErrInboundSettings
		}
		key := foldFieldKey(name)
		if _, exists := seen[key]; exists {
			if key == "LISTEN" {
				return nil, ErrEntryListen
			}
			return nil, ErrInboundSettings
		}
		seen[key] = struct{}{}
		switch {
		case strings.EqualFold(name, "listen"):
			var rawVal json.RawMessage
			if dec.Decode(&rawVal) != nil {
				return nil, ErrInboundSettings
			}
			host, err := parseListenOverrideValue(rawVal)
			if err != nil {
				return nil, err
			}
			extra["listen"] = host
		case strings.EqualFold(name, "streamSettings"), strings.EqualFold(name, "tcpBrutal"):
			var rawVal json.RawMessage
			if dec.Decode(&rawVal) != nil || !validateNestedSettingsField(name, rawVal) {
				return nil, ErrInboundSettings
			}
			sub := json.NewDecoder(bytes.NewReader(rawVal))
			sub.UseNumber()
			var decoded any
			if sub.Decode(&decoded) != nil {
				return nil, ErrInboundSettings
			}
			extra[name] = decoded
		default:
			var decoded any
			if dec.Decode(&decoded) != nil {
				return nil, ErrInboundSettings
			}
			extra[name] = decoded
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil, ErrInboundSettings
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrInboundSettings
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
	tcp, _, _ := inb.ListenerNetworks()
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
	tcp, udp, _ = inb.ListenerNetworks()
	return tcp, udp
}

// WildcardFamilies 仅返回对外通配监听的地址族。切换单栈后，旧通配地址按新模式绑定。
func (mode IPStackMode) WildcardFamilies(listen string) (v4, v6 bool) {
	host, err := mode.EntryListenHost(listen)
	if err != nil {
		return false, false
	}
	switch host {
	case "", "::":
		return mode.PortHopFamilies()
	case "0.0.0.0":
		return true, false
	default:
		return false, false
	}
}

// ListenerNetworks 统一端口冲突检查和防火墙的监听范围，含 TCP 接管。
func (inb *InboundRuntimeSpec) ListenerNetworks() (tcp, udp bool, listen string) {
	var opt struct {
		Listen  string `json:"listen"`
		Network string `json:"network"`
		UDP     bool   `json:"udp"`
		Stream  struct {
			Network string `json:"network"`
		} `json:"streamSettings"`
		Brutal struct {
			Enabled bool `json:"enabled"`
		} `json:"tcpBrutal"`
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
		tcp = network != "udp" || opt.Brutal.Enabled
		return tcp, network == "" || strings.Contains(network, "udp"), listen
	case "socks", "socks5":
		return true, opt.UDP, listen
	case "vless", "vmess", "trojan":
		switch strings.ToLower(strings.TrimSpace(opt.Stream.Network)) {
		case "kcp", "mkcp", "quic", "hysteria":
			return opt.Brutal.Enabled, true, listen
		}
	}
	return true, false, listen
}
