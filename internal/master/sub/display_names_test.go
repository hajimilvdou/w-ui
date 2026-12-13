package sub

import (
	"encoding/json"
	"net"
	"slices"
	"strings"
	"testing"
)

func TestDisplayNameCollisions(t *testing.T) {
	// --- 双栈入口、独立节点和策略组争用同一名称时，保留显式名称 ---
	nodes := []ProxyNodeIR{
		{Name: "edge", ServerIPv4: net.IPv4(192, 0, 2, 9).String(), ServerIPv6: "2001:db8::9", Port: 80, Protocol: "http"},
		{Name: "edge [IPv4]", Server: "other.invalid", Port: 80, Protocol: "http"},
		{Name: "edge [IPv4] (2)", Server: "third.invalid", Port: 80, Protocol: "http"},
		{Name: "DIRECT", Server: "entry.invalid", Port: 80, Protocol: "http"},
		{Name: "exit", DialerProxy: "DIRECT", Server: "exit.invalid", Port: 80, Protocol: "http"},
	}
	groups := []GroupSpec{{Name: "edge [IPv6]", IncludeAll: true}}
	want := []string{"edge [IPv4] (3)", "edge [IPv6] (2)"}
	for _, format := range []ClientFormat{FormatClash, FormatSingBox, FormatSurge} {
		_, body, err := Render(nodes, RenderOptions{Format: format, Groups: groups})
		if err != nil {
			t.Fatal(err)
		}
		output := string(body)
		switch format {
		case FormatClash:
			if !strings.Contains(output, "      - \""+want[0]+"\"\n      - \""+want[1]+"\"") || !strings.Contains(output, `dialer-proxy: "DIRECT (2)"`) {
				t.Error("Clash 双栈组或链路引用错误")
			}
		case FormatSurge:
			if !strings.Contains(output, "edge = fallback, "+strings.Join(want, ", ")+",") || !strings.Contains(output, "underlying-proxy=DIRECT (2)") {
				t.Error("Surge 双栈组或链路引用错误")
			}
		case FormatSingBox:
			var config struct {
				Outbounds []struct {
					Tag       string
					Detour    string
					Outbounds []string
				}
			}
			if err := json.Unmarshal(body, &config); err != nil {
				t.Fatal(err)
			}
			seen := make(map[string]bool)
			for _, out := range config.Outbounds {
				if seen[out.Tag] || (out.Tag == "edge" && !slices.Equal(out.Outbounds, want)) || (out.Tag == "exit" && out.Detour != "DIRECT (2)") {
					t.Errorf("sing-box 标签重复或引用错误 %q", out.Tag)
				}
				seen[out.Tag] = true
			}
			for _, tag := range []string{"exit", "edge", want[0], want[1], "DIRECT (2)", groups[0].Name} {
				if !seen[tag] {
					t.Errorf("sing-box 缺少 %q", tag)
				}
			}
		}
	}

	// --- 单节点链接无策略组，保持原始名称并同步导出元数据 ---
	_, exported := ExportURIs(nodes)
	if len(exported) != 5 || exported[0].Name != want[0] || exported[1].Name != "edge [IPv6]" || exported[4].Name != "DIRECT" {
		t.Error("单节点链接名称重复或错误引用了策略组")
	}
}

func TestDisplayNameGroupPriority(t *testing.T) {
	for _, tc := range []struct {
		format ClientFormat
		group  string
		node   string
		want   string
	}{
		{FormatClash, "", "节点选择", `name: "节点选择 (2)"`},
		{FormatSingBox, "", "direct", `"tag": "direct (2)"`},
		{FormatSurge, "A=B", "A-B", "A-B (2) = http,"},
		{FormatSurge, "A", "A,", "A (2) = http,"},
	} {
		opts := RenderOptions{Format: tc.format}
		if tc.group != "" {
			opts.Groups = []GroupSpec{{Name: tc.group, IncludeAll: true}}
		}
		_, body, err := Render([]ProxyNodeIR{{Name: tc.node, Server: "node.invalid", Port: 80, Protocol: "http"}}, opts)
		if err != nil || !strings.Contains(string(body), tc.want) {
			t.Errorf("%s 没有为内置名称或策略组保留位置", tc.format)
		}
	}
}
