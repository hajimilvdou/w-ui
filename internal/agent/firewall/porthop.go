package firewall

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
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
	b.WriteString("table inet w_ui_hy2\n")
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
			cmd := exec.Command(name, args...)
			if stdin != "" {
				cmd.Stdin = strings.NewReader(stdin)
			}
			out, err := cmd.CombinedOutput()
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

// Sync atomically replaces all W-UI Hysteria2 port-hopping rules (empty slice clears all W-UI rules).
func (m *Manager) Sync(rules []HopRule) (backend string, err error) {
	var nftErr error
	if _, err := m.lookPath("nft"); err == nil {
		script := BuildNftablesScript(rules)
		// Ensure table exists before atomic flush/replace on fresh hosts.
		_, _ = m.runCmd("", "nft", "add", "table", "inet", "w_ui_hy2")
		if out, err := m.runCmd(script, "nft", "-f", "-"); err == nil {
			return "nftables", nil
		} else {
			nftErr = fmt.Errorf("apply nftables rules: %w (%s)", err, strings.TrimSpace(out))
		}
	}

	if _, err := m.lookPath("iptables"); err == nil {
		if err := m.syncIPTables("iptables", rules, false); err != nil {
			return "iptables", err
		}
		if _, err6 := m.lookPath("ip6tables"); err6 == nil {
			if err := m.syncIPTables("ip6tables", rules, true); err != nil {
				return "iptables", err
			}
		}
		return "iptables", nil
	}

	if nftErr != nil {
		return "nftables", nftErr
	}
	if len(rules) == 0 {
		return "none", nil
	}
	return "none", fmt.Errorf("neither nft nor iptables found on host for Hysteria2 port hopping")
}

func (m *Manager) syncIPTables(bin string, rules []HopRule, v6 bool) error {
	const chain = "W_UI_HY2_HOP"
	_, _ = m.runCmd("", bin, "-w", "-t", "nat", "-N", chain)
	_, _ = m.runCmd("", bin, "-w", "-t", "nat", "-F", chain)
	// Ensure PREROUTING jumps once into our dedicated chain.
	if _, err := m.runCmd("", bin, "-w", "-t", "nat", "-C", "PREROUTING", "-j", chain); err != nil {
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
