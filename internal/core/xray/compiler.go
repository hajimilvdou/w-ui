package xray

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"

	xcore "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"

	"w-ui/pkg/protocol"
)

const (
	OutboundDirectV4   = "direct-v4"
	OutboundDirectV6   = "direct-v6"
	OutboundDirectV4V6 = "direct-v4v6"
	OutboundDirectV6V4 = "direct-v6v4"
	OutboundBlock      = "block"
)

// CompiledConfig holds the compiled Xray protobuf config plus per-inbound metadata
// required by WuiDispatcher (InboundID and chain attribution).
type CompiledConfig struct {
	ProtoConfig    *xcore.Config
	RawJSON        []byte
	TagMeta        map[string]inboundMeta
	anyTLSInbounds []protocol.InboundRuntimeSpec
}

// EgressCapabilities reports actual live IPv4/IPv6 internet reachability probed on the VPS.
type EgressCapabilities struct {
	HasIPv4 bool
	HasIPv6 bool
}

// ExitOutboundTag maps W-UI ExitIPMode to the corresponding Xray Freedom outbound tag assuming full dual-stack.
func ExitOutboundTag(mode protocol.IPStackMode) string {
	switch mode {
	case protocol.IPModeV4Only:
		return OutboundDirectV4
	case protocol.IPModeV6Only:
		return OutboundDirectV6
	case protocol.IPModeDualPreferV6:
		return OutboundDirectV6V4
	default:
		return OutboundDirectV4V6
	}
}

// ExitOutboundTagWithEgress maps W-UI ExitIPMode with true VPS-side auto-failover for dual_prefer_* modes:
// on an IPv4-only VPS, dual_prefer_v6 transparently degrades to direct-v4 so AAAA domains never hit ENETUNREACH;
// on an IPv6-only VPS, dual_prefer_v4 transparently degrades to direct-v6.
func ExitOutboundTagWithEgress(mode protocol.IPStackMode, cap EgressCapabilities) string {
	return ExitOutboundTag(effectiveExitMode(mode, cap))
}

// --- 直连路由和 AnyTLS 的多目标 UDP 解析必须使用同一个生效模式 ---
func effectiveExitMode(mode protocol.IPStackMode, cap EgressCapabilities) protocol.IPStackMode {
	switch mode {
	case protocol.IPModeV4Only, protocol.IPModeV6Only:
		return mode
	case protocol.IPModeDualPreferV6:
		if !cap.HasIPv6 && cap.HasIPv4 {
			return protocol.IPModeV4Only
		}
		return mode
	default:
		if !cap.HasIPv4 && cap.HasIPv6 {
			return protocol.IPModeV6Only
		}
		return protocol.IPModeDualPreferV4
	}
}

var (
	ipv6ListenOnce sync.Once
	ipv6ListenOK   bool
)

func hostSupportsIPv6Listen() bool {
	ipv6ListenOnce.Do(func() {
		ln, err := net.Listen("tcp6", "[::]:0")
		if err == nil {
			_ = ln.Close()
			ipv6ListenOK = true
			return
		}
		ln, err = net.Listen("tcp6", "[::1]:0")
		if err == nil {
			_ = ln.Close()
			ipv6ListenOK = true
		}
	})
	return ipv6ListenOK
}

// ListenAddressForEntry maps W-UI EntryIPMode to the default Xray inbound bind address.
func ListenAddressForEntry(mode protocol.IPStackMode) string {
	switch mode {
	case protocol.IPModeV4Only:
		return "0.0.0.0"
	case protocol.IPModeV6Only:
		return "::"
	default:
		// "::" accepts IPv6 and (via Linux dual-stack IPV6_V6ONLY=0) IPv4 simultaneously on one port.
		// Fall back to "0.0.0.0" when IPv6 is disabled in the host kernel (e.g. ipv6.disable=1).
		if hostSupportsIPv6Listen() {
			return "::"
		}
		return "0.0.0.0"
	}
}

// --- 旧版同步帧把未指定的 RawMessage 编码为 null，保留省略设置时的默认值 ---
func entrySettings(raw json.RawMessage) (map[string]any, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		raw = nil
	}
	return protocol.DecodeInboundSettings(raw)
}

// --- 原生入站、AnyTLS 和 TCP 接管共用入口选择，明确单栈时不探测宿主机 ---
func entryListener(mode protocol.IPStackMode, extra map[string]any) (network, host string, err error) {
	host, err = mode.EntryListenHost(extra["listen"])
	if err != nil {
		return "", "", err
	}
	if host == "" {
		host = ListenAddressForEntry(mode)
	}
	switch {
	case mode == protocol.IPModeV6Only:
		network = "tcp6"
	case mode == protocol.IPModeV4Only || host == netip.IPv4Unspecified().String():
		network = "tcp4"
	default:
		network = "tcp"
	}
	return network, host, nil
}

// CompileConfig translates W-UI's ConfigSyncPayload into an Xray-core protobuf Config assuming dual-stack.
func CompileConfig(cfg *protocol.ConfigSyncPayload) (*CompiledConfig, error) {
	return CompileConfigWithEgress(cfg, EgressCapabilities{HasIPv4: true, HasIPv6: true})
}

// CompileConfigWithEgress translates ConfigSyncPayload honoring real probed VPS IPv4/IPv6 egress failover.
func CompileConfigWithEgress(cfg *protocol.ConfigSyncPayload, egress EgressCapabilities) (*CompiledConfig, error) {
	if cfg == nil {
		return nil, fmt.Errorf("nil ConfigSyncPayload")
	}

	usersByID := make(map[uint]protocol.UserPolicy, len(cfg.Users))
	for _, u := range cfg.Users {
		if u.Enabled {
			usersByID[u.UserID] = u
		}
	}

	chainByInboundTag := make(map[string]protocol.ChainOutboundSpec, len(cfg.ChainOutbounds))
	for _, ch := range cfg.ChainOutbounds {
		chainByInboundTag[ch.TransitInboundTag] = ch
	}

	tagMeta := make(map[string]inboundMeta, len(cfg.Inbounds))
	var anyTLSInbounds []protocol.InboundRuntimeSpec
	inbounds := make([]map[string]any, 0, len(cfg.Inbounds))
	rules := make([]map[string]any, 0, len(cfg.Inbounds)+len(cfg.ChainOutbounds))

	for _, spec := range cfg.Inbounds {
		// --- 标签同时索引分发策略和监听器，覆盖会让旧监听器失去关闭入口 ---
		if _, exists := tagMeta[spec.Tag]; exists {
			return nil, fmt.Errorf("重复的入站标签 %q", spec.Tag)
		}
		chain, isChain := chainByInboundTag[spec.Tag]
		tagMeta[spec.Tag] = inboundMeta{
			InboundID:   spec.InboundID,
			IsChain:     isChain,
			EntryIPMode: spec.EntryIPMode,
		}

		// Routing rule is ALWAYS emitted — including for in-process AnyTLS inbounds whose streams
		// are dispatched directly into Xray via xcore.Dial with session.Inbound{Tag: spec.Tag}.
		targetOutbound := chain.OutboundTag
		if !isChain {
			spec.ExitIPMode = effectiveExitMode(spec.ExitIPMode, egress)
			targetOutbound = ExitOutboundTag(spec.ExitIPMode)
		}
		rules = append(rules, map[string]any{
			"type":        "field",
			"inboundTag":  []string{spec.Tag},
			"outboundTag": targetOutbound,
		})

		// AnyTLS listeners are served natively by anytlsManager (github.com/anytls/sing-anytls).
		if strings.EqualFold(strings.TrimSpace(spec.Protocol), "anytls") {
			extra, err := entrySettings(spec.SettingsJSON)
			if err == nil {
				_, err = spec.EntryIPMode.EntryListenHost(extra["listen"])
			}
			if err == nil {
				_, err = protocol.ResolveInboundCertificate(spec.Protocol, extra)
			}
			if err != nil {
				return nil, fmt.Errorf("compile inbound %q: %w", spec.Tag, err)
			}
			anyTLSInbounds = append(anyTLSInbounds, spec)
			continue
		}

		inbUsers := resolveInboundUsers(spec.UserIDs, usersByID, cfg.Users)
		inbObj, err := buildInboundJSON(spec, inbUsers)
		if err != nil {
			return nil, fmt.Errorf("compile inbound %q: %w", spec.Tag, err)
		}
		inbounds = append(inbounds, inbObj)
	}

	// Outbounds: 4 dual-stack ExitIPMode Freedom handlers + Blackhole + Chain landing outbounds.
	outbounds := []map[string]any{
		{"tag": OutboundDirectV4V6, "protocol": "freedom", "settings": map[string]any{"domainStrategy": "UseIPv4v6"}},
		{"tag": OutboundDirectV6V4, "protocol": "freedom", "settings": map[string]any{"domainStrategy": "UseIPv6v4"}},
		{"tag": OutboundDirectV4, "protocol": "freedom", "settings": map[string]any{"domainStrategy": "UseIPv4"}},
		{"tag": OutboundDirectV6, "protocol": "freedom", "settings": map[string]any{"domainStrategy": "UseIPv6"}},
		{"tag": OutboundBlock, "protocol": "blackhole", "settings": map[string]any{}},
	}
	seenOutbounds := make(map[string]struct{}, len(cfg.ChainOutbounds))
	for _, ch := range cfg.ChainOutbounds {
		if _, dup := seenOutbounds[ch.OutboundTag]; dup {
			continue
		}
		seenOutbounds[ch.OutboundTag] = struct{}{}
		outObj, err := buildChainOutboundJSON(ch)
		if err != nil {
			return nil, fmt.Errorf("compile chain outbound %q: %w", ch.OutboundTag, err)
		}
		outbounds = append(outbounds, outObj)
	}

	root := map[string]any{
		"log": map[string]any{
			"loglevel": "warning",
		},
		"policy": map[string]any{
			"levels": map[string]any{
				"0": map[string]any{
					"handshake":    4,
					"connIdle":     300,
					"uplinkOnly":   2,
					"downlinkOnly": 2,
				},
			},
		},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"routing": map[string]any{
			"domainStrategy": "AsIs",
			"rules":          rules,
		},
	}

	rawJSON, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("marshal xray json: %w", err)
	}

	var jsonConf conf.Config
	if err := json.Unmarshal(rawJSON, &jsonConf); err != nil {
		return nil, fmt.Errorf("parse xray conf.Config: %w", err)
	}
	pbConfig, err := jsonConf.Build()
	if err != nil {
		return nil, fmt.Errorf("build xray protobuf config: %w", err)
	}

	return &CompiledConfig{
		ProtoConfig:    pbConfig,
		RawJSON:        rawJSON,
		TagMeta:        tagMeta,
		anyTLSInbounds: anyTLSInbounds,
	}, nil
}

func resolveInboundUsers(allowedIDs []uint, activeByID map[uint]protocol.UserPolicy, all []protocol.UserPolicy) []protocol.UserPolicy {
	// Nil slice means no per-inbound ACL was specified (legacy/test fixture); allow all enabled users.
	// Explicit empty non-nil slice ([]uint{}) means zero users are authorized on this inbound.
	if allowedIDs == nil {
		res := make([]protocol.UserPolicy, 0, len(all))
		for _, u := range all {
			if u.Enabled {
				res = append(res, u)
			}
		}
		return res
	}
	res := make([]protocol.UserPolicy, 0, len(allowedIDs))
	for _, id := range allowedIDs {
		if u, ok := activeByID[id]; ok {
			res = append(res, u)
		}
	}
	return res
}

func buildInboundJSON(spec protocol.InboundRuntimeSpec, users []protocol.UserPolicy) (map[string]any, error) {
	extra, err := entrySettings(spec.SettingsJSON)
	if err != nil {
		return nil, err
	}

	_, listenAddr, err := entryListener(spec.EntryIPMode, extra)
	if err != nil {
		return nil, err
	}

	protoName := strings.ToLower(strings.TrimSpace(spec.Protocol))
	var xrayProto string
	var settings map[string]any

	switch protoName {
	case "vless":
		xrayProto = "vless"
		flow, _ := extra["flow"].(string)
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			c := map[string]any{
				"id":    u.UUID,
				"email": u.UUID, // Email carries canonical User UUID for WuiDispatcher accounting & limits
				"level": 0,
			}
			if flow != "" {
				c["flow"] = flow
			}
			clients = append(clients, c)
		}
		settings = map[string]any{
			"clients":    clients,
			"decryption": "none",
		}
		if fb, ok := extra["fallbacks"]; ok {
			settings["fallbacks"] = fb
		}

	case "trojan":
		xrayProto = "trojan"
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			clients = append(clients, map[string]any{
				"password": u.UUID,
				"email":    u.UUID,
				"level":    0,
			})
		}
		settings = map[string]any{
			"clients": clients,
		}
		if fb, ok := extra["fallbacks"]; ok {
			settings["fallbacks"] = fb
		}

	case "vmess":
		xrayProto = "vmess"
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			clients = append(clients, map[string]any{
				"id":    u.UUID,
				"email": u.UUID,
				"level": 0,
			})
		}
		settings = map[string]any{
			"clients": clients,
		}

	case "hysteria2", "hysteria":
		xrayProto = "hysteria"
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			clients = append(clients, map[string]any{
				"auth":  u.UUID,
				"email": u.UUID,
				"level": 0,
			})
		}
		settings = map[string]any{
			"version": 2,
			"clients": clients,
		}

	case "ss2022", "shadowsocks2022", "shadowsocks", "ss":
		xrayProto = "shadowsocks"
		method, _ := extra["method"].(string)
		if method == "" {
			method = "2022-blake3-aes-128-gcm"
		}
		network, _ := extra["network"].(string)
		if network == "" {
			network = "tcp,udp"
		}
		is2022 := strings.HasPrefix(strings.ToLower(method), "2022-")
		if is2022 {
			serverKey, _ := extra["password"].(string)
			if serverKey == "" {
				serverKey, _ = extra["serverKey"].(string)
			}
			clients := make([]map[string]any, 0, len(users)+1)
			for _, u := range users {
				pwd := protocol.DeriveSS2022UserKey(u.UUID, method)
				clients = append(clients, map[string]any{
					"password": pwd,
					"email":    u.UUID,
					"level":    0,
				})
			}
			if len(clients) == 0 {
				// Critical: Xray builds single-user ServerConfig (no UserManager!) when clients is empty,
				// which would break hot AddUser when the first user is later created on a fresh panel.
				clients = append(clients, map[string]any{
					"password": protocol.DeriveSS2022UserKey(randomPlaceholderSecret(), method),
					"email":    "__wui_placeholder__",
					"level":    0,
				})
			}
			settings = map[string]any{
				"method":   method,
				"password": serverKey,
				"network":  network,
				"clients":  clients,
			}
		} else {
			// Classic AEAD Shadowsocks (aes-256-gcm / aes-128-gcm / chacha20-ietf-poly1305):
			// Xray requires per-user `method` inside each client entry.
			clients := make([]map[string]any, 0, len(users))
			for _, u := range users {
				clients = append(clients, map[string]any{
					"method":   method,
					"password": protocol.DeriveProxyPassword(u.UUID),
					"email":    u.UUID,
					"level":    0,
				})
			}
			if len(clients) == 0 {
				// Prevent empty classic SS inbound error when node has zero active users yet.
				clients = append(clients, map[string]any{
					"method":   method,
					"password": randomPlaceholderSecret(),
					"email":    "__wui_placeholder__",
					"level":    0,
				})
			}
			settings = map[string]any{
				"network": network,
				"clients": clients,
			}
		}

	case "socks5", "socks":
		xrayProto = "socks"
		accounts := make([]map[string]any, 0, len(users))
		for _, u := range users {
			accounts = append(accounts, map[string]any{
				"user": u.UUID, // Xray sets inbound.User.Email = username -> full WuiDispatcher policy/billing!
				"pass": protocol.DeriveProxyPassword(u.UUID),
			})
		}
		if len(accounts) == 0 {
			// Security guard: NEVER leave a public SOCKS5 listener unauthenticated.
			accounts = append(accounts, map[string]any{
				"user": "__wui_locked__",
				"pass": randomPlaceholderSecret(),
			})
		}
		udpEnabled, _ := extra["udp"].(bool)
		settings = map[string]any{
			"auth":      "password",
			"accounts":  accounts,
			"udp":       udpEnabled,
			"userLevel": 0,
		}

	case "http":
		xrayProto = "http"
		accounts := make([]map[string]any, 0, len(users))
		for _, u := range users {
			accounts = append(accounts, map[string]any{
				"user": u.UUID, // Xray sets inbound.User.Email = username -> full WuiDispatcher policy/billing!
				"pass": protocol.DeriveProxyPassword(u.UUID),
			})
		}
		if len(accounts) == 0 {
			// Security guard: NEVER leave a public HTTP proxy unauthenticated.
			accounts = append(accounts, map[string]any{
				"user": "__wui_locked__",
				"pass": randomPlaceholderSecret(),
			})
		}
		settings = map[string]any{
			"accounts":  accounts,
			"userLevel": 0,
		}

	default:
		return nil, fmt.Errorf("unsupported inbound protocol %q", spec.Protocol)
	}

	obj := map[string]any{
		"tag":      spec.Tag,
		"listen":   listenAddr,
		"port":     spec.ListenPort,
		"protocol": xrayProto,
		"settings": settings,
		"sniffing": map[string]any{
			"enabled":      true,
			"destOverride": []string{"http", "tls", "quic"},
			"routeOnly":    true,
		},
	}

	ss, err := normalizeStreamSettings(spec, xrayProto, extra)
	if err != nil {
		return nil, err
	}
	wantProxyProto, _ := extra["__wui_accept_proxy_protocol"].(bool)
	so, _ := ss["sockopt"].(map[string]any)
	if wantProxyProto || spec.EntryIPMode == protocol.IPModeV6Only || spec.EntryIPMode == protocol.IPModeV4Only && so != nil {
		if ss == nil {
			ss = map[string]any{}
		}
		if so == nil {
			so = map[string]any{}
		}
		if wantProxyProto {
			so["acceptProxyProtocol"] = true
		}
		so["v6only"] = spec.EntryIPMode == protocol.IPModeV6Only
		ss["sockopt"] = so
	}
	if len(ss) > 0 {
		obj["streamSettings"] = ss
	}
	return obj, nil
}

func randomPlaceholderSecret() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func normalizeStreamSettings(spec protocol.InboundRuntimeSpec, xrayProto string, extra map[string]any) (map[string]any, error) {
	if xrayProto == "socks" || xrayProto == "http" {
		return nil, nil
	}

	ss := map[string]any{}
	if rawSS, ok := extra["streamSettings"].(map[string]any); ok {
		for k, v := range rawSS {
			ss[k] = v
		}
	}

	// Move shorthand streamSettings.path & host into transport-specific settings.
	shorthandPath, _ := ss["path"].(string)
	delete(ss, "path")
	shorthandHost, _ := ss["host"].(string)
	delete(ss, "host")
	if shorthandHost == "" {
		shorthandHost, _ = extra["host"].(string)
	}

	netName, _ := ss["network"].(string)
	if xrayProto == "hysteria" {
		netName = "hysteria"
		ss["network"] = "hysteria"
		if _, ok := ss["hysteriaSettings"]; !ok {
			ss["hysteriaSettings"] = map[string]any{"version": 2}
		}
		ss["security"] = "tls"

		// Optional Hysteria2 Salamander UDP obfuscation + Brutal Mbps via Xray finalmask.
		// Only emit finalmask when explicitly requested so plain Hysteria2 keeps a clean raw UDP socket.
		obfsPwd := firstString(extra, "obfsPassword", "obfs_password")
		upMbps := intFromAny(extra["upMbps"], intFromAny(extra["up_mbps"], 0))
		downMbps := intFromAny(extra["downMbps"], intFromAny(extra["down_mbps"], 0))
		if obfsPwd != "" || upMbps > 0 || downMbps > 0 {
			fm, _ := ss["finalmask"].(map[string]any)
			if fm == nil {
				fm = map[string]any{}
			}
			if obfsPwd != "" {
				fm["udp"] = []map[string]any{
					{
						"type":     "salamander",
						"settings": map[string]any{"password": obfsPwd},
					},
				}
			}
			if upMbps > 0 || downMbps > 0 {
				qp := map[string]any{"congestion": "brutal"}
				if upMbps > 0 {
					qp["brutalUp"] = fmt.Sprintf("%d mbps", upMbps)
				}
				if downMbps > 0 {
					qp["brutalDown"] = fmt.Sprintf("%d mbps", downMbps)
				}
				fm["quicParams"] = qp
			}
			ss["finalmask"] = fm
		}
	} else if netName == "" && (xrayProto == "vless" || xrayProto == "trojan" || xrayProto == "vmess") {
		netName = "tcp"
		ss["network"] = "tcp"
	}

	if shorthandPath != "" || shorthandHost != "" {
		switch strings.ToLower(netName) {
		case "ws":
			ws, _ := ss["wsSettings"].(map[string]any)
			if ws == nil {
				ws = map[string]any{}
			}
			if shorthandPath != "" {
				if _, has := ws["path"]; !has {
					ws["path"] = shorthandPath
				}
			}
			if shorthandHost != "" {
				if _, has := ws["host"]; !has {
					ws["host"] = shorthandHost
				}
			}
			ss["wsSettings"] = ws
		case "httpupgrade":
			hu, _ := ss["httpupgradeSettings"].(map[string]any)
			if hu == nil {
				hu = map[string]any{}
			}
			if shorthandPath != "" {
				if _, has := hu["path"]; !has {
					hu["path"] = shorthandPath
				}
			}
			if shorthandHost != "" {
				if _, has := hu["host"]; !has {
					hu["host"] = shorthandHost
				}
			}
			ss["httpupgradeSettings"] = hu
		case "xhttp":
			xh, _ := ss["xhttpSettings"].(map[string]any)
			if xh == nil {
				xh = map[string]any{}
			}
			if shorthandPath != "" {
				if _, has := xh["path"]; !has {
					xh["path"] = shorthandPath
				}
			}
			if shorthandHost != "" {
				if _, has := xh["host"]; !has {
					xh["host"] = shorthandHost
				}
			}
			ss["xhttpSettings"] = xh
		case "grpc":
			gr, _ := ss["grpcSettings"].(map[string]any)
			if gr == nil {
				gr = map[string]any{}
			}
			if shorthandPath != "" {
				if _, has := gr["serviceName"]; !has {
					gr["serviceName"] = strings.TrimPrefix(shorthandPath, "/")
				}
			}
			ss["grpcSettings"] = gr
		}
	}

	sec, _ := ss["security"].(string)
	if sec == "" && spec.TLSMode != "" && xrayProto != "shadowsocks" {
		sec = strings.ToLower(strings.TrimSpace(spec.TLSMode))
		ss["security"] = sec
	}

	switch strings.ToLower(sec) {
	case "reality":
		rs, _ := ss["realitySettings"].(map[string]any)
		if rs == nil {
			rs = map[string]any{}
		}
		sni := strings.TrimSpace(spec.SNIOrDomain)
		if sni != "" {
			if strings.Contains(sni, ":") {
				rs["target"] = sni
			} else {
				rs["target"] = sni + ":443"
			}
			hostOnly := strings.Split(sni, ":")[0]
			rs["serverNames"] = []string{hostOnly}
		} else {
			if !hasNonEmptyString(rs, "target") {
				if dest, ok := rs["dest"].(string); ok && strings.TrimSpace(dest) != "" {
					rs["target"] = strings.TrimSpace(dest)
				} else {
					rs["target"] = "aws.amazon.com:443"
				}
			}
			if !hasNonEmptySlice(rs, "serverNames") {
				rs["serverNames"] = []string{"aws.amazon.com"}
			}
		}
		if !hasNonEmptyString(rs, "privateKey") {
			if pk, ok := extra["privateKey"].(string); ok && strings.TrimSpace(pk) != "" {
				rs["privateKey"] = strings.TrimSpace(pk)
			}
		}
		if !hasNonEmptySlice(rs, "shortIds") {
			if sids, ok := extra["shortIds"].([]any); ok && len(sids) > 0 {
				rs["shortIds"] = sids
			} else if sid, ok := extra["shortId"].(string); ok && strings.TrimSpace(sid) != "" {
				rs["shortIds"] = []string{strings.TrimSpace(sid)}
			} else {
				rs["shortIds"] = []string{""}
			}
		}
		// Built-in anti-traffic-theft protection on unauthenticated REALITY fallback traffic:
		// permits normal ~1 MiB browser probe bursts for authentic camouflage, then caps
		// unauthorized fallback transfers to 16 KB/s so attackers cannot abuse the VPS as an open proxy.
		if _, has := rs["limitFallbackUpload"]; !has {
			rs["limitFallbackUpload"] = map[string]any{
				"afterBytes":       1048576,
				"bytesPerSec":      16384,
				"burstBytesPerSec": 65536,
			}
		}
		if _, has := rs["limitFallbackDownload"]; !has {
			rs["limitFallbackDownload"] = map[string]any{
				"afterBytes":       1048576,
				"bytesPerSec":      16384,
				"burstBytesPerSec": 65536,
			}
		}
		ss["realitySettings"] = rs

	case "tls":
		ts, _ := ss["tlsSettings"].(map[string]any)
		if ts == nil {
			ts = map[string]any{}
		}
		cert, err := protocol.ResolveInboundCertificate(spec.Protocol, extra)
		if err != nil {
			return nil, err
		}
		if !cert.Nested {
			var entry map[string]any
			switch {
			case cert.CertFile != "":
				entry = map[string]any{"certificateFile": cert.CertFile, "keyFile": cert.KeyFile}
			case cert.SHA256 != "":
				entry = map[string]any{"certificate": strings.Split(cert.CertPEM, "\n"), "key": strings.Split(cert.KeyPEM, "\n")}
			default:
				dom := strings.TrimSpace(spec.SNIOrDomain)
				if dom == "" {
					dom = "www.bing.com"
				}
				certLines, keyLines, err := getOrCreateSelfSignedPEM(dom)
				if err != nil {
					return nil, err
				}
				entry = map[string]any{"certificate": certLines, "key": keyLines}
			}
			ts["certificates"] = []map[string]any{entry}
		}
		if _, has := ts["minVersion"]; !has {
			ts["minVersion"] = "1.2"
		}
		if xrayProto == "hysteria" {
			if _, has := ts["alpn"]; !has {
				ts["alpn"] = []string{"h3"}
			}
		}
		ss["tlsSettings"] = ts
	}

	return ss, nil
}

func hasNonEmptyString(m map[string]any, key string) bool {
	s, ok := m[key].(string)
	return ok && strings.TrimSpace(s) != ""
}

func hasNonEmptySlice(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch s := v.(type) {
	case []any:
		return len(s) > 0
	case []string:
		return len(s) > 0
	case []map[string]any:
		return len(s) > 0
	}
	return false
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func intFromAny(v any, fallback int) int {
	switch n := v.(type) {
	case json.Number:
		if value, err := n.Float64(); err == nil {
			return int(value)
		}
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return fallback
}

var (
	selfSignedMu    sync.Mutex
	selfSignedCache = map[string][2][]string{}
)

func getOrCreateSelfSignedPEM(domain string) (certLines, keyLines []string, err error) {
	selfSignedMu.Lock()
	defer selfSignedMu.Unlock()
	if pair, ok := selfSignedCache[domain]; ok {
		return pair[0], pair[1], nil
	}

	certPEM, keyPEM, _, err := protocol.GenerateSelfSignedCertPEM(domain)
	if err != nil {
		return nil, nil, err
	}
	certLines = strings.Split(strings.TrimSpace(certPEM), "\n")
	keyLines = strings.Split(strings.TrimSpace(keyPEM), "\n")
	selfSignedCache[domain] = [2][]string{certLines, keyLines}
	return certLines, keyLines, nil
}

func buildChainOutboundJSON(ch protocol.ChainOutboundSpec) (map[string]any, error) {
	extra := map[string]any{}
	if len(ch.SettingsJSON) > 0 {
		_ = json.Unmarshal(ch.SettingsJSON, &extra)
	}
	protoName := strings.ToLower(strings.TrimSpace(ch.Protocol))
	if protoName == "" {
		protoName = "vless"
	}
	if protoName == "hysteria2" {
		protoName = "hysteria"
	}
	if protoName == "ss2022" || protoName == "ss" {
		protoName = "shadowsocks"
	}
	if protoName == "socks5" {
		protoName = "socks"
	}

	obj := map[string]any{
		"tag":      ch.OutboundTag,
		"protocol": protoName,
	}
	if s, ok := extra["settings"]; ok {
		obj["settings"] = s
	} else {
		obj["settings"] = map[string]any{}
	}
	if ss, ok := extra["streamSettings"]; ok {
		obj["streamSettings"] = ss
	}
	return obj, nil
}
