package sub

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// ExportURIs 返回管理端实际导出的链接与对应端点，双栈节点按生成的链接数计数。
func ExportURIs(nodes []ProxyNodeIR) ([]byte, []ProxyNodeIR) {
	exported := make([]ProxyNodeIR, 0, len(nodes))
	body := renderBase64URIs(nodes, RenderOptions{Format: FormatURI}, &exported)
	return body, exported
}

func renderBase64URIs(nodes []ProxyNodeIR, opts RenderOptions, exported *[]ProxyNodeIR) []byte {
	prepared, names := prepareDisplayNodes(nodes, opts)
	lines := make([]string, 0, len(prepared)*2)
	for _, node := range prepared {
		endpoints, _ := names.expand(node)
		for _, ep := range endpoints {
			if uri := formatSingleURI(ep); uri != "" {
				lines = append(lines, uri)
				if exported != nil {
					*exported = append(*exported, ep)
				}
			}
		}
	}
	joined := strings.Join(lines, "\n")
	return []byte(base64.StdEncoding.EncodeToString([]byte(joined)))
}

func formatSingleURI(n ProxyNodeIR) string {
	// --- 分享链接无法表达前置依赖或保留加密要求时，不能降级为普通直连 ---
	if n.requiresDialer() || !FormatURI.supportsNode(&n) {
		return ""
	}
	// --- 按 URL 组成部分分别编码，账号密码中的空格不能用查询字符串的加号替代 ---
	host := strings.TrimSuffix(strings.TrimPrefix(n.Server, "["), "]")
	link := url.URL{
		Scheme:   strings.ToLower(n.Protocol),
		Host:     net.JoinHostPort(host, strconv.Itoa(n.Port)),
		Fragment: n.Name,
	}
	q := url.Values{}
	switch link.Scheme {
	case "anytls", "hysteria2":
		link.User = url.User(n.Password)
		link.Path = "/"
		if n.SNI != "" {
			q.Set("sni", n.SNI)
		}
		if n.SkipCertVerify {
			q.Set("insecure", "1")
		}
		if link.Scheme == "anytls" {
			if len(n.ALPN) > 0 {
				q.Set("alpn", strings.Join(n.ALPN, ","))
			}
			if n.Fingerprint != "" {
				q.Set("fp", n.Fingerprint)
			}
		} else {
			if n.PinSHA256 != "" && !n.IsValidCACert {
				q.Set("pinSHA256", n.PinSHA256)
			}
			if n.ObfsPassword != "" {
				q.Set("obfs", firstNonEmpty(n.Obfs, "salamander"))
				q.Set("obfs-password", n.ObfsPassword)
			}
			if n.PortHopRange != "" {
				q.Set("mport", n.PortHopRange)
			}
		}

	case "vless", "trojan":
		if link.Scheme == "vless" {
			link.User = url.User(n.UUID)
			q.Set("encryption", "none")
			if n.Flow != "" {
				q.Set("flow", n.Flow)
			}
		} else {
			link.User = url.User(n.Password)
			q.Set("security", "none")
		}
		netType := firstNonEmpty(n.Network, "tcp")
		q.Set("type", netType)
		if n.RealityPubKey != "" {
			q.Set("security", "reality")
			q.Set("pbk", n.RealityPubKey)
			if n.RealityShortID != "" {
				q.Set("sid", n.RealityShortID)
			}
		} else if n.TLS {
			q.Set("security", "tls")
			if n.SkipCertVerify {
				q.Set("allowInsecure", "1")
			}
			if n.PinSHA256 != "" && !n.IsValidCACert {
				q.Set("pcs", n.PinSHA256)
			}
		}
		if n.SNI != "" {
			q.Set("sni", n.SNI)
		}
		if n.Fingerprint != "" {
			q.Set("fp", n.Fingerprint)
		}
		if n.Path != "" {
			q.Set("path", n.Path)
		}
		if n.Host != "" {
			q.Set("host", n.Host)
		}
		if netType == "grpc" && n.ServiceName != "" {
			q.Set("serviceName", n.ServiceName)
		}

	case "vmess":
		netType := firstNonEmpty(n.Network, "tcp")
		pathVal := n.Path
		if netType == "grpc" && n.ServiceName != "" {
			pathVal = n.ServiceName
		}
		tlsVal := ""
		if n.TLS {
			tlsVal = "tls"
		}
		doc := map[string]any{
			"v":    "2",
			"ps":   n.Name,
			"add":  n.Server,
			"port": strconv.Itoa(n.Port),
			"id":   n.UUID,
			"aid":  strconv.Itoa(n.AlterID),
			"scy":  firstNonEmpty(n.Security, "auto"),
			"net":  netType,
			"type": "none",
			"host": n.Host,
			"path": pathVal,
			"tls":  tlsVal,
			"sni":  n.SNI,
			"fp":   firstNonEmpty(n.Fingerprint, "chrome"),
		}
		raw, _ := json.Marshal(doc)
		return "vmess://" + base64.StdEncoding.EncodeToString(raw)

	case "ss", "ss2022", "shadowsocks", "socks5", "socks":
		identity := n.Method
		if link.Scheme == "socks" || link.Scheme == "socks5" {
			link.Scheme = "socks"
			identity = n.Username
		} else {
			link.Scheme = "ss"
		}
		// --- 账号本身含冒号时，Base64 解码后无法判断分隔位置 ---
		if strings.Contains(identity, ":") {
			link.User = url.UserPassword(identity, n.Password)
		} else {
			link.User = url.User(base64.RawURLEncoding.EncodeToString([]byte(identity + ":" + n.Password)))
		}

	case "http":
		if n.TLS {
			link.Scheme = "https"
		}
		if n.Username != "" || n.Password != "" {
			link.User = url.UserPassword(n.Username, n.Password)
		}
	default:
		return ""
	}
	link.RawQuery = q.Encode()
	return link.String()
}
