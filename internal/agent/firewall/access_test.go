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
