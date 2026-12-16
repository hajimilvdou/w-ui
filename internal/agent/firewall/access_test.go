package firewall

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"w-ui/internal/agent/checker"
	"w-ui/pkg/protocol"
)

// --- 仅模拟规则清单与命令回执，任何分支均不执行系统命令 ---
func TestAccessLifecycle(t *testing.T) {
	for _, backend := range []string{"ufw", "iptables", "nftables", "firewalld"} {
		t.Run(backend, func(t *testing.T) {
			dir := t.TempDir()
			lines := map[string]string{}
			fail := ""
			writes := 0
			m := NewManagerWithExec(nil, func(_, bin string, args ...string) (string, error) {
				cmd := strings.Join(args, " ")
				switch {
				case strings.Contains(cmd, "-S "):
					return "-P INPUT DROP\n" + lines[bin], nil
				case cmd == "--get-active-zones":
					return "public\n  interfaces: eth0\n", nil
				case strings.Contains(cmd, "--list-ports"):
					return "22/tcp", nil
				case strings.Contains(cmd, "--list-rich-rules"):
					return lines[bin], nil
				case strings.Contains(cmd, "list ruleset"):
					return "table inet filter { hook input }", nil
				case strings.Contains(cmd, "list chain"):
					return "type filter hook input priority 0; policy drop;\n" + lines[bin], nil
				}
				writes++
				if fail != "" && strings.Contains(cmd, fail) {
					return "", errors.New("模拟失败")
				}
				switch {
				case strings.Contains(cmd, "-A "):
					lines[bin] += strings.Replace(strings.TrimPrefix(cmd, "-w 2 "), "--dport", "-m "+args[5]+" --dport", 1) + "\n"
				case strings.Contains(cmd, "-D "):
					rule := strings.Replace(strings.TrimPrefix(cmd, "-w 2 "), "-D ", "-A ", 1)
					lines[bin] = strings.Replace(lines[bin], strings.Replace(rule, "--dport", "-m "+args[5]+" --dport", 1)+"\n", "", 1)
				case strings.Contains(cmd, "--add-rich-rule="):
					lines[bin] = strings.SplitN(cmd, "--add-rich-rule=", 2)[1] + "\n"
				case strings.Contains(cmd, "--remove-rich-rule="):
					if lines[bin] != strings.SplitN(cmd, "--remove-rich-rule=", 2)[1]+"\n" {
						t.Fatal("删除的规则不匹配")
					}
					lines[bin] = ""
				case strings.HasPrefix(cmd, "add rule"):
					lines[bin] = args[len(args)-1] + "\t\t# handle 19\n"
				case strings.HasSuffix(cmd, "handle 19"):
					lines[bin] = ""
				default:
					t.Fatal(cmd)
				}
				return "", nil
			})
			a := NewAccess(dir, m)
			a.inspect = func() checker.EnvCheckResult {
				return checker.EnvCheckResult{FirewallBackend: backend, HasIPTables: true, UFWActive: backend == "ufw", FirewalldActive: backend == "firewalld"}
			}
			want := []Port{{443, "tcp", 4}}
			verify := func(r Report) {
				t.Helper()
				if r.Warning != "" || !slices.Equal(r.Managed, want) {
					t.Fatal(r)
				}
			}
			verify(a.Sync(want))
			verify(a.Check())
			if writes != 1 {
				t.Fatal("重复放行")
			}
			clear(lines)
			verify(a.Check())
			if writes != 2 {
				t.Fatal("未恢复运行时规则")
			}
			if backend == "iptables" {
				// --- 管理员已删掉托管项并改为拒绝，停机只应清空清单 ---
				before := lines["iptables"]
				lines["iptables"] = "-A INPUT -j DROP\n"
				if r := a.Sync(nil); r.Warning != "" || writes != 2 {
					t.Fatalf("原规则已不存在，不能阻止清理或改动其他规则: %+v", r)
				}
				lines["iptables"] = ""
				verify(a.Sync(want))
				if lines["iptables"] != before {
					t.Fatal("恢复后产生不同的实例标记")
				}
			}
			if backend == "ufw" {
				original := lines["iptables"]
				lines["iptables"] = strings.Replace(original, "-j ACCEPT", "-j DROP", 1)
				if a.Check().Warning == "" || writes != 2 {
					t.Fatal("用户改写的规则不应覆盖")
				}
				lines["iptables"] = original
			}
			if backend == "iptables" {
				fail = "-D"
				if a.Sync(nil).Warning == "" {
					t.Fatal("清理失败没有提示")
				}
				fail = ""
			}
			if r := NewAccess(dir, m).Sync(nil); r.Warning != "" {
				t.Fatal(r)
			}
			for _, v := range lines {
				if v != "" {
					t.Fatalf("残留 %q", v)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "firewall-ports.json")); !os.IsNotExist(err) {
				t.Fatal("残留清单")
			}
			if backend == "iptables" {
				old := "-A INPUT -p tcp -m tcp --dport 443 -j ACCEPT\n"
				lines["iptables"] = old
				fail = "--dport 445"
				if r := a.Sync([]Port{want[0], {444, "tcp", 4}, {445, "tcp", 4}}); r.Warning == "" {
					t.Fatal("未报告部分失败")
				}
				if lines["iptables"] != old {
					t.Fatal("回滚误删原有规则或残留新增规则")
				}
			}
		})
	}
}

func TestAccessDesired(t *testing.T) {
	cfg := &protocol.ConfigSyncPayload{AutoFirewall: true, Inbounds: []protocol.InboundRuntimeSpec{
		{Protocol: "ss2022", ListenPort: 8080, EntryIPMode: protocol.IPModeV4Only},
		{Protocol: "vless", ListenPort: 8080, EntryIPMode: protocol.IPModeV4Only},
		{Protocol: "vless", ListenPort: 8081, SettingsJSON: []byte(`{"listen":"127.0.0.1"}`)},
		{Protocol: "hysteria2", ListenPort: 8443, PortHopRange: "30000-30100"},
	}}
	if !slices.Equal(Desired(cfg, nil), []Port{{8080, "tcp", 4}, {8080, "udp", 4}, {8443, "udp", 4}, {8443, "udp", 6}}) {
		t.Fatal("监听范围不符")
	}
	cfg.MonitorOnly = true
	if len(Desired(cfg, nil)) > 0 {
		t.Fatal("监控模式不能开放端口")
	}
}

func TestAccessWildcard(t *testing.T) {
	cfg := &protocol.ConfigSyncPayload{AutoFirewall: true, Inbounds: []protocol.InboundRuntimeSpec{
		{Protocol: "vless", ListenPort: 443, EntryIPMode: protocol.IPModeV6Only, SettingsJSON: []byte(`{"listen":"0.0.0.0"}`)},
		{Protocol: "vless", ListenPort: 444, EntryIPMode: protocol.IPModeV4Only, SettingsJSON: []byte(`{"listen":"::"}`)},
		{Protocol: "vless", ListenPort: 445, SettingsJSON: []byte(`{"listen":"0.0.0.0"}`)},
		{Protocol: "vless", ListenPort: 446, SettingsJSON: []byte(`{"listen":"::1"}`)},
	}}
	want := []Port{{443, "tcp", 6}, {444, "tcp", 4}, {445, "tcp", 4}}
	if got := Desired(cfg, nil); !slices.Equal(got, want) {
		t.Fatalf("通配地址切换单栈后未按实际监听托管: %v", got)
	}
}

// --- 双栈独立下发，无法读取或写入 IPv6 时仍保留 IPv4，修复后只补缺失的一侧。 ---
func TestAccessDualStackPartialFailure(t *testing.T) {
	for _, failure := range []string{"read", "write", "verify"} {
		t.Run(failure, func(t *testing.T) {
			fault := failure
			lines := map[string]string{}
			changes := map[string]int{}
			driver := NewManagerWithExec(nil, func(_, bin string, args ...string) (string, error) {
				broken := bin == "ip6tables"
				switch args[2] {
				case "-S":
					if broken && fault == "read" {
						return "", os.ErrNotExist
					}
					if broken && fault == "verify" && lines[bin] != "" {
						fault = ""
						return "", errors.New("模拟复读失败")
					}
					return "-P INPUT DROP\n" + lines[bin], nil
				case "-A":
					if broken && fault == "write" {
						return "", errors.New("模拟 IPv6 写入失败")
					}
					changes[bin]++
					lines[bin] = strings.Replace(strings.Join(args[2:], " "), "--dport", "-m tcp --dport", 1)
				case "-D":
					lines[bin] = ""
				default:
					t.Fatalf("意外的模拟命令 %v", args)
				}
				return "", nil
			})
			a := NewAccess(t.TempDir(), driver)
			a.inspect = func() checker.EnvCheckResult {
				return checker.EnvCheckResult{FirewallBackend: "ufw", HasIPTables: true, UFWActive: true}
			}
			want := []Port{{443, "tcp", 4}, {443, "tcp", 6}}
			if got := a.Sync(want); got.Warning == "" || !slices.Equal(got.Managed, want[:1]) || lines["ip6tables"] != "" {
				t.Fatalf("单侧失败应报告告警并只保留 IPv4: %+v", got)
			}
			fault = ""
			if got := a.Check(); got.Warning != "" || !slices.Equal(got.Managed, want) || changes["iptables"] != 1 {
				t.Fatalf("未按需修复: %+v", got)
			}
			if got := a.Sync(nil); got.Warning != "" || lines["iptables"] != "" || lines["ip6tables"] != "" {
				t.Fatalf("清理异常: %+v", got)
			}
		})
	}
}

// --- 模拟发行版默认的链尾拒绝。绝不移动已有规则，也不把端口专属拒绝当成默认策略。 ---
func TestAccessIPTablesOrdering(t *testing.T) {
	const before = "-P INPUT ACCEPT\n-A INPUT -s 192.0.2.1/32 -j DROP\n-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT\n"
	for _, end := range []string{"-A INPUT -j REJECT --reject-with icmp-host-prohibited", "-A INPUT -j DROP", "-A INPUT -j REJECT"} {
		t.Run(end, func(t *testing.T) {
			var managed string
			driver := NewManagerWithExec(nil, func(_, bin string, args ...string) (string, error) {
				switch args[2] {
				case "-S":
					return before + managed + end + "\n", nil
				case "-I":
					if bin != "iptables" || args[3] != "INPUT" || args[4] != "3" || managed != "" {
						t.Fatalf("插入位置或次数不对: %v", args)
					}
					managed = "-A INPUT " + strings.Replace(strings.Join(args[5:], " "), "--dport", "-m tcp --dport", 1) + "\n"
				case "-D":
					managed = ""
				default:
					t.Fatalf("不能追加到拒绝规则之后: %v", args)
				}
				return "", nil
			})
			a := NewAccess(t.TempDir(), driver)
			a.inspect = func() checker.EnvCheckResult { return checker.EnvCheckResult{FirewallBackend: "iptables"} }
			want := []Port{{22, "tcp", 4}, {443, "tcp", 4}}
			for _, got := range []Report{a.Sync(want), a.Check()} {
				if got.Warning != "" || !slices.Equal(got.Managed, want[1:]) || !slices.Equal(got.Existing, want[:1]) {
					t.Fatalf("未区分已有放行与托管: %+v", got)
				}
			}
			if got := a.Sync(nil); got.Warning != "" || managed != "" {
				t.Fatalf("回收失败: %+v", got)
			}
		})
	}
	for _, block := range []string{
		"-A INPUT -p tcp -m tcp --dport 443 -j REJECT --reject-with tcp-reset",
		"-A INPUT -p tcp -m tcp --dport 443 -j DROP",
		"-A INPUT -j DROP\n-A INPUT -p tcp -m tcp --dport 443 -j ACCEPT",
	} {
		driver := NewManagerWithExec(nil, func(_, bin string, args ...string) (string, error) {
			if args[2] != "-S" {
				t.Fatalf("不能改写定向拒绝或不明确的规则: %v", args)
			}
			return before + block, nil
		})
		a := NewAccess(t.TempDir(), driver)
		a.inspect = func() checker.EnvCheckResult { return checker.EnvCheckResult{FirewallBackend: "iptables"} }
		if got := a.Sync([]Port{{443, "tcp", 4}}); got.Warning == "" || len(got.Managed)+len(got.Existing) > 0 {
			t.Fatalf("不应报告成功: %+v", got)
		}
	}
}

// --- iptables-nft 可能只初始化了 IPv6 过滤表。额外存在 inet 入站链时不能自动选取。 ---
func TestAccessNftIPTablesFamily(t *testing.T) {
	const input = " filter { chain INPUT { type filter hook input priority 0; policy drop; } }"
	for _, family := range []string{"ip", "ip6"} {
		rules := "table " + family + input
		driver := NewManagerWithExec(nil, func(_, bin string, args ...string) (string, error) {
			if bin != "nft" || strings.Join(args, " ") != "-a -n list ruleset" {
				t.Fatalf("不应修改防火墙: %s %v", bin, args)
			}
			return rules, nil
		})
		s := session{manager: driver, cache: map[string]string{}}
		env := checker.EnvCheckResult{FirewallBackend: "nftables", HasIPTables: true}
		ports := []Port{{443, "tcp", 6}}
		if got, err := s.targets(env, ports); err != nil || len(got) != 1 || got[0].Backend != "iptables" {
			t.Fatalf("%s 应走 iptables 兼容接口: %v %v", family, got, err)
		}
		rules += "\ntable inet" + input
		clear(s.cache)
		if got, err := s.targets(env, ports); err == nil || len(got) != 0 {
			t.Fatalf("不应接管混合入站链: %v", got)
		}
	}
}

func TestAccessNftChainOrder(t *testing.T) {
	const prefix = "type filter hook input priority 0; policy drop;\ntcp dport 22 accept # handle 3\n"
	const tail = "counter packets 7 bytes 512 reject with icmpx type port-unreachable # handle 12\n"
	var managed string
	driver := NewManagerWithExec(nil, func(_, bin string, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "-a -n list ruleset":
			return "table inet filter { chain input { type filter hook input priority 0; policy drop; } }", nil
		case "-a -n list chain inet filter input":
			return prefix + "udp dport 8443 drop # handle 9\n" + managed + tail, nil
		case "delete rule inet filter input handle 21":
			managed = ""
		default:
			if bin != "nft" || len(args) != 8 || strings.Join(args[:7], " ") != "insert rule inet filter input position 12" || !strings.Contains(args[7], "tcp dport 8443 accept") || managed != "" {
				t.Fatalf("错误的规则或位置: %v", args)
			}
			managed = args[7] + " # handle 21\n"
		}
		return "", nil
	})
	a := NewAccess(t.TempDir(), driver)
	a.inspect = func() checker.EnvCheckResult { return checker.EnvCheckResult{FirewallBackend: "nftables"} }
	want := []Port{{8443, "tcp", 4}, {8443, "udp", 4}}
	if got := a.Sync(want); got.Warning == "" || !slices.Equal(got.Managed, want[:1]) {
		t.Fatalf("已有 UDP 限制不能被覆盖: %+v", got)
	}
	if got := a.Check(); got.Warning == "" || !slices.Equal(got.Managed, want[:1]) {
		t.Fatalf("规则核对异常: %+v", got)
	}
	if got := a.Sync(nil); got.Warning != "" || managed != "" {
		t.Fatalf("清理异常: %+v", got)
	}
}
