package firewall

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// HopRule redirects a UDP port range [StartPort..EndPort] to a local Hysteria2 ListenPort.
type HopRule struct {
	StartPort   int
	EndPort     int
	ListenPort  int
	DisableIPv4 bool
	EnableIPv6  bool
}

// ParsePortRange parses "20000-29999" into validated start/end UDP ports.
func ParsePortRange(spec string) (int, int, error) {
	spec = strings.TrimSpace(spec)
	parts := strings.Split(spec, "-")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid port range %q (expected start-end)", spec)
	}
	start, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid start port: %w", err)
	}
	end, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid end port: %w", err)
	}
	if start < 1 || end > 65535 || start >= end {
		return 0, 0, fmt.Errorf("port range out of bounds: %d-%d", start, end)
	}
	return start, end, nil
}

// BuildNftablesScript renders a self-contained, atomic nftables script inside a dedicated
// table `inet w_ui_hy2` so W-UI never collides with host UFW/firewalld/Docker rules.
func BuildNftablesScript(rules []HopRule) string {
	var b strings.Builder
	b.WriteString("add table inet w_ui_hy2\n")
	b.WriteString("delete table inet w_ui_hy2\n")
	if len(rules) == 0 {
		return b.String()
	}
	b.WriteString("table inet w_ui_hy2 {\n")
	b.WriteString("  chain prerouting {\n")
	b.WriteString("    type nat hook prerouting priority dstnat; policy accept;\n")
	for _, r := range rules {
		if !r.DisableIPv4 {
			fmt.Fprintf(&b, "    iifname != \"lo\" fib daddr type local meta nfproto ipv4 udp dport %d-%d redirect to :%d\n", r.StartPort, r.EndPort, r.ListenPort)
		}
		if r.EnableIPv6 {
			fmt.Fprintf(&b, "    iifname != \"lo\" fib daddr type local meta nfproto ipv6 udp dport %d-%d redirect to :%d\n", r.StartPort, r.EndPort, r.ListenPort)
		}
	}
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}

// Manager applies or cleans up Hysteria2 UDP port-hopping NAT rules via nftables (preferred) or iptables.
type Manager struct {
	lookPath func(file string) (string, error)
	runCmd   func(stdin string, name string, args ...string) (string, error)
}

// NewManager constructs a production firewall Manager.
func NewManager() *Manager {
	return &Manager{
		lookPath: exec.LookPath,
		runCmd: func(stdin string, name string, args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, name, args...)
			if stdin != "" {
				cmd.Stdin = strings.NewReader(stdin)
			}
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return string(out), err
		},
	}
}

// NewManagerWithExec constructs a firewall Manager with injectable binary lookup and command runner.
func NewManagerWithExec(
	lookPath func(file string) (string, error),
	runCmd func(stdin string, name string, args ...string) (string, error),
) *Manager {
	return &Manager{
		lookPath: lookPath,
		runCmd:   runCmd,
	}
}

// Sync 同步本次规则。节点进程使用 SyncManaged 记录跨重启的清理责任。
func (m *Manager) Sync(rules []HopRule) (string, error) {
	return m.sync("", rules)
}

// SyncManaged 在节点数据根目录按后端记录清理标记，切换节点身份后仍能撤销旧规则。
func (m *Manager) SyncManaged(dir string, rules []HopRule) (string, error) {
	if dir == "" {
		return "none", errors.New("缺少跳跃端口状态目录")
	}
	return m.sync(dir, rules)
}

func (m *Manager) sync(dir string, rules []HopRule) (string, error) {
	if len(rules) == 0 {
		return "none", errors.Join(m.clear(dir, "nft"), m.clear(dir, "iptables"), m.clear(dir, "ip6tables"))
	}

	var nftErr error
	if _, err := m.lookPath("nft"); err == nil {
		// --- 整批提交，失败时不额外创建空表 ---
		created, err := markBackend(dir, "nft")
		if err != nil {
			return "nftables", err
		}
		if out, err := m.runCmd(BuildNftablesScript(rules), "nft", "-f", "-"); err == nil {
			if dir != "" {
				err = errors.Join(m.clear(dir, "iptables"), m.clear(dir, "ip6tables"))
			}
			return "nftables", err
		} else {
			nftErr = fmt.Errorf("apply nftables rules: %w (%s)", err, strings.TrimSpace(out))
		}
		// --- 首次原子提交失败可回退。已有规则时保留标记，禁止叠加另一套转发 ---
		if dir != "" {
			var exitErr *exec.ExitError
			if !created || errors.Is(nftErr, context.DeadlineExceeded) || errors.Is(nftErr, context.Canceled) ||
				(errors.As(nftErr, &exitErr) && exitErr.ExitCode() < 0) {
				return "nftables", nftErr
			}
			if err := removeMark(dir, "nft"); err != nil {
				return "nftables", errors.Join(nftErr, err)
			}
		}
	} else if dir != "" {
		if err := m.clear(dir, "nft"); err != nil {
			return "nftables", err
		}
	}

	var need4, need6, require6 bool
	for _, r := range rules {
		need4 = need4 || !r.DisableIPv4
		need6 = need6 || r.EnableIPv6
		require6 = require6 || (r.DisableIPv4 && r.EnableIPv6)
	}
	// --- 双栈偏好在仅有 IPv4 工具的主机上沿用原行为，显式 IPv6 入站不能静默忽略 ---
	if need6 && !require6 {
		_, err := m.lookPath("ip6tables")
		need6 = err == nil
	}
	err := errors.Join(
		m.syncFamily(dir, "iptables", rules, need4),
		m.syncFamily(dir, "ip6tables", rules, need6),
	)
	if err != nil {
		return "iptables", errors.Join(nftErr, err)
	}
	return "iptables", nil
}

func (m *Manager) syncFamily(dir, bin string, rules []HopRule, needed bool) error {
	if !needed {
		return m.clear(dir, bin)
	}
	if _, err := m.lookPath(bin); err != nil {
		return fmt.Errorf("%s 不可用: %w", bin, err)
	}
	if _, err := markBackend(dir, bin); err != nil {
		return err
	}
	return m.syncIPTables(bin, rules, bin == "ip6tables")
}

const chain = "W_UI_HY2_HOP"

func (m *Manager) syncIPTables(bin string, rules []HopRule, v6 bool) error {
	// --- 链已存在时创建会失败，必须确认清空成功才能继续写入 ---
	_, _ = m.runCmd("", bin, "-w", "-t", "nat", "-N", chain)
	if out, err := m.runCmd("", bin, "-w", "-t", "nat", "-F", chain); err != nil {
		return fmt.Errorf("%s flush chain: %w (%s)", bin, err, strings.TrimSpace(out))
	}
	// --- 仅在检查明确返回未匹配时追加，超时或执行异常时保留标记等待重试 ---
	if _, err := m.runCmd("", bin, "-w", "-t", "nat", "-C", "PREROUTING", "-j", chain); err != nil {
		var status interface{ ExitCode() int }
		if !errors.As(err, &status) || status.ExitCode() != 1 {
			return fmt.Errorf("%s check chain: %w", bin, err)
		}
		if out, addErr := m.runCmd("", bin, "-w", "-t", "nat", "-A", "PREROUTING", "-j", chain); addErr != nil {
			return fmt.Errorf("%s attach chain: %w (%s)", bin, addErr, strings.TrimSpace(out))
		}
	}
	for _, r := range rules {
		if v6 && !r.EnableIPv6 {
			continue
		}
		if !v6 && r.DisableIPv4 {
			continue
		}
		portSpec := fmt.Sprintf("%d:%d", r.StartPort, r.EndPort)
		if out, err := m.runCmd("", bin, "-w", "-t", "nat", "-A", chain, "!", "-i", "lo", "-m", "addrtype", "--dst-type", "LOCAL", "-p", "udp", "--dport", portSpec, "-j", "REDIRECT", "--to-ports", strconv.Itoa(r.ListenPort)); err != nil {
			return fmt.Errorf("%s add hop %s->%d: %w (%s)", bin, portSpec, r.ListenPort, err, strings.TrimSpace(out))
		}
	}
	return nil
}
