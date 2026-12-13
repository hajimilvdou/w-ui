package sub

import (
	"encoding/base64"
	"encoding/json"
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

// ParseURILines parses newline-separated (or Base64-encoded) external share URIs — or Clash YAML proxies —
// into unified ProxyNodeIR items, automatically skipping noise/info nodes matching excludeNameRegex.
func ParseURILines(raw string, tags []string, excludeNameRegex string) []ProxyNodeIR {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	// Auto-decode Base64 subscription payloads if not starting with a known scheme or Clash YAML.
	if !strings.Contains(raw, "://") && !strings.Contains(raw, "proxies:") {
		if decoded, err := decodeFlexibleBase64(raw); err == nil && (strings.Contains(decoded, "://") || strings.Contains(decoded, "proxies:")) {
			raw = decoded
		}
	}

	var excludeRe *regexp.Regexp
	if strings.TrimSpace(excludeNameRegex) != "" {
		excludeRe = compileCachedRegexp(excludeNameRegex)
	}

	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]ProxyNodeIR, 0, len(lines))
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		node, err := parseSingleURI(line, i+1)
		if err != nil {
			continue
		}
		if excludeRe != nil && excludeRe.MatchString(node.Name) {
			continue
		}
		node.IsExternal = true
		node.Tags = append([]string(nil), tags...)
		out = append(out, node)
	}
	if len(out) == 0 && strings.Contains(raw, "proxies:") {
		for _, node := range parseClashYAMLProxies(raw) {
			if excludeRe != nil && excludeRe.MatchString(node.Name) {
				continue
			}
			node.IsExternal = true
			node.Tags = append([]string(nil), tags...)
			out = append(out, node)
		}
		// --- 来源本身就缺少入口时，不把不可用的链路写入外部节点目录 ---
		return ResolveDialers(out)
	}
	return out
}

// parseClashYAMLProxies handles lightweight Clash YAML proxy blocks (inline JSON-like or simple indented YAML)
// returned by external airports when they ignore non-Clash User-Agents.
func parseClashYAMLProxies(raw string) []ProxyNodeIR {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	inProxies := false
	var items []map[string]string
	var cur map[string]string

	flushCur := func() {
		if len(cur) > 0 {
			items = append(items, cur)
			cur = nil
		}
	}
	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.HasPrefix(rawLine, " ") && !strings.HasPrefix(rawLine, "\t") && !strings.HasPrefix(rawLine, "-") {
			if strings.HasPrefix(trimmed, "proxies:") {
				inProxies = true
				continue
			}
			if inProxies {
				flushCur()
				break
			}
			continue
		}
		if !inProxies {
			continue
		}
		if strings.HasPrefix(trimmed, "- {") && strings.HasSuffix(trimmed, "}") {
			flushCur()
			inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, "- {"), "}")
			m := map[string]string{}
			for _, pair := range splitTopLevelCommas(inner) {
				kv := strings.SplitN(pair, ":", 2)
				if len(kv) == 2 {
					k := strings.ToLower(strings.Trim(strings.TrimSpace(kv[0]), `"'`))
					v := strings.Trim(strings.TrimSpace(kv[1]), `"'`)
					m[k] = v
				}
			}
			if len(m) > 0 {
				items = append(items, m)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			flushCur()
			cur = map[string]string{}
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			if kv := strings.SplitN(rest, ":", 2); len(kv) == 2 {
				cur[strings.ToLower(strings.Trim(strings.TrimSpace(kv[0]), `"'`))] = strings.Trim(strings.TrimSpace(kv[1]), `"'`)
			}
			continue
		}
		if cur != nil {
			if kv := strings.SplitN(trimmed, ":", 2); len(kv) == 2 {
				k := strings.ToLower(strings.Trim(strings.TrimSpace(kv[0]), `"'`))
				v := strings.Trim(strings.TrimSpace(kv[1]), `"'`)
				if v != "" {
					cur[k] = v
				}
			}
		}
	}
	flushCur()

	out := make([]ProxyNodeIR, 0, len(items))
	for i, m := range items {
		pType := strings.ToLower(m["type"])
		server := m["server"]
		port, _ := strconv.Atoi(m["port"])
		if pType == "" || server == "" || port <= 0 {
			continue
		}
		name := firstNonEmpty(m["name"], fmt.Sprintf("ext-%s-%d", pType, i+1))
		node := ProxyNodeIR{
			ID:             fmt.Sprintf("ext-%d", i+1),
			Name:           name,
			Protocol:       pType,
			Server:         server,
			DialerProxy:    strings.TrimSpace(m["dialer-proxy"]),
			Port:           port,
			UUID:           m["uuid"],
			Password:       m["password"],
			Username:       m["username"],
			Method:         firstNonEmpty(m["cipher"], m["method"]),
			Security:       firstNonEmpty(m["cipher"], "auto"),
			Flow:           m["flow"],
			Network:        strings.ToLower(firstNonEmpty(m["network"], "tcp")),
			SNI:            firstNonEmpty(m["sni"], m["servername"]),
			Fingerprint:    firstNonEmpty(m["client-fingerprint"], "chrome"),
			RealityPubKey:  m["public-key"],
			RealityShortID: m["short-id"],
			Path:           m["path"],
			Host:           m["host"],
			ServiceName:    m["grpc-service-name"],
			PortHopRange:   m["ports"],
			Obfs:           m["obfs"],
			ObfsPassword:   m["obfs-password"],
			TLS:            strings.EqualFold(m["tls"], "true") || pType == "trojan" || pType == "hysteria2" || pType == "anytls",
			SkipCertVerify: strings.EqualFold(m["skip-cert-verify"], "true"),
		}
		if pType == "ss" && strings.HasPrefix(strings.ToLower(node.Method), "2022-") {
			node.Protocol = "ss2022"
		}
		out = append(out, node)
	}
	return out
}

func splitTopLevelCommas(s string) []string {
	var out []string
	var cur strings.Builder
	depth := 0
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			cur.WriteRune(r)
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
			cur.WriteRune(r)
		case r == '{' || r == '[':
			depth++
			cur.WriteRune(r)
		case r == '}' || r == ']':
			if depth > 0 {
				depth--
			}
			cur.WriteRune(r)
		case r == ',' && depth == 0:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func parseSingleURI(uri string, idx int) (ProxyNodeIR, error) {
	// Standard v2rayN Base64-JSON VMess URI: vmess://<base64-json>
	if strings.HasPrefix(strings.ToLower(uri), "vmess://") {
		return parseVMessURI(uri[8:], idx)
	}

	u, err := url.Parse(uri)
	if err != nil {
		return ProxyNodeIR{}, err
	}
	scheme := strings.ToLower(u.Scheme)
	name, _ := url.QueryUnescape(u.Fragment)
	if strings.TrimSpace(name) == "" {
		name = fmt.Sprintf("ext-%s-%d", scheme, idx)
	}
	q := u.Query()
	port, _ := strconv.Atoi(u.Port())

	switch scheme {
	case "anytls":
		if port == 0 {
			port = 443
		}
		pwd := u.User.Username()
		if p, ok := u.User.Password(); ok && p != "" {
			pwd = pwd + ":" + p
		}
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
			Password:       pwd,
			TLS:            true,
			SNI:            q.Get("sni"),
			ALPN:           alpn,
			Fingerprint:    firstNonEmpty(q.Get("fp"), "chrome"),
			SkipCertVerify: q.Get("insecure") == "1" || q.Get("allowInsecure") == "1",
		}, nil

	case "vless":
		if port == 0 {
			port = 443
		}
		sec := strings.ToLower(q.Get("security"))
		netType := strings.ToLower(q.Get("type"))
		if netType == "" {
			netType = "tcp"
		}
		return ProxyNodeIR{
			ID:             fmt.Sprintf("ext-%d", idx),
			Name:           name,
			Protocol:       "vless",
			Server:         u.Hostname(),
			Port:           port,
			UUID:           u.User.Username(),
			Flow:           q.Get("flow"),
			Network:        netType,
			Path:           q.Get("path"),
			Host:           q.Get("host"),
			ServiceName:    q.Get("serviceName"),
			TLS:            sec == "tls" || sec == "reality",
			SNI:            q.Get("sni"),
			Fingerprint:    firstNonEmpty(q.Get("fp"), "chrome"),
			RealityPubKey:  q.Get("pbk"),
			RealityShortID: q.Get("sid"),
			PinSHA256:      q.Get("pcs"),
			SkipCertVerify: q.Get("allowInsecure") == "1" || q.Get("insecure") == "1",
		}, nil

	case "hy2", "hysteria2":
		if port == 0 {
			port = 443
		}
		auth := u.User.Username()
		if p, ok := u.User.Password(); ok && p != "" {
			auth = auth + ":" + p
		}
		return ProxyNodeIR{
			ID:             fmt.Sprintf("ext-%d", idx),
			Name:           name,
			Protocol:       "hysteria2",
			Server:         u.Hostname(),
			Port:           port,
			PortHopRange:   q.Get("mport"),
			Password:       auth,
			Obfs:           q.Get("obfs"),
			ObfsPassword:   q.Get("obfs-password"),
			TLS:            true,
			SNI:            q.Get("sni"),
			PinSHA256:      q.Get("pinSHA256"),
			SkipCertVerify: q.Get("insecure") == "1",
		}, nil

	case "ss":
		// Supports both ss://base64(method:password)@host:port#name and ss://method:password@host:port#name.
		method := u.User.Username()
		pass, hasPass := u.User.Password()
		if !hasPass && method != "" {
			if decoded, err := decodeFlexibleBase64(method); err == nil {
				if parts := strings.SplitN(decoded, ":", 2); len(parts) == 2 {
					method, pass = parts[0], parts[1]
				}
			}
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

	case "trojan":
		if port == 0 {
			port = 443
		}
		sec := strings.ToLower(q.Get("security"))
		netType := strings.ToLower(q.Get("type"))
		if netType == "" {
			netType = "tcp"
		}
		return ProxyNodeIR{
			ID:             fmt.Sprintf("ext-%d", idx),
			Name:           name,
			Protocol:       "trojan",
			Server:         u.Hostname(),
			Port:           port,
			Password:       u.User.Username(),
			Network:        netType,
			Path:           q.Get("path"),
			Host:           q.Get("host"),
			ServiceName:    q.Get("serviceName"),
			TLS:            sec != "none",
			SNI:            q.Get("sni"),
			Fingerprint:    firstNonEmpty(q.Get("fp"), "chrome"),
			RealityPubKey:  q.Get("pbk"),
			RealityShortID: q.Get("sid"),
			PinSHA256:      q.Get("pcs"),
			SkipCertVerify: q.Get("allowInsecure") == "1" || q.Get("insecure") == "1",
		}, nil

	case "socks", "socks5":
		if port == 0 {
			port = 1080
		}
		user := u.User.Username()
		pass, hasPass := u.User.Password()
		if !hasPass && user != "" {
			if decoded, err := decodeFlexibleBase64(user); err == nil {
				if parts := strings.SplitN(decoded, ":", 2); len(parts) == 2 {
					user, pass = parts[0], parts[1]
				}
			}
		}
		return ProxyNodeIR{
			ID:       fmt.Sprintf("ext-%d", idx),
			Name:     name,
			Protocol: "socks5",
			Server:   u.Hostname(),
			Port:     port,
			Username: user,
			Password: pass,
		}, nil

	case "http", "https":
		if port == 0 {
			if scheme == "https" {
				port = 443
			} else {
				port = 8080
			}
		}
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
		return ProxyNodeIR{}, fmt.Errorf("unsupported uri scheme %q", scheme)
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
				return strconv.Itoa(int(t))
			}
		}
		return ""
	}
	port, _ := strconv.Atoi(str("port"))
	if port == 0 {
		port = 443
	}
	aid, _ := strconv.Atoi(str("aid"))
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
	s = strings.NewReplacer("-", "+", "_", "/").Replace(s)
	if pad := len(s) % 4; pad != 0 {
		s += strings.Repeat("=", 4-pad)
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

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
