package sub

import (
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
)

func TestGroupDependencies(t *testing.T) {
	// --- 内置精细模板可能优先引用没有地区匹配的组，继续选择下一个可用成员 ---
	groups := []GroupSpec{
		{Name: "main", Proxies: []string{"missing", "region", "active", "active", "DIRECT"}},
		{Name: "region", Proxies: []string{"empty"}},
		{Name: "active", Proxies: []string{"entry"}, IncludeAll: true},
		{Name: "empty", Filter: "never"},
	}
	nodes := []ProxyNodeIR{{Name: "entry", Server: "entry.invalid", Protocol: "http", Port: 80, Multiplier: 2}}
	for _, format := range []ClientFormat{FormatClash, FormatSingBox, FormatSurge} {
		_, body, err := Render(nodes, RenderOptions{Format: format, Groups: groups, AppendMultLabel: true})
		if err != nil {
			t.Fatal(err)
		}
		output := string(body)
		if strings.Contains(output, "missing") || strings.Contains(output, "region") {
			t.Errorf("%s 仍引用无效成员或空组", format)
		}
		switch format {
		case FormatClash:
			if !strings.Contains(output, "      - \"active\"\n      - \"DIRECT\"") || !strings.Contains(output, "      - \"entry [×2]\"") || strings.Contains(output, "      - \"entry\"") {
				t.Error("Clash 固定成员顺序或倍率名称错误")
			}
		case FormatSurge:
			if !strings.Contains(output, "main = select, active, DIRECT\n") || !strings.Contains(output, "active = select, entry [×2]\n") {
				t.Error("Surge 策略组成员错误")
			}
		case FormatSingBox:
			var cfg struct {
				Outbounds []struct {
					Tag       string
					Default   string
					Outbounds []string
				}
			}
			if err := json.Unmarshal(body, &cfg); err != nil {
				t.Fatal(err)
			}
			if len(cfg.Outbounds) < 2 || cfg.Outbounds[0].Tag != "main" || cfg.Outbounds[0].Default != "active" || !slices.Equal(cfg.Outbounds[0].Outbounds, []string{"active", "direct"}) || !slices.Equal(cfg.Outbounds[1].Outbounds, []string{"entry [×2]"}) {
				t.Error("sing-box 选中了空策略组或丢失显式直连")
			}
		}
	}
	if groups[0].Proxies[0] != "missing" || groups[2].Proxies[0] != "entry" {
		t.Fatal("渲染污染了模板")
	}
}

func TestGroupUnusableMembers(t *testing.T) {
	groups := []GroupSpec{{Name: "main", Proxies: []string{"unsupported", "removed"}}}
	nodes := []ProxyNodeIR{{Name: "unsupported", Protocol: "vless", Server: "vless.invalid", Port: 80}}
	_, body, err := Render(nodes, RenderOptions{Format: FormatSurge, Groups: groups})
	if err != nil || !strings.Contains(string(body), "main = select, REJECT\n") {
		t.Error("Surge 仍引用不支持的节点或隐式直连")
	}
	_, body, err = Render(nil, RenderOptions{Format: FormatClash})
	if err != nil || !strings.Contains(string(body), "      - \"REJECT\"") {
		t.Error("空订阅不应自动启用直连")
	}
	for _, fixed := range []string{"removed", "REJECT"} {
		_, body, err = Render(nil, RenderOptions{Format: FormatSingBox, Groups: []GroupSpec{{Name: "main", Proxies: []string{fixed}}}})
		if err == nil || len(body) != 0 {
			t.Error("sing-box 不应把不可用的唯一出口变成 direct")
		}
	}
	if _, body, err = Render(nil, RenderOptions{Format: FormatSingBox}); !errors.Is(err, ErrNoGroupMembers) || len(body) > 0 {
		t.Fatal("空的默认 sing-box 订阅不应自动直连")
	}
	if _, body, err = Render(nil, RenderOptions{Format: FormatSingBox, Groups: []GroupSpec{{Name: "main", Proxies: []string{"DIRECT"}}}}); err != nil || !strings.Contains(string(body), `"default": "direct"`) {
		t.Fatal("未保留手动选择的直连策略")
	}

	// P0-01: 内置 MetaCubeX 主组声明了 IncludeAll + [自动选择, DIRECT]：
	// 1) Surge 跳过全部 VLESS 后零可用代理时，主组必须变为 REJECT，绝不能只剩 DIRECT；
	// 2) sing-box 零可用代理时必须返回 ErrNoGroupMembers；
	// 3) 仅剩被自动选择排除的“测试-01”节点时，真实节点必须排在 DIRECT 之前。
	metaGroups := []GroupSpec{
		{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"自动选择", "DIRECT"}},
		{Name: "自动选择", Type: "url-test", IncludeAll: true, ExcludeFilter: "测试|过期|到期"},
		{Name: "AI 服务", Type: "select", IncludeAll: true, Proxies: []string{"节点选择", "自动选择"}},
	}
	vlessOnly := []ProxyNodeIR{{Name: "JP-VLESS", Protocol: "vless", Server: "vless.invalid", Port: 443, UUID: "u"}}
	if _, body, err = Render(vlessOnly, RenderOptions{Format: FormatSurge, Groups: metaGroups}); err != nil || !strings.Contains(string(body), "节点选择 = select, REJECT\n") || strings.Contains(string(body), "节点选择 = select, DIRECT") {
		t.Fatalf("P0-01 失败: Surge 剔除全部 VLESS 后主组退化为直连:\n%s", string(body))
	}
	if _, body, err = Render(nil, RenderOptions{Format: FormatSingBox, Groups: metaGroups}); !errors.Is(err, ErrNoGroupMembers) || len(body) > 0 {
		t.Fatalf("P0-01 失败: sing-box 内置模板零代理不应退化为 direct: err=%v\n%s", err, string(body))
	}
	testNodeOnly := []ProxyNodeIR{{Name: "测试-01", Protocol: "trojan", Server: "tr.invalid", Port: 443, Password: "p"}}
	if _, body, err = Render(testNodeOnly, RenderOptions{Format: FormatClash, Groups: metaGroups}); err != nil {
		t.Fatal(err)
	} else {
		wantOrder := "  - name: \"节点选择\"\n    type: select\n    proxies:\n      - \"测试-01\"\n      - \"DIRECT\""
		if !strings.Contains(string(body), wantOrder) {
			t.Fatalf("P0-01 失败: 仅剩测试节点时 DIRECT 不应顶到主组首位:\n%s", string(body))
		}
	}

	// 新 P0 (3.1): 外部订阅中伪装成普通名称的 type: direct / reject 节点，无论导入阶段还是旧缓存直接进入 Render，
	// 都不得混充代理节点或满足 hasProxy。
	directYAML := "proxies:\n  - { name: US-VIP, type: direct, server: 1.2.3.4, port: 443 }\n  - { name: Drop-Node, type: reject, server: 1.2.3.4, port: 443 }\n"
	if imported := ParseURILines(directYAML, nil, ""); len(imported) != 0 {
		t.Fatalf("外部导入不应接受 direct/reject 非代理出站: %+v", imported)
	}
	cachedDirect := []ProxyNodeIR{{Name: "US-VIP", Protocol: "direct", Server: "1.2.3.4", Port: 443}}
	if _, body, err = Render(cachedDirect, RenderOptions{Format: FormatClash, Groups: metaGroups}); err != nil || strings.Contains(string(body), "US-VIP") || !strings.Contains(string(body), "      - \"REJECT\"") {
		t.Fatalf("Mihomo 渲染不应将旧缓存 direct 节点当作代理: err=%v\n%s", err, string(body))
	}
	if _, body, err = Render(cachedDirect, RenderOptions{Format: FormatSingBox, Groups: metaGroups}); !errors.Is(err, ErrNoGroupMembers) || len(body) > 0 {
		t.Fatalf("sing-box 不应将旧缓存 direct 节点当作代理: err=%v\n%s", err, string(body))
	}

	// 新 P1 (3.3): 嵌套纯直连子组在首选代理组筛空后，不得顶到主组默认首位；当所有代理子组都空时，主组必须拒绝或报错。
	nestedGroups := []GroupSpec{
		{Name: "主组", Type: "select", Proxies: []string{"首选组", "本地直连组", "备用代理组"}},
		{Name: "首选组", Type: "url-test", IncludeAll: true, Filter: "日本"},
		{Name: "本地直连组", Type: "select", Proxies: []string{"DIRECT"}},
		{Name: "备用代理组", Type: "select", IncludeAll: true, Filter: "美国"},
	}
	usOnly := []ProxyNodeIR{{Name: "美国-01", Protocol: "trojan", Server: "us.invalid", Port: 443, Password: "p"}}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatClash, Groups: nestedGroups}); err != nil {
		t.Fatal(err)
	} else {
		wantNested := "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"备用代理组\"\n      - \"本地直连组\""
		if !strings.Contains(string(body), wantNested) {
			t.Fatalf("嵌套纯直连子组不应顶到代理主组默认首位:\n%s", string(body))
		}
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatSingBox, Groups: nestedGroups}); err != nil || !strings.Contains(string(body), `"default": "备用代理组"`) {
		t.Fatalf("sing-box 嵌套纯直连子组不应成为默认出口: err=%v\n%s", err, string(body))
	}
	if _, body, err = Render(nil, RenderOptions{Format: FormatSingBox, Groups: nestedGroups}); !errors.Is(err, ErrNoGroupMembers) || len(body) > 0 {
		t.Fatalf("所有代理子组都为空时，嵌套纯直连子组不应让代理主组通过校验: err=%v", err)
	}

	// 第三轮 P1 (4.2): 显式排在首位的 REJECT 或纯拒绝子组不得被延后到代理节点之后。
	rejectFirstGroups := []GroupSpec{
		{Name: "默认拦截", Type: "select", Proxies: []string{"REJECT", "美国-01"}},
		{Name: "经子组拦截", Type: "select", Proxies: []string{"纯拒子组", "美国-01"}},
		{Name: "拒或直连", Type: "select", Proxies: []string{"纯拒子组", "DIRECT"}},
		{Name: "纯拒子组", Type: "select", Proxies: []string{"REJECT"}},
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatClash, Groups: rejectFirstGroups}); err != nil {
		t.Fatal(err)
	} else {
		s := string(body)
		if !strings.Contains(s, "  - name: \"默认拦截\"\n    type: select\n    proxies:\n      - \"REJECT\"\n      - \"美国-01\"") ||
			!strings.Contains(s, "  - name: \"经子组拦截\"\n    type: select\n    proxies:\n      - \"纯拒子组\"\n      - \"美国-01\"") ||
			!strings.Contains(s, "  - name: \"拒或直连\"\n    type: select\n    proxies:\n      - \"纯拒子组\"\n      - \"DIRECT\"") {
			t.Fatalf("显式排首位的 REJECT 或纯拒绝子组被意外后移或丢失直连备选:\n%s", s)
		}
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatSurge, Groups: rejectFirstGroups}); err != nil ||
		!strings.Contains(string(body), "默认拦截 = select, REJECT, 美国-01\n") {
		t.Fatalf("Surge 显式排首位的 REJECT 被意外后移: err=%v\n%s", err, string(body))
	}

	// 第三轮 P1 (4.1): 自动调度组（url-test / fallback / load-balance）要求代理时必须剔除直连分支，避免测速/回退/UDP 自动走直连。
	autoWithDirect := []GroupSpec{
		{Name: "主手选", Type: "select", IncludeAll: true, Proxies: []string{"自动测速", "故障回退", "负载均衡", "DIRECT"}},
		{Name: "自动测速", Type: "url-test", IncludeAll: true, Proxies: []string{"DIRECT", "本地直连组"}},
		{Name: "故障回退", Type: "fallback", IncludeAll: true, Proxies: []string{"DIRECT", "本地直连组"}},
		{Name: "负载均衡", Type: "load-balance", IncludeAll: true, Proxies: []string{"DIRECT"}},
		{Name: "本地直连组", Type: "select", Proxies: []string{"DIRECT"}},
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatClash, Groups: autoWithDirect}); err != nil {
		t.Fatal(err)
	} else {
		s := string(body)
		for _, autoName := range []string{"自动测速", "故障回退", "负载均衡"} {
			idx := strings.Index(s, `name: "`+autoName+`"`)
			if idx < 0 {
				t.Fatalf("缺少自动组 %s", autoName)
			}
			end := strings.Index(s[idx+1:], "\n  - name: ")
			chunk := s[idx:]
			if end > 0 {
				chunk = s[idx : idx+1+end]
			}
			if strings.Contains(chunk, `"DIRECT"`) || strings.Contains(chunk, `"本地直连组"`) {
				t.Fatalf("自动调度组 %s 不应保留直连分支:\n%s", autoName, chunk)
			}
		}
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatSingBox, Groups: autoWithDirect}); err != nil {
		t.Fatal(err)
	} else {
		var sb struct {
			Outbounds []struct {
				Tag       string   `json:"tag"`
				Outbounds []string `json:"outbounds"`
			} `json:"outbounds"`
		}
		if err := json.Unmarshal(body, &sb); err != nil {
			t.Fatal(err)
		}
		for _, ob := range sb.Outbounds {
			if ob.Tag == "自动测速" && (slices.Contains(ob.Outbounds, "direct") || slices.Contains(ob.Outbounds, "本地直连组")) {
				t.Fatalf("sing-box 自动测速组不应包含直连分支: %+v", ob.Outbounds)
			}
		}
	}
}

func TestGroupInvalidReferences(t *testing.T) {
	for _, groups := range [][]GroupSpec{
		{{Name: "main", Proxies: []string{"main"}}},
		{{Name: "main", Proxies: []string{"child"}}, {Name: "child", Proxies: []string{"main"}, IncludeAll: true}},
		{{Name: "A,B"}, {Name: "A B"}},
		{{Name: "DIRECT"}},
	} {
		if _, body, err := Render(nil, RenderOptions{Format: FormatSurge, Groups: groups}); err == nil || len(body) != 0 {
			t.Error("Surge 未阻止重名或循环组")
		}
	}
}

func TestGroupRuleTargets(t *testing.T) {
	// --- 空策略组不能再作为规则目标，保留可用的双栈端点和唯一原名 ---
	opts := RenderOptions{Format: FormatSingBox, AppendMultLabel: true, Groups: []GroupSpec{
		{Name: "main", Proxies: []string{"edge [IPv6]", "absent", "unused"}},
		{Name: "AI", Filter: "not-present"},
	}}
	nodes := []ProxyNodeIR{
		{Name: "edge", ServerIPv4: net.IPv4(192, 0, 2, 10).String(), ServerIPv6: "2001:db8::10"},
		{Name: "unique", Server: "unique.invalid", Multiplier: 2},
		{Name: "same", Server: "first.invalid", Multiplier: 2},
		{Name: "same", Server: "second.invalid", Multiplier: 3},
	}
	prepared, names := prepareDisplayNodes(nodes, opts)
	for _, node := range prepared {
		names.expand(node)
	}
	compiled, err := names.compileGroups(opts, prepared)
	if err != nil || !slices.Equal(compiled.groups[0].Proxies, []string{"edge [IPv6]"}) {
		t.Fatalf("双栈端点选择失败 %v", err)
	}
	if compiled.target("ai", "") != "REJECT" {
		t.Error("失效的内置规则目标应拒绝连接")
	}
	for dest, want := range map[string]string{
		"AI": "REJECT", "absent": "REJECT", "same": "REJECT", "unique": "unique [×2]",
		"main": "main", "DIRECT": "direct", "": "main",
	} {
		if got := compiled.target("custom", dest); got != want {
			t.Errorf("目标 %q 解析为 %q，预期 %q", dest, got, want)
		}
	}
}

func TestGroupRoleBoundaries(t *testing.T) {
	for role, names := range map[string][]string{
		"ai":        {"AI专用", "OpenAI", "ChatGPT", "服务-ai"},
		"telegram":  {"TG专用", "电报", "Telegram"},
		"streaming": {"流媒体", "YouTube"},
	} {
		for _, name := range names {
			groups := []GroupSpec{{Name: "main"}, {Name: "outgoing"}, {Name: name}}
			if got := resolveRoleTarget(role, "", groups); got != name {
				t.Errorf("%s 匹配到 %q，预期 %q", role, got, name)
			}
		}
	}
}
