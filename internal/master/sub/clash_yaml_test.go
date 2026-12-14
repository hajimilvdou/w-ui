package sub

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v2"
)

type clashDocument struct {
	Providers map[string]any `yaml:"rule-providers"`
	Rules     []string
	Proxies   []map[string]any
	Groups    []struct {
		Name    string
		Type    string
		Hidden  bool
		Proxies []string
	} `yaml:"proxy-groups"`
}

// --- 以实际导出文档复验，覆盖同名分配、协议别名和双栈展开 ---
func TestClashVerifiedKeys(t *testing.T) {
	opts := RenderOptions{Format: FormatClash, AppendMultLabel: true}
	var nodes []ProxyNodeIR
	for i, proto := range []string{"vless", "anytls", "vmess", "trojan", "ss2022", "ss", "hysteria2", "socks5", "http"} {
		node := ProxyNodeIR{NodeKey: proto, Protocol: proto, Name: "demo", Server: "example.invalid", Port: 1001 + i, Multiplier: 2}
		if proto == "ss2022" {
			node.Method = "2022-blake3-aes-128-gcm"
		}
		nodes = append(nodes, node)
	}
	nodes[0].Server, nodes[0].ServerIPv4, nodes[0].ServerIPv6 = "", "v4.invalid", "v6.invalid"
	other := nodes[1]
	other.NodeKey, other.IsExternal = "external", true
	nodes = append(nodes, other)
	_, body, err := Render(nodes, opts)
	if err != nil {
		t.Fatal(err)
	}
	keys := VerifiedClashKeys(body, nodes, opts)
	if len(keys) != len(nodes)-1 || keys[other.NodeKey] {
		t.Fatalf("实际匹配的自建入口 %v", keys)
	}
	for _, changed := range []string{
		strings.Replace(string(body), "v6.invalid", "moved.invalid", 1),
		strings.Replace(string(body), "port: 1001", "port: 4321", 1),
		strings.Replace(string(body), "type: vless", "type: vmess", 1),
	} {
		got := VerifiedClashKeys([]byte(changed), nodes, opts)
		if got["vless"] || len(got) != len(keys)-1 {
			t.Fatal("双栈的一个端点不匹配时应只排除对应入口")
		}
	}
	for _, malformed := range []string{"proxies:", "proxies: []", "proxies: [", string(body) + "\n---\nproxies: []"} {
		if len(VerifiedClashKeys([]byte(malformed), nodes, opts)) != 0 {
			t.Fatal("空文档或损坏的订阅不能返回有效入口")
		}
	}
}

func parseRenderedClash(t *testing.T, nodes []ProxyNodeIR, options RenderOptions) clashDocument {
	t.Helper()
	options.Format = FormatClash
	_, data, err := Render(nodes, options)
	if err != nil {
		t.Fatal(err)
	}
	var doc clashDocument
	var raw map[string]any
	if err := yaml.UnmarshalStrict(data, &raw); err != nil {
		t.Fatalf("YAML 结构异常或字段重复 %v", err)
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("订阅不是有效的 YAML 文档 %v", err)
	}
	return doc
}

func TestClashRuleScalars(t *testing.T) {
	const main = "线路: 国内 #1"
	const ai = "AI [测试] \"备用\""
	nodes := []ProxyNodeIR{{Name: "入口", Protocol: "http", Port: 80, Server: "entry.invalid", Multiplier: 2}}
	doc := parseRenderedClash(t, nodes, RenderOptions{
		AppendMultLabel: true,
		Groups:          []GroupSpec{{Name: main, IncludeAll: true}, {Name: ai, IncludeAll: true}},
		CustomRules:     []CustomRuleProvider{{Name: "custom", URL: "https://rules.invalid/one", Behavior: "ipcidr", TargetGroup: "入口"}},
	})
	for _, want := range []string{"MATCH," + main, "RULE-SET,mcx_ai," + ai, "RULE-SET,custom,入口 [×2],no-resolve"} {
		if !slices.Contains(doc.Rules, want) {
			t.Errorf("解析后规则没有精确命中原名 %q", want)
		}
	}
}

func TestClashRuleDelimiters(t *testing.T) {
	// --- 逗号用于分隔规则字段，显示名称和依赖关系仍须保留 ---
	const main = "主,组"
	const node = "主,节点"
	nodes := []ProxyNodeIR{
		{Name: node, Protocol: "http", Server: "entry.invalid", Port: 80},
		{Name: "rule-target-1", Protocol: "http", Server: "other.invalid", Port: 80},
	}
	opts := RenderOptions{
		Groups:      []GroupSpec{{Name: main, Proxies: []string{node}}},
		CustomRules: []CustomRuleProvider{{Name: "custom", URL: "https://rules.invalid/one", TargetGroup: node}},
	}
	doc := parseRenderedClash(t, nodes, opts)
	if len(doc.Groups) != 3 || doc.Groups[0].Name != main || !slices.Equal(doc.Groups[0].Proxies, []string{node}) {
		t.Fatal("未保留原组、原节点及两条独立的安全引用")
	}
	aliases := make(map[string]string)
	for _, g := range doc.Groups[1:] {
		if !g.Hidden || g.Type != "select" || len(g.Proxies) != 1 || g.Name == "rule-target-1" {
			t.Fatal("隐藏组有歧义或与原有节点重名")
		}
		aliases[g.Name] = g.Proxies[0]
	}
	var match, custom bool
	for _, rule := range doc.Rules {
		fields := strings.Split(rule, ",")
		switch {
		case fields[0] == "MATCH":
			match = len(fields) == 2 && aliases[fields[1]] == main
		case strings.HasPrefix(rule, "RULE-SET,custom,"):
			custom = len(fields) == 3 && aliases[fields[2]] == node
		}
	}
	if !match || !custom {
		t.Fatal("逗号改变了规则字段或目标")
	}
}

func TestClashTokenScalars(t *testing.T) {
	// --- 底层写出函数必须把动态文本限制在单个标量内，且顶层 Render 会拦截非白名单协议/传输 ---
	nodes := []ProxyNodeIR{
		{Name: "first", Protocol: "vmess", Network: "ws\n    note: sample", Server: "one.invalid", Port: 80},
		{Name: "second", Protocol: "http # note", Server: "two.invalid", Port: 80},
		{Name: "third", Protocol: "vless", Network: "off", Server: "three.invalid", Port: 80},
	}
	var b bytes.Buffer
	b.WriteString("proxies:\n")
	for _, n := range nodes {
		writeClashProxyYAML(&b, n, true)
	}
	var doc clashDocument
	var raw map[string]any
	if err := yaml.UnmarshalStrict(b.Bytes(), &raw); err != nil {
		t.Fatalf("YAML 结构异常或字段重复 %v", err)
	}
	if err := yaml.Unmarshal(b.Bytes(), &doc); err != nil {
		t.Fatalf("订阅不是有效的 YAML 文档 %v", err)
	}
	if len(doc.Proxies) != 3 || doc.Proxies[0]["network"] != nodes[0].Network || doc.Proxies[0]["note"] != nil || doc.Proxies[1]["type"] != nodes[1].Protocol || doc.Proxies[2]["network"] != "off" {
		t.Fatal("动态字段未按单个文本值写出")
	}
	// 顶层 Render 必须过滤非法协议和不支持的传输
	rendered := parseRenderedClash(t, nodes, RenderOptions{})
	if len(rendered.Proxies) != 0 {
		t.Fatalf("Render 不应输出非白名单协议或不支持传输的节点，得到 %d 个", len(rendered.Proxies))
	}
}

func TestClashRuleProviders(t *testing.T) {
	for _, source := range []string{RuleSourceMetaCubeX, RuleSourceBlackmatrix7, RuleSourceLoyalsoldier} {
		nodes := []ProxyNodeIR{
			{Name: "前置", Protocol: "trojan", Server: "one.invalid", Port: 443},
			{Name: "落地", Protocol: "vless", Network: "httpupgrade", Server: "two.invalid", Port: 443, DialerProxy: "前置"},
			{Name: "备用", Protocol: "vmess", Server: "three.invalid", Port: 443},
		}
		doc := parseRenderedClash(t, nodes, RenderOptions{RuleSource: source, CustomRules: []CustomRuleProvider{
			{Name: "null", URL: "https://rules.invalid/first"},
			{Name: "null", URL: "https://rules.invalid/second"},
		}})
		if len(doc.Proxies) != 3 || doc.Proxies[0]["network"] != nil || doc.Proxies[1]["network"] != "ws" || doc.Proxies[1]["dialer-proxy"] != "前置" || doc.Proxies[2]["network"] != "tcp" {
			t.Fatal("传输类型或链路引用发生变化")
		}
		seen := make(map[string]bool)
		for _, rule := range doc.Rules {
			if !strings.HasPrefix(rule, "RULE-SET,") {
				continue
			}
			fields := strings.Split(rule, ",")
			if len(fields) < 3 || doc.Providers[fields[1]] == nil || seen[fields[1]] {
				t.Fatalf("%s 规则集缺失或重复 %q", source, rule)
			}
			seen[fields[1]] = true
		}
		if !seen["null"] || !seen["null_2"] || len(seen) != len(doc.Providers) {
			t.Fatalf("%s 规则键未完整保留", source)
		}
	}
}
