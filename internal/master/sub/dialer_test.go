package sub

import (
	"encoding/base64"
	"net"
	"strings"
	"testing"
)

func TestDialerReferences(t *testing.T) {
	// --- 同名的外部节点先出现，链路仍须绑定指定入口 ---
	nodes := []ProxyNodeIR{
		{Name: "entry", NodeKey: "source", Server: "other.invalid", Port: 80, Protocol: "http", IsExternal: true},
		{Name: "entry", NodeKey: "local", Server: "local.invalid", Port: 80, Protocol: "http"},
		{Name: "linked", DialerKey: "local", DialerProxy: "entry", Server: "linked.invalid", Port: 80, Protocol: "http"},
	}
	for format, want := range map[ClientFormat]string{
		FormatClash:   `dialer-proxy: "entry (2)"`,
		FormatSingBox: `"detour": "entry (2)"`,
		FormatSurge:   "underlying-proxy=entry (2)",
	} {
		_, body, err := Render(nodes, RenderOptions{Format: format})
		if err != nil || !strings.Contains(string(body), want) || !strings.Contains(string(body), "linked.invalid") {
			t.Errorf("%s 引用了错误的前置节点，错误 %v", format, err)
		}
	}
	if nodes[1].Name != "entry" || nodes[2].DialerProxy != "entry" {
		t.Fatal("渲染修改了原始节点，影响后续导出")
	}
	nodes[1].Multiplier = 2
	prepared, _ := prepareDisplayNodes(nodes, RenderOptions{Format: FormatClash, AppendMultLabel: true})
	if len(prepared) != 3 || prepared[2].DialerProxy != "entry [×2]" {
		t.Fatal("倍率改变名称后前置引用未同步")
	}
}

func TestDialerInvalidDependencies(t *testing.T) {
	nodes := []ProxyNodeIR{
		{Name: "root", Server: "root.invalid", Port: 80, Protocol: "http"},
		{Name: "root", Server: "other.invalid", Port: 80, Protocol: "http"},
		{Name: "ambiguous", DialerProxy: "root"},
		{Name: "missing", DialerProxy: "root", DialerKey: "removed"},
		{Name: "dependent", DialerProxy: "missing"},
		{Name: "cycle-a", DialerProxy: "cycle-b"},
		{Name: "cycle-b", DialerProxy: "cycle-a"},
		{Name: "self", DialerProxy: "self"},
		{Name: "empty"},
		{Name: "broken", DialerProxy: "empty"},
	}
	for i := 2; i < len(nodes); i++ {
		if nodes[i].Name != "empty" {
			nodes[i].Server, nodes[i].Port, nodes[i].Protocol = "hidden.invalid", 80, "http"
		}
	}
	for _, format := range []ClientFormat{FormatClash, FormatSingBox, FormatSurge} {
		_, body, err := Render(nodes, RenderOptions{Format: format})
		if err != nil || strings.Contains(string(body), "hidden.invalid") || !strings.Contains(string(body), "root.invalid") {
			t.Fatalf("%s 未排除断链、循环或歧义引用", format)
		}
	}
}

func TestDialerURIExport(t *testing.T) {
	// --- 独立双栈节点生成两条链接，依赖它的节点不能变成独立链接 ---
	nodes := []ProxyNodeIR{
		{Name: "dual", ServerIPv4: net.IPv4(192, 0, 2, 5).String(), ServerIPv6: "2001:db8::5", Port: 80, Protocol: "http"},
		{Name: "hidden", DialerProxy: "dual", Server: "hidden.invalid", Port: 80, Protocol: "http"},
		{Name: "unknown", Server: "unknown.invalid", Port: 80, Protocol: "unknown"},
	}
	body, exported := ExportURIs(nodes)
	_, public, err := Render(nodes, RenderOptions{Format: FormatURI})
	if err != nil || string(body) != string(public) || len(exported) != 2 {
		t.Fatal("订阅与管理端导出的链接或端点数量不符")
	}
	data, err := base64.StdEncoding.DecodeString(string(body))
	if err != nil || strings.Count(string(data), "\n") != 1 || strings.Contains(string(data), "hidden.invalid") {
		t.Fatal("单节点链接包含不支持的链式节点")
	}
	for _, ep := range exported {
		if ep.requiresDialer() || !strings.Contains(string(data), ep.Server) {
			t.Fatal("导出元数据与实际链接不一致")
		}
	}
}

// --- 比对实际输出，包含单独协议不支持和上游被过滤两种场景 ---
func TestAvailabilityMatchesExports(t *testing.T) {
	nodes := []ProxyNodeIR{
		{Name: "entry", NodeKey: "one", Protocol: "vless", Network: "xhttp", Server: "entry.invalid", Port: 443},
		{Name: "child", DialerKey: "one", Protocol: "http", Server: "child.invalid", Port: 80},
		{Name: "direct", Protocol: "http", Server: "direct.invalid", Port: 80},
	}
	result := ClientAvailability(nodes)
	for format, want := range map[ClientFormat]int{FormatClash: 3, FormatURI: 2, FormatSingBox: 1, FormatSurge: 1} {
		a := result[format]
		if a.Count != want || len(a.Skipped) != len(nodes)-want {
			t.Fatalf("%s 计数或跳过原因不符 %+v", format, a)
		}
		if format == FormatURI {
			_, items := ExportURIs(nodes)
			if len(items) != want {
				t.Fatal("分享链接数量不一致")
			}
			continue
		}
		_, body, err := Render(nodes, RenderOptions{Format: format})
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, n := range nodes {
			if strings.Contains(string(body), n.Server) {
				count++
			}
		}
		if count != want {
			t.Fatalf("%s 实际输出 %d 条，预期 %d", format, count, want)
		}
	}
}
