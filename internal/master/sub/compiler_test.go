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

	// 1. Mihomo: nameserver-policy 仅绑定 domain 类型直连规则集，且保留国内 QUIC、cn_ip 放末尾兜底。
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
	// blackmatrix7 的 bm7_apple 是 classical，不得写入 nameserver-policy。
	_, bm7Clash, err := Render(nodes, RenderOptions{Format: FormatClash, RuleSource: RuleSourceBlackmatrix7})
	if err != nil {
		t.Fatalf("render blackmatrix7 clash failed: %v", err)
	}
	if strings.Contains(string(bm7Clash), `"rule-set:bm7_apple"`) || !strings.Contains(string(bm7Clash), `"rule-set:bm7_cn_domain"`) {
		t.Fatalf("blackmatrix7 nameserver-policy 应只引用 domain 规则集:\n%s", string(bm7Clash))
	}

	// 2. sing-box 1.12+/1.14 规范：无旧版 address / rcode:// / outbound: any / domain_strategy。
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
		`"geosite-microsoft-cn"`,
		`"geosite-steam-cn"`,
		`"geosite-google-cn"`,
	} {
		if !strings.Contains(sbStr, want) {
			t.Fatalf("sing-box 1.12+ 配置缺少 %s:\n%s", want, sbStr)
		}
	}

	// 3. Surge 默认使用每日更新的 MetaCubeX，仅在显式指定 blackmatrix7 时回退归档源。
	_, surgeDefault, err := Render(nodes, RenderOptions{Format: FormatSurge})
	if err != nil {
		t.Fatalf("render default surge failed: %v", err)
	}
	sd := string(surgeDefault)
	if strings.Contains(sd, "blackmatrix7/ios_rule_script") {
		t.Fatalf("默认 Surge 不应再指向已归档的 blackmatrix7 仓库:\n%s", sd)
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
	if err != nil || !strings.Contains(string(surgeLegacy), "blackmatrix7/ios_rule_script@master/rule/Surge/OpenAI/OpenAI.list") {
		t.Fatalf("显式指定 blackmatrix7 时应保持历史 Surge 兼容: err=%v\n%s", err, string(surgeLegacy))
	}
}
