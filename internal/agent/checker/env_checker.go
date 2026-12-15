package checker

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PortRange represents an inclusive TCP/UDP port interval [Start, End] allowed by a host firewall.
type PortRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// EnvCheckResult reports Linux host networking, multi-backend firewall (UFW / firewalld / nftables / iptables),
// and port occupancy facts for Drool Mode.
type EnvCheckResult struct {
	Container           bool        `json:"container,omitempty"`
	BBRControl          string      `json:"bbr_control"`
	BBREnabled          bool        `json:"bbr_enabled"`
	DefaultQdisc        string      `json:"default_qdisc"`
	RmemMaxBytes        int64       `json:"rmem_max_bytes"`
	WmemMaxBytes        int64       `json:"wmem_max_bytes"`
	UDPReady            bool        `json:"udp_ready"`
	IsRoot              bool        `json:"is_root"`
	HasUFW              bool        `json:"has_ufw"`
	UFWActive           bool        `json:"ufw_active"`
	UFWAllowedTCP       []PortRange `json:"ufw_allowed_tcp,omitempty"`
	UFWAllowedUDP       []PortRange `json:"ufw_allowed_udp,omitempty"`
	HasFirewalld        bool        `json:"has_firewalld"`
	FirewalldActive     bool        `json:"firewalld_active"`
	FirewalldAllowedTCP []PortRange `json:"firewalld_allowed_tcp,omitempty"`
	FirewalldAllowedUDP []PortRange `json:"firewalld_allowed_udp,omitempty"`
	HasNFT              bool        `json:"has_nft"`
	HasIPTables         bool        `json:"has_iptables"`
	FirewallBackend     string      `json:"firewall_backend"` // ufw | firewalld | nftables | iptables | none
	FirewallActive      bool        `json:"firewall_active"`
	ListeningTCP        []int       `json:"listening_tcp"`
	ListeningUDP        []int       `json:"listening_udp"`
	Port443InUse        bool        `json:"port_443_in_use"`
}

// InspectHostEnv gathers kernel congestion control, UDP buffer ceiling, privilege level,
// active firewall backend (UFW / firewalld / nftables / iptables) & allowed port ranges, and listening ports.
func InspectHostEnv() EnvCheckResult {
	_, docker := os.Stat("/.dockerenv")
	_, podman := os.Stat("/run/.containerenv")
	res := EnvCheckResult{
		Container:       docker == nil || podman == nil,
		BBRControl:      readTrimmedFile("/proc/sys/net/ipv4/tcp_congestion_control"),
		DefaultQdisc:    readTrimmedFile("/proc/sys/net/core/default_qdisc"),
		RmemMaxBytes:    parseInt64File("/proc/sys/net/core/rmem_max"),
		WmemMaxBytes:    parseInt64File("/proc/sys/net/core/wmem_max"),
		IsRoot:          os.Geteuid() == 0,
		HasUFW:          commandExists("ufw"),
		HasFirewalld:    commandExists("firewall-cmd"),
		HasNFT:          commandExists("nft"),
		HasIPTables:     commandExists("iptables"),
		FirewallBackend: "none",
	}
	res.BBREnabled = strings.EqualFold(res.BBRControl, "bbr")
	res.UDPReady = res.RmemMaxBytes >= 4*1024*1024

	if res.HasUFW {
		res.UFWActive = detectUFWEnabled("/etc/ufw/ufw.conf")
		if res.UFWActive {
			tcp4, udp4 := parseUFWRulesFile("/etc/ufw/user.rules")
			tcp6, udp6 := parseUFWRulesFile("/etc/ufw/user6.rules")
			res.UFWAllowedTCP = append(tcp4, tcp6...)
			res.UFWAllowedUDP = append(udp4, udp6...)
		}
	}

	if res.HasFirewalld {
		res.FirewalldActive = detectFirewalldActive()
		if res.FirewalldActive {
			res.FirewalldAllowedTCP, res.FirewalldAllowedUDP = inspectFirewalldPorts()
		}
	}

	switch {
	case res.UFWActive:
		res.FirewallBackend = "ufw"
		res.FirewallActive = true
	case res.FirewalldActive:
		res.FirewallBackend = "firewalld"
		res.FirewallActive = true
	case res.HasNFT:
		res.FirewallBackend = "nftables"
	case res.HasIPTables:
		res.FirewallBackend = "iptables"
	}

	tcpSet := make(map[int]struct{})
	for _, p := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		for _, port := range parseProcNetPorts(p, "0A") {
			tcpSet[port] = struct{}{}
		}
	}
	udpSet := make(map[int]struct{})
	for _, p := range []string{"/proc/net/udp", "/proc/net/udp6"} {
		for _, port := range parseProcNetPorts(p, "07") {
			udpSet[port] = struct{}{}
		}
	}

	res.ListeningTCP = sortedKeys(tcpSet)
	res.ListeningUDP = sortedKeys(udpSet)
	_, res.Port443InUse = tcpSet[443]
	return res
}

// IsPortAllowedByFirewall reports whether `port` for `proto` ("tcp" or "udp") is permitted by the active host firewall (UFW or firewalld).
func IsPortAllowedByFirewall(env EnvCheckResult, port int, proto string) bool {
	if env.UFWActive {
		ranges := env.UFWAllowedTCP
		if strings.EqualFold(proto, "udp") {
			ranges = env.UFWAllowedUDP
		}
		for _, r := range ranges {
			if port >= r.Start && port <= r.End {
				return true
			}
		}
		return false
	}
	if env.FirewalldActive {
		ranges := env.FirewalldAllowedTCP
		if strings.EqualFold(proto, "udp") {
			ranges = env.FirewalldAllowedUDP
		}
		for _, r := range ranges {
			if port >= r.Start && port <= r.End {
				return true
			}
		}
		return false
	}
	return env.FirewallBackend == "none"
}

// IsPortAllowedByUFW keeps backward compatibility while delegating to multi-backend IsPortAllowedByFirewall.
func IsPortAllowedByUFW(env EnvCheckResult, port int, proto string) bool {
	return IsPortAllowedByFirewall(env, port, proto)
}

func detectFirewalldActive() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "firewall-cmd", "--state").CombinedOutput()
	return err == nil && strings.Contains(strings.ToLower(string(out)), "running")
}

func inspectFirewalldPorts() (tcpRanges, udpRanges []PortRange) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "firewall-cmd", "--list-ports").CombinedOutput()
	if err != nil {
		return nil, nil
	}
	return parseFirewalldPortList(string(out))
}

func parseFirewalldPortList(raw string) (tcpRanges, udpRanges []PortRange) {
	for _, tok := range strings.Fields(raw) {
		parts := strings.SplitN(strings.TrimSpace(tok), "/", 2)
		if len(parts) != 2 {
			continue
		}
		portPart := strings.ReplaceAll(parts[0], "-", ":")
		proto := strings.ToLower(parts[1])
		parsed := parsePortSpecs(portPart)
		switch proto {
		case "tcp":
			tcpRanges = append(tcpRanges, parsed...)
		case "udp":
			udpRanges = append(udpRanges, parsed...)
		}
	}
	return tcpRanges, udpRanges
}

// PickFreePortsForEnv selects up to `count` conflict-free ports for `proto` ("tcp" or "udp").
// When UFW or firewalld is active and already permits open port ranges,
// it prioritizes clean free ports INSIDE those already-open ranges so nodes work immediately out of the box!
func PickFreePortsForEnv(env EnvCheckResult, extraReserved, preferred []int, count int, proto string) []int {
	if !env.UFWActive && !env.FirewalldActive {
		return PickFreePorts(env.ListeningTCP, env.ListeningUDP, extraReserved, preferred, count)
	}
	allowedCandidates := make([]int, 0, count*2+8)
	for _, p := range preferred {
		if IsPortAllowedByFirewall(env, p, proto) {
			allowedCandidates = append(allowedCandidates, p)
		}
	}
	var ranges []PortRange
	if env.UFWActive {
		ranges = env.UFWAllowedTCP
		if strings.EqualFold(proto, "udp") {
			ranges = env.UFWAllowedUDP
		}
	} else if env.FirewalldActive {
		ranges = env.FirewalldAllowedTCP
		if strings.EqualFold(proto, "udp") {
			ranges = env.FirewalldAllowedUDP
		}
	}
	for _, r := range ranges {
		if r.End-r.Start >= 20 {
			start := r.Start + 443
			if start > r.End {
				start = r.Start + 10
			}
			for p := start; p <= r.End && len(allowedCandidates) < count*4+20; p += 10 {
				allowedCandidates = append(allowedCandidates, p)
			}
			for p := r.Start + 1; p <= r.End && len(allowedCandidates) < count*4+20; p++ {
				allowedCandidates = append(allowedCandidates, p)
			}
		} else if r.Start >= 1024 {
			for p := r.Start; p <= r.End; p++ {
				allowedCandidates = append(allowedCandidates, p)
			}
		}
	}
	allowedCandidates = append(allowedCandidates, preferred...)
	return PickFreePorts(env.ListeningTCP, env.ListeningUDP, extraReserved, allowedCandidates, count)
}

// PickFreePorts returns up to `count` ports that do not collide with usedTCP, usedUDP, or extraReserved.
// It tries preferred candidates first, then scans a clean high-port range (20443..49999).
func PickFreePorts(usedTCP, usedUDP, extraReserved, preferred []int, count int) []int {
	if count <= 0 {
		return nil
	}
	blocked := make(map[int]struct{}, len(usedTCP)+len(usedUDP)+len(extraReserved)+16)
	for _, p := range usedTCP {
		blocked[p] = struct{}{}
	}
	for _, p := range usedUDP {
		blocked[p] = struct{}{}
	}
	for _, p := range extraReserved {
		blocked[p] = struct{}{}
	}
	// Never recommend well-known SSH/HTTP/panel default ports unless explicitly free & preferred.
	for _, sysPort := range []int{20, 21, 22, 25, 53, 80, 888, 3306, 6379, 8888} {
		blocked[sysPort] = struct{}{}
	}

	out := make([]int, 0, count)
	pick := func(port int) {
		if len(out) >= count || port < 1 || port > 65535 {
			return
		}
		if _, busy := blocked[port]; busy {
			return
		}
		blocked[port] = struct{}{}
		out = append(out, port)
	}

	for _, p := range preferred {
		pick(p)
	}
	for p := 20443; p < 50000 && len(out) < count; p += 100 {
		pick(p)
	}
	for p := 21000; p < 60000 && len(out) < count; p++ {
		pick(p)
	}
	return out
}

func detectUFWEnabled(confPath string) bool {
	b, err := os.ReadFile(confPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(s, "#") {
			continue
		}
		if strings.EqualFold(s, "ENABLED=yes") {
			return true
		}
	}
	return false
}

func parseUFWRulesFile(path string) (tcpRanges, udpRanges []PortRange) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = f.Close() }()
	return parseUFWRulesReader(bufio.NewScanner(f))
}

func parseUFWRulesReader(sc *bufio.Scanner) (tcpRanges, udpRanges []PortRange) {
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "-A ufw-user-input") && !strings.HasPrefix(line, "-A ufw6-user-input") {
			continue
		}
		fields := strings.Fields(line)
		isAccept := false
		proto := ""
		portSpec := ""
		hasSourceRestrict := false
		for i := 0; i < len(fields); i++ {
			switch fields[i] {
			case "-j":
				if i+1 < len(fields) && strings.EqualFold(fields[i+1], "ACCEPT") {
					isAccept = true
				}
			case "-p":
				if i+1 < len(fields) {
					proto = strings.ToLower(fields[i+1])
				}
			case "--dport", "--dports":
				if i+1 < len(fields) {
					portSpec = fields[i+1]
				}
			case "-s":
				if i+1 < len(fields) && fields[i+1] != "0.0.0.0/0" && fields[i+1] != "::/0" {
					hasSourceRestrict = true
				}
			}
		}
		if !isAccept || hasSourceRestrict || portSpec == "" {
			continue
		}
		parsed := parsePortSpecs(portSpec)
		switch proto {
		case "tcp":
			tcpRanges = append(tcpRanges, parsed...)
		case "udp":
			udpRanges = append(udpRanges, parsed...)
		case "", "all":
			tcpRanges = append(tcpRanges, parsed...)
			udpRanges = append(udpRanges, parsed...)
		}
	}
	return tcpRanges, udpRanges
}

func parsePortSpecs(spec string) []PortRange {
	var out []PortRange
	for _, tok := range strings.Split(spec, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if strings.Contains(tok, ":") {
			parts := strings.SplitN(tok, ":", 2)
			s, err1 := strconv.Atoi(parts[0])
			e, err2 := strconv.Atoi(parts[1])
			if err1 == nil && err2 == nil && s >= 1 && e <= 65535 && s <= e {
				out = append(out, PortRange{Start: s, End: e})
			}
		} else {
			p, err := strconv.Atoi(tok)
			if err == nil && p >= 1 && p <= 65535 {
				out = append(out, PortRange{Start: p, End: p})
			}
		}
	}
	return out
}

func parseProcNetPorts(path string, wantState string) []int {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	return parseProcNetReader(bufio.NewScanner(f), wantState)
}

func parseProcNetReader(sc *bufio.Scanner, wantState string) []int {
	var ports []int
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if first {
			first = false
			continue // skip header
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if wantState != "" && !strings.EqualFold(fields[3], wantState) {
			continue
		}
		localAddr := fields[1]
		idx := strings.LastIndexByte(localAddr, ':')
		if idx < 0 || idx+1 >= len(localAddr) {
			continue
		}
		p, err := strconv.ParseInt(localAddr[idx+1:], 16, 32)
		if err == nil && p > 0 && p <= 65535 {
			ports = append(ports, int(p))
		}
	}
	return ports
}

func sortedKeys(m map[int]struct{}) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

func readTrimmedFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func parseInt64File(path string) int64 {
	s := readTrimmedFile(path)
	if s == "" {
		return 0
	}
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
