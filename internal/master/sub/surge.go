package sub

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

func isSurgeSupportedProtocol(proto string) bool {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "anytls", "hysteria2", "trojan", "vmess", "ss", "ss2022", "shadowsocks", "socks", "socks5", "http":
		return true
	default:
		return false
	}
}

// isSurgeSupportedNode 同时核对协议与传输层能力，避免将 Surge 未实现的传输（如 gRPC/XHTTP/HTTPUpgrade 或 Trojan REALITY）静默降级为裸 TCP。
func isSurgeSupportedNode(n *ProxyNodeIR) bool {
	if n == nil || !isSurgeSupportedProtocol(n.Protocol) {
		return false
	}
	proto := strings.ToLower(strings.TrimSpace(n.Protocol))
	netType := strings.ToLower(strings.TrimSpace(n.Network))
	switch proto {
	case "trojan":
		if n.RealityPubKey != "" {
			return false
		}
		return netType == "" || netType == "tcp" || netType == "ws"
	case "vmess":
		return netType == "" || netType == "tcp" || netType == "ws"
	default:
		return true
	}
}

func renderSurgeConf(nodes []ProxyNodeIR, opts RenderOptions) ([]byte, error) {
	var b bytes.Buffer
	b.Grow(4096 + len(nodes)*256)
	if strings.TrimSpace(opts.SubURL) != "" {
		b.WriteString(fmt.Sprintf("#!MANAGED-CONFIG %s interval=43200 strict=false\n\n", strings.TrimSpace(opts.SubURL)))
	}
	hardened := !opts.DisableHardenedSecurity
	b.WriteString("[General]\n")
	b.WriteString("loglevel = notify\n")
	b.WriteString("bypass-system = true\n")
	b.WriteString("skip-proxy = 127.0.0.1, 192.168.0.0/16, 10.0.0.0/8, 172.16.0.0/12, 100.64.0.0/10, ::1/128, fc00::/7, fe80::/10, localhost, *.local, *.lan, *.arpa, *.edu.cn\n")
	if hardened {
		b.WriteString("dns-server = 223.5.5.5, 119.29.29.29\n")
		b.WriteString("encrypted-dns-server = https://223.5.5.5/dns-query, https://1.12.12.12/dns-query\n")
		b.WriteString("encrypted-dns-follow-outbound-mode = true\n")
		b.WriteString("hijack-dns = *:53\n")
		b.WriteString("exclude-simple-hostnames = true\n")
		b.WriteString("udp-policy-not-supported-behaviour = REJECT\n")
	} else {
		b.WriteString("dns-server = 223.5.5.5, 119.29.29.29, system\n")
		b.WriteString("encrypted-dns-server = https://223.5.5.5/dns-query, https://1.12.12.12/dns-query\n")
	}
	b.WriteString("ipv6 = true\n\n")

	type surgeFallback struct {
		GroupName string
		Members   []string
	}
	var fallbacks []surgeFallback
	prepared, names := prepareDisplayNodes(nodes, opts)
	emittedLogical := make([]ProxyNodeIR, 0, len(prepared))

	b.WriteString("[Proxy]\n")
	b.WriteString("DIRECT = direct\n")
	for _, node := range prepared {
		pType := strings.ToLower(node.Protocol)
		if pType == "vless" {
			b.WriteString(fmt.Sprintf("# [本导出器暂跳过 VLESS（兼容 Surge 5/旧版），建议开启 AnyTLS / Hysteria2 / Trojan / VMess / SS] %s\n", node.Name))
			continue
		}

		if !FormatSurge.supportsNode(&node) {
			continue
		}
		endpoints, needFB := names.expand(node)
		if needFB {
			members := make([]string, 0, len(endpoints))
			for _, ep := range endpoints {
				if line, ok := formatSurgeProxyLine(ep, opts.SkipValidCAPin); ok {
					b.WriteString(line + "\n")
					members = append(members, ep.Name)
				}
			}
			if len(members) > 0 {
				emittedLogical = append(emittedLogical, node)
				fallbacks = append(fallbacks, surgeFallback{
					GroupName: node.Name,
					Members:   members,
				})
			}
		} else if len(endpoints) == 1 {
			ep := endpoints[0]
			ep.Name = node.Name
			if line, ok := formatSurgeProxyLine(ep, opts.SkipValidCAPin); ok {
				b.WriteString(line + "\n")
				emittedLogical = append(emittedLogical, node)
			}
		}
	}

	compiled, err := names.compileGroups(opts, emittedLogical)
	if err != nil {
		return nil, err
	}
	groups := compiled.groups

	b.WriteString("\n[Proxy Group]\n")
	for _, g := range groups {
		if len(g.Proxies) == 0 {
			continue
		}
		gName := g.Name
		gType := strings.ToLower(strings.TrimSpace(g.Type))
		switch gType {
		case "url-test", "fallback", "load-balance", "select":
		default:
			gType = "select"
		}

		line := fmt.Sprintf("%s = %s, %s", gName, gType, strings.Join(g.Proxies, ", "))
		if gType != "select" {
			testURL := firstNonEmpty(g.URL, "https://cp.cloudflare.com/generate_204")
			interval := g.Interval
			if interval <= 0 {
				interval = 300
			}
			line += fmt.Sprintf(", url=%s, interval=%d", testURL, interval)
			if gType == "url-test" {
				tol := g.Tolerance
				if tol <= 0 {
					tol = 50
				}
				line += fmt.Sprintf(", tolerance=%d", tol)
			}
		}
		if g.Hidden {
			line += ", hidden=true"
		}
		b.WriteString(line + "\n")
	}

	for _, fb := range fallbacks {
		b.WriteString(fmt.Sprintf("%s = fallback, %s, url=https://cp.cloudflare.com/generate_204, interval=60, hidden=true\n",
			fb.GroupName, strings.Join(fb.Members, ", ")))
	}

	primaryGroup := groups[0].Name
	b.WriteString("\n[Rule]\n")
	quicEmitted := opts.DisableBlockQUIC
	for _, rs := range surgeRuleSets(opts.RuleSource) {
		u := buildMirrorURL(opts.CDNMirror, rs.Owner, rs.Repo, rs.Branch, rs.Path)
		target := compiled.target(rs.Role, "")
		if rs.DomainSet {
			b.WriteString(fmt.Sprintf("DOMAIN-SET,%s,%s\n", u, target))
		} else if rs.NoResolve {
			b.WriteString(fmt.Sprintf("RULE-SET,%s,%s,no-resolve\n", u, target))
		} else {
			b.WriteString(fmt.Sprintf("RULE-SET,%s,%s\n", u, target))
		}
		if !quicEmitted && rs.BlockQUICAfter {
			b.WriteString("AND,((PROTOCOL,UDP), (DEST-PORT,443)),REJECT-NO-DROP\n")
			quicEmitted = true
		}
	}
	if !quicEmitted {
		b.WriteString("AND,((PROTOCOL,UDP), (DEST-PORT,443)),REJECT-NO-DROP\n")
	}
	b.WriteString("GEOIP,CN,DIRECT\n")
	b.WriteString(fmt.Sprintf("FINAL,%s,dns-failed\n", primaryGroup))

	return b.Bytes(), nil
}

func formatSurgeProxyLine(n ProxyNodeIR, skipValidCAPin bool) (string, bool) {
	pType := strings.ToLower(strings.TrimSpace(n.Protocol))
	if pType == "ss2022" || pType == "shadowsocks" {
		pType = "ss"
	}
	if pType == "socks" {
		pType = "socks5"
	}

	var parts []string
	switch pType {
	case "anytls":
		parts = append(parts, "anytls", n.Server, strconv.Itoa(n.Port), "password="+n.Password, "reuse=true")
		if n.SNI != "" {
			parts = append(parts, "sni="+n.SNI)
		}
		if n.SkipCertVerify {
			parts = append(parts, "skip-cert-verify=true")
		}

	case "hysteria2":
		parts = append(parts, "hysteria2", n.Server, strconv.Itoa(n.Port), "password="+n.Password)
		down := n.DownMbps
		if down <= 0 {
			down = 100
		}
		parts = append(parts, fmt.Sprintf("download-bandwidth=%d", down))
		if n.PortHopRange != "" {
			parts = append(parts, "port-hopping="+n.PortHopRange)
		}
		if n.ObfsPassword != "" {
			parts = append(parts, "obfs="+firstNonEmpty(n.Obfs, "salamander"), "obfs-password="+n.ObfsPassword)
		}
		if n.SNI != "" {
			parts = append(parts, "sni="+n.SNI)
		}
		if n.PinSHA256 != "" && !(skipValidCAPin && n.IsValidCACert) {
			parts = append(parts, "server-cert-fingerprint-sha256="+n.PinSHA256)
		}
		if n.SkipCertVerify {
			parts = append(parts, "skip-cert-verify=true")
		}

	case "trojan":
		parts = append(parts, "trojan", n.Server, strconv.Itoa(n.Port), "password="+n.Password)
		if n.SNI != "" {
			parts = append(parts, "sni="+n.SNI)
		}
		if n.SkipCertVerify {
			parts = append(parts, "skip-cert-verify=true")
		}
		if strings.EqualFold(n.Network, "ws") {
			parts = append(parts, "ws=true", "ws-path="+firstNonEmpty(n.Path, "/"))
			if n.Host != "" {
				parts = append(parts, "ws-headers=Host:"+n.Host)
			}
		}

	case "vmess":
		parts = append(parts, "vmess", n.Server, strconv.Itoa(n.Port),
			"username="+n.UUID, "vmess-aead=true", "encrypt-method="+firstNonEmpty(n.Security, "auto"))
		if n.TLS {
			parts = append(parts, "tls=true")
			if n.SNI != "" {
				parts = append(parts, "sni="+n.SNI)
			}
			if n.SkipCertVerify {
				parts = append(parts, "skip-cert-verify=true")
			}
		}
		if strings.EqualFold(n.Network, "ws") {
			parts = append(parts, "ws=true", "ws-path="+firstNonEmpty(n.Path, "/"))
			if n.Host != "" {
				parts = append(parts, "ws-headers=Host:"+n.Host)
			}
		}

	case "ss":
		udpFlag := "udp-relay=true"
		if n.DisableUDP {
			udpFlag = "udp-relay=false"
		}
		parts = append(parts, "ss", n.Server, strconv.Itoa(n.Port),
			"encrypt-method="+n.Method, "password="+n.Password, udpFlag)

	case "socks5":
		kind := "socks5"
		if n.TLS {
			kind = "socks5-tls"
		}
		parts = append(parts, kind, n.Server, strconv.Itoa(n.Port))
		if n.Username != "" {
			parts = append(parts, "username="+n.Username)
		}
		if n.Password != "" {
			parts = append(parts, "password="+n.Password)
		}
		if n.DisableUDP {
			parts = append(parts, "udp-relay=false")
		} else {
			parts = append(parts, "udp-relay=true")
		}
		if n.TLS && n.SkipCertVerify {
			parts = append(parts, "skip-cert-verify=true")
		}

	case "http":
		kind := "http"
		if n.TLS {
			kind = "https"
		}
		parts = append(parts, kind, n.Server, strconv.Itoa(n.Port))
		if n.Username != "" {
			parts = append(parts, "username="+n.Username)
		}
		if n.Password != "" {
			parts = append(parts, "password="+n.Password)
		}
		if n.TLS && n.SkipCertVerify {
			parts = append(parts, "skip-cert-verify=true")
		}

	default:
		return "", false
	}

	if strings.TrimSpace(n.DialerProxy) != "" {
		parts = append(parts, "underlying-proxy="+sanitizeSurgeName(n.DialerProxy))
	}
	return fmt.Sprintf("%s = %s", sanitizeSurgeName(n.Name), strings.Join(parts, ", ")), true
}

func sanitizeSurgeName(s string) string {
	s = strings.ReplaceAll(s, ",", " ")
	s = strings.ReplaceAll(s, "=", "-")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", "")
	return strings.TrimSpace(s)
}
