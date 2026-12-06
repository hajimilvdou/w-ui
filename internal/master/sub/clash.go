package sub

import (
	"bytes"
	"strconv"
	"strings"

	"w-ui/pkg/protocol"
)

func writeQuotedLine(b *bytes.Buffer, prefix, val string) {
	b.WriteString(prefix)
	b.Write(strconv.AppendQuote(b.AvailableBuffer(), val))
	b.WriteByte('\n')
}

func writeRawLine(b *bytes.Buffer, prefix, val string) {
	b.WriteString(prefix)
	b.WriteString(val)
	b.WriteByte('\n')
}

func writeIntLine(b *bytes.Buffer, prefix string, val int) {
	b.WriteString(prefix)
	b.Write(strconv.AppendInt(b.AvailableBuffer(), int64(val), 10))
	b.WriteByte('\n')
}

func writeMbpsQuotedLine(b *bytes.Buffer, prefix string, mbps int) {
	b.WriteString(prefix)
	b.WriteByte('"')
	b.Write(strconv.AppendInt(b.AvailableBuffer(), int64(mbps), 10))
	b.WriteString(" Mbps\"\n")
}

func renderClashYAML(nodes []ProxyNodeIR, opts RenderOptions) ([]byte, error) {
	groups := opts.Groups
	if len(groups) == 0 {
		groups = []GroupSpec{
			{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"自动选择", "DIRECT"}},
			{Name: "自动选择", Type: "url-test", IncludeAll: true, URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
		}
	}
	primaryGroup := groups[0].Name
	hardened := !opts.DisableHardenedSecurity
	blockQUIC := !opts.DisableBlockQUIC

	var b bytes.Buffer
	b.Grow(4096 + len(nodes)*512)
	b.WriteString("mixed-port: 7890\n")
	b.WriteString("allow-lan: false\n")
	b.WriteString("bind-address: 127.0.0.1\n")
	b.WriteString("mode: rule\n")
	b.WriteString("log-level: warning\n")
	b.WriteString("ipv6: true\n")
	if hardened {
		b.WriteString("unified-delay: true\n")
		b.WriteString("tcp-concurrent: true\n")
		b.WriteString("find-process-mode: strict\n")
		b.WriteString("global-client-fingerprint: chrome\n")
		b.WriteString("sniffer:\n")
		b.WriteString("  enable: true\n")
		b.WriteString("  force-dns-mapping: true\n")
		b.WriteString("  parse-pure-ip: true\n")
		b.WriteString("  override-destination: true\n")
		b.WriteString("  sniff:\n")
		b.WriteString("    HTTP:\n")
		b.WriteString("      ports: [80, 8080-8880]\n")
		b.WriteString("      override-destination: true\n")
		b.WriteString("    TLS:\n")
		b.WriteString("      ports: [443, 8443]\n")
		b.WriteString("    QUIC:\n")
		b.WriteString("      ports: [443, 8443]\n")
		b.WriteString("  skip-domain:\n")
		b.WriteString("    - \"Mijia Cloud\"\n")
		b.WriteString("    - \"+.push.apple.com\"\n")
		b.WriteString("tun:\n")
		b.WriteString("  enable: false\n")
		b.WriteString("  stack: mixed\n")
		b.WriteString("  auto-route: true\n")
		b.WriteString("  auto-redirect: true\n")
		b.WriteString("  auto-detect-interface: true\n")
		b.WriteString("  strict-route: true\n")
		b.WriteString("  dns-hijack:\n")
		b.WriteString("    - \"any:53\"\n")
		b.WriteString("    - \"tcp://any:53\"\n")
		b.WriteString("dns:\n")
		b.WriteString("  enable: true\n")
		b.WriteString("  cache-algorithm: arc\n")
		b.WriteString("  ipv6: true\n")
		b.WriteString("  enhanced-mode: fake-ip\n")
		b.WriteString("  fake-ip-range: 198.18.0.1/16\n")
		b.WriteString("  respect-rules: true\n")
		b.WriteString("  default-nameserver:\n")
		b.WriteString("    - 223.5.5.5\n")
		b.WriteString("    - 119.29.29.29\n")
		b.WriteString("  proxy-server-nameserver:\n")
		b.WriteString("    - https://223.5.5.5/dns-query\n")
		b.WriteString("    - https://1.12.12.12/dns-query\n")
		b.WriteString("  direct-nameserver:\n")
		b.WriteString("    - https://223.5.5.5/dns-query\n")
		b.WriteString("    - https://1.12.12.12/dns-query\n")
		b.WriteString("  nameserver:\n")
		b.WriteString("    - https://1.1.1.1/dns-query\n")
		b.WriteString("    - https://8.8.8.8/dns-query\n")
		b.WriteString("  nameserver-policy:\n")
		b.WriteString("    \"+.cn\":\n")
		b.WriteString("      - https://223.5.5.5/dns-query\n")
		b.WriteString("      - https://1.12.12.12/dns-query\n")
		b.WriteString("    \"+.edu.cn\":\n")
		b.WriteString("      - https://223.5.5.5/dns-query\n")
		b.WriteString("      - https://1.12.12.12/dns-query\n")
		b.WriteString("  fake-ip-filter:\n")
		b.WriteString("    - \"*.lan\"\n")
		b.WriteString("    - \"*.local\"\n")
		b.WriteString("    - \"*.arpa\"\n")
		b.WriteString("    - \"localhost.ptlogin2.qq.com\"\n")
		b.WriteString("    - \"+.msftconnecttest.com\"\n")
		b.WriteString("    - \"+.msftncsi.com\"\n")
		b.WriteString("    - \"time.*.com\"\n")
		b.WriteString("    - \"ntp.*.com\"\n")
		b.WriteString("    - \"+.stun.*.*\"\n")
		b.WriteString("    - \"+.stun.*.*.*\"\n")
		b.WriteString("    - \"+.edu.cn\"\n\n")
	} else {
		b.WriteString("dns:\n")
		b.WriteString("  enable: true\n")
		b.WriteString("  enhanced-mode: fake-ip\n")
		b.WriteString("  default-nameserver:\n")
		b.WriteString("    - 223.5.5.5\n")
		b.WriteString("    - 119.29.29.29\n")
		b.WriteString("  nameserver:\n")
		b.WriteString("    - https://223.5.5.5/dns-query\n")
		b.WriteString("    - https://1.12.12.12/dns-query\n")
		b.WriteString("  fallback:\n")
		b.WriteString("    - https://1.1.1.1/dns-query\n")
		b.WriteString("    - https://8.8.8.8/dns-query\n\n")
	}

	// Track logical nodes (for visual proxy groups) AND hidden dual-stack fallback groups.
	type fallbackEntry struct {
		GroupName string
		Members   []string
	}
	var fallbacks []fallbackEntry
	prepared := prepareDisplayNodes(nodes, opts.AppendMultLabel, nil)
	logicalNodes := make([]ProxyNodeIR, 0, len(prepared))

	b.WriteString("proxies:\n")
	for _, node := range prepared {
		endpoints, needFB := node.ExpandDualStackEntry()
		if len(endpoints) == 0 {
			continue
		}
		logicalNodes = append(logicalNodes, node)
		if needFB {
			members := make([]string, 0, len(endpoints))
			for _, ep := range endpoints {
				writeClashProxyYAML(&b, ep, opts.SkipValidCAPin)
				members = append(members, ep.Name)
			}
			fallbacks = append(fallbacks, fallbackEntry{
				GroupName: node.Name,
				Members:   members,
			})
		} else {
			writeClashProxyYAML(&b, endpoints[0], opts.SkipValidCAPin)
		}
	}

	b.WriteString("\nproxy-groups:\n")
	for _, g := range groups {
		matched := matchGroupNodes(g, logicalNodes)
		writeQuotedLine(&b, "  - name: ", g.Name)
		gType := strings.TrimSpace(g.Type)
		if gType == "" {
			gType = "select"
		}
		writeRawLine(&b, "    type: ", safeClashRuleScalar(gType))
		if gType != "select" {
			testURL := firstNonEmpty(g.URL, "https://cp.cloudflare.com/generate_204")
			interval := g.Interval
			if interval <= 0 {
				interval = 300
			}
			writeQuotedLine(&b, "    url: ", testURL)
			writeIntLine(&b, "    interval: ", interval)
			if gType == "url-test" && g.Tolerance > 0 {
				writeIntLine(&b, "    tolerance: ", g.Tolerance)
			}
		}
		b.WriteString("    proxies:\n")
		seen := make(map[string]struct{}, len(g.Proxies)+len(matched))
		emitted := 0
		for _, fixed := range g.Proxies {
			if fixed == "" {
				continue
			}
			if _, dup := seen[fixed]; dup {
				continue
			}
			seen[fixed] = struct{}{}
			writeQuotedLine(&b, "      - ", fixed)
			emitted++
		}
		for _, m := range matched {
			if m.Name == "" {
				continue
			}
			if _, dup := seen[m.Name]; dup {
				continue
			}
			seen[m.Name] = struct{}{}
			writeQuotedLine(&b, "      - ", m.Name)
			emitted++
		}
		if emitted == 0 {
			b.WriteString("      - DIRECT\n")
		}
	}

	// Emit hidden per-node Dual-Stack Fallback Groups so raw-IP dual-stack nodes seamlessly fail over
	// between IPv4 and IPv6 according to EntryIPMode priority!
	for _, fb := range fallbacks {
		writeQuotedLine(&b, "  - name: ", fb.GroupName)
		b.WriteString("    type: fallback\n")
		b.WriteString("    hidden: true\n")
		b.WriteString("    url: \"https://cp.cloudflare.com/generate_204\"\n")
		b.WriteString("    interval: 60\n")
		b.WriteString("    proxies:\n")
		for _, m := range fb.Members {
			writeQuotedLine(&b, "      - ", m)
		}
	}

	// Emit upstream continuously-updated GitHub rule-providers + RULE-SET routing rules.
	providers := clashProvidersForSource(opts.RuleSource, opts.CustomRules)
	b.WriteString("\nrule-providers:\n")
	for _, rp := range providers {
		rpURL := rp.DirectURL
		if rpURL == "" {
			rpURL = buildMirrorURL(opts.CDNMirror, rp.Owner, rp.Repo, rp.Branch, rp.Path)
		}
		interval := rp.Interval
		if interval <= 0 {
			interval = 86400
		}
		b.WriteString("  ")
		b.WriteString(safeClashRuleScalar(rp.Key))
		b.WriteString(":\n")
		b.WriteString("    type: http\n")
		writeRawLine(&b, "    behavior: ", safeClashRuleScalar(rp.Behavior))
		if rp.Format != "" {
			writeRawLine(&b, "    format: ", safeClashRuleScalar(rp.Format))
		}
		writeQuotedLine(&b, "    url: ", rpURL)
		if hardened {
			writeQuotedLine(&b, "    proxy: ", primaryGroup)
		}
		ext := rp.Format
		if ext == "" {
			ext = "yaml"
		}
		writeQuotedLine(&b, "    path: ", "./ruleset/"+rp.Key+"."+ext)
		writeIntLine(&b, "    interval: ", interval)
	}

	b.WriteString("\nrules:\n")
	if hardened {
		b.WriteString("  - DOMAIN-SUFFIX,local,DIRECT\n")
		b.WriteString("  - DOMAIN-SUFFIX,lan,DIRECT\n")
		b.WriteString("  - IP-CIDR,127.0.0.0/8,DIRECT,no-resolve\n")
		b.WriteString("  - IP-CIDR,10.0.0.0/8,DIRECT,no-resolve\n")
		b.WriteString("  - IP-CIDR,172.16.0.0/12,DIRECT,no-resolve\n")
		b.WriteString("  - IP-CIDR,192.168.0.0/16,DIRECT,no-resolve\n")
		b.WriteString("  - IP-CIDR,100.64.0.0/10,DIRECT,no-resolve\n")
	}
	if blockQUIC {
		b.WriteString("  - AND,((NETWORK,UDP),(DST-PORT,443)),REJECT\n")
	}
	for _, rp := range providers {
		target := resolveRoleTarget(rp.Role, rp.CustomDest, groups)
		b.WriteString("  - RULE-SET,")
		b.WriteString(safeClashRuleScalar(rp.Key))
		b.WriteByte(',')
		b.WriteString(safeClashRuleScalar(target))
		if rp.NoResolve {
			b.WriteString(",no-resolve\n")
		} else {
			b.WriteByte('\n')
		}
	}
	b.WriteString("  - MATCH,")
	b.WriteString(safeClashRuleScalar(primaryGroup))
	b.WriteByte('\n')

	return b.Bytes(), nil
}

// writeClashProxyYAML writes deterministic key-ordered Clash/Mihomo YAML for a single proxy endpoint.
func writeClashProxyYAML(b *bytes.Buffer, n ProxyNodeIR, skipValidCAPin bool) {
	pType := strings.ToLower(n.Protocol)
	if pType == "ss2022" || pType == "shadowsocks" {
		pType = "ss"
	}
	if pType == "socks" {
		pType = "socks5"
	}
	writeQuotedLine(b, "  - name: ", n.Name)
	writeRawLine(b, "    type: ", pType)
	writeQuotedLine(b, "    server: ", n.Server)
	writeIntLine(b, "    port: ", n.Port)
	if pType != "http" {
		b.WriteString("    udp: true\n")
	}
	if n.DialerProxy != "" {
		writeQuotedLine(b, "    dialer-proxy: ", n.DialerProxy)
	}

	// Domain-based dual-stack priority: emit Mihomo native ip-version preference.
	if ipVer := clashIPVersion(n.EntryIPMode); ipVer != "" && n.Server != n.ServerIPv4 && n.Server != n.ServerIPv6 {
		writeRawLine(b, "    ip-version: ", ipVer)
	}

	switch pType {
	case "anytls":
		writeQuotedLine(b, "    password: ", n.Password)
		writeQuotedLine(b, "    client-fingerprint: ", firstNonEmpty(n.Fingerprint, "chrome"))
		b.WriteString("    idle-session-check-interval: 30\n")
		b.WriteString("    idle-session-timeout: 30\n")
		b.WriteString("    min-idle-session: 0\n")
		if n.SNI != "" {
			writeQuotedLine(b, "    sni: ", n.SNI)
		}
		alpn := n.ALPN
		if len(alpn) == 0 {
			alpn = []string{"h2", "http/1.1"}
		}
		b.WriteString("    alpn:\n")
		for _, a := range alpn {
			writeQuotedLine(b, "      - ", a)
		}
		if n.SkipCertVerify {
			b.WriteString("    skip-cert-verify: true\n")
		}

	case "vless":
		writeQuotedLine(b, "    uuid: ", n.UUID)
		if n.Flow != "" {
			writeQuotedLine(b, "    flow: ", n.Flow)
		}
		netType := strings.ToLower(firstNonEmpty(n.Network, "tcp"))
		clashNet := netType
		if netType == "httpupgrade" {
			clashNet = "ws"
		}
		writeRawLine(b, "    network: ", clashNet)
		if n.TLS {
			b.WriteString("    tls: true\n")
		}
		if n.SNI != "" {
			writeQuotedLine(b, "    servername: ", n.SNI)
		}
		if n.Fingerprint != "" {
			writeQuotedLine(b, "    client-fingerprint: ", n.Fingerprint)
		}
		if n.RealityPubKey != "" {
			b.WriteString("    reality-opts:\n")
			writeQuotedLine(b, "      public-key: ", n.RealityPubKey)
			if n.RealityShortID != "" {
				writeQuotedLine(b, "      short-id: ", n.RealityShortID)
			}
			// Critical Xray-core 25.5+/26.x REALITY post-quantum compatibility for Mihomo!
			b.WriteString("      support-x25519mlkem768: true\n")
		} else if n.TLS && n.SkipCertVerify {
			b.WriteString("    skip-cert-verify: true\n")
		}
		writeClashTransportOpts(b, netType, n)

	case "trojan":
		writeQuotedLine(b, "    password: ", n.Password)
		if n.SNI != "" {
			writeQuotedLine(b, "    sni: ", n.SNI)
		}
		if n.Fingerprint != "" {
			writeQuotedLine(b, "    client-fingerprint: ", n.Fingerprint)
		}
		netType := strings.ToLower(firstNonEmpty(n.Network, "tcp"))
		if netType != "tcp" {
			clashNet := netType
			if netType == "httpupgrade" {
				clashNet = "ws"
			}
			writeRawLine(b, "    network: ", clashNet)
			writeClashTransportOpts(b, netType, n)
		}
		if n.RealityPubKey != "" {
			b.WriteString("    reality-opts:\n")
			writeQuotedLine(b, "      public-key: ", n.RealityPubKey)
			if n.RealityShortID != "" {
				writeQuotedLine(b, "      short-id: ", n.RealityShortID)
			}
			b.WriteString("      support-x25519mlkem768: true\n")
		} else if n.SkipCertVerify {
			b.WriteString("    skip-cert-verify: true\n")
		}

	case "vmess":
		writeQuotedLine(b, "    uuid: ", n.UUID)
		writeIntLine(b, "    alterId: ", n.AlterID)
		writeQuotedLine(b, "    cipher: ", firstNonEmpty(n.Security, "auto"))
		netType := strings.ToLower(firstNonEmpty(n.Network, "tcp"))
		clashNet := netType
		if netType == "httpupgrade" {
			clashNet = "ws"
		}
		writeRawLine(b, "    network: ", clashNet)
		if n.TLS {
			b.WriteString("    tls: true\n")
			if n.SNI != "" {
				writeQuotedLine(b, "    servername: ", n.SNI)
			}
			if n.Fingerprint != "" {
				writeQuotedLine(b, "    client-fingerprint: ", n.Fingerprint)
			}
			if n.SkipCertVerify {
				b.WriteString("    skip-cert-verify: true\n")
			}
		}
		writeClashTransportOpts(b, netType, n)

	case "hysteria2":
		writeQuotedLine(b, "    password: ", n.Password)
		if n.PortHopRange != "" {
			writeQuotedLine(b, "    ports: ", n.PortHopRange)
		}
		if n.ObfsPassword != "" {
			writeQuotedLine(b, "    obfs: ", firstNonEmpty(n.Obfs, "salamander"))
			writeQuotedLine(b, "    obfs-password: ", n.ObfsPassword)
		}
		if n.UpMbps > 0 {
			writeMbpsQuotedLine(b, "    up: ", n.UpMbps)
		}
		if n.DownMbps > 0 {
			writeMbpsQuotedLine(b, "    down: ", n.DownMbps)
		}
		if n.SNI != "" {
			writeQuotedLine(b, "    sni: ", n.SNI)
		}
		if n.PinSHA256 != "" && !(skipValidCAPin && n.IsValidCACert) {
			writeQuotedLine(b, "    fingerprint: ", n.PinSHA256)
		}
		if n.SkipCertVerify {
			b.WriteString("    skip-cert-verify: true\n")
		}

	case "ss":
		writeQuotedLine(b, "    cipher: ", n.Method)
		writeQuotedLine(b, "    password: ", n.Password)

	case "socks5", "http":
		if n.Username != "" {
			writeQuotedLine(b, "    username: ", n.Username)
		}
		if n.Password != "" {
			writeQuotedLine(b, "    password: ", n.Password)
		}
		if n.TLS {
			b.WriteString("    tls: true\n")
			if n.SkipCertVerify {
				b.WriteString("    skip-cert-verify: true\n")
			}
		}
	}
}

func writeClashTransportOpts(b *bytes.Buffer, netType string, n ProxyNodeIR) {
	switch netType {
	case "ws", "httpupgrade":
		if n.Path != "" || n.Host != "" || netType == "httpupgrade" {
			b.WriteString("    ws-opts:\n")
			writeQuotedLine(b, "      path: ", firstNonEmpty(n.Path, "/"))
			if n.Host != "" {
				b.WriteString("      headers:\n")
				writeQuotedLine(b, "        Host: ", n.Host)
			}
			if netType == "httpupgrade" {
				b.WriteString("      v2ray-http-upgrade: true\n")
			}
		}
	case "xhttp":
		if n.Path != "" || n.Host != "" {
			b.WriteString("    xhttp-opts:\n")
			if n.Path != "" {
				writeQuotedLine(b, "      path: ", n.Path)
			}
			if n.Host != "" {
				writeQuotedLine(b, "      host: ", n.Host)
			}
		}
	case "grpc":
		svc := firstNonEmpty(n.ServiceName, strings.TrimPrefix(n.Path, "/"))
		if svc != "" {
			b.WriteString("    grpc-opts:\n")
			writeQuotedLine(b, "      grpc-service-name: ", svc)
		}
	}
}

func clashIPVersion(mode protocol.IPStackMode) string {
	switch mode {
	case protocol.IPModeV4Only:
		return "ipv4"
	case protocol.IPModeV6Only:
		return "ipv6"
	case protocol.IPModeDualPreferV6:
		return "ipv6-prefer"
	case protocol.IPModeDualPreferV4:
		return "ipv4-prefer"
	default:
		return ""
	}
}

func yamlQuote(s string) string {
	return strconv.Quote(s)
}
