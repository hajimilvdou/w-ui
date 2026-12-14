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

// --- 仅普通枚举值可直接写入，避免 YAML 将动态文本识别为布尔值或额外字段 ---
func plainClashToken(val string) bool {
	if val == "" || val[0] < 'a' || val[0] > 'z' {
		return false
	}
	switch val {
	case "y", "n", "yes", "no", "true", "false", "on", "off", "null":
		return false
	}
	for _, r := range val {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func writeTokenLine(b *bytes.Buffer, prefix, val string) {
	if !plainClashToken(val) {
		writeQuotedLine(b, prefix, val)
		return
	}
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
	hardened := !opts.DisableHardenedSecurity
	blockQUIC := !opts.DisableBlockQUIC
	providers := clashProvidersForSource(opts.RuleSource, opts.CustomRules)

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
		// --- 关联内置直连域名规则集，避免国内 .com/.net 站点发往海外 DoH 导致 CDN 绕路 ---
		for _, rp := range providers {
			if rp.Role == "direct" && rp.Behavior == "domain" && rp.DirectURL == "" {
				b.WriteString("    \"rule-set:" + rp.Key + "\":\n")
				b.WriteString("      - https://223.5.5.5/dns-query\n")
				b.WriteString("      - https://1.12.12.12/dns-query\n")
			}
		}
		b.WriteString("  fake-ip-filter:\n")
		b.WriteString("    - \"*.lan\"\n")
		b.WriteString("    - \"*.local\"\n")
		b.WriteString("    - \"*.arpa\"\n")
		b.WriteString("    - \"localhost.ptlogin2.qq.com\"\n")
		b.WriteString("    - \"localhost.sec.qq.com\"\n")
		b.WriteString("    - \"localhost.work.weixin.qq.com\"\n")
		b.WriteString("    - \"+.msftconnecttest.com\"\n")
		b.WriteString("    - \"+.msftncsi.com\"\n")
		b.WriteString("    - \"+.push.apple.com\"\n")
		b.WriteString("    - \"+.market.xiaomi.com\"\n")
		b.WriteString("    - \"+.pool.ntp.org\"\n")
		b.WriteString("    - \"time.*.com\"\n")
		b.WriteString("    - \"time.*.gov\"\n")
		b.WriteString("    - \"time.*.apple.com\"\n")
		b.WriteString("    - \"time-ios.apple.com\"\n")
		b.WriteString("    - \"ntp.*.com\"\n")
		b.WriteString("    - \"+.stun.*.*\"\n")
		b.WriteString("    - \"+.stun.*.*.*\"\n")
		b.WriteString("    - \"+.battlenet.com.cn\"\n")
		b.WriteString("    - \"+.xboxlive.com\"\n")
		b.WriteString("    - \"+.nintendo.net\"\n")
		b.WriteString("    - \"+.playstation.net\"\n")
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
	prepared, names := prepareDisplayNodes(nodes, opts)
	logicalNodes := make([]ProxyNodeIR, 0, len(prepared))

	b.WriteString("proxies:\n")
	for _, node := range prepared {
		if !FormatClash.supportsNode(&node) {
			continue
		}
		endpoints, needFB := names.expand(node)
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

	compiled, err := names.compileGroups(opts, logicalNodes)
	if err != nil {
		return nil, err
	}
	groups := compiled.groups
	primaryGroup := groups[0].Name
	b.WriteString("\nproxy-groups:\n")
	for _, g := range groups {
		if len(g.Proxies) == 0 {
			continue
		}
		writeQuotedLine(&b, "  - name: ", g.Name)
		gType := strings.TrimSpace(g.Type)
		if gType == "" {
			gType = "select"
		}
		writeTokenLine(&b, "    type: ", gType)
		if g.Hidden {
			b.WriteString("    hidden: true\n")
		}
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
		for _, member := range g.Proxies {
			writeQuotedLine(&b, "      - ", member)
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
	rules := clashRoutingRules(&b, names, compiled, providers, blockQUIC)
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
		b.Write(strconv.AppendQuote(b.AvailableBuffer(), rp.Key))
		b.WriteString(":\n")
		b.WriteString("    type: http\n")
		writeTokenLine(&b, "    behavior: ", rp.Behavior)
		if rp.Format != "" {
			writeTokenLine(&b, "    format: ", rp.Format)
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
		b.WriteString("  - IP-CIDR6,::1/128,DIRECT,no-resolve\n")
		b.WriteString("  - IP-CIDR6,fc00::/7,DIRECT,no-resolve\n")
		b.WriteString("  - IP-CIDR6,fe80::/10,DIRECT,no-resolve\n")
	}
	// --- YAML 以整条规则为一个标量，字段内的引号会成为目标名称的一部分 ---
	for _, rule := range rules {
		writeQuotedLine(&b, "  - ", rule)
	}

	return b.Bytes(), nil
}

// clashRoutingRules 在策略组段结束前，为包含规则分隔符的目标生成唯一的单成员组。
// 引用同一目标的多条规则复用一个组，节点名、过滤条件和前置链路保持原样。
func clashRoutingRules(b *bytes.Buffer, names displayNames, compiled compiledGroups, providers []clashRuleProviderSpec, blockQUIC bool) []string {
	aliases := make(map[string]string)
	target := func(name string) string {
		if !strings.ContainsAny(name, ",\r\n") {
			return name
		}
		if alias, ok := aliases[name]; ok {
			return alias
		}
		alias := names.claim("rule-target-" + strconv.Itoa(len(aliases)+1))
		aliases[name] = alias
		writeQuotedLine(b, "  - name: ", alias)
		b.WriteString("    type: select\n    hidden: true\n    proxies:\n")
		writeQuotedLine(b, "      - ", name)
		return alias
	}
	rules := make([]string, 0, len(providers)*2+4)
	quicEmitted := !blockQUIC
	for _, rp := range providers {
		rawDest := compiled.target(rp.Role, rp.CustomDest)
		dest := target(rawDest)
		rule := "RULE-SET," + rp.Key + "," + dest
		if rp.NoResolve {
			rule += ",no-resolve"
		}
		rules = append(rules, rule)
		// --- Mihomo 会在目标节点不支持 UDP 时跳过该规则继续向下匹配；对包含代理的目标补一条同集 UDP 拒绝，防止业务 UDP 落入后续 CN IP 或内建 DIRECT ---
		if compiled.targetHasProxy(rawDest) {
			subRule := "RULE-SET," + rp.Key
			if rp.NoResolve {
				subRule += ",no-resolve"
			}
			rules = append(rules, "AND,((NETWORK,UDP),("+subRule+")),REJECT")
		}
		// --- 将 UDP/443 拦截放在国内直连域名段之后，放行国内 QUIC 同时促使海外流量回退 TCP ---
		if !quicEmitted && rp.BlockQUICAfter {
			rules = append(rules, "AND,((NETWORK,UDP),(DST-PORT,443)),REJECT")
			quicEmitted = true
		}
	}
	if !quicEmitted {
		rules = append(rules, "AND,((NETWORK,UDP),(DST-PORT,443)),REJECT")
	}
	primaryRaw := compiled.groups[0].Name
	primary := target(primaryRaw)
	// --- 在最终 MATCH 前补 NETWORK,UDP 兜底拒绝：主组当前选中不支持 UDP 的代理时拒绝该 UDP，阻止 Mihomo 跳过 MATCH 回落到内建 DIRECT，同时保持 MATCH 为最后一条规则 ---
	if compiled.targetHasProxy(primaryRaw) {
		rules = append(rules, "NETWORK,UDP,"+primary, "NETWORK,UDP,REJECT")
	}
	return append(rules, "MATCH,"+primary)
}

// VerifiedClashKeys 核对实际生成的 YAML，只返回所有端点都匹配的逻辑节点引用。
func VerifiedClashKeys(body []byte, nodes []ProxyNodeIR, opts RenderOptions) map[string]bool {
	type endpoint struct {
		server, protocol string
		port             int
	}
	actual := make(map[string]endpoint, len(nodes))
	duplicate := false
	ok := readClashProxies(bytes.NewReader(body), func(node ProxyNodeIR) {
		if _, exists := actual[node.Name]; exists {
			duplicate = true
		}
		actual[node.Name] = endpoint{node.Server, node.Protocol, node.Port}
	})
	if !ok || duplicate || len(actual) == 0 {
		return nil
	}
	// --- 复用渲染时的名称分配顺序。同名外部节点或双栈的单个副本不能顶替完整入口 ---
	prepared, names := prepareDisplayNodes(nodes, opts)
	verified := make(map[string]bool)
	for _, node := range prepared {
		endpoints, _ := names.expand(node)
		if node.NodeKey == "" || node.IsExternal || len(endpoints) == 0 {
			continue
		}
		matched := true
		for _, ep := range endpoints {
			if actual[ep.Name] != (endpoint{ep.Server, ep.Protocol, ep.Port}) {
				matched = false
				break
			}
		}
		if matched {
			verified[node.NodeKey] = true
		}
	}
	return verified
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
	writeTokenLine(b, "    type: ", pType)
	writeQuotedLine(b, "    server: ", n.Server)
	writeIntLine(b, "    port: ", n.Port)
	if pType != "http" {
		if n.DisableUDP {
			b.WriteString("    udp: false\n")
		} else {
			b.WriteString("    udp: true\n")
		}
	}
	if n.DialerProxy != "" {
		writeQuotedLine(b, "    dialer-proxy: ", n.DialerProxy)
	}

	// Domain-based dual-stack priority: emit Mihomo native ip-version preference.
	if ipVer := clashIPVersion(n.EntryIPMode); ipVer != "" && n.Server != n.ServerIPv4 && n.Server != n.ServerIPv6 {
		writeTokenLine(b, "    ip-version: ", ipVer)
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
		writeClashTransportOpts(b, n, false)

	case "trojan":
		writeQuotedLine(b, "    password: ", n.Password)
		if n.SNI != "" {
			writeQuotedLine(b, "    sni: ", n.SNI)
		}
		if n.Fingerprint != "" {
			writeQuotedLine(b, "    client-fingerprint: ", n.Fingerprint)
		}
		writeClashTransportOpts(b, n, true)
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
		writeClashTransportOpts(b, n, false)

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

// --- 三种协议共用传输层输出，Trojan 默认省略 TCP ---
func writeClashTransportOpts(b *bytes.Buffer, n ProxyNodeIR, omitTCP bool) {
	netType := strings.ToLower(firstNonEmpty(n.Network, "tcp"))
	if omitTCP && netType == "tcp" {
		return
	}
	value := netType
	if value == "httpupgrade" {
		value = "ws"
	}
	writeTokenLine(b, "    network: ", value)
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
