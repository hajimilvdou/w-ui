package sysctl

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	qdiscServicePath = "/etc/systemd/system/w-ui-tcpfit-qdisc.service"
	routeServicePath = "/etc/systemd/system/w-ui-tcpfit-route.service"
	bbrModulePath    = "/etc/modules-load.d/w-ui-bbr.conf"
	swapMarkerFile   = "tcpfit-swap-owned"
	swapFilePath     = "/swapfile"
	swapFstabTag     = "# w-ui-tcpfit-swap"
)

// MachineProfile contains real-time hardware, kernel, NIC, qdisc, route, and health telemetry for TCPFit.
type MachineProfile struct {
	Iface          string   `json:"iface"`
	Driver         string   `json:"driver"`
	RxQueues       int      `json:"rx_queues"`
	LinkMbps       int      `json:"link_mbps"`
	Kernel         string   `json:"kernel"`
	Virt           string   `json:"virt"`
	Cores          int      `json:"cores"`
	RAMMB          int64    `json:"ram_mb"`
	SwapTotalMB    int64    `json:"swap_total_mb"`
	SwapUsedMB     int64    `json:"swap_used_mb"`
	SwapOwnedByWUI bool     `json:"swap_owned_by_wui"`
	CCAvailable    []string `json:"cc_available"`
	BBRAvailable   bool     `json:"bbr_available"`
	ActiveQdisc    string   `json:"active_qdisc"`
	ShaperRateMbit int      `json:"shaper_rate_mbit"`
	InitCWND       int      `json:"initcwnd"`
	InitRWND       int      `json:"initrwnd"`
	BootRetransPct float64  `json:"boot_retrans_pct"`
	OutSegs        int64    `json:"out_segs"`
	RetransSegs    int64    `json:"retrans_segs"`
	HasTC          bool     `json:"has_tc"`
	HasIP          bool     `json:"has_ip"`
	HasIperf3      bool     `json:"has_iperf3"`
	IsRoot         bool     `json:"is_root"`
	LowRAMWarning  bool     `json:"low_ram_warning"`
	QdiscPersisted bool     `json:"qdisc_persisted"`
	RoutePersisted bool     `json:"route_persisted"`
}

// QdiscSnapshot stores the pre-test qdisc state so probe/sweep/cancel always restores cleanly.
type QdiscSnapshot struct {
	Iface      string
	HadShaper  bool
	ShaperRate int
	WasMQ      bool
}

func runCmdTimeout(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func detectDefaultIface() string {
	out, err := runCmdTimeout(3*time.Second, "ip", "-4", "route", "show", "default")
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Fields(line)
			for i := 0; i+1 < len(fields); i++ {
				if fields[i] == "dev" {
					return fields[i+1]
				}
			}
		}
	}
	// Fallback: inspect /sys/class/net for first non-lo running interface
	entries, err := os.ReadDir("/sys/class/net")
	if err == nil {
		for _, e := range entries {
			if e.Name() == "lo" || strings.HasPrefix(e.Name(), "docker") || strings.HasPrefix(e.Name(), "veth") {
				continue
			}
			if state, rerr := os.ReadFile(filepath.Join("/sys/class/net", e.Name(), "operstate")); rerr == nil {
				if strings.TrimSpace(string(state)) == "up" {
					return e.Name()
				}
			}
		}
	}
	return "eth0"
}

func readMemInfoMB() (ramMB, swapTotalMB, swapUsedMB int64) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 1024, 0, 0
	}
	var memTotalKB, swapTotalKB, swapFreeKB int64
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			memTotalKB = v
		case "SwapTotal:":
			swapTotalKB = v
		case "SwapFree:":
			swapFreeKB = v
		}
	}
	ramMB = memTotalKB / 1024
	if ramMB <= 0 {
		ramMB = 512
	}
	swapTotalMB = swapTotalKB / 1024
	if swapTotalKB >= swapFreeKB {
		swapUsedMB = (swapTotalKB - swapFreeKB) / 1024
	}
	return ramMB, swapTotalMB, swapUsedMB
}

func readBootTCPRetrans() (outSegs, retransSegs int64, pct float64) {
	b, err := os.ReadFile("/proc/net/snmp")
	if err != nil {
		return 0, 0, 0
	}
	lines := strings.Split(string(b), "\n")
	for i := 0; i+1 < len(lines); i++ {
		if strings.HasPrefix(lines[i], "Tcp:") && strings.HasPrefix(lines[i+1], "Tcp:") {
			keys := strings.Fields(lines[i])
			vals := strings.Fields(lines[i+1])
			if len(keys) != len(vals) {
				continue
			}
			for idx, k := range keys {
				if k == "OutSegs" {
					outSegs, _ = strconv.ParseInt(vals[idx], 10, 64)
				} else if k == "RetransSegs" {
					retransSegs, _ = strconv.ParseInt(vals[idx], 10, 64)
				}
			}
			break
		}
	}
	if outSegs > 0 && retransSegs >= 0 {
		pct = math.Round((float64(retransSegs)*100.0/float64(outSegs))*1000) / 1000
	}
	return outSegs, retransSegs, pct
}

func detectNICDetails(iface string) (driver string, rxQueues int, linkMbps int) {
	driver = "unknown"
	rxQueues = 1
	if iface == "" {
		return driver, rxQueues, 0
	}
	if target, err := os.Readlink(filepath.Join("/sys/class/net", iface, "device/driver")); err == nil {
		driver = filepath.Base(target)
	}
	if entries, err := os.ReadDir(filepath.Join("/sys/class/net", iface, "queues")); err == nil {
		cnt := 0
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "rx-") {
				cnt++
			}
		}
		if cnt > 0 {
			rxQueues = cnt
		}
	}
	if b, err := os.ReadFile(filepath.Join("/sys/class/net", iface, "speed")); err == nil {
		if v, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && v > 0 && v < 1000000 {
			linkMbps = v
		}
	}
	return driver, rxQueues, linkMbps
}

func detectActiveQdiscAndShaper(iface string) (summary string, shaperMbit int, isMQ bool) {
	if iface == "" {
		return "unknown", 0, false
	}
	if _, err := exec.LookPath("tc"); err != nil {
		return "no-tc", 0, false
	}
	qOut, err := runCmdTimeout(3*time.Second, "tc", "qdisc", "show", "dev", iface)
	if err != nil || qOut == "" {
		return "unknown", 0, false
	}
	lines := strings.Split(qOut, "\n")
	var kinds []string
	hasHTB := false
	for _, ln := range lines {
		f := strings.Fields(ln)
		if len(f) < 2 || f[0] != "qdisc" {
			continue
		}
		kind := f[1]
		if strings.Contains(ln, "root") {
			if kind == "mq" {
				isMQ = true
			}
			if kind == "htb" {
				hasHTB = true
			}
			kinds = append([]string{kind}, kinds...)
		} else if len(kinds) < 2 {
			dup := false
			for _, k := range kinds {
				if k == kind {
					dup = true
					break
				}
			}
			if !dup {
				kinds = append(kinds, kind)
			}
		}
	}
	summary = strings.Join(kinds, "+")
	if summary == "" {
		summary = "unknown"
	}

	if hasHTB {
		cOut, cerr := runCmdTimeout(3*time.Second, "tc", "class", "show", "dev", iface)
		if cerr == nil {
			for _, ln := range strings.Split(cOut, "\n") {
				if !strings.Contains(ln, "1:10") {
					continue
				}
				f := strings.Fields(ln)
				for i := 0; i+1 < len(f); i++ {
					if f[i] == "ceil" || f[i] == "rate" {
						if m := ParseTCRateMbit(f[i+1]); m > 0 {
							shaperMbit = m
							if f[i] == "ceil" {
								break
							}
						}
					}
				}
			}
		}
	}
	return summary, shaperMbit, isMQ
}

func detectRouteCWND() (initcwnd, initrwnd int) {
	out, err := runCmdTimeout(3*time.Second, "ip", "-4", "route", "show", "default")
	if err != nil {
		return 0, 0
	}
	first := strings.Split(out, "\n")[0]
	f := strings.Fields(first)
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "initcwnd" {
			initcwnd, _ = strconv.Atoi(f[i+1])
		} else if f[i] == "initrwnd" {
			initrwnd, _ = strconv.Atoi(f[i+1])
		}
	}
	return initcwnd, initrwnd
}

func (t *Tuner) detectMachineProfile() MachineProfile {
	iface := detectDefaultIface()
	driver, rxQ, linkMbps := detectNICDetails(iface)
	ramMB, swapTotal, swapUsed := readMemInfoMB()
	outSegs, retransSegs, retransPct := readBootTCPRetrans()
	qSummary, shaperMbit, _ := detectActiveQdiscAndShaper(iface)
	ic, ir := detectRouteCWND()

	kernel := "linux"
	if k, err := runCmdTimeout(2*time.Second, "uname", "-r"); err == nil && k != "" {
		kernel = k
	}
	virt := "baremetal"
	if v, err := runCmdTimeout(2*time.Second, "systemd-detect-virt"); err == nil && v != "" && v != "none" {
		virt = v
	} else {
		if _, err := os.Stat("/.dockerenv"); err == nil {
			virt = "docker"
		} else if dmi, derr := os.ReadFile("/sys/class/dmi/id/product_name"); derr == nil {
			low := strings.ToLower(strings.TrimSpace(string(dmi)))
			switch {
			case strings.Contains(low, "kvm") || strings.Contains(low, "qemu"):
				virt = "kvm"
			case strings.Contains(low, "vmware"):
				virt = "vmware"
			case strings.Contains(low, "virtualbox"):
				virt = "oracle"
			case strings.Contains(low, "xen"):
				virt = "xen"
			}
		}
	}

	ccAvailStr := t.readParam("net.ipv4.tcp_available_congestion_control")
	var ccAvail []string
	bbrAvail := false
	for _, c := range strings.Fields(ccAvailStr) {
		ccAvail = append(ccAvail, c)
		if c == "bbr" {
			bbrAvail = true
		}
	}
	if !bbrAvail {
		// Check if tcp_bbr module is loadable even if not yet loaded
		if _, err := runCmdTimeout(2*time.Second, "modinfo", "tcp_bbr"); err == nil {
			bbrAvail = true
		}
	}

	_, errTC := exec.LookPath("tc")
	_, errIP := exec.LookPath("ip")
	_, errIperf := exec.LookPath("iperf3")
	_, errSwapMark := os.Stat(filepath.Join(t.backupDir, swapMarkerFile))
	_, errQdiscSvc := os.Stat(qdiscServicePath)
	_, errQdiscLocal := os.Stat("/etc/local.d/w-ui-tcpfit-qdisc.start")
	_, errRouteSvc := os.Stat(routeServicePath)
	_, errRouteLocal := os.Stat("/etc/local.d/w-ui-tcpfit-route.start")

	return MachineProfile{
		Iface:          iface,
		Driver:         driver,
		RxQueues:       rxQ,
		LinkMbps:       linkMbps,
		Kernel:         kernel,
		Virt:           virt,
		Cores:          runtime.NumCPU(),
		RAMMB:          ramMB,
		SwapTotalMB:    swapTotal,
		SwapUsedMB:     swapUsed,
		SwapOwnedByWUI: errSwapMark == nil,
		CCAvailable:    ccAvail,
		BBRAvailable:   bbrAvail,
		ActiveQdisc:    qSummary,
		ShaperRateMbit: shaperMbit,
		InitCWND:       ic,
		InitRWND:       ir,
		BootRetransPct: retransPct,
		OutSegs:        outSegs,
		RetransSegs:    retransSegs,
		HasTC:          errTC == nil,
		HasIP:          errIP == nil,
		HasIperf3:      errIperf == nil,
		IsRoot:         os.Geteuid() == 0,
		LowRAMWarning:  ramMB <= 1024 && swapTotal == 0,
		QdiscPersisted: errQdiscSvc == nil || errQdiscLocal == nil,
		RoutePersisted: errRouteSvc == nil || errRouteLocal == nil,
	}
}

// ensureBBRModule loads tcp_bbr if needed and persists /etc/modules-load.d/w-ui-bbr.conf.
func ensureBBRModule(readParam func(string) string) bool {
	if strings.Contains(readParam("net.ipv4.tcp_available_congestion_control"), "bbr") {
		return true
	}
	_, _ = runCmdTimeout(4*time.Second, "modprobe", "tcp_bbr")
	if strings.Contains(readParam("net.ipv4.tcp_available_congestion_control"), "bbr") {
		_ = os.MkdirAll(filepath.Dir(bbrModulePath), 0o755)
		_ = os.WriteFile(bbrModulePath, []byte("# Managed by W-UI TCPFit\ntcp_bbr\n"), 0o644)
		return true
	}
	return false
}

// clearRootQdisc safely removes root qdisc, working around mq handle 0: quirk on multi-queue NICs.
func clearRootQdisc(iface string) {
	if _, err := runCmdTimeout(3*time.Second, "tc", "qdisc", "del", "dev", iface, "root"); err != nil {
		// On some kernels with mq 0:, replacing root handle first allows clean deletion.
		_, _ = runCmdTimeout(3*time.Second, "tc", "qdisc", "replace", "dev", iface, "root", "handle", "1:", "mq")
		_, _ = runCmdTimeout(3*time.Second, "tc", "qdisc", "del", "dev", iface, "root")
	}
}

// setPureFQ applies pure FQ without shaping, preserving multi-queue mq root when present.
func setPureFQ(iface string, rxQueues int) error {
	if _, err := exec.LookPath("tc"); err != nil {
		return fmt.Errorf("未检测到 tc (iproute2) 命令")
	}
	clearRootQdisc(iface)
	if rxQueues > 1 {
		if _, err := runCmdTimeout(3*time.Second, "tc", "qdisc", "replace", "dev", iface, "root", "handle", "1:", "mq"); err == nil {
			for q := 1; q <= rxQueues; q++ {
				_, _ = runCmdTimeout(3*time.Second, "tc", "qdisc", "replace", "dev", iface, "parent", fmt.Sprintf("1:%x", q), "fq")
			}
			return nil
		}
	}
	if out, err := runCmdTimeout(3*time.Second, "tc", "qdisc", "replace", "dev", iface, "root", "fq"); err != nil {
		return fmt.Errorf("设置纯 FQ 失败: %v (%s)", err, out)
	}
	return nil
}

// applyHTBShaper enforces HTB root 1: -> class 1:10 (rate/ceil/burst/quantum 1514) -> leaf fq maxrate.
func applyHTBShaper(iface string, rateMbit int) error {
	if rateMbit < 1 || rateMbit > 40000 {
		return fmt.Errorf("无效整形速率 %d Mbit（允许 1..40000）", rateMbit)
	}
	if _, err := exec.LookPath("tc"); err != nil {
		return fmt.Errorf("未检测到 tc (iproute2) 命令")
	}
	burst := CalcBurst(rateMbit)
	rateArg := fmt.Sprintf("%dmbit", rateMbit)
	burstArg := strconv.FormatInt(burst, 10)

	clearRootQdisc(iface)
	if out, err := runCmdTimeout(4*time.Second, "tc", "qdisc", "replace", "dev", iface, "root", "handle", "1:", "htb", "default", "10"); err != nil {
		return fmt.Errorf("挂载 HTB 根队列失败: %v (%s)", err, out)
	}
	if out, err := runCmdTimeout(4*time.Second, "tc", "class", "replace", "dev", iface, "parent", "1:", "classid", "1:10",
		"htb", "rate", rateArg, "ceil", rateArg, "burst", burstArg, "cburst", burstArg, "quantum", "1514"); err != nil {
		clearRootQdisc(iface)
		return fmt.Errorf("配置 HTB 限速类失败: %v (%s)", err, out)
	}
	if out, err := runCmdTimeout(4*time.Second, "tc", "qdisc", "replace", "dev", iface, "parent", "1:10", "handle", "10:",
		"fq", "limit", "40960", "flow_limit", "8192", "maxrate", rateArg); err != nil {
		// Fallback to plain fq if older kernel lacks flow_limit or maxrate
		if out2, err2 := runCmdTimeout(4*time.Second, "tc", "qdisc", "replace", "dev", iface, "parent", "1:10", "handle", "10:", "fq"); err2 != nil {
			clearRootQdisc(iface)
			return fmt.Errorf("挂载 FQ 叶队列失败: %v (%s / %s)", err2, out, out2)
		}
	}
	return nil
}

func writeQdiscSystemdUnit(iface string, rateMbit int) {
	burst := CalcBurst(rateMbit)
	cmdLine := fmt.Sprintf("tc qdisc del dev %s root 2>/dev/null || true; tc qdisc replace dev %s root handle 1: htb default 10 && tc class replace dev %s parent 1: classid 1:10 htb rate %dmbit ceil %dmbit burst %d cburst %d quantum 1514 && (tc qdisc replace dev %s parent 1:10 handle 10: fq limit 40960 flow_limit 8192 maxrate %dmbit || tc qdisc replace dev %s parent 1:10 handle 10: fq)",
		iface, iface, iface, rateMbit, rateMbit, burst, burst, iface, rateMbit, iface)
	if _, err := exec.LookPath("systemctl"); err == nil {
		unit := fmt.Sprintf(`[Unit]
Description=W-UI TCPFit HTB+FQ Egress Shaper (%d Mbit on %s)
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c '%s'

[Install]
WantedBy=multi-user.target
`, rateMbit, iface, cmdLine)
		if err := os.WriteFile(qdiscServicePath, []byte(unit), 0o644); err == nil {
			_, _ = runCmdTimeout(5*time.Second, "systemctl", "daemon-reload")
			_, _ = runCmdTimeout(5*time.Second, "systemctl", "enable", "w-ui-tcpfit-qdisc.service")
		}
		return
	}
	if st, err := os.Stat("/etc/local.d"); err == nil && st.IsDir() {
		_ = os.WriteFile("/etc/local.d/w-ui-tcpfit-qdisc.start", []byte("#!/bin/sh\n"+cmdLine+"\n"), 0o755)
	}
}

func removeQdiscSystemdUnit() {
	if _, err := os.Stat(qdiscServicePath); err == nil {
		_, _ = runCmdTimeout(5*time.Second, "systemctl", "disable", "w-ui-tcpfit-qdisc.service")
		_ = os.Remove(qdiscServicePath)
		_, _ = runCmdTimeout(5*time.Second, "systemctl", "daemon-reload")
	}
	_ = os.Remove("/etc/local.d/w-ui-tcpfit-qdisc.start")
}

func (t *Tuner) saveQdiscState() (QdiscSnapshot, error) {
	iface := detectDefaultIface()
	kind, rate, isMQ := detectActiveQdiscAndShaper(iface)
	if iface == "" || kind == "unknown" || kind == "no-tc" || (strings.HasPrefix(kind, "htb") && (rate == 0 || rate > 40000)) {
		return QdiscSnapshot{}, fmt.Errorf("无法确认当前队列配置，已跳过临时队列调整")
	}
	return QdiscSnapshot{
		Iface:      iface,
		HadShaper:  rate > 0,
		ShaperRate: rate,
		WasMQ:      isMQ,
	}, nil
}

func (t *Tuner) restoreQdiscState(snap QdiscSnapshot) error {
	if snap.Iface == "" {
		return fmt.Errorf("无法确认待恢复的网卡")
	}
	if snap.HadShaper && snap.ShaperRate > 0 {
		return applyHTBShaper(snap.Iface, snap.ShaperRate)
	}
	_, rxQ, _ := detectNICDetails(snap.Iface)
	if !snap.WasMQ {
		rxQ = 1
	}
	return setPureFQ(snap.Iface, rxQ)
}

// buildCleanDefaultRouteTokens strips initcwnd/initrwnd pairs from the primary default route line.
func buildCleanDefaultRouteTokens() ([]string, error) {
	out, err := runCmdTimeout(3*time.Second, "ip", "-4", "route", "show", "default")
	if err != nil || strings.TrimSpace(out) == "" {
		return nil, fmt.Errorf("未找到默认 IPv4 路由")
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	// Skip ECMP multipath routes safely
	for _, ln := range lines {
		if strings.Contains(ln, "nexthop") {
			return nil, fmt.Errorf("检测到多路径 ECMP 路由，跳过 initcwnd 修改以确保安全")
		}
	}
	tokens := strings.Fields(lines[0])
	cleaned := make([]string, 0, len(tokens)+4)
	for i := 0; i < len(tokens); i++ {
		if (tokens[i] == "initcwnd" || tokens[i] == "initrwnd") && i+1 < len(tokens) {
			i++
			continue
		}
		cleaned = append(cleaned, tokens[i])
	}
	return cleaned, nil
}

// applyInitCWND sets initcwnd 32 initrwnd 32 on the default route and persists via systemd oneshot or OpenRC local.d.
func applyInitCWND(cwnd, rwnd int) error {
	if _, err := exec.LookPath("ip"); err != nil {
		return fmt.Errorf("未检测到 ip 命令")
	}
	base, err := buildCleanDefaultRouteTokens()
	if err != nil {
		return err
	}
	args := append([]string{"-4", "route", "change"}, base...)
	args = append(args, "initcwnd", strconv.Itoa(cwnd), "initrwnd", strconv.Itoa(rwnd))
	if out, err := runCmdTimeout(4*time.Second, "ip", args...); err != nil {
		return fmt.Errorf("设置 initcwnd=%d 失败: %v (%s)", cwnd, err, out)
	}
	patchCmd := fmt.Sprintf(`R=$(ip -4 route show default | head -n1 | sed -E "s/ initcwnd [0-9]+//g; s/ initrwnd [0-9]+//g"); [ -n "$R" ] && ! echo "$R" | grep -q nexthop && ip -4 route change $R initcwnd %d initrwnd %d || true`, cwnd, rwnd)
	// Persist across reboot using a small systemd oneshot service that dynamically patches whatever default route comes up.
	if _, err := exec.LookPath("systemctl"); err == nil {
		unit := fmt.Sprintf(`[Unit]
Description=W-UI TCPFit Default Route initcwnd/initrwnd=%d
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c '%s'

[Install]
WantedBy=multi-user.target
`, cwnd, patchCmd)
		if err := os.WriteFile(routeServicePath, []byte(unit), 0o644); err == nil {
			_, _ = runCmdTimeout(5*time.Second, "systemctl", "daemon-reload")
			_, _ = runCmdTimeout(5*time.Second, "systemctl", "enable", "w-ui-tcpfit-route.service")
		}
	} else if st, err := os.Stat("/etc/local.d"); err == nil && st.IsDir() {
		_ = os.WriteFile("/etc/local.d/w-ui-tcpfit-route.start", []byte("#!/bin/sh\n"+patchCmd+"\n"), 0o755)
	}
	return nil
}

// removeInitCWND resets default route initcwnd/initrwnd back to Linux kernel defaults and removes persistence unit.
func removeInitCWND() {
	if base, err := buildCleanDefaultRouteTokens(); err == nil {
		args := append([]string{"-4", "route", "change"}, base...)
		// Setting 0 restores kernel defaults on Linux iproute2; fallback to 10 if kernel rejects 0.
		if _, err := runCmdTimeout(3*time.Second, "ip", append(args, "initcwnd", "0", "initrwnd", "0")...); err != nil {
			_, _ = runCmdTimeout(3*time.Second, "ip", append(args, "initcwnd", "10", "initrwnd", "10")...)
		}
	}
	if _, err := os.Stat(routeServicePath); err == nil {
		_, _ = runCmdTimeout(5*time.Second, "systemctl", "disable", "w-ui-tcpfit-route.service")
		_ = os.Remove(routeServicePath)
		_, _ = runCmdTimeout(5*time.Second, "systemctl", "daemon-reload")
	}
	_ = os.Remove("/etc/local.d/w-ui-tcpfit-route.start")
}

// HardenSwap creates a safe swapfile (1..4 GB, auto-sized to disk budget) and configures vm.swappiness=10 for low-memory VPS.
// Safely handles XFS (Rocky/Alma 9) and Btrfs (Fedora) where fallocate swapfiles are rejected by swapon.
func (t *Tuner) HardenSwap(sizeGB int) (string, error) {
	if sizeGB < 1 {
		sizeGB = 1
	}
	if sizeGB > 4 {
		sizeGB = 4
	}
	if os.Geteuid() != 0 {
		return "", fmt.Errorf("创建 Swap 需要 root 权限")
	}
	_, swapTotalMB, _ := readMemInfoMB()
	if swapTotalMB >= int64(sizeGB*900) {
		_ = t.writeParam("vm.swappiness", "10")
		return fmt.Sprintf("当前已存在 %d MB Swap，已直接应用 vm.swappiness=10", swapTotalMB), nil
	}
	if _, err := os.Stat(swapFilePath); err == nil {
		return "", fmt.Errorf("%s 已存在，请先手动检查或清理后再创建", swapFilePath)
	}

	sizeMB := sizeGB * 1024
	if availMB := freeDiskMB("/"); availMB > 0 {
		maxSwapMB := availMB - 512
		if maxSwapMB < 256 {
			return "", fmt.Errorf("根分区剩余空间不足（仅剩 %d MB），无法安全创建 Swap", availMB)
		}
		if int64(sizeMB) > maxSwapMB {
			sizeMB = int(maxSwapMB)
		}
	}

	if err := os.MkdirAll(t.backupDir, 0o750); err != nil {
		return "", err
	}

	fsType := detectRootFSType()
	preferDD := fsType == "xfs" || fsType == "btrfs"

	createSwapWithDD := func() error {
		_ = os.Remove(swapFilePath)
		if f, err := os.OpenFile(swapFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil {
			_ = f.Close()
		}
		if fsType == "btrfs" {
			_, _ = runCmdTimeout(5*time.Second, "chattr", "+C", swapFilePath)
		}
		if out, err2 := runCmdTimeout(180*time.Second, "dd", "if=/dev/zero", "of="+swapFilePath, "bs=1M", fmt.Sprintf("count=%d", sizeMB)); err2 != nil {
			_ = os.Remove(swapFilePath)
			return fmt.Errorf("分配 Swap 文件失败: %v (%s)", err2, out)
		}
		return nil
	}

	usedDD := false
	if preferDD {
		if err := createSwapWithDD(); err != nil {
			return "", err
		}
		usedDD = true
	} else {
		if _, err := runCmdTimeout(30*time.Second, "fallocate", "-l", fmt.Sprintf("%dM", sizeMB), swapFilePath); err != nil {
			if err2 := createSwapWithDD(); err2 != nil {
				return "", err2
			}
			usedDD = true
		}
	}

	activateSwap := func() error {
		if err := os.Chmod(swapFilePath, 0o600); err != nil {
			return err
		}
		if out, err := runCmdTimeout(15*time.Second, "mkswap", swapFilePath); err != nil {
			return fmt.Errorf("mkswap 失败: %v (%s)", err, out)
		}
		if out, err := runCmdTimeout(15*time.Second, "swapon", swapFilePath); err != nil {
			return fmt.Errorf("swapon 失败: %v (%s)", err, out)
		}
		return nil
	}

	if err := activateSwap(); err != nil {
		if !usedDD {
			if ddErr := createSwapWithDD(); ddErr != nil {
				return "", ddErr
			}
			if err2 := activateSwap(); err2 != nil {
				_ = os.Remove(swapFilePath)
				return "", err2
			}
		} else {
			_ = os.Remove(swapFilePath)
			return "", err
		}
	}

	// Mark ownership so Rollback(purgeSwap=true) only removes W-UI created swapfiles.
	_ = os.WriteFile(filepath.Join(t.backupDir, swapMarkerFile), []byte(fmt.Sprintf("%s %dM\n", swapFilePath, sizeMB)), 0o600)

	// Persist in /etc/fstab if not already present
	if fstab, err := os.ReadFile("/etc/fstab"); err == nil {
		if !strings.Contains(string(fstab), swapFilePath) {
			line := fmt.Sprintf("\n%s none swap sw 0 0 %s\n", swapFilePath, swapFstabTag)
			_ = os.WriteFile("/etc/fstab", append(fstab, []byte(line)...), 0o644)
		}
	}
	_ = t.writeParam("vm.swappiness", "10")
	return fmt.Sprintf("已成功创建并启用 %d MB Swap (%s)，并设置 vm.swappiness=10", sizeMB, swapFilePath), nil
}

func detectRootFSType() string {
	out, err := runCmdTimeout(3*time.Second, "stat", "-f", "-c", "%T", "/")
	if err == nil && out != "" {
		return strings.ToLower(strings.TrimSpace(out))
	}
	return ""
}

func freeDiskMB(path string) int64 {
	out, err := runCmdTimeout(3*time.Second, "df", "-m", "-P", path)
	if err != nil {
		return 0
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return 0
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return 0
	}
	v, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// purgeOwnedSwap disables and deletes /swapfile ONLY if it was created by W-UI TCPFit.
func (t *Tuner) purgeOwnedSwap() {
	marker := filepath.Join(t.backupDir, swapMarkerFile)
	if _, err := os.Stat(marker); err != nil {
		return
	}
	_, _ = runCmdTimeout(15*time.Second, "swapoff", swapFilePath)
	_ = os.Remove(swapFilePath)
	_ = os.Remove(marker)
	if fstab, err := os.ReadFile("/etc/fstab"); err == nil {
		var kept []string
		for _, ln := range strings.Split(string(fstab), "\n") {
			if strings.Contains(ln, swapFstabTag) {
				continue
			}
			kept = append(kept, ln)
		}
		_ = os.WriteFile("/etc/fstab", []byte(strings.Join(kept, "\n")), 0o644)
	}
}
