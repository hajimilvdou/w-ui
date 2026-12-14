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

	// 第三轮 P1 (4.2) & 第四轮 P1 (4.2): 显式排在首位的 REJECT、纯拒绝子组与“先 REJECT 后 DIRECT”的混合子组
	// 在手选父组中保留原顺序；而“先 DIRECT 后 REJECT”的默认直连子组必须延后并在零代理时剔除。
	rejectFirstGroups := []GroupSpec{
		{Name: "默认拦截", Type: "select", Proxies: []string{"REJECT", "美国-01"}},
		{Name: "经子组拦截", Type: "select", Proxies: []string{"纯拒子组", "美国-01"}},
		{Name: "拒优先混合", Type: "select", Proxies: []string{"先拒后直", "美国-01"}},
		{Name: "直优先混合", Type: "select", Proxies: []string{"先直后拒", "美国-01"}},
		{Name: "拒或直连", Type: "select", Proxies: []string{"纯拒子组", "DIRECT"}},
		{Name: "纯拒子组", Type: "select", Proxies: []string{"REJECT"}},
		{Name: "先拒后直", Type: "select", Proxies: []string{"REJECT", "DIRECT"}},
		{Name: "先直后拒", Type: "select", Proxies: []string{"DIRECT", "REJECT"}},
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatClash, Groups: rejectFirstGroups}); err != nil {
		t.Fatal(err)
	} else {
		s := string(body)
		for _, want := range []string{
			"  - name: \"默认拦截\"\n    type: select\n    proxies:\n      - \"REJECT\"\n      - \"美国-01\"",
			"  - name: \"经子组拦截\"\n    type: select\n    proxies:\n      - \"纯拒子组\"\n      - \"美国-01\"",
			"  - name: \"拒优先混合\"\n    type: select\n    proxies:\n      - \"先拒后直\"\n      - \"美国-01\"",
			"  - name: \"直优先混合\"\n    type: select\n    proxies:\n      - \"美国-01\"\n      - \"先直后拒\"",
			"  - name: \"拒或直连\"\n    type: select\n    proxies:\n      - \"纯拒子组\"\n      - \"DIRECT\"",
		} {
			if !strings.Contains(s, want) {
				t.Fatalf("REJECT / 混合子组顺序不符合预期，缺少:\n%s\n实际输出:\n%s", want, s)
			}
		}
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatSurge, Groups: rejectFirstGroups}); err != nil ||
		!strings.Contains(string(body), "默认拦截 = select, REJECT, 美国-01\n") ||
		!strings.Contains(string(body), "拒优先混合 = select, 先拒后直, 美国-01\n") ||
		!strings.Contains(string(body), "直优先混合 = select, 美国-01, 先直后拒\n") {
		t.Fatalf("Surge 显式 REJECT / 混合子组顺序不符合预期: err=%v\n%s", err, string(body))
	}
	// 默认直连子组（先直后拒）与拒绝优先混合子组（先拒后直）在要求代理且零代理的主组中均不得保留直连可达路径，
	// 防止客户端 store-selected 历史选择将先拒后直恢复成 DIRECT；原独立子组本身不受影响。
	directFirstEmpty := []GroupSpec{
		{Name: "主组", Type: "select", Filter: "日本", Proxies: []string{"先直后拒"}},
		{Name: "先直后拒", Type: "select", Proxies: []string{"DIRECT", "REJECT"}},
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatClash, Groups: directFirstEmpty}); err != nil ||
		!strings.Contains(string(body), "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"REJECT\"\n") {
		t.Fatalf("零代理时先直后拒子组不应保留在主组中: err=%v\n%s", err, string(body))
	}
	rejectFirstEmpty := []GroupSpec{
		{Name: "主组", Type: "select", Filter: "^未命中$", Proxies: []string{"先拒后直"}},
		{Name: "先拒后直", Type: "select", Proxies: []string{"REJECT", "DIRECT"}},
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatClash, Groups: rejectFirstEmpty}); err != nil ||
		!strings.Contains(string(body), "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"REJECT\"\n") ||
		!strings.Contains(string(body), "  - name: \"先拒后直\"\n    type: select\n    proxies:\n      - \"REJECT\"\n      - \"DIRECT\"") {
		t.Fatalf("零代理主组应将先拒后直折叠为字面 REJECT（且保持独立子组原样）: err=%v\n%s", err, string(body))
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatSingBox, Groups: rejectFirstEmpty}); !errors.Is(err, ErrNoGroupMembers) || len(body) > 0 {
		t.Fatalf("sing-box 零代理主组仅剩先拒后直子组时应返回 ErrNoGroupMembers: err=%v", err)
	}

	// 第三轮 P1 (4.1) & 第四轮 P1 (4.1): 自动调度组（url-test / fallback / load-balance）要求代理时
	// 不仅剔除字面 DIRECT 与纯直连/含直连无代理子组，还对嵌套混合手选子组（含两级以上）生成隐藏的 [仅代理] 副本，
	// 使自动组任何可达路径都不含 DIRECT，同时保留原手选子组的手动直连能力。
	autoWithDirect := []GroupSpec{
		{Name: "主手选", Type: "select", IncludeAll: true, Proxies: []string{"自动测速", "故障回退", "负载均衡", "一层混合手选", "DIRECT"}},
		{Name: "自动测速", Type: "url-test", IncludeAll: true, Proxies: []string{"DIRECT", "本地直连组", "先拒后直", "一层混合手选"}},
		{Name: "故障回退", Type: "fallback", IncludeAll: true, Proxies: []string{"DIRECT", "本地直连组", "一层混合手选"}},
		{Name: "负载均衡", Type: "load-balance", IncludeAll: true, Proxies: []string{"DIRECT", "二层混合手选"}},
		{Name: "一层混合手选", Type: "select", Proxies: []string{"二层混合手选", "DIRECT"}},
		{Name: "二层混合手选", Type: "select", Proxies: []string{"美国-01", "DIRECT"}},
		{Name: "先拒后直", Type: "select", Proxies: []string{"REJECT", "DIRECT"}},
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
			for _, forbidden := range []string{`"DIRECT"`, `"本地直连组"`, `"先拒后直"`, `"一层混合手选"`, `"二层混合手选"`} {
				if strings.Contains(chunk, forbidden) {
					t.Fatalf("自动调度组 %s 不应直接引用含直连路径的成员 %s:\n%s", autoName, forbidden, chunk)
				}
			}
		}
		for _, want := range []string{
			"  - name: \"一层混合手选\"\n    type: select\n    proxies:\n      - \"二层混合手选\"\n      - \"DIRECT\"",
			"  - name: \"一层混合手选 [仅代理]\"\n    type: select\n    hidden: true\n    proxies:\n      - \"二层混合手选 [仅代理]\"\n",
			"  - name: \"二层混合手选 [仅代理]\"\n    type: select\n    hidden: true\n    proxies:\n      - \"美国-01\"\n",
		} {
			if !strings.Contains(s, want) {
				t.Fatalf("Clash 未按预期生成嵌套混合子组的隐藏仅代理副本或破坏原手选组，缺少:\n%s\n实际输出:\n%s", want, s)
			}
		}
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatSurge, Groups: autoWithDirect}); err != nil ||
		!strings.Contains(string(body), "二层混合手选 [仅代理] = select, 美国-01, hidden=true\n") ||
		!strings.Contains(string(body), "一层混合手选 [仅代理] = select, 二层混合手选 [仅代理], hidden=true\n") {
		t.Fatalf("Surge 未为自动组生成隐藏的仅代理子组副本: err=%v\n%s", err, string(body))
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
		byTag := make(map[string][]string, len(sb.Outbounds))
		for _, ob := range sb.Outbounds {
			byTag[ob.Tag] = ob.Outbounds
		}
		var reaches func(tag, target string, visited map[string]bool) bool
		reaches = func(tag, target string, visited map[string]bool) bool {
			if tag == target {
				return true
			}
			if visited[tag] {
				return false
			}
			visited[tag] = true
			for _, m := range byTag[tag] {
				if reaches(m, target, visited) {
					return true
				}
			}
			return false
		}
		for _, autoTag := range []string{"自动测速", "故障回退", "负载均衡"} {
			if len(byTag[autoTag]) == 0 {
				t.Fatalf("sing-box 自动组 %s 缺失或为空: %+v", autoTag, byTag)
			}
			if !reaches(autoTag, "美国-01", map[string]bool{}) {
				t.Fatalf("sing-box 自动组 %s 应能到达真实代理 美国-01: %+v", autoTag, byTag)
			}
			if reaches(autoTag, "direct", map[string]bool{}) {
				t.Fatalf("sing-box 自动组 %s 仍存在可达 direct 的嵌套路径: %+v", autoTag, byTag)
			}
		}
		if !slices.Contains(byTag["一层混合手选"], "direct") {
			t.Fatalf("原手选子组的一层手动直连选项不应被破坏: %+v", byTag["一层混合手选"])
		}
	}

	// 第五轮 P1 (3.3) & P2 (3.4): 内部隐藏副本不得进入用户显式查找表接住失效自定义规则，
	// 用户实际声明的同名组仍优先；且副本对嵌套“先拒后直”子组应折叠为 REJECT 保持与字面 REJECT 一致。
	staleRule := []CustomRuleProvider{{Name: "Stale", URL: "https://rules.invalid/stale.yaml", Behavior: "domain", TargetGroup: "一层混合手选 [仅代理]"}}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatClash, Groups: autoWithDirect, CustomRules: staleRule}); err != nil ||
		!strings.Contains(string(body), "\"RULE-SET,stale,REJECT\"") {
		t.Fatalf("内部隐藏副本不应接住失效自定义规则目标: err=%v\n%s", err, string(body))
	}
	userDeclaredClone := append(slices.Clone(autoWithDirect), GroupSpec{Name: "一层混合手选 [仅代理]", Type: "select", Proxies: []string{"美国-01"}})
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatClash, Groups: userDeclaredClone, CustomRules: staleRule}); err != nil ||
		!strings.Contains(string(body), "\"RULE-SET,stale,一层混合手选 [仅代理]\"") ||
		!strings.Contains(string(body), "  - name: \"一层混合手选 [仅代理] (2)\"\n    type: select\n    hidden: true\n") {
		t.Fatalf("用户声明同名组时应优先归属用户组且自动副本另取新名: err=%v\n%s", err, string(body))
	}
	nestedRejectAuto := []GroupSpec{
		{Name: "主手选", Type: "select", Proxies: []string{"自动组", "混合组"}},
		{Name: "自动组", Type: "url-test", Proxies: []string{"混合组"}},
		{Name: "混合组", Type: "select", Proxies: []string{"先拒后直", "美国-01", "DIRECT"}},
		{Name: "先拒后直", Type: "select", Proxies: []string{"REJECT", "DIRECT"}},
	}
	if _, body, err = Render(usOnly, RenderOptions{Format: FormatClash, Groups: nestedRejectAuto}); err != nil ||
		!strings.Contains(string(body), "  - name: \"混合组 [仅代理]\"\n    type: select\n    hidden: true\n    proxies:\n      - \"REJECT\"\n      - \"美国-01\"\n") {
		t.Fatalf("自动副本应将嵌套先拒后直子组折叠为 REJECT 保留拒绝优先语义: err=%v\n%s", err, string(body))
	}

	// 第六轮 P0 (3): 下级子组原本声明了代理但代理全部消失后仅剩 REJECT（或由先拒后直折叠为 REJECT）时，
	// 代理要求必须逐层传给父组，父组绝不能把排在前面的 DIRECT 放回首位；而从未声明代理的 [DIRECT, 纯拒] 仍保持原样。
	unmatchedOnly := []ProxyNodeIR{{Name: "日本-01", Protocol: "http", Server: "jp.invalid", Port: 80}}
	for _, tc := range []struct {
		name   string
		groups []GroupSpec
	}{
		{
			name: "子组仅代理A",
			groups: []GroupSpec{
				{Name: "主组", Type: "select", Proxies: []string{"DIRECT", "地区"}},
				{Name: "地区", Type: "select", Proxies: []string{"美国-01"}},
			},
		},
		{
			name: "子组代理A加REJECT",
			groups: []GroupSpec{
				{Name: "主组", Type: "select", Proxies: []string{"DIRECT", "地区"}},
				{Name: "地区", Type: "select", Proxies: []string{"美国-01", "REJECT"}},
			},
		},
		{
			name: "子组代理A加先拒后直X",
			groups: []GroupSpec{
				{Name: "主组", Type: "select", Proxies: []string{"DIRECT", "地区"}},
				{Name: "地区", Type: "select", Proxies: []string{"美国-01", "先拒后直"}},
				{Name: "先拒后直", Type: "select", Proxies: []string{"REJECT", "DIRECT"}},
			},
		},
	} {
		// 1) A 存在时，主组应把地区排在 DIRECT 前
		if _, body, err := Render(usOnly, RenderOptions{Format: FormatClash, Groups: tc.groups}); err != nil ||
			!strings.Contains(string(body), "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"地区\"\n      - \"DIRECT\"") {
			t.Fatalf("%s 在 A 可用时主组应优先选择地区: err=%v\n%s", tc.name, err, string(body))
		}
		// 2) A 消失后，Mihomo 与 Surge 主组绝不能保留 DIRECT（且地区子组本身也不得有直连路径）
		for _, format := range []ClientFormat{FormatClash, FormatSurge} {
			_, body, err := Render(unmatchedOnly, RenderOptions{Format: format, Groups: tc.groups})
			if err != nil {
				t.Fatalf("%s (%s) 渲染失败: %v", tc.name, format, err)
			}
			s := string(body)
			if format == FormatClash {
				idx := strings.Index(s, `name: "主组"`)
				end := strings.Index(s[idx+1:], "\n  - name: ")
				chunk := s[idx:]
				if end > 0 {
					chunk = s[idx : idx+1+end]
				}
				if strings.Contains(chunk, `"DIRECT"`) {
					t.Fatalf("%s (Clash) A 消失后主组不应把 DIRECT 放回成员: %s", tc.name, chunk)
				}
			} else if strings.Contains(s, "主组 = select, DIRECT") || strings.Contains(s, "主组 = select, 地区, DIRECT") {
				t.Fatalf("%s (Surge) A 消失后主组不应包含 DIRECT:\n%s", tc.name, s)
			}
		}
		// 3) sing-box 在 A 消失后必须返回 ErrNoGroupMembers（503）
		if _, body, err := Render(unmatchedOnly, RenderOptions{Format: FormatSingBox, Groups: tc.groups}); !errors.Is(err, ErrNoGroupMembers) || len(body) > 0 {
			t.Fatalf("%s (sing-box) A 消失后应返回 ErrNoGroupMembers: err=%v", tc.name, err)
		}
	}
	// 对照：从未要求代理的 [DIRECT, 纯拒] 仍保持管理员原顺序。
	pureControl := []GroupSpec{
		{Name: "主组", Type: "select", Proxies: []string{"DIRECT", "纯拒"}},
		{Name: "纯拒", Type: "select", Proxies: []string{"REJECT"}},
	}
	if _, body, err := Render(unmatchedOnly, RenderOptions{Format: FormatClash, Groups: pureControl}); err != nil ||
		!strings.Contains(string(body), "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"DIRECT\"\n      - \"纯拒\"") {
		t.Fatalf("从未声明代理的显式 [DIRECT, 纯拒] 组应保持原顺序: err=%v\n%s", err, string(body))
	}

	// 第六轮 P1 (5.2) & 第七轮 P1 (4.2): sing-box 无法在组内表达首位 REJECT，
	// 无论后续成员是 DIRECT、代理 A 还是两者并存，主组均不得静默变为直连或代理转发。
	for _, groups := range [][]GroupSpec{
		{{Name: "主组", Type: "select", Proxies: []string{"REJECT", "DIRECT"}}},
		{{Name: "主组", Type: "select", Proxies: []string{"纯拒", "DIRECT"}}, {Name: "纯拒", Type: "select", Proxies: []string{"REJECT"}}},
		{{Name: "主组", Type: "select", Proxies: []string{"REJECT", "美国-01"}}},
		{{Name: "主组", Type: "select", Proxies: []string{"REJECT", "美国-01", "DIRECT"}}},
		{{Name: "主组", Type: "select", Proxies: []string{"纯拒", "美国-01"}}, {Name: "纯拒", Type: "select", Proxies: []string{"REJECT"}}},
	} {
		if _, body, err := Render(usOnly, RenderOptions{Format: FormatSingBox, Groups: groups}); !errors.Is(err, ErrNoGroupMembers) || len(body) > 0 {
			t.Fatalf("sing-box 不得将拒绝优先主组静默转成直连或代理转发: err=%v\n%s", err, string(body))
		}
	}
	// 若 [REJECT, DIRECT] 或 [REJECT, 美国-01] 作为 sing-box 模板子组被自定义规则引用，
	// 必须精确定位对应 route.rules 条目验证其 action == "reject" 且无 outbound，且不生成对应 selector。
	sbSubReject := []GroupSpec{
		{Name: "主组", Type: "select", IncludeAll: true},
		{Name: "先拒后直", Type: "select", Proxies: []string{"REJECT", "DIRECT"}},
		{Name: "先拒后代", Type: "select", Proxies: []string{"REJECT", "美国-01"}},
	}
	sbRules := []CustomRuleProvider{
		{Name: "BlockSet", URL: "https://rules.invalid/block.srs", Format: "srs", TargetGroup: "先拒后直"},
		{Name: "BlockProxy", URL: "https://rules.invalid/block2.srs", Format: "srs", TargetGroup: "先拒后代"},
	}
	if _, body, err := Render(usOnly, RenderOptions{Format: FormatSingBox, Groups: sbSubReject, CustomRules: sbRules}); err != nil {
		t.Fatalf("sing-box 子组拒绝转换失败: %v", err)
	} else {
		var parsed struct {
			Outbounds []struct{ Tag string } `json:"outbounds"`
			Route     struct {
				Rules []map[string]any `json:"rules"`
			} `json:"route"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatal(err)
		}
		for _, ob := range parsed.Outbounds {
			if ob.Tag == "先拒后直" || ob.Tag == "先拒后代" {
				t.Fatalf("sing-box 不应为拒绝优先子组生成 selector 出站: %q", ob.Tag)
			}
		}
		for _, wantTag := range []string{"blockset", "blockproxy"} {
			found := false
			for _, rule := range parsed.Route.Rules {
				if rule["rule_set"] == wantTag {
					found = true
					if rule["action"] != "reject" || rule["outbound"] != nil {
						t.Fatalf("sing-box 规则 %s 应转为纯 action:reject 且无 outbound，实际: %+v", wantTag, rule)
					}
				}
			}
			if !found {
				t.Fatalf("sing-box route.rules 缺少自定义规则 %s:\n%s", wantTag, string(body))
			}
		}
	}

	// 第七轮 P0 (3): 空壳子组、仅写排除项的空组、或经多层引用空壳子组时，不得免除父组代理要求而让 DIRECT 成为唯一出口。
	for _, tc := range []struct {
		name   string
		groups []GroupSpec
	}{
		{
			name: "空壳子组_地区在前",
			groups: []GroupSpec{
				{Name: "主组", Type: "select", Proxies: []string{"地区", "DIRECT"}},
				{Name: "地区", Type: "select", Proxies: []string{}},
			},
		},
		{
			name: "空壳子组_直连在前",
			groups: []GroupSpec{
				{Name: "主组", Type: "select", Proxies: []string{"DIRECT", "地区"}},
				{Name: "地区", Type: "select", Proxies: []string{}},
			},
		},
		{
			name: "仅排除条件空组",
			groups: []GroupSpec{
				{Name: "主组", Type: "select", Proxies: []string{"地区", "DIRECT"}},
				{Name: "地区", Type: "select", ExcludeFilter: "美国"},
			},
		},
		{
			name: "多层引用空壳子组",
			groups: []GroupSpec{
				{Name: "主组", Type: "select", Proxies: []string{"中间", "DIRECT"}},
				{Name: "中间", Type: "select", Proxies: []string{"地区"}},
				{Name: "地区", Type: "select", Proxies: []string{}},
			},
		},
	} {
		if _, body, err := Render(unmatchedOnly, RenderOptions{Format: FormatClash, Groups: tc.groups}); err != nil ||
			!strings.Contains(string(body), "  - name: \"主组\"\n    type: select\n    proxies:\n      - \"REJECT\"\n") {
			t.Fatalf("%s (Clash) 空壳子组不应让主组只剩 DIRECT: err=%v\n%s", tc.name, err, string(body))
		}
		if _, body, err := Render(unmatchedOnly, RenderOptions{Format: FormatSurge, Groups: tc.groups}); err != nil ||
			!strings.Contains(string(body), "主组 = select, REJECT\n") {
			t.Fatalf("%s (Surge) 空壳子组不应让主组只剩 DIRECT: err=%v\n%s", tc.name, err, string(body))
		}
		if _, body, err := Render(unmatchedOnly, RenderOptions{Format: FormatSingBox, Groups: tc.groups}); !errors.Is(err, ErrNoGroupMembers) || len(body) > 0 {
			t.Fatalf("%s (sing-box) 空壳子组应返回 ErrNoGroupMembers: err=%v\n%s", tc.name, err, string(body))
		}
	}

	// 第八轮 P1 (4.1): sing-box 筛选掉失效前置或延后直连后，若 REJECT（或拒优先子组）成为手选组首个生效动作，
	// 同样不得跳过拒绝而静默选中后面的代理 B；而前置 A 可用时则正常保留 [A, B]。
	nodeB := ProxyNodeIR{Name: "日本-01", Protocol: "http", Server: "jp.invalid", Port: 80}
	for _, tc := range []struct {
		name   string
		groups []GroupSpec
	}{
		{name: "前置缺失后接REJECT", groups: []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"美国-01", "REJECT", "日本-01"}}}},
		{name: "空地区组后接REJECT", groups: []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"空地区", "REJECT", "日本-01"}}, {Name: "空地区", Type: "select", Proxies: []string{}}}},
		{name: "直连延后后接REJECT", groups: []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"DIRECT", "REJECT", "日本-01"}}}},
		{name: "前置缺失后接先拒后直", groups: []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"美国-01", "先拒后直", "日本-01"}}, {Name: "先拒后直", Type: "select", Proxies: []string{"REJECT", "DIRECT"}}}},
	} {
		if _, body, err := Render([]ProxyNodeIR{nodeB}, RenderOptions{Format: FormatSingBox, Groups: tc.groups}); !errors.Is(err, ErrNoGroupMembers) || len(body) > 0 {
			t.Fatalf("%s (sing-box) 筛选后首位为拒绝时不得静默选中 B: err=%v\n%s", tc.name, err, string(body))
		}
	}
	// 对照：A 可用时 [A, REJECT, B] 在 sing-box 正常保留 A 为默认出口，不误判第二项 REJECT。
	if _, body, err := Render([]ProxyNodeIR{usOnly[0], nodeB}, RenderOptions{
		Format: FormatSingBox,
		Groups: []GroupSpec{{Name: "主组", Type: "select", Proxies: []string{"美国-01", "REJECT", "日本-01"}}},
	}); err != nil || !strings.Contains(string(body), `"default": "美国-01"`) {
		t.Fatalf("[A, REJECT, B] 在 A 可用时应保持 A 为默认出口: err=%v\n%s", err, string(body))
	}
	// 子组筛选后首位变为拒绝且被自定义规则引用时，同样转为纯 action:reject 而非转发给 B。
	sbFilteredSub := []GroupSpec{
		{Name: "主组", Type: "select", IncludeAll: true},
		{Name: "过滤拒组", Type: "select", Proxies: []string{"美国-01", "REJECT", "日本-01"}},
	}
	if _, body, err := Render([]ProxyNodeIR{nodeB}, RenderOptions{
		Format:      FormatSingBox,
		Groups:      sbFilteredSub,
		CustomRules: []CustomRuleProvider{{Name: "FiltBlk", URL: "https://rules.invalid/fb.srs", Format: "srs", TargetGroup: "过滤拒组"}},
	}); err != nil {
		t.Fatal(err)
	} else {
		var parsed struct {
			Outbounds []struct{ Tag string } `json:"outbounds"`
			Route     struct {
				Rules []map[string]any `json:"rules"`
			} `json:"route"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatal(err)
		}
		for _, ob := range parsed.Outbounds {
			if ob.Tag == "过滤拒组" {
				t.Fatalf("sing-box 不应为筛选后首位为拒绝的子组生成 selector: %q", ob.Tag)
			}
		}
		found := false
		for _, rule := range parsed.Route.Rules {
			if rule["rule_set"] == "filtblk" {
				found = true
				if rule["action"] != "reject" || rule["outbound"] != nil {
					t.Fatalf("过滤拒组对应规则应转为 action:reject 且无 outbound: %+v", rule)
				}
			}
		}
		if !found {
			t.Fatalf("缺少自定义规则 filtblk:\n%s", string(body))
		}
	}

	// 第九轮 P0 (3): 四种策略组类型（select / fallback / load-balance / url-test）作为非主业务子组时，
	// 只要首位为 REJECT（含 [REJECT, DIRECT]、[REJECT, B] 及带 include_all），在 sing-box 中均必须转为纯 action:reject，
	// 绝不能退化为仅直连出站或误转发；同时显式纯直连 [DIRECT] 子组仍保留直连能力。
	for _, gType := range []string{"select", "fallback", "load-balance", "url-test"} {
		for _, subCase := range []struct {
			desc       string
			proxies    []string
			includeAll bool
		}{
			{desc: "先拒后直", proxies: []string{"REJECT", "DIRECT"}},
			{desc: "先拒后代理", proxies: []string{"REJECT", "日本-01"}},
			{desc: "先拒后直加全节点", proxies: []string{"REJECT", "DIRECT"}, includeAll: true},
		} {
			groups := []GroupSpec{
				{Name: "主组", Type: "select", IncludeAll: true},
				{Name: "AI 服务", Type: gType, IncludeAll: subCase.includeAll, Proxies: subCase.proxies},
			}
			_, body, err := Render([]ProxyNodeIR{nodeB}, RenderOptions{
				Format:      FormatSingBox,
				Groups:      groups,
				CustomRules: []CustomRuleProvider{{Name: "CustAI", URL: "https://rules.invalid/ai.srs", Format: "srs", TargetGroup: "AI 服务"}},
			})
			if err != nil {
				t.Fatalf("sing-box %s (%s) 渲染失败: %v", gType, subCase.desc, err)
			}
			var parsed struct {
				Outbounds []struct{ Tag string } `json:"outbounds"`
				Route     struct {
					Rules []map[string]any `json:"rules"`
				} `json:"route"`
			}
			if err := json.Unmarshal(body, &parsed); err != nil {
				t.Fatal(err)
			}
			for _, ob := range parsed.Outbounds {
				if ob.Tag == "AI 服务" {
					t.Fatalf("sing-box %s (%s) 不应保留首位拒绝子组出站", gType, subCase.desc)
				}
			}
			for _, tag := range []string{"geosite-ai", "custai"} {
				found := false
				for _, rule := range parsed.Route.Rules {
					if rule["rule_set"] == tag {
						found = true
						if rule["action"] != "reject" || rule["outbound"] != nil {
							t.Fatalf("sing-box %s (%s) 规则 %s 应转为纯 action:reject，实际: %+v", gType, subCase.desc, tag, rule)
						}
					}
				}
				if !found {
					t.Fatalf("sing-box %s (%s) 缺少规则 %s", gType, subCase.desc, tag)
				}
			}
		}
	}
	// 对照：显式纯直连 [DIRECT] 手选子组仍应指向实际成员为 ["direct"] 的出站，且含大小写/空白的 " URL-TEST " 规范化为 urltest。
	if _, body, err := Render([]ProxyNodeIR{nodeB}, RenderOptions{
		Format: FormatSingBox,
		Groups: []GroupSpec{
			{Name: "主组", Type: " URL-TEST ", IncludeAll: true},
			{Name: "AI 服务", Type: "select", Proxies: []string{"DIRECT"}},
		},
	}); err != nil {
		t.Fatal(err)
	} else {
		var parsed struct {
			Outbounds []struct {
				Tag       string   `json:"tag"`
				Type      string   `json:"type"`
				Outbounds []string `json:"outbounds"`
			} `json:"outbounds"`
			Route struct {
				Rules []map[string]any `json:"rules"`
			} `json:"route"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatal(err)
		}
		var sawMainURLTest, sawAIDirect, sawAIRoute bool
		for _, ob := range parsed.Outbounds {
			if ob.Tag == "主组" && ob.Type == "urltest" {
				sawMainURLTest = true
			}
			if ob.Tag == "AI 服务" && slices.Equal(ob.Outbounds, []string{"direct"}) {
				sawAIDirect = true
			}
		}
		for _, rule := range parsed.Route.Rules {
			if rule["rule_set"] == "geosite-ai" && rule["outbound"] == "AI 服务" {
				sawAIRoute = true
			}
		}
		if !sawMainURLTest || !sawAIDirect || !sawAIRoute {
			t.Fatalf("纯直连子组或 URL-TEST 规范化断言失败: mainURLTest=%v aiDirect=%v aiRoute=%v\n%s", sawMainURLTest, sawAIDirect, sawAIRoute, string(body))
		}
	}

	// 第七轮 P1 (4.1) & 第八轮 P2 (9.2): 内部隐藏副本先生成后，后续用户组若含与副本同名的失效固定成员，
	// 绝不能触发切片越界 panic，且三端实际成员中均不得接住该内部副本。
	cloneIndexCollision := []GroupSpec{
		{Name: "主组", Type: "select", Proxies: []string{"自动组", "滞后组"}},
		{Name: "滞后组", Type: "select", Proxies: []string{"混合手选 [仅代理]", "DIRECT"}, IncludeAll: true},
		{Name: "自动组", Type: "url-test", Proxies: []string{"混合手选"}},
		{Name: "混合手选", Type: "select", Proxies: []string{"美国-01", "DIRECT"}},
	}
	for _, format := range []ClientFormat{FormatClash, FormatSurge, FormatSingBox} {
		_, body, err := Render(usOnly, RenderOptions{Format: format, Groups: cloneIndexCollision})
		if err != nil {
			t.Fatalf("副本同名旧固定成员 (%s) 不应失败或 panic: %v", format, err)
		}
		s := string(body)
		switch format {
		case FormatClash:
			idx := strings.Index(s, `name: "滞后组"`)
			if idx < 0 {
				t.Fatalf("Clash 缺少滞后组:\n%s", s)
			}
			end := strings.Index(s[idx+1:], "\n  - name: ")
			chunk := s[idx:]
			if end > 0 {
				chunk = s[idx : idx+1+end]
			}
			if strings.Contains(chunk, `"混合手选 [仅代理]"`) || !strings.Contains(chunk, `"美国-01"`) {
				t.Fatalf("Clash 滞后组成员异常:\n%s", chunk)
			}
		case FormatSurge:
			if !strings.Contains(s, "滞后组 = select, 美国-01, DIRECT\n") {
				t.Fatalf("Surge 滞后组不应接住内部隐藏副本:\n%s", s)
			}
		case FormatSingBox:
			var parsed struct {
				Outbounds []struct {
					Tag       string   `json:"tag"`
					Outbounds []string `json:"outbounds"`
				} `json:"outbounds"`
			}
			if err := json.Unmarshal(body, &parsed); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, ob := range parsed.Outbounds {
				if ob.Tag == "滞后组" {
					found = true
					if slices.Contains(ob.Outbounds, "混合手选 [仅代理]") || !slices.Contains(ob.Outbounds, "美国-01") {
						t.Fatalf("sing-box 滞后组成员异常: %+v", ob.Outbounds)
					}
				}
			}
			if !found {
				t.Fatalf("sing-box 缺少滞后组:\n%s", s)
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
