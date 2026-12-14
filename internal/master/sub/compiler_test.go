package sub

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"w-ui/pkg/protocol"
)

func TestDualStackEntryFallbackAndMihomoCompat(t *testing.T) {
	nodes := []ProxyNodeIR{
		{
			Name:          "日本大阪-优化",
			Protocol:      "vless",
			ServerIPv4:    "203.0.113.196",
			ServerIPv6:    "2001:db8:6::2b8",
			EntryIPMode:   protocol.IPModeDualPreferV4, // Raw dual-stack IP => auto hidden fallback group [IPv4, IPv6]
			Port:          443,
			UUID:          "11111111-2222-3333-4444-555555555555",
			Flow:          "xtls-rprx-vision",
			Network:       "tcp",
			TLS:           true,
			SNI:           "www.apple.com",
			Fingerprint:   "chrome",
			RealityPubKey: "pubKey123",
			Multiplier:    1.5,
		},
		{
			Name:          "美国-域名节点",
			Protocol:      "hysteria2",
			Server:        "us.example.com",
			ServerIPv4:    "1.2.3.4",
			ServerIPv6:    "2001:db8::1",
			EntryIPMode:   protocol.IPModeDualPreferV6, // Domain dual-stack => native ip-version: ipv6-prefer
			Port:          443,
			PortHopRange:  "20000-29999",
			Password:      "secret-hy2",
			TLS:           true,
			SNI:           "us.example.com",
			IsValidCACert: true,
			PinSHA256:     "should-be-skipped-on-ca",
		},
	}

	ct, body, err := Render(nodes, RenderOptions{
		Format:          FormatClash,
		SkipValidCAPin:  true,
		AppendMultLabel: true,
		Groups: []GroupSpec{
			{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"日本组", "DIRECT"}},
			{Name: "日本组", Type: "url-test", IncludeAll: true, Filter: "日本|大阪"},
		},
	})
	if err != nil {
		t.Fatalf("Render Clash failed: %v", err)
	}
	if !strings.Contains(ct, "yaml") {
		t.Fatalf("unexpected content-type: %s", ct)
	}
	yaml := string(body)

	// 1. Raw-IP dual-stack node expanded with IPv4 primary & IPv6 fallback inside hidden fallback group.
	for _, want := range []string{
		`name: "日本大阪-优化 [×1.5] [IPv4]"`,
		`name: "日本大阪-优化 [×1.5] [IPv6]"`,
		`type: fallback`,
		`hidden: true`,
		`support-x25519mlkem768: true`,
		`ip-version: ipv6-prefer`,
		`ports: "20000-29999"`,
	} {
		if !strings.Contains(yaml, want) {
			t.Fatalf("expected Clash YAML to contain %q, got:\n%s", want, yaml)
		}
	}

	// 2. Valid CA certificate pin MUST be omitted when SkipValidCAPin=true.
	if strings.Contains(yaml, "should-be-skipped-on-ca") {
		t.Fatal("expected valid CA pinSHA256 to be omitted")
	}

	// 3. Deterministic rendering: rendering twice must produce byte-identical output.
	_, body2, err := Render(nodes, RenderOptions{
		Format:          FormatClash,
		SkipValidCAPin:  true,
		AppendMultLabel: true,
		Groups: []GroupSpec{
			{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"日本组", "DIRECT"}},
			{Name: "日本组", Type: "url-test", IncludeAll: true, Filter: "日本|大阪"},
		},
	})
	if err != nil || string(body2) != yaml {
		t.Fatal("expected byte-identical deterministic YAML output across renders")
	}
}

func TestParseURILinesAndFilterNoise(t *testing.T) {
	raw := strings.Join([]string{
		"vless://11111111-2222-3333-4444-555555555555@1.1.1.1:443?security=reality&pbk=abc&sni=apple.com#香港IEPL-01",
		"vless://11111111-2222-3333-4444-555555555555@1.1.1.1:443?security=tls#剩余流量：88GB",
		"hysteria2://pass@2.2.2.2:443?mport=20000-25000&sni=hy2.example.com#美国Hy2",
	}, "\n")
	encoded := base64.StdEncoding.EncodeToString([]byte(raw))

	parsed := ParseURILines(encoded, []string{"备用机场"}, "剩余|流量|到期|订阅")
	if len(parsed) != 2 {
		t.Fatalf("expected 2 valid nodes after filtering noise node, got %d: %+v", len(parsed), parsed)
	}
	if parsed[0].Name != "香港IEPL-01" || parsed[1].PortHopRange != "20000-25000" {
		t.Fatalf("unexpected parsed nodes: %+v", parsed)
	}
}

func TestSniffClientFormatAndBrowserBlock(t *testing.T) {
	if got := SniffClientFormat("", "clash-verge/v2.0 mihomo"); got != FormatClash {
		t.Fatalf("expected clash, got %s", got)
	}
	if got := SniffClientFormat("", "SFA/1.10 sing-box"); got != FormatSingBox {
		t.Fatalf("expected singbox, got %s", got)
	}
	if !IsBrowserUA("Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/130.0.0.0") {
		t.Fatal("expected Chrome UA to be detected as browser")
	}
	if IsBrowserUA("ClashMeta/1.18") {
		t.Fatal("expected ClashMeta UA not to be blocked as browser")
	}
}

func TestUpstreamGitHubRuleSetsAndChainedProxies(t *testing.T) {
	nodes := []ProxyNodeIR{
		{
			Name:           "Relay-Entry",
			Protocol:       "vless",
			Server:         "203.0.113.42",
			Port:           39443,
			UUID:           "11111111-2222-3333-4444-555555555555",
			Flow:           "xtls-rprx-vision",
			TLS:            true,
			SNI:            "aws.amazon.com",
			RealityPubKey:  "pubKey123",
			RealityShortID: "abcd1234",
		},
		{
			Name:        "Relay+Residential-SOCKS5",
			Protocol:    "socks5",
			Server:      "198.51.100.21",
			Port:        39605,
			Username:    "resuser",
			Password:    "respass",
			DialerProxy: "Relay-Entry",
		},
	}

	// 1. MetaCubeX .mrs + custom provider + Mihomo dialer-proxy
	_, mcxBody, err := Render(nodes, RenderOptions{
		Format:     FormatClash,
		RuleSource: RuleSourceMetaCubeX,
		CDNMirror:  MirrorFastlyJSDelivr,
		Groups: []GroupSpec{
			{Name: "节点选择", Type: "select", IncludeAll: true},
			{Name: "AI 服务", Type: "select", IncludeAll: true},
		},
		CustomRules: []CustomRuleProvider{
			{Name: "my_custom", URL: "https://example.com/custom.yaml", Behavior: "domain", Format: "yaml", TargetGroup: "AI 服务"},
		},
	})
	if err != nil {
		t.Fatalf("MetaCubeX Clash render failed: %v", err)
	}
	mcxStr := string(mcxBody)
	for _, want := range []string{
		"rule-providers:",
		"MetaCubeX/meta-rules-dat@meta/geo/geosite/category-ai-!cn.mrs",
		"format: mrs",
		"RULE-SET,mcx_ai,AI 服务",
		"RULE-SET,my_custom,AI 服务",
		`type: socks5`,
		`dialer-proxy: "Relay-Entry"`,
		`username: "resuser"`,
	} {
		if !strings.Contains(mcxStr, want) {
			t.Fatalf("MetaCubeX YAML missing %q:\n%s", want, mcxStr)
		}
	}

	// 2. Blackmatrix7 & Loyalsoldier presets with raw GitHub mirror
	_, bm7Body, err := Render(nodes, RenderOptions{
		Format:     FormatClash,
		RuleSource: RuleSourceBlackmatrix7,
		CDNMirror:  MirrorGitHubRaw,
	})
	if err != nil || !strings.Contains(string(bm7Body), "raw.githubusercontent.com/blackmatrix7/ios_rule_script/master/rule/Clash/OpenAI/OpenAI.yaml") {
		t.Fatalf("Blackmatrix7 YAML unexpected: err=%v\n%s", err, string(bm7Body))
	}

	_, lsBody, err := Render(nodes, RenderOptions{
		Format:     FormatClash,
		RuleSource: RuleSourceLoyalsoldier,
		CDNMirror:  MirrorFastlyJSDelivr,
	})
	if err != nil || !strings.Contains(string(lsBody), "Loyalsoldier/clash-rules@release/cncidr.txt") {
		t.Fatalf("Loyalsoldier YAML unexpected: err=%v\n%s", err, string(lsBody))
	}

	// 3. Sing-box modern .srs remote rule_set + detour
	_, sbBody, err := Render(nodes, RenderOptions{
		Format:     FormatSingBox,
		RuleSource: RuleSourceMetaCubeX,
		CDNMirror:  MirrorFastlyJSDelivr,
		Groups: []GroupSpec{
			{Name: "节点选择", Type: "select", IncludeAll: true},
			{Name: "AI 服务", Type: "select", IncludeAll: true},
		},
	})
	if err != nil {
		t.Fatalf("Sing-box render failed: %v", err)
	}
	sbStr := string(sbBody)
	for _, want := range []string{
		`"rule_set"`,
		"MetaCubeX/meta-rules-dat@sing/geo/geosite/category-ai-!cn.srs",
		`"detour": "Relay-Entry"`,
		`"type": "socks"`,
	} {
		if !strings.Contains(sbStr, want) {
			t.Fatalf("Sing-box JSON missing %q:\n%s", want, sbStr)
		}
	}
}

func TestHardenedAntiLeakSubscriptionsAndOptOut(t *testing.T) {
	nodes := []ProxyNodeIR{
		{
			Name:     "HK-Trojan",
			Protocol: "trojan",
			Server:   "hk.example.com",
			Port:     443,
			Password: "secret-password",
			TLS:      true,
			SNI:      "hk.example.com",
		},
	}

	// 1. Clash/Mihomo default hardened output: zero DNS leak, sniffer, TUN defaults, proxy-tunneled rulesets, QUIC block.
	_, clashBytes, err := Render(nodes, RenderOptions{Format: FormatClash})
	if err != nil {
		t.Fatalf("render hardened clash failed: %v", err)
	}
	clashStr := string(clashBytes)
	for _, want := range []string{
		"allow-lan: false",
		"bind-address: 127.0.0.1",
		"global-client-fingerprint: chrome",
		"sniffer:",
		"parse-pure-ip: true",
		"strict-route: true",
		"respect-rules: true",
		"proxy-server-nameserver:",
		"direct-nameserver:",
		`"+.edu.cn"`,
		`proxy: "节点选择"`,
		"IP-CIDR,10.0.0.0/8,DIRECT,no-resolve",
		"AND,((NETWORK,UDP),(DST-PORT,443)),REJECT",
	} {
		if !strings.Contains(clashStr, want) {
			t.Fatalf("hardened Clash YAML missing %q\n%s", want, clashStr)
		}
	}
	// Ensure nameserver block does NOT mix Alibaba 223.5.5.5 alongside Cloudflare 1.1.1.1.
	nsIdx := strings.Index(clashStr, "  nameserver:\n")
	polIdx := strings.Index(clashStr, "  nameserver-policy:\n")
	if nsIdx < 0 || polIdx <= nsIdx {
		t.Fatalf("missing nameserver / nameserver-policy sections in hardened Clash YAML")
	}
	nsBlock := clashStr[nsIdx:polIdx]
	if strings.Contains(nsBlock, "223.5.5.5") || strings.Contains(nsBlock, "1.12.12.12") {
		t.Fatalf("DNS LEAK: domestic DNS found inside primary proxy nameserver block:\n%s", nsBlock)
	}

	// 2. sing-box default hardened output: split encrypted DoH, sniff, QUIC reject, default chrome uTLS.
	_, sbBytes, err := Render(nodes, RenderOptions{Format: FormatSingBox})
	if err != nil {
		t.Fatalf("render hardened sing-box failed: %v", err)
	}
	sbStr := string(sbBytes)
	for _, want := range []string{
		`"dns"`,
		`"tag": "dns-remote"`,
		`"detour": "节点选择"`,
		`"tag": "dns-direct"`,
		`"final": "dns-remote"`,
		`"action": "sniff"`,
		`"protocol": "quic"`,
		`"ip_is_private": true`,
		`"fingerprint": "chrome"`,
	} {
		if !strings.Contains(sbStr, want) {
			t.Fatalf("hardened sing-box JSON missing %q\n%s", want, sbStr)
		}
	}

	// 3. Surge default hardened output: no system DHCP DNS, encrypted DNS follows outbound, UDP REJECT, QUIC REJECT.
	_, surgeBytes, err := Render(nodes, RenderOptions{Format: FormatSurge})
	if err != nil {
		t.Fatalf("render hardened surge failed: %v", err)
	}
	surgeStr := string(surgeBytes)
	for _, want := range []string{
		"dns-server = 223.5.5.5, 119.29.29.29\n",
		"encrypted-dns-follow-outbound-mode = true",
		"hijack-dns = *:53",
		"udp-policy-not-supported-behaviour = REJECT",
		"AND,((PROTOCOL,UDP), (DEST-PORT,443)),REJECT-NO-DROP",
	} {
		if !strings.Contains(surgeStr, want) {
			t.Fatalf("hardened Surge conf missing %q\n%s", want, surgeStr)
		}
	}
	if strings.Contains(surgeStr, "dns-server = 223.5.5.5, 119.29.29.29, system") {
		t.Fatal("hardened Surge conf must not fall back to campus/system DHCP DNS")
	}

	// 4. Opt-out toggles must cleanly disable hardened extras and QUIC blocking.
	_, optOutClash, err := Render(nodes, RenderOptions{
		Format:                  FormatClash,
		DisableHardenedSecurity: true,
		DisableBlockQUIC:        true,
	})
	if err != nil {
		t.Fatalf("render opt-out clash failed: %v", err)
	}
	optStr := string(optOutClash)
	if strings.Contains(optStr, "sniffer:") || strings.Contains(optStr, "AND,((NETWORK,UDP),(DST-PORT,443)),REJECT") {
		t.Fatalf("expected opt-out Clash YAML to omit sniffer and QUIC reject:\n%s", optStr)
	}
}

func TestModernCNPoliciesAndSingBox112Schema(t *testing.T) {
	nodes := []ProxyNodeIR{
		{
			Name:        "JP-Domain-Dual",
			Protocol:    "trojan",
			Server:      "jp.example.com",
			ServerIPv4:  "198.51.100.10",
			ServerIPv6:  "2001:db8::10",
			EntryIPMode: protocol.IPModeDualPreferV6,
			Port:        443,
			Password:    "secret-password",
			TLS:         true,
			SNI:         "jp.example.com",
		},
	}

	// 1. Mihomo: nameserver-policy 仅绑定 domain 类型直连规则集，含 IPv6 私网保护，且保留国内 QUIC、cn_ip 放末尾兜底。
	_, clashBytes, err := Render(nodes, RenderOptions{Format: FormatClash, RuleSource: RuleSourceMetaCubeX})
	if err != nil {
		t.Fatalf("render clash failed: %v", err)
	}
	clashStr := string(clashBytes)
	for _, want := range []string{
		`"rule-set:mcx_private_domain":`,
		`"rule-set:mcx_apple_cn":`,
		`"rule-set:mcx_microsoft_cn":`,
		`"rule-set:mcx_steam_cn":`,
		`"rule-set:mcx_google_cn":`,
		`"rule-set:mcx_cn_domain":`,
		`"localhost.work.weixin.qq.com"`,
		`"+.push.apple.com"`,
		`"+.market.xiaomi.com"`,
		"IP-CIDR6,::1/128,DIRECT,no-resolve",
		"IP-CIDR6,fc00::/7,DIRECT,no-resolve",
		"IP-CIDR6,fe80::/10,DIRECT,no-resolve",
		"geo/geosite/microsoft@cn.mrs",
		"geo/geosite/steam@cn.mrs",
		"geo/geosite/google-cn.mrs",
	} {
		if !strings.Contains(clashStr, want) {
			t.Fatalf("Mihomo CN YAML missing %q", want)
		}
	}
	if strings.Contains(clashStr, "RULE-SET,mcx_cn_ip,DIRECT,no-resolve") {
		t.Fatal("mcx_cn_ip 末尾兜底规则不应加 no-resolve，否则未收录国内站会绕海外代理")
	}
	// 第三轮 P0: Mihomo 业务代理规则后应紧跟同集 UDP 拒绝，最终 MATCH 前应补 NETWORK,UDP 兜底拒绝防止不支持 UDP 时落回内建 DIRECT。
	for _, want := range []string{
		"\"RULE-SET,mcx_ai,节点选择\"\n  - \"AND,((NETWORK,UDP),(RULE-SET,mcx_ai)),REJECT\"",
		"\"RULE-SET,mcx_telegram_ip,节点选择,no-resolve\"\n  - \"AND,((NETWORK,UDP),(RULE-SET,mcx_telegram_ip,no-resolve)),REJECT\"",
		"\"NETWORK,UDP,节点选择\"\n  - \"NETWORK,UDP,REJECT\"\n  - \"MATCH,节点选择\"\n",
	} {
		if !strings.Contains(clashStr, want) {
			t.Fatalf("Mihomo 缺少防 UDP 意外直连兜底规则 %q", want)
		}
	}
	if !strings.HasSuffix(clashStr, "  - \"MATCH,节点选择\"\n") {
		t.Fatalf("Mihomo 规则列表应保持 MATCH 在最后一条:\n%s", clashStr[max(0, len(clashStr)-240):])
	}
	for _, forbidden := range []string{
		"AND,((NETWORK,UDP),(RULE-SET,mcx_cn_domain)),REJECT",
		"AND,((NETWORK,UDP),(RULE-SET,mcx_ads)),REJECT",
	} {
		if strings.Contains(clashStr, forbidden) {
			t.Fatalf("直连或拒绝规则不应生成额外 UDP 拦截 %q", forbidden)
		}
	}
	// 第四轮 P0 (3.2) & P2 (6.4): 真实代理节点命名为保留字大小写变体（Direct / Reject / PASS 等）时，
	// 必须自动重命名并始终按真实代理识别，绝不能因此丢失业务规则与末尾 UDP 保护。
	for _, tc := range []struct {
		name      string
		mult      float64
		appendLbl bool
		wantNode  string
	}{
		{name: "Direct", wantNode: "Direct (2)"},
		{name: "DIRECT", wantNode: "DIRECT (2)"},
		{name: "Reject", wantNode: "Reject (2)"},
		{name: "PASS", wantNode: "PASS (2)"},
		{name: "Direct", mult: 2.0, appendLbl: true, wantNode: "Direct [×2]"},
	} {
		singleNoUDP := []ProxyNodeIR{{
			Name: tc.name, Protocol: "ss", Method: "aes-256-gcm", Password: "p",
			Server: "edge.invalid", Port: 443, DisableUDP: true, Multiplier: tc.mult,
		}}
		_, gotBytes, err := Render(singleNoUDP, RenderOptions{
			Format:          FormatClash,
			AppendMultLabel: tc.appendLbl,
			Groups: []GroupSpec{
				{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"DIRECT"}},
			},
		})
		if err != nil {
			t.Fatalf("render reserved-variant node %q failed: %v", tc.name, err)
		}
		got := string(gotBytes)
		for _, want := range []string{
			"  - name: \"" + tc.wantNode + "\"\n",
			"      - \"" + tc.wantNode + "\"\n",
			"\"RULE-SET,mcx_ai,节点选择\"\n  - \"AND,((NETWORK,UDP),(RULE-SET,mcx_ai)),REJECT\"",
			"\"NETWORK,UDP,节点选择\"\n  - \"NETWORK,UDP,REJECT\"\n  - \"MATCH,节点选择\"\n",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("保留字变体节点 %q (mult=%.1f) 缺少预期代理成员或 UDP 保护 %q:\n%s", tc.name, tc.mult, want, got)
			}
		}
	}
	for _, reserved := range []string{"Direct", "Reject", "REJECT-DROP", "COMPATIBLE", "PASS", "PASS-RULE"} {
		if err := ValidateGroups([]GroupSpec{{Name: reserved, Type: "select", IncludeAll: true}}); err == nil {
			t.Fatalf("ValidateGroups 应拒绝 Mihomo 内置保留策略组名 %q", reserved)
		}
	}
	// 第五轮 P1 (4.1): 按目标格式区分策略组与节点保留名（sing-box 允许 PASS；Surge 拒绝 REJECT-DROP / REJECT-NO-DROP / REJECT-TINYGIF / CELLULAR / HYBRID）。
	if err := ValidateGroupsForFormat([]GroupSpec{{Name: "PASS", Type: "select", IncludeAll: true}}, FormatSingBox); err != nil {
		t.Fatalf("sing-box 不应误拦组名 PASS: %v", err)
	}
	for _, surgeReserved := range []string{"REJECT-DROP", "REJECT-NO-DROP", "REJECT-TINYGIF", "CELLULAR", "CELLULAR-ONLY", "HYBRID", "NO-HYBRID"} {
		if err := ValidateGroupsForFormat([]GroupSpec{{Name: surgeReserved, Type: "select", IncludeAll: true}}, FormatSurge); err == nil {
			t.Fatalf("Surge 校验应拒绝内置保留策略组名 %q", surgeReserved)
		}
	}
	if _, surgeResBytes, err := Render([]ProxyNodeIR{
		{Name: "REJECT-DROP", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "s1.invalid", Port: 443},
		{Name: "CELLULAR", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "s2.invalid", Port: 443},
	}, RenderOptions{Format: FormatSurge}); err != nil ||
		!strings.Contains(string(surgeResBytes), "REJECT-DROP (2) = ss,") ||
		!strings.Contains(string(surgeResBytes), "CELLULAR (2) = ss,") {
		t.Fatalf("Surge 应自动重命名命中内置保留字的真实节点: err=%v\n%s", err, string(surgeResBytes))
	}

	// 第五轮 P0 (3.1): 旧模板手写非全大写 "Direct" 作为固定成员或自定义规则目标时，绝不能静默退化为内置 DIRECT：
	// 1) 同名真实节点存在时继续绑定改名后的真实代理并保留 UDP 保护；2) 节点移除或重名歧义时降级为 REJECT；3) 已有 "Direct (2)" 节点时不得抢占其原名。
	directNode := ProxyNodeIR{Name: "Direct", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "d1.invalid", Port: 443, DisableUDP: true}
	otherNode := ProxyNodeIR{Name: "Other", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "o1.invalid", Port: 443, DisableUDP: true}
	direct2Node := ProxyNodeIR{Name: "Direct (2)", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "d2.invalid", Port: 443, DisableUDP: true}
	legacyDirectGroup := []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"Direct"}}}
	if _, gotBytes, err := Render([]ProxyNodeIR{directNode}, RenderOptions{Format: FormatClash, Groups: legacyDirectGroup}); err != nil {
		t.Fatal(err)
	} else {
		got := string(gotBytes)
		if !strings.Contains(got, "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"Direct (2)\"\n") ||
			!strings.Contains(got, "\"NETWORK,UDP,主组\"\n  - \"NETWORK,UDP,REJECT\"\n  - \"MATCH,主组\"\n") {
			t.Fatalf("旧模板手写 Direct 应继续指向改名后的真实代理并带 UDP 保护:\n%s", got)
		}
	}
	if _, gotBytes, err := Render([]ProxyNodeIR{otherNode}, RenderOptions{Format: FormatClash, Groups: legacyDirectGroup}); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(gotBytes), "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"REJECT\"\n") {
		t.Fatalf("节点 Direct 移除后，旧固定成员 Direct 不得变成内置 DIRECT，应退化为 REJECT:\n%s", string(gotBytes))
	}
	customDirectRule := []CustomRuleProvider{{Name: "Legacy", URL: "https://rules.invalid/a.yaml", Behavior: "domain", TargetGroup: "Direct"}}
	if _, gotBytes, err := Render([]ProxyNodeIR{directNode, otherNode}, RenderOptions{Format: FormatClash, CustomRules: customDirectRule}); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(gotBytes), "\"RULE-SET,legacy,Direct (2)\"\n  - \"AND,((NETWORK,UDP),(RULE-SET,legacy)),REJECT\"") {
		t.Fatalf("自定义规则目标写 Direct 且存在该真实节点时应指向 Direct (2) 并附 UDP 保护:\n%s", string(gotBytes))
	}
	if _, gotBytes, err := Render([]ProxyNodeIR{otherNode}, RenderOptions{Format: FormatClash, CustomRules: customDirectRule}); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(gotBytes), "\"RULE-SET,legacy,REJECT\"") {
		t.Fatalf("自定义规则目标写 Direct 且不存在该节点时应拒绝而非直连:\n%s", string(gotBytes))
	}
	if _, gotBytes, err := Render([]ProxyNodeIR{directNode, direct2Node}, RenderOptions{
		Format: FormatClash,
		Groups: []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"Direct", "Direct (2)"}}},
	}); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(gotBytes), "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"Direct (3)\"\n      - \"Direct (2)\"\n") {
		t.Fatalf("已存在节点 Direct (2) 时，Direct 改名不得抢占原 Direct (2) 名称:\n%s", string(gotBytes))
	}
	if _, gotBytes, err := Render([]ProxyNodeIR{directNode, directNode}, RenderOptions{Format: FormatClash, CustomRules: customDirectRule}); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(gotBytes), "\"RULE-SET,legacy,REJECT\"") {
		t.Fatalf("存在多个同名 Direct 节点产生歧义时，自定义规则目标 Direct 应拒绝而非静默选错:\n%s", string(gotBytes))
	}

	// 第六轮 P1 (4.1): Reject / reject / REJECT / REJECT-DROP 等拒绝类目标遇到同名真实代理节点时，
	// 绝不能从拒绝静默变成代理转发。
	for _, target := range []string{"Reject", "reject", "REJECT", "REJECT-DROP"} {
		sameNameNode := ProxyNodeIR{Name: target, Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "r.invalid", Port: 443}
		rule := []CustomRuleProvider{{Name: "Deny", URL: "https://rules.invalid/deny.yaml", Behavior: "domain", TargetGroup: target}}
		if _, gotBytes, err := Render([]ProxyNodeIR{sameNameNode, otherNode}, RenderOptions{Format: FormatClash, CustomRules: rule}); err != nil ||
			!strings.Contains(string(gotBytes), "\"RULE-SET,deny,REJECT\"") {
			t.Fatalf("Mihomo 拒绝类目标 %q 遇到同名代理节点时不得变为转发: err=%v\n%s", target, err, string(gotBytes))
		}
	}
	for _, target := range []string{"Reject", "reject", "REJECT"} {
		sameNameNode := ProxyNodeIR{Name: target, Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "r.invalid", Port: 443}
		rule := []CustomRuleProvider{{Name: "Deny", URL: "https://rules.invalid/deny.srs", Format: "srs", TargetGroup: target}}
		if _, gotBytes, err := Render([]ProxyNodeIR{sameNameNode, otherNode}, RenderOptions{Format: FormatSingBox, CustomRules: rule}); err != nil ||
			strings.Contains(string(gotBytes), `"outbound": "`+target+` (2)"`) {
			t.Fatalf("sing-box 拒绝类目标 %q 遇到同名代理节点时不得变为转发: err=%v\n%s", target, err, string(gotBytes))
		}
	}

	// 第六轮 P1 (4.2): 带倍率标签的 "Direct (2)"（倍率 2x）与 "Direct"（倍率 1x）同时存在时，
	// 无论输入顺序如何，自动编号均不得生成 "Direct (2)" 覆盖倍率节点的原名映射。
	direct2Mult := ProxyNodeIR{Name: "Direct (2)", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "d2m.invalid", Port: 443, Multiplier: 2}
	for _, pair := range [][]ProxyNodeIR{{directNode, direct2Mult}, {direct2Mult, directNode}} {
		_, gotBytes, err := Render(pair, RenderOptions{
			Format:          FormatClash,
			AppendMultLabel: true,
			Groups:          []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"Direct", "Direct (2)"}}},
			CustomRules:     []CustomRuleProvider{{Name: "PickB", URL: "https://rules.invalid/b.yaml", Behavior: "domain", TargetGroup: "Direct (2)"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := string(gotBytes)
		if !strings.Contains(got, "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"Direct (3)\"\n      - \"Direct (2) [×2]\"\n") ||
			!strings.Contains(got, "\"RULE-SET,pickb,Direct (2) [×2]\"") {
			t.Fatalf("带倍率的 Direct (2) 原名被自动编号覆盖或两实体被合并:\n%s", got)
		}
	}

	// 第七轮 P1 (4.3 场景二): 节点原名本身含倍率文字（B="香港 [×2]" 1x）与带倍率节点（A="香港" 2x）共存时，
	// 无论输入顺序如何，B 均优先保住原名 "香港 [×2]"，A 得 "香港 [×2] (2)"，两条引用指向各自真实实体。
	hk2x := ProxyNodeIR{Name: "香港", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "hk-a.invalid", Port: 443, Multiplier: 2}
	hkLiteral := ProxyNodeIR{Name: "香港 [×2]", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "hk-b.invalid", Port: 443, Multiplier: 1}
	for _, pair := range [][]ProxyNodeIR{{hk2x, hkLiteral}, {hkLiteral, hk2x}} {
		_, gotBytes, err := Render(pair, RenderOptions{
			Format:          FormatClash,
			AppendMultLabel: true,
			Groups:          []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"香港", "香港 [×2]"}}},
			CustomRules: []CustomRuleProvider{
				{Name: "RuleA", URL: "https://rules.invalid/a.yaml", Behavior: "domain", TargetGroup: "香港"},
				{Name: "RuleB", URL: "https://rules.invalid/b.yaml", Behavior: "domain", TargetGroup: "香港 [×2]"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := string(gotBytes)
		if !strings.Contains(got, "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"香港 [×2] (2)\"\n      - \"香港 [×2]\"\n") ||
			!strings.Contains(got, "\"RULE-SET,rulea,香港 [×2] (2)\"") ||
			!strings.Contains(got, "\"RULE-SET,ruleb,香港 [×2]\"") {
			t.Fatalf("原名自带倍率文字时两实体发生名称抢占或合并:\n%s", got)
		}
	}
	// 第八轮 P1 (4.2): 两节点均带倍率（A="香港" 2x、B="香港 [×2]" 3x）时，无论输入顺序如何，
	// B 的原名 "香港 [×2]" 必须先受保护，A 得 "香港 [×2] (2)"，B 得 "香港 [×2] [×3]"，两者不合并。
	hkLiteral3x := ProxyNodeIR{Name: "香港 [×2]", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "hk-b3.invalid", Port: 443, Multiplier: 3}
	for _, pair := range [][]ProxyNodeIR{{hk2x, hkLiteral3x}, {hkLiteral3x, hk2x}} {
		_, gotBytes, err := Render(pair, RenderOptions{
			Format:          FormatClash,
			AppendMultLabel: true,
			Groups:          []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"香港", "香港 [×2]"}}},
			CustomRules: []CustomRuleProvider{
				{Name: "RuleA", URL: "https://rules.invalid/a.yaml", Behavior: "domain", TargetGroup: "香港"},
				{Name: "RuleB", URL: "https://rules.invalid/b.yaml", Behavior: "domain", TargetGroup: "香港 [×2]"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := string(gotBytes)
		if !strings.Contains(got, "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"香港 [×2] (2)\"\n      - \"香港 [×2] [×3]\"\n") ||
			!strings.Contains(got, "\"RULE-SET,rulea,香港 [×2] (2)\"") ||
			!strings.Contains(got, "\"RULE-SET,ruleb,香港 [×2] [×3]\"") {
			t.Fatalf("双方均带倍率时原名与生成名冲突合并:\n%s", got)
		}
	}
	// 第七轮 P1 (4.2/5.1): ValidateGroupsForFormat 静态拦截 sing-box 主组首位 REJECT。
	if err := ValidateGroupsForFormat([]GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"REJECT", "DIRECT"}}}, FormatSingBox); err == nil {
		t.Fatal("sing-box 静态校验应拦截首位 REJECT 主组")
	}
	if err := ValidateGroupsForFormat([]GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"REJECT", "DIRECT"}}}, FormatClash); err != nil {
		t.Fatalf("Clash 静态校验不应误拦首位 REJECT 主组: %v", err)
	}
	// 纯直连主组 / 空代理退化主组不需要额外的 NETWORK,UDP 代理兜底行，避免冗余规则。
	if _, pureDirectClash, err := Render(nil, RenderOptions{
		Format: FormatClash,
		Groups: []GroupSpec{{Name: "仅直连", Type: "select", Proxies: []string{"DIRECT"}}},
	}); err != nil || strings.Contains(string(pureDirectClash), "NETWORK,UDP,REJECT") || !strings.HasSuffix(string(pureDirectClash), "  - \"MATCH,仅直连\"\n") {
		t.Fatalf("纯直连主组不应追加多余的 NETWORK,UDP 拒绝规则: err=%v\n%s", err, string(pureDirectClash))
	}
	// blackmatrix7 的 bm7_apple 是 classical，不得写入 nameserver-policy，但 bm7_apple_domain 应写入并补全分片。
	_, bm7Clash, err := Render(nodes, RenderOptions{Format: FormatClash, RuleSource: RuleSourceBlackmatrix7})
	if err != nil {
		t.Fatalf("render blackmatrix7 clash failed: %v", err)
	}
	bm7Str := string(bm7Clash)
	if strings.Contains(bm7Str, `"rule-set:bm7_apple":`) || !strings.Contains(bm7Str, `"rule-set:bm7_apple_domain":`) || !strings.Contains(bm7Str, `"rule-set:bm7_cn_domain":`) {
		t.Fatalf("blackmatrix7 nameserver-policy 应只引用 domain 规则集:\n%s", bm7Str)
	}
	for _, want := range []string{"Apple_Domain.yaml", "AdvertisingLite.yaml", "ChinaMax.yaml", "Netflix_IP.yaml"} {
		if !strings.Contains(bm7Str, want) {
			t.Fatalf("blackmatrix7 Clash 缺少上游配对分片 %s", want)
		}
	}

	// 2. sing-box 1.12+/1.14 规范：无旧版 address / rcode:// / outbound: any / domain_strategy，且 geoip-cn 前带 resolve。
	_, sbBytes, err := Render(nodes, RenderOptions{Format: FormatSingBox})
	if err != nil {
		t.Fatalf("render sing-box failed: %v", err)
	}
	var sb map[string]any
	if err := json.Unmarshal(sbBytes, &sb); err != nil {
		t.Fatalf("invalid sing-box JSON: %v", err)
	}
	sbStr := string(sbBytes)
	for _, forbidden := range []string{`"address":`, `rcode://`, `"outbound": "any"`, `"domain_strategy":`, `"detour": "direct"`} {
		if strings.Contains(sbStr, forbidden) {
			t.Fatalf("sing-box 1.12+ 配置仍包含已弃用字段 %s:\n%s", forbidden, sbStr)
		}
	}
	for _, want := range []string{
		`"type": "https"`,
		`"server": "1.1.1.1"`,
		`"server": "223.5.5.5"`,
		`"default_domain_resolver": "dns-direct"`,
		`"domain_resolver":`,
		`"strategy": "prefer_ipv6"`,
		`"cache_file":`,
		`"action": "resolve"`,
		`"geosite-microsoft-cn"`,
		`"geosite-steam-cn"`,
		`"geosite-google-cn"`,
	} {
		if !strings.Contains(sbStr, want) {
			t.Fatalf("sing-box 1.12+ 配置缺少 %s:\n%s", want, sbStr)
		}
	}
	nonCNRulePos := strings.LastIndex(sbStr, `"rule_set": "geosite-noncn"`)
	resolvePos := strings.Index(sbStr, `"action": "resolve"`)
	geoIPCNRulePos := strings.LastIndex(sbStr, `"rule_set": "geoip-cn"`)
	if !(nonCNRulePos > 0 && resolvePos > nonCNRulePos && geoIPCNRulePos > resolvePos) {
		t.Fatalf("sing-box action:resolve 必须位于 geosite-noncn 之后、geoip-cn 之前")
	}

	// 3. Surge 默认使用每日更新的 MetaCubeX；显式指定 blackmatrix7 时使用正确 DOMAIN-SET/RULE-SET 且移除 404 的 ChinaMax_IP.list。
	_, surgeDefault, err := Render(nodes, RenderOptions{Format: FormatSurge})
	if err != nil {
		t.Fatalf("render default surge failed: %v", err)
	}
	sd := string(surgeDefault)
	if strings.Contains(sd, "blackmatrix7/ios_rule_script") {
		t.Fatalf("默认 Surge 不应再指向已归档的 blackmatrix7 仓库:\n%s", sd)
	}
	if !strings.Contains(sd, "::1/128, fc00::/7, fe80::/10") {
		t.Fatalf("Surge skip-proxy 缺少 IPv6 私网段:\n%s", sd)
	}
	googleCNPos := strings.Index(sd, "google-cn.list,DIRECT")
	quicPos := strings.Index(sd, "AND,((PROTOCOL,UDP), (DEST-PORT,443)),REJECT-NO-DROP")
	aiPos := strings.Index(sd, "category-ai-!cn.list")
	nonCNPos := strings.Index(sd, "geolocation-!cn.list")
	geoIPPos := strings.Index(sd, "GEOIP,CN,DIRECT")
	if !(googleCNPos > 0 && quicPos > googleCNPos && aiPos > quicPos && nonCNPos > aiPos && geoIPPos > nonCNPos) {
		t.Fatalf("Surge 规则顺序异常:\n%s", sd)
	}

	_, surgeLegacy, err := Render(nodes, RenderOptions{Format: FormatSurge, RuleSource: RuleSourceBlackmatrix7})
	if err != nil {
		t.Fatalf("render legacy surge failed: %v", err)
	}
	sl := string(surgeLegacy)
	for _, want := range []string{
		"DOMAIN-SET,https://fastly.jsdelivr.net/gh/blackmatrix7/ios_rule_script@master/rule/Surge/ChinaMax/ChinaMax_Domain.list,DIRECT",
		"DOMAIN-SET,https://fastly.jsdelivr.net/gh/blackmatrix7/ios_rule_script@master/rule/Surge/AdvertisingLite/AdvertisingLite_Domain.list,REJECT",
		"DOMAIN-SET,https://fastly.jsdelivr.net/gh/blackmatrix7/ios_rule_script@master/rule/Surge/Apple/Apple_Domain.list,DIRECT",
		"RULE-SET,https://fastly.jsdelivr.net/gh/blackmatrix7/ios_rule_script@master/rule/Surge/ChinaMax/ChinaMax.list,DIRECT",
		"blackmatrix7/ios_rule_script@master/rule/Surge/OpenAI/OpenAI.list",
	} {
		if !strings.Contains(sl, want) {
			t.Fatalf("blackmatrix7 Surge 缺少 %q:\n%s", want, sl)
		}
	}
	if strings.Contains(sl, "ChinaMax_IP.list") {
		t.Fatalf("blackmatrix7 Surge 不应再引用不存在的 ChinaMax_IP.list:\n%s", sl)
	}

	// 4. P1-07 协议/传输过滤与外部 udp: false 保留。
	mixed := []ProxyNodeIR{
		{Name: "VLESS-XHTTP", Protocol: "vless", Network: "xhttp", Path: "/xh", Server: "x.invalid", Port: 443, UUID: "u", TLS: true},
		{Name: "Trojan-gRPC", Protocol: "trojan", Network: "grpc", ServiceName: "svc", Server: "g.invalid", Port: 443, Password: "p", TLS: true},
		{Name: "Trojan-REALITY", Protocol: "trojan", Network: "tcp", Server: "r.invalid", Port: 443, Password: "p", TLS: true, RealityPubKey: "pbk"},
		{Name: "SS-NoUDP", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "s.invalid", Port: 443, DisableUDP: true},
	}
	if got := CountSupportedNodes(mixed, FormatSingBox); got != 3 {
		t.Fatalf("sing-box 应跳过 XHTTP 节点，预期 3 个兼容节点，实际 %d", got)
	}
	if got := CountSupportedNodes(mixed, FormatSurge); got != 1 {
		t.Fatalf("Surge 应跳过 VLESS/Trojan-gRPC/Trojan-REALITY，预期 1 个兼容节点，实际 %d", got)
	}
	_, sbMixed, err := Render(mixed, RenderOptions{Format: FormatSingBox})
	if err != nil || strings.Contains(string(sbMixed), "VLESS-XHTTP") || !strings.Contains(string(sbMixed), `"network": "tcp"`) {
		t.Fatalf("sing-box 应跳过 XHTTP 并对 DisableUDP 节点写出 network=tcp: err=%v\n%s", err, string(sbMixed))
	}
	// P2-05: Base64 格式计数必须排除依赖前置的链式节点
	chainedURI := []ProxyNodeIR{
		{Name: "Entry", Protocol: "http", Server: "e.invalid", Port: 80},
		{Name: "Exit", Protocol: "http", Server: "x.invalid", Port: 80, DialerProxy: "Entry"},
	}
	if got := CountSupportedNodes(chainedURI, FormatURI); got != 1 {
		t.Fatalf("FormatURI 计数应排除链式下游节点，预期 1，实际 %d", got)
	}
	_, clashMixed, err := Render(mixed, RenderOptions{Format: FormatClash})
	if err != nil || !strings.Contains(string(clashMixed), "udp: false") || !strings.Contains(string(clashMixed), "VLESS-XHTTP") {
		t.Fatalf("Mihomo 应保留 VLESS-XHTTP 与 udp: false: err=%v\n%s", err, string(clashMixed))
	}
	_, surgeMixed, err := Render(mixed, RenderOptions{Format: FormatSurge})
	if err != nil || !strings.Contains(string(surgeMixed), "udp-relay=false") || strings.Contains(string(surgeMixed), "Trojan-gRPC") || strings.Contains(string(surgeMixed), "Trojan-REALITY") {
		t.Fatalf("Surge 应保留 udp-relay=false 并过滤不支持的 Trojan 传输: err=%v\n%s", err, string(surgeMixed))
	}
	// Clash 导入保留 udp: false
	imported := ParseURILines("proxies:\n  - { name: Ext-NoUDP, type: ss, server: s.invalid, port: 443, cipher: aes-256-gcm, password: p, udp: false }\n", nil, "")
	if len(imported) != 1 || !imported[0].DisableUDP {
		t.Fatalf("Clash 导入未保留 udp: false: %+v", imported)
	}

	// 5. P2-04 地区边界正则：匹配 US-01/US01/[LA]，不得误匹配 London-Plus。
	usFilter := `美国|(^|[^a-z])(us|la|vmiss)([^a-z]|$)|洛杉矶|America`
	regionNodes := []ProxyNodeIR{
		{Name: "London-Plus", Protocol: "http", Server: "uk.invalid", Port: 80},
		{Name: "US-01", Protocol: "http", Server: "us1.invalid", Port: 80},
		{Name: "LA02", Protocol: "http", Server: "la2.invalid", Port: 80},
	}
	var matched []string
	matchGroupNodes(GroupSpec{IncludeAll: true, Filter: usFilter}, regionNodes, func(name string) { matched = append(matched, name) })
	if len(matched) != 2 || matched[0] != "US-01" || matched[1] != "LA02" {
		t.Fatalf("地区正则边界误匹配: %v", matched)
	}
}
