package sub

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestCustomRuleRendering(t *testing.T) {
	const base = "https://rules.invalid/"
	nodes := []ProxyNodeIR{{Name: "entry", Server: "node.invalid", Protocol: "http", Port: 80}}
	rules := []CustomRuleProvider{
		{Name: "MCX AI", URL: base + "first.yaml", TargetGroup: "REJECT", Interval: 3600},
		{Name: "Geosite-AI", URL: base + "second.SRS?version=1", Format: "yaml", TargetGroup: "DIRECT", Interval: 1800},
		{Name: "mcx_ai!", URL: base + "third.list#label", Behavior: "ipcidr", TargetGroup: "DIRECT"},
		{Name: "geosite-ai", URL: base + "fourth", Format: "source", TargetGroup: "REJECT"},
		{Name: "mcx_ai_2", URL: base + "fifth.mrs", Behavior: "domain"},
	}
	original := slices.Clone(rules)
	_, body, err := Render(nodes, RenderOptions{Format: FormatClash, CustomRules: rules})
	if err != nil {
		t.Fatal(err)
	}
	clash := string(body)
	if strings.Contains(clash, base+"second") || strings.Contains(clash, base+"fourth") {
		t.Error("Clash 混入 sing-box 规则")
	}
	for _, part := range []string{"./ruleset/mcx_ai_2.yaml", "./ruleset/mcx_ai_3.text", "./ruleset/mcx_ai_2_2.mrs", "./ruleset/mcx_ai.mrs", "interval: 3600"} {
		if strings.Count(clash, part) != 1 {
			t.Errorf("Clash 规则路径或间隔错误 %s", part)
		}
	}
	last := -1
	for _, part := range []string{"IP-CIDR,100.64.0.0/10,DIRECT,no-resolve", "RULE-SET,mcx_ai_2,REJECT", "RULE-SET,mcx_ai_3,DIRECT,no-resolve", "RULE-SET,mcx_ai_2_2,节点选择", "RULE-SET,mcx_ads,REJECT", "RULE-SET,mcx_cn_domain,DIRECT", "DST-PORT,443", "RULE-SET,mcx_ai,节点选择", "RULE-SET,mcx_geolocation_noncn,节点选择", "RULE-SET,mcx_cn_ip,DIRECT"} {
		pos := strings.Index(clash, part)
		if pos <= last {
			t.Errorf("Clash 规则缺失或顺序错误 %s", part)
		}
		last = pos
	}
	_, body, err = Render(nodes, RenderOptions{Format: FormatSingBox, CustomRules: rules})
	if err != nil {
		t.Fatal(err)
	}
	type route struct {
		Set                        string `json:"rule_set"`
		Action, Outbound, Protocol string
		IPPrivate                  bool `json:"ip_is_private"`
	}
	var doc struct {
		Route struct {
			Sets []struct {
				Tag, Format, URL string
				Interval         string `json:"update_interval"`
			} `json:"rule_set"`
			Rules []route
		}
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	sets := doc.Route.Sets
	if len(sets) != len(singBoxRuleSets())+2 || sets[0].Tag != "geosite-ai_2" || sets[0].Format != "binary" || sets[0].URL != rules[1].URL || sets[0].Interval != "1800s" || sets[1].Tag != "geosite-ai_3" || sets[1].Format != "source" {
		t.Fatal("sing-box 规则格式、标识、间隔或优先级错误")
	}
	seen := make(map[string]bool)
	for _, set := range sets {
		if seen[set.Tag] {
			t.Fatalf("重复规则 %s", set.Tag)
		}
		seen[set.Tag] = true
	}
	routes := doc.Route.Rules
	start := slices.IndexFunc(routes, func(r route) bool { return r.Set != "" })
	if start < 1 || len(routes) < start+3 || !routes[start-1].IPPrivate || routes[start].Set != sets[0].Tag || routes[start].Outbound != "direct" || routes[start+1].Set != sets[1].Tag || routes[start+1].Action != "reject" || routes[start+2].Set != "geosite-ads" {
		t.Fatal("sing-box 自定义规则未排在保护规则后、内置规则前")
	}
	cnIdx := slices.IndexFunc(routes, func(r route) bool { return r.Set == "geosite-cn" })
	quicIdx := slices.IndexFunc(routes, func(r route) bool { return r.Protocol == "quic" && r.Action == "reject" })
	aiIdx := slices.IndexFunc(routes, func(r route) bool { return r.Set == "geosite-ai" })
	nonCNIdx := slices.IndexFunc(routes, func(r route) bool { return r.Set == "geosite-noncn" })
	cnIPIdx := slices.IndexFunc(routes, func(r route) bool { return r.Set == "geoip-cn" })
	if !(cnIdx > start+2 && quicIdx > cnIdx && aiIdx > quicIdx && nonCNIdx > aiIdx && cnIPIdx > nonCNIdx) {
		t.Fatalf("sing-box CN/QUIC/GeoIP 规则顺序错误: cn=%d quic=%d ai=%d noncn=%d cnip=%d", cnIdx, quicIdx, aiIdx, nonCNIdx, cnIPIdx)
	}
	if !slices.Equal(original, rules) {
		t.Fatal("渲染修改了原始模板")
	}
}

func TestCustomRuleFormats(t *testing.T) {
	const base = "https://rules.invalid/"
	for _, tc := range []struct{ file, format, want string }{
		{"one?name=test.srs", "", "yaml"},
		{"two.JSON?revision=1", "", "source"},
		{"three.list?revision=1", "yaml", "text"},
		{"four", "srs", "binary"},
		{"five", "json", "source"},
		{"six", "mrs", "mrs"},
		{"seven.json", "yml", "yaml"},
	} {
		got, err := (CustomRuleProvider{URL: base + tc.file, Format: tc.format}).normalize(0)
		if err != nil || got.Format != tc.want || got.URL != base+tc.file {
			t.Errorf("类型 %q 识别为 %q，预期 %q", tc.format, got.Format, tc.want)
		}
	}
	for _, rule := range []CustomRuleProvider{
		{URL: "invalid private-value"},
		{URL: "https://user:private-value@rules.invalid/a.yaml"},
		{URL: base + "private-value", Format: "unknown"},
		{URL: base + "private-value", Behavior: "unknown"},
		{URL: base + "private-value.mrs", Behavior: "classical"},
		{URL: base + "private-value", Format: "mrs", Behavior: "classical"},
	} {
		_, body, err := Render(nil, RenderOptions{Format: FormatClash, CustomRules: []CustomRuleProvider{rule}})
		if err == nil || len(body) != 0 || strings.Contains(err.Error(), "private-value") {
			t.Fatalf("异常规则未被拦截或错误信息包含地址: %+v err=%v", rule, err)
		}
	}
	// MRS 缺省 behavior 时自动收敛为 domain
	if got, err := (CustomRuleProvider{URL: base + "auto.mrs"}).normalize(0); err != nil || got.Format != "mrs" || got.Behavior != "domain" {
		t.Fatalf("MRS 缺省行为应收敛为 domain: %+v err=%v", got, err)
	}
	// CDNMirror 校验：允许内置预设与安全 HTTPS 前缀，拒绝凭据/明文/查询串
	for _, valid := range []string{"", MirrorFastlyJSDelivr, MirrorGitHubRaw, "https://gh-proxy.example.com/"} {
		if err := ValidateCDNMirror(valid); err != nil {
			t.Errorf("合法镜像被误拒 %q: %v", valid, err)
		}
	}
	for _, invalid := range []string{"http://mirror.invalid/", "https://u:p@mirror.invalid/", "https://mirror.invalid/?k=1", "javascript:alert(1)", "https://mirror.invalid/\nbad"} {
		if err := ValidateCDNMirror(invalid); err == nil {
			t.Errorf("非法镜像未被拦截 %q", invalid)
		}
	}
}
