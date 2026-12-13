package sub

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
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
	prepared := prepareDisplayNodes(nodes, opts)
	lines := make([]string, 0, len(prepared)*2)
	for _, node := range prepared {
		// --- 单条分享链接无法表达前置依赖，禁止把链式落地节点降为独立直连 ---
		if node.requiresDialer() {
			continue
		}
		endpoints, _ := node.ExpandDualStackEntry()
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
	host := n.Server
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	frag := url.PathEscape(n.Name)
	switch strings.ToLower(n.Protocol) {
	case "anytls":
		q := url.Values{}
		if n.SNI != "" {
			q.Set("sni", n.SNI)
		}
		if n.SkipCertVerify {
			q.Set("insecure", "1")
		}
		if len(n.ALPN) > 0 {
			q.Set("alpn", strings.Join(n.ALPN, ","))
		}
		if len(q) > 0 {
			return fmt.Sprintf("anytls://%s@%s:%d/?%s#%s", url.QueryEscape(n.Password), host, n.Port, encodeSortedQuery(q), frag)
		}
		return fmt.Sprintf("anytls://%s@%s:%d/#%s", url.QueryEscape(n.Password), host, n.Port, frag)

	case "vless":
		q := url.Values{}
		q.Set("encryption", "none")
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
		if n.Flow != "" {
			q.Set("flow", n.Flow)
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
		return fmt.Sprintf("vless://%s@%s:%d?%s#%s", n.UUID, host, n.Port, encodeSortedQuery(q), frag)

	case "trojan":
		q := url.Values{}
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
		} else {
			q.Set("security", "none")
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
		return fmt.Sprintf("trojan://%s@%s:%d?%s#%s", url.QueryEscape(n.Password), host, n.Port, encodeSortedQuery(q), frag)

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

	case "hysteria2":
		q := url.Values{}
		if n.SNI != "" {
			q.Set("sni", n.SNI)
		}
		if n.SkipCertVerify {
			q.Set("insecure", "1")
		}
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
		return fmt.Sprintf("hysteria2://%s@%s:%d/?%s#%s", url.QueryEscape(n.Password), host, n.Port, encodeSortedQuery(q), frag)

	case "ss", "ss2022", "shadowsocks":
		cred := base64.RawURLEncoding.EncodeToString([]byte(n.Method + ":" + n.Password))
		return fmt.Sprintf("ss://%s@%s:%d#%s", cred, host, n.Port, frag)

	case "socks5", "socks":
		cred := base64.RawURLEncoding.EncodeToString([]byte(n.Username + ":" + n.Password))
		return fmt.Sprintf("socks://%s@%s:%d#%s", cred, host, n.Port, frag)

	case "http":
		scheme := "http"
		if n.TLS {
			scheme = "https"
		}
		if n.Username != "" {
			return fmt.Sprintf("%s://%s:%s@%s:%d#%s", scheme, url.QueryEscape(n.Username), url.QueryEscape(n.Password), host, n.Port, frag)
		}
		return fmt.Sprintf("%s://%s:%d#%s", scheme, host, n.Port, frag)

	default:
		return ""
	}
}

func encodeSortedQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+url.QueryEscape(q.Get(k)))
	}
	return strings.Join(parts, "&")
}
