package sub

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"w-ui/pkg/protocol"
)

// ProxyNodeIR is the unified intermediate representation for self-hosted Xray/AnyTLS inbounds,
// single-hop chain entries, and imported external airport nodes.
type ProxyNodeIR struct {
	ID             string               `json:"id"`
	CatalogRef     string               `json:"catalog_ref,omitempty"` // 外部节点在来源内的持久引用，与解析行号无关
	Name           string               `json:"name"`
	Protocol       string               `json:"protocol"` // vless | anytls | hysteria2 | trojan | vmess | ss2022 | ss | socks5 | http
	Server         string               `json:"server"`
	ServerIPv4     string               `json:"server_ipv4,omitempty"`
	ServerIPv6     string               `json:"server_ipv6,omitempty"`
	EntryIPMode    protocol.IPStackMode `json:"entry_ip_mode,omitempty"`
	Port           int                  `json:"port"`
	PortHopRange   string               `json:"port_hop_range,omitempty"`
	UUID           string               `json:"uuid,omitempty"`
	Username       string               `json:"username,omitempty"`
	Password       string               `json:"password,omitempty"`
	Method         string               `json:"method,omitempty"`
	Security       string               `json:"security,omitempty"` // VMess cipher (auto / aes-128-gcm / chacha20-poly1305)
	AlterID        int                  `json:"alter_id,omitempty"`
	Flow           string               `json:"flow,omitempty"`
	Network        string               `json:"network,omitempty"` // tcp | xhttp | ws | grpc | httpupgrade
	Path           string               `json:"path,omitempty"`
	Host           string               `json:"host,omitempty"`
	ServiceName    string               `json:"service_name,omitempty"`
	Obfs           string               `json:"obfs,omitempty"`          // e.g. salamander for Hysteria2
	ObfsPassword   string               `json:"obfs_password,omitempty"` // Salamander password
	UpMbps         int                  `json:"up_mbps,omitempty"`
	DownMbps       int                  `json:"down_mbps,omitempty"`
	ALPN           []string             `json:"alpn,omitempty"`
	TLS            bool                 `json:"tls"`
	SNI            string               `json:"sni,omitempty"`
	Fingerprint    string               `json:"fingerprint,omitempty"` // uTLS client fingerprint e.g. chrome
	RealityPubKey  string               `json:"reality_pub_key,omitempty"`
	RealityShortID string               `json:"reality_short_id,omitempty"`
	SkipCertVerify bool                 `json:"skip_cert_verify,omitempty"`
	IsValidCACert  bool                 `json:"is_valid_ca_cert,omitempty"` // When true, do not pin cert SHA256
	PinSHA256      string               `json:"pin_sha256,omitempty"`
	DisableUDP     bool                 `json:"disable_udp,omitempty"`  // 外部订阅显式声明 udp: false 时保留禁用状态
	RefVersion     int                  `json:"ref_version,omitempty"`  // 外部节点引用元信息版本：0=未记录 UDP 能力的旧缓存，2=已明确记录 DisableUDP
	DialerProxy    string               `json:"dialer_proxy,omitempty"` // Optional client-side front hop (Clash dialer-proxy / sing-box detour)
	// --- 只在本次订阅中使用目录引用，名称、倍率与展示顺序都不参与授权 ---
	NodeKey    string   `json:"-"`
	DialerKey  string   `json:"-"`
	Tags       []string `json:"tags,omitempty"`
	IsExternal bool     `json:"is_external"`
	Multiplier float64  `json:"multiplier,omitempty"`
}

// ExpandDualStackEntry expands a dual-stack raw-IP node into ordered primary/secondary endpoints
// so Clash/Mihomo and sing-box can wrap them in a prioritized fallback group (transparent to users).
// Domain-based dual-stack nodes keep a single entry and use native ip-version / domain_strategy instead.
func (n ProxyNodeIR) ExpandDualStackEntry() (endpoints []ProxyNodeIR, needsFallbackGroup bool) {
	hasBothIPs := n.ServerIPv4 != "" && n.ServerIPv6 != ""
	// If node uses a domain name (not raw IP), native client ip-version / domain_strategy handles priority.
	isDomain := n.Server != "" && n.Server != n.ServerIPv4 && n.Server != n.ServerIPv6
	if isDomain || !hasBothIPs {
		single := n
		if single.Server == "" {
			switch n.EntryIPMode {
			case protocol.IPModeV6Only:
				if n.ServerIPv6 == "" {
					return nil, false
				}
				single.Server = n.ServerIPv6
			case protocol.IPModeV4Only:
				if n.ServerIPv4 == "" {
					return nil, false
				}
				single.Server = n.ServerIPv4
			case protocol.IPModeDualPreferV6:
				single.Server = firstNonEmpty(n.ServerIPv6, n.ServerIPv4)
			default:
				single.Server = firstNonEmpty(n.ServerIPv4, n.ServerIPv6)
			}
		}
		if single.Server == "" {
			return nil, false
		}
		return []ProxyNodeIR{single}, false
	}

	switch n.EntryIPMode {
	case protocol.IPModeV4Only:
		v4 := n
		v4.Server = n.ServerIPv4
		return []ProxyNodeIR{v4}, false
	case protocol.IPModeV6Only:
		v6 := n
		v6.Server = n.ServerIPv6
		return []ProxyNodeIR{v6}, false
	case protocol.IPModeDualPreferV6:
		v6 := n
		v6.Name = n.Name + " [IPv6]"
		v6.Server = n.ServerIPv6
		v4 := n
		v4.Name = n.Name + " [IPv4]"
		v4.Server = n.ServerIPv4
		return []ProxyNodeIR{v6, v4}, true
	default: // IPModeDualPreferV4
		v4 := n
		v4.Name = n.Name + " [IPv4]"
		v4.Server = n.ServerIPv4
		v6 := n
		v6.Name = n.Name + " [IPv6]"
		v6.Server = n.ServerIPv6
		return []ProxyNodeIR{v4, v6}, true
	}
}

// ParseURILines 供只需要节点列表的调用方使用，解析失败时不返回部分结果。
func ParseURILines(raw string, tags []string, excludeNameRegex string) []ProxyNodeIR {
	nodes, _ := ParseExternalSubscription(raw, tags, excludeNameRegex)
	return nodes
}

// ExternalNodeFilter 校验外部节点过滤表达式，空白表示不过滤。
func ExternalNodeFilter(pattern string) (*regexp.Regexp, error) {
	if strings.TrimSpace(pattern) == "" {
		return nil, nil
	}
	re := compileCachedRegexp(pattern)
	if re == nil {
		return nil, errors.New("外部节点过滤表达式无效，请检查订阅设置")
	}
	return re, nil
}

// ParseExternalSubscription 解析完整订阅，错误只含位置与类型，不回显来源或凭据。
func ParseExternalSubscription(raw string, tags []string, excludeNameRegex string) ([]ProxyNodeIR, error) {
	excludeRe, err := ExternalNodeFilter(excludeNameRegex)
	if err != nil {
		return nil, err
	}
	raw = strings.TrimPrefix(raw, "\ufeff")
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	// --- URI 和 YAML 键都含冒号，Base64 字母表不含冒号 ---
	if !strings.Contains(raw, ":") {
		if decoded, err := decodeFlexibleBase64(raw); err == nil {
			raw = strings.TrimPrefix(decoded, "\ufeff")
		}
	}
	out := make([]ProxyNodeIR, 0)
	add := func(node ProxyNodeIR) {
		if excludeRe != nil && excludeRe.MatchString(node.Name) {
			return
		}
		node.IsExternal = true
		node.Tags = append([]string(nil), tags...)
		out = append(out, node)
	}
	// --- 先确定文档类型，说明文字和规则地址不能被误收为代理节点 ---
	if looksLikeClash(strings.TrimSpace(raw)) {
		if !readClashProxies(strings.NewReader(raw), add) {
			return nil, errors.New("外部 Clash 订阅格式或节点参数无效，请检查原文")
		}
		return ResolveDialers(out), nil
	}

	// --- 流式遍历分享链接，保留原始行号，空行不预分配节点 ---
	index := 0
	for line := range strings.SplitSeq(raw, "\n") {
		index++
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		node, err := parseSingleURI(line, index)
		if err == errUnknownScheme {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("第 %d 行的节点链接无效，请检查地址、端口和参数", index)
		}
		add(node)
	}
	return out, nil
}

func subscriptionFlag(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		return true, true
	case "false", "0", "no", "off", "":
		return false, true
	default:
		return false, false
	}
}

// --- 单密码协议允许未转义的冒号，URL 拆出的空密码也要保留分隔符 ---
func uriPassword(user *url.Userinfo) string {
	if suffix, ok := user.Password(); ok {
		return user.Username() + ":" + suffix
	}
	return user.Username()
}

// --- SS 和 SOCKS 同时兼容显式账号密码与 Base64 包装的凭据 ---
func uriCredentials(user *url.Userinfo) (string, string) {
	account := user.Username()
	if password, ok := user.Password(); ok {
		return account, password
	}
	if account != "" {
		if decoded, err := decodeFlexibleBase64(account); err == nil {
			if name, password, ok := strings.Cut(decoded, ":"); ok {
				return name, password
			}
		}
	}
	return account, ""
}

var (
	errUnknownScheme = errors.New("无法识别的链接类型")
	errInvalidURI    = errors.New("节点参数无效")
)

// --- 仅缺省端口允许使用协议默认值，显式零值和越界值不能回退 ---
func parseURIPort(text string) (int, error) {
	port, err := strconv.ParseUint(text, 10, 16)
	if err != nil || port == 0 {
		return 0, errInvalidURI
	}
	return int(port), nil
}

func parseSingleURI(uri string, idx int) (ProxyNodeIR, error) {
	prefix, body, ok := strings.Cut(uri, "://")
	if !ok {
		return ProxyNodeIR{}, errUnknownScheme
	}
	scheme := strings.ToLower(prefix)
	var port int
	requiresUser := false
	switch scheme {
	case "vmess":
		return parseVMessURI(body, idx)
	case "vless", "trojan", "anytls", "hy2", "hysteria2":
		requiresUser = true
		port = 443
	case "https":
		port = 443
	case "socks", "socks5":
		port = 1080
	case "http":
		port = 8080
	case "ss": // 必须指定端口
	default:
		return ProxyNodeIR{}, errUnknownScheme
	}
	u, err := url.Parse(uri)
	if err != nil || strings.TrimSpace(u.Hostname()) == "" || strings.HasSuffix(u.Host, ":") {
		return ProxyNodeIR{}, errInvalidURI
	}
	// --- 单密码协议的冒号属于密码本身，VLESS 则只读取用户名部分 ---
	var credential string
	if requiresUser {
		credential = u.User.Username()
		if scheme != "vless" {
			credential = uriPassword(u.User)
		}
		if credential == "" {
			return ProxyNodeIR{}, errInvalidURI
		}
	}
	if u.Port() != "" || port == 0 {
		port, err = parseURIPort(u.Port())
		if err != nil {
			return ProxyNodeIR{}, err
		}
	}
	// Fragment 已由 url.Parse 解码，再按查询参数解码会破坏加号和百分号。
	name := u.Fragment
	if strings.TrimSpace(name) == "" {
		name = fmt.Sprintf("ext-%s-%d", scheme, idx)
	}
	// --- 只解析当前使用的查询参数，SS 插件等扩展可能包含未转义的分号 ---
	var q url.Values
	if requiresUser || scheme == "socks" || scheme == "socks5" {
		q, err = url.ParseQuery(u.RawQuery)
		if err != nil {
			return ProxyNodeIR{}, errInvalidURI
		}
	}

	switch scheme {
	case "anytls":
		var alpn []string
		if rawAlpn := strings.TrimSpace(q.Get("alpn")); rawAlpn != "" {
			for _, part := range strings.Split(rawAlpn, ",") {
				if p := strings.TrimSpace(part); p != "" {
					alpn = append(alpn, p)
				}
			}
		}
		return ProxyNodeIR{
			ID:             fmt.Sprintf("ext-%d", idx),
			Name:           name,
			Protocol:       "anytls",
			Server:         u.Hostname(),
			Port:           port,
			Password:       credential,
			TLS:            true,
			SNI:            q.Get("sni"),
			ALPN:           alpn,
			Fingerprint:    firstNonEmpty(q.Get("fp"), "chrome"),
			SkipCertVerify: q.Get("insecure") == "1" || q.Get("allowInsecure") == "1",
		}, nil

	case "vless", "trojan":
		sec := strings.ToLower(q.Get("security"))
		node := ProxyNodeIR{
			ID:             fmt.Sprintf("ext-%d", idx),
			Name:           name,
			Protocol:       scheme,
			Server:         u.Hostname(),
			Port:           port,
			Network:        strings.ToLower(firstNonEmpty(q.Get("type"), "tcp")),
			Path:           q.Get("path"),
			Host:           q.Get("host"),
			ServiceName:    q.Get("serviceName"),
			SNI:            q.Get("sni"),
			Fingerprint:    firstNonEmpty(q.Get("fp"), "chrome"),
			RealityPubKey:  q.Get("pbk"),
			RealityShortID: q.Get("sid"),
			PinSHA256:      q.Get("pcs"),
			SkipCertVerify: q.Get("allowInsecure") == "1" || q.Get("insecure") == "1",
		}
		if scheme == "trojan" {
			node.Password = credential
			node.TLS = sec != "none"
		} else {
			node.UUID = credential
			node.Flow = q.Get("flow")
			node.TLS = sec == "tls" || sec == "reality"
		}
		return node, nil

	case "hy2", "hysteria2":
		return ProxyNodeIR{
			ID:             fmt.Sprintf("ext-%d", idx),
			Name:           name,
			Protocol:       "hysteria2",
			Server:         u.Hostname(),
			Port:           port,
			PortHopRange:   q.Get("mport"),
			Password:       credential,
			Obfs:           q.Get("obfs"),
			ObfsPassword:   q.Get("obfs-password"),
			TLS:            true,
			SNI:            q.Get("sni"),
			PinSHA256:      q.Get("pinSHA256"),
			SkipCertVerify: q.Get("insecure") == "1",
		}, nil

	case "ss":
		method, pass := uriCredentials(u.User)
		if method == "" || pass == "" {
			return ProxyNodeIR{}, errInvalidURI
		}
		proto := "ss"
		if strings.HasPrefix(strings.ToLower(method), "2022-") {
			proto = "ss2022"
		}
		return ProxyNodeIR{
			ID:       fmt.Sprintf("ext-%d", idx),
			Name:     name,
			Protocol: proto,
			Server:   u.Hostname(),
			Port:     port,
			Method:   method,
			Password: pass,
		}, nil

	case "socks", "socks5":
		tls, ok := subscriptionFlag(q.Get("tls"))
		if !ok {
			return ProxyNodeIR{}, fmt.Errorf("SOCKS TLS 参数无效")
		}
		user, pass := uriCredentials(u.User)
		return ProxyNodeIR{
			ID:       fmt.Sprintf("ext-%d", idx),
			Name:     name,
			Protocol: "socks5",
			TLS:      tls || strings.EqualFold(q.Get("security"), "tls"),
			Server:   u.Hostname(),
			Port:     port,
			Username: user,
			Password: pass,
		}, nil

	case "http", "https":
		pass, _ := u.User.Password()
		return ProxyNodeIR{
			ID:       fmt.Sprintf("ext-%d", idx),
			Name:     name,
			Protocol: "http",
			Server:   u.Hostname(),
			Port:     port,
			Username: u.User.Username(),
			Password: pass,
			TLS:      scheme == "https",
		}, nil

	default:
		return ProxyNodeIR{}, errUnknownScheme
	}
}

func parseVMessURI(payload string, idx int) (ProxyNodeIR, error) {
	decoded, err := decodeFlexibleBase64(payload)
	if err != nil {
		return ProxyNodeIR{}, err
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(decoded), &m); err != nil {
		return ProxyNodeIR{}, err
	}
	str := func(k string) string {
		if v, ok := m[k]; ok && v != nil {
			switch t := v.(type) {
			case string:
				return strings.TrimSpace(t)
			case float64:
				return strconv.FormatFloat(t, 'f', -1, 64)
			}
		}
		return ""
	}
	if str("add") == "" || str("id") == "" {
		return ProxyNodeIR{}, errInvalidURI
	}
	port := 443
	if _, present := m["port"]; present {
		port, err = parseURIPort(str("port"))
		if err != nil {
			return ProxyNodeIR{}, err
		}
	}
	aid, err := strconv.Atoi(firstNonEmpty(str("aid"), "0"))
	if err != nil || aid < 0 {
		return ProxyNodeIR{}, errInvalidURI
	}
	name := firstNonEmpty(str("ps"), fmt.Sprintf("ext-vmess-%d", idx))
	netType := firstNonEmpty(strings.ToLower(str("net")), "tcp")
	tlsOn := strings.EqualFold(str("tls"), "tls")
	return ProxyNodeIR{
		ID:          fmt.Sprintf("ext-%d", idx),
		Name:        name,
		Protocol:    "vmess",
		Server:      str("add"),
		Port:        port,
		UUID:        str("id"),
		AlterID:     aid,
		Security:    firstNonEmpty(str("scy"), "auto"),
		Network:     netType,
		Host:        str("host"),
		Path:        str("path"),
		ServiceName: str("path"),
		TLS:         tlsOn,
		SNI:         firstNonEmpty(str("sni"), str("host")),
		Fingerprint: firstNonEmpty(str("fp"), "chrome"),
	}, nil
}

func decodeFlexibleBase64(s string) (string, error) {
	s = strings.TrimSpace(s)
	s = base64Cleaner.Replace(s)
	if pad := len(s) % 4; pad != 0 {
		s += strings.Repeat("=", 4-pad)
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// --- 忽略折行后再补齐 Base64 长度，复用同一替换器 ---
var base64Cleaner = strings.NewReplacer("-", "+", "_", "/", "\r", "", "\n", "")

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// MarshalParsedNodes serializes parsed external nodes deterministically for SQLite storage.
func MarshalParsedNodes(nodes []ProxyNodeIR) string {
	b, _ := json.Marshal(nodes)
	return string(b)
}
