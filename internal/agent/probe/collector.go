package probe

import (
	"bufio"
	"context"
	"encoding/binary"
	"math"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"w-ui/pkg/protocol"
)

var icmpSeqCounter atomic.Uint32

type staticSystemSpec struct {
	OS             string
	Arch           string
	Kernel         string
	CPUModel       string
	Virtualization string
}

type gpuSnapshot struct {
	Name       string
	UtilPct    float64
	MemUsed    uint64
	MemTotal   uint64
	TempC      float64
	LastSample time.Time
}

type diskCounters struct {
	readsCompleted  uint64
	sectorsRead     uint64
	writesCompleted uint64
	sectorsWritten  uint64
	ioTimeMs        uint64
}

// Collector gathers lightweight Linux hardware, disk I/O, socket, swap, optional GPU, and NIC metrics
// from /proc + /sys + statfs and runs periodic TCPing / ICMP probes with zero external runtime dependencies.
type Collector struct {
	mu             sync.Mutex
	nicFilter      []string
	filterVersion  uint64
	prevCPUIdle    uint64
	prevCPUTotal   uint64
	hasPrevCPU     bool
	prevNetIn      uint64
	prevNetOut     uint64
	hasPrevNet     bool
	prevDisk       diskCounters
	prevSampleAt   time.Time
	hasPrev        bool
	hasPrevDisk    bool
	spec           staticSystemSpec
	specLoadedAt   time.Time
	hasNvidiaSMI   bool
	gpuCheckedOnce bool
	gpuCache       gpuSnapshot
}

// NewCollector initializes a lightweight Linux system & network probe collector.
func NewCollector() *Collector {
	return &Collector{}
}

// SetNICFilter sets an optional comma-separated NIC whitelist (e.g. "eth0" or "eth0,ens3").
// Empty filter restores automatic physical interface aggregation.
func (c *Collector) SetNICFilter(filter string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var list []string
	for _, part := range strings.Split(filter, ",") {
		if s := strings.TrimSpace(part); s != "" {
			list = append(list, s)
		}
	}
	// Reset previous NIC counters if filter changed to avoid artificial delta spikes.
	if strings.Join(c.nicFilter, ",") != strings.Join(list, ",") {
		c.nicFilter = list
		c.filterVersion++
		c.hasPrevNet = false
	}
}

// SampleHardware reads CPU%, RAM, Swap, Disk (/), Disk I/O, Load 1/5/15, Processes, TCP/UDP sockets,
// Uptime, optional GPU, static OS/CPU specs, and real-time + cumulative NIC bytes.
func (c *Collector) SampleHardware(nodeID uint, agentVersion string) (payload protocol.TelemetryPushPayload, nicDeltaBytes int64) {
	p, rxDelta, txDelta := c.SampleHardwareDetailed(nodeID, agentVersion)
	return p, rxDelta + txDelta
}

// SampleHardwareDetailed returns TelemetryPushPayload plus split nicRxDelta and nicTxDelta bytes
// since the previous call for 3-layer traffic reconciliation and per-direction billing modes.
func (c *Collector) SampleHardwareDetailed(nodeID uint, agentVersion string) (payload protocol.TelemetryPushPayload, nicRxDelta int64, nicTxDelta int64) {
	now := time.Now()
	idle, total, cpuOK := readProcCPU()
	memUsed, memTotal, swapUsed, swapTotal := readProcMemAndSwap()
	diskUsed, diskTotal := readRootDisk()
	l1, l5, l15, procs := readProcLoadAndProcs()
	uptimeSec := readProcUptime()
	tcpConns, udpConns := readProcSockStat()
	curDisk, diskOK := readProcDiskStats()

	c.mu.Lock()
	nicFilter := append([]string(nil), c.nicFilter...)
	filterVer := c.filterVersion
	if c.specLoadedAt.IsZero() || now.Sub(c.specLoadedAt) > 10*time.Minute {
		c.spec = readStaticSpecs()
		c.specLoadedAt = now
	}
	spec := c.spec
	c.mu.Unlock()

	netIn, netOut, netOK := readProcNetDev(nicFilter)

	c.mu.Lock()
	var cpuPct float64
	var upBps, downBps int64
	var diskReadBps, diskWriteBps int64
	var diskReadIOPS, diskWriteIOPS, diskUtilPct float64

	if c.hasPrev {
		elapsed := now.Sub(c.prevSampleAt).Seconds()
		if elapsed <= 0 {
			elapsed = 1
		}
		if cpuOK && c.hasPrevCPU && total > c.prevCPUTotal && idle >= c.prevCPUIdle {
			dTotal := total - c.prevCPUTotal
			dIdle := idle - c.prevCPUIdle
			if dIdle <= dTotal {
				cpuPct = float64(dTotal-dIdle) / float64(dTotal) * 100.0
			}
		}
		if netOK && c.hasPrevNet && filterVer == c.filterVersion {
			var dIn, dOut uint64
			if netIn >= c.prevNetIn {
				dIn = netIn - c.prevNetIn
			}
			if netOut >= c.prevNetOut {
				dOut = netOut - c.prevNetOut
			}
			downBps = int64(float64(dIn) / elapsed)
			upBps = int64(float64(dOut) / elapsed)
			nicRxDelta = int64(dIn)
			nicTxDelta = int64(dOut)
		}

		if diskOK && c.hasPrevDisk {
			if curDisk.sectorsRead >= c.prevDisk.sectorsRead {
				diskReadBps = int64(float64((curDisk.sectorsRead-c.prevDisk.sectorsRead)*512) / elapsed)
			}
			if curDisk.sectorsWritten >= c.prevDisk.sectorsWritten {
				diskWriteBps = int64(float64((curDisk.sectorsWritten-c.prevDisk.sectorsWritten)*512) / elapsed)
			}
			if curDisk.readsCompleted >= c.prevDisk.readsCompleted {
				diskReadIOPS = math.Round(float64(curDisk.readsCompleted-c.prevDisk.readsCompleted)/elapsed*10) / 10
			}
			if curDisk.writesCompleted >= c.prevDisk.writesCompleted {
				diskWriteIOPS = math.Round(float64(curDisk.writesCompleted-c.prevDisk.writesCompleted)/elapsed*10) / 10
			}
			if curDisk.ioTimeMs >= c.prevDisk.ioTimeMs {
				util := float64(curDisk.ioTimeMs-c.prevDisk.ioTimeMs) / (elapsed * 1000.0) * 100.0
				if util > 100 {
					util = 100
				}
				diskUtilPct = math.Round(util*10) / 10
			}
		}
	}
	if cpuOK {
		c.prevCPUIdle = idle
		c.prevCPUTotal = total
		c.hasPrevCPU = true
	}
	if netOK && filterVer == c.filterVersion {
		c.prevNetIn = netIn
		c.prevNetOut = netOut
		c.hasPrevNet = true
	} else if !netOK && c.hasPrevNet {
		// Preserve last known cumulative NIC totals on transient read error.
		netIn = c.prevNetIn
		netOut = c.prevNetOut
	}
	if diskOK {
		c.prevDisk = curDisk
		c.hasPrevDisk = true
	}
	c.prevSampleAt = now
	c.hasPrev = true

	// Optional GPU telemetry (cached 10s, zero overhead when nvidia-smi absent).
	if !c.gpuCheckedOnce {
		c.gpuCheckedOnce = true
		_, err := exec.LookPath("nvidia-smi")
		c.hasNvidiaSMI = err == nil
	}
	needGPU := c.hasNvidiaSMI && (c.gpuCache.LastSample.IsZero() || now.Sub(c.gpuCache.LastSample) >= 10*time.Second)
	gpu := c.gpuCache
	c.mu.Unlock()

	if needGPU {
		if fresh, ok := sampleNvidiaGPU(); ok {
			fresh.LastSample = now
			c.mu.Lock()
			c.gpuCache = fresh
			c.mu.Unlock()
			gpu = fresh
		} else {
			// Still bump LastSample on failure so broken/sandboxed nvidia-smi isn't forked every 2s.
			c.mu.Lock()
			c.gpuCache.LastSample = now
			c.mu.Unlock()
		}
	}

	return protocol.TelemetryPushPayload{
		NodeID:         nodeID,
		CPUPercent:     cpuPct,
		CPUCores:       runtime.NumCPU(),
		MemUsed:        memUsed,
		MemTotal:       memTotal,
		SwapUsed:       swapUsed,
		SwapTotal:      swapTotal,
		DiskUsed:       diskUsed,
		DiskTotal:      diskTotal,
		DiskReadBps:    diskReadBps,
		DiskWriteBps:   diskWriteBps,
		DiskReadIOPS:   diskReadIOPS,
		DiskWriteIOPS:  diskWriteIOPS,
		DiskUtilPct:    diskUtilPct,
		Load1:          l1,
		Load5:          l5,
		Load15:         l15,
		UptimeSec:      uptimeSec,
		NetUpBps:       upBps,
		NetDownBps:     downBps,
		NetOutTotal:    netOut,
		NetInTotal:     netIn,
		TCPConns:       tcpConns,
		UDPConns:       udpConns,
		Processes:      procs,
		OS:             spec.OS,
		Arch:           spec.Arch,
		Kernel:         spec.Kernel,
		CPUModel:       spec.CPUModel,
		Virtualization: spec.Virtualization,
		GPUName:        gpu.Name,
		GPUUtilPct:     gpu.UtilPct,
		GPUMemUsed:     gpu.MemUsed,
		GPUMemTotal:    gpu.MemTotal,
		GPUTempC:       gpu.TempC,
		AgentVersion:   agentVersion,
	}, nicRxDelta, nicTxDelta
}

// ProbeCarriers concurrently executes TCPing or ICMP Ping probes for all configured targets
// and returns RTT ms (-1 on timeout) and loss rate.
func ProbeCarriers(ctx context.Context, targets []protocol.ProbeTargetSpec, timeout time.Duration) []protocol.CarrierSample {
	if len(targets) == 0 {
		return nil
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	samples := make([]protocol.CarrierSample, len(targets))
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Add(1)
		go func(idx int, t protocol.ProbeTargetSpec) {
			defer wg.Done()
			var rtt float64
			var ok bool
			if strings.EqualFold(strings.TrimSpace(t.ProbeType), "icmp") {
				rtt, ok = probeICMP(ctx, t.HostPort, timeout)
			} else {
				rtt, ok = probeTCP(ctx, t.HostPort, timeout)
			}
			if !ok {
				samples[idx] = protocol.CarrierSample{
					TargetID: t.TargetID,
					Name:     t.Name,
					RTTMs:    -1,
					LossRate: 100.0,
				}
				return
			}
			samples[idx] = protocol.CarrierSample{
				TargetID: t.TargetID,
				Name:     t.Name,
				RTTMs:    math.Round(rtt*100) / 100,
				LossRate: 0.0,
			}
		}(i, tgt)
	}
	wg.Wait()
	return samples
}

func probeTCP(ctx context.Context, hostPort string, timeout time.Duration) (float64, bool) {
	addr := strings.TrimSpace(hostPort)
	if addr == "" {
		return -1, false
	}
	hasPort := true
	if _, _, err := net.SplitHostPort(addr); err != nil {
		hasPort = false
		addr = net.JoinHostPort(strings.Trim(addr, "[]"), "443")
	}
	d := &net.Dialer{Timeout: timeout}
	start := time.Now()
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil && !hasPort {
		// Fallback to port 80 if bare host only listens on HTTP.
		addr80 := net.JoinHostPort(strings.Trim(strings.TrimSpace(hostPort), "[]"), "80")
		start = time.Now()
		conn, err = d.DialContext(ctx, "tcp", addr80)
	}
	if err != nil {
		return -1, false
	}
	rtt := float64(time.Since(start).Microseconds()) / 1000.0
	if rtt < 0 {
		rtt = 0.01
	}
	_ = conn.Close()
	return rtt, true
}

var pingTimeRe = regexp.MustCompile(`time[=<]\s*([0-9]+(?:\.[0-9]+)?)\s*ms`)

func probeICMP(ctx context.Context, hostOrHostPort string, timeout time.Duration) (float64, bool) {
	host := extractHost(hostOrHostPort)
	if host == "" {
		return -1, false
	}
	// 1. Attempt fast zero-fork IPv4 ICMP Echo via raw socket.
	if !strings.Contains(host, ":") {
		if rtt, ok := probeICMPSocket(ctx, host, timeout); ok {
			return rtt, true
		}
	}
	// 2. Fallback to system ping binary (handles containers without raw/unpriv ICMP caps and IPv6).
	sec := int(math.Ceil(timeout.Seconds()))
	if sec < 1 {
		sec = 1
	}
	cctx, cancel := context.WithTimeout(ctx, timeout+500*time.Millisecond)
	defer cancel()
	isIPv6 := strings.Contains(host, ":")
	args := []string{"-c", "1", "-W", strconv.Itoa(sec), "-n"}
	if isIPv6 {
		args = append(args, "-6")
	}
	args = append(args, "--", host)
	out, err := exec.CommandContext(cctx, "ping", args...).CombinedOutput()
	if err != nil {
		// BusyBox ping (Alpine Linux) does not support `-n` or `--` (and may use `ping6` for IPv6).
		bin := "ping"
		bbArgs := []string{"-c", "1", "-W", strconv.Itoa(sec), host}
		if isIPv6 {
			if _, p6Err := exec.LookPath("ping6"); p6Err == nil {
				bin = "ping6"
			} else {
				bbArgs = []string{"-6", "-c", "1", "-W", strconv.Itoa(sec), host}
			}
		}
		out, err = exec.CommandContext(cctx, bin, bbArgs...).CombinedOutput()
		if err != nil {
			return -1, false
		}
	}
	if m := pingTimeRe.FindSubmatch(out); len(m) == 2 {
		if v, perr := strconv.ParseFloat(string(m[1]), 64); perr == nil && v >= 0 {
			return v, true
		}
	}
	return -1, false
}

func extractHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(s, "[]")
}

func probeICMPSocket(ctx context.Context, host string, timeout time.Duration) (float64, bool) {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil || len(ips) == 0 {
		return -1, false
	}
	dstIP := ips[0].To4()
	if dstIP == nil {
		return -1, false
	}

	conn, err := net.ListenPacket("ip4:icmp", "0.0.0.0")
	if err != nil {
		return -1, false
	}
	defer func() { _ = conn.Close() }()
	dst := &net.IPAddr{IP: dstIP}

	id := uint16(os.Getpid() & 0xffff)
	seq := uint16(icmpSeqCounter.Add(1) & 0xffff)
	pkt := make([]byte, 16)
	pkt[0] = 8 // Echo Request
	pkt[1] = 0 // Code
	binary.BigEndian.PutUint16(pkt[4:6], id)
	binary.BigEndian.PutUint16(pkt[6:8], seq)
	copy(pkt[8:], "wui-ping")
	cs := icmpChecksum(pkt)
	binary.BigEndian.PutUint16(pkt[2:4], cs)

	deadline := time.Now().Add(timeout)
	_ = conn.SetDeadline(deadline)
	start := time.Now()
	if _, err := conn.WriteTo(pkt, dst); err != nil {
		return -1, false
	}

	buf := make([]byte, 512)
	for time.Now().Before(deadline) {
		n, peer, err := conn.ReadFrom(buf)
		if err != nil {
			return -1, false
		}
		if n < 8 {
			continue
		}
		if ipAddr, ok := peer.(*net.IPAddr); ok && !ipAddr.IP.Equal(dstIP) {
			continue
		}
		if buf[0] == 0 && buf[1] == 0 { // Echo Reply
			rid := binary.BigEndian.Uint16(buf[4:6])
			rseq := binary.BigEndian.Uint16(buf[6:8])
			if rid == id && rseq == seq {
				rtt := float64(time.Since(start).Microseconds()) / 1000.0
				if rtt < 0 {
					rtt = 0.01
				}
				return rtt, true
			}
		}
	}
	return -1, false
}

func icmpChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i : i+2]))
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum > 0xffff {
		sum = (sum >> 16) + (sum & 0xffff)
	}
	return ^uint16(sum)
}

func readStaticSpecs() staticSystemSpec {
	return staticSystemSpec{
		OS:             readOSRelease(),
		Arch:           runtime.GOARCH,
		Kernel:         readKernelRelease(),
		CPUModel:       readCPUModel(),
		Virtualization: detectVirtualization(),
	}
}

func readOSRelease() string {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	var pretty, name string
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			pretty = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"'`)
		} else if strings.HasPrefix(line, "NAME=") {
			name = strings.Trim(strings.TrimPrefix(line, "NAME="), `"'`)
		}
	}
	if pretty != "" {
		return pretty
	}
	if name != "" {
		return name
	}
	return runtime.GOOS
}

func readKernelRelease() string {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readCPUModel() string {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	var fallback string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(strings.ToLower(line[:idx]))
		val := strings.Join(strings.Fields(strings.TrimSpace(line[idx+1:])), " ")
		if val == "" {
			continue
		}
		if key == "model name" {
			return val
		}
		if fallback == "" && (key == "hardware" || key == "processor") {
			// Skip bare numeric processor indices (e.g. "processor : 0")
			if _, numErr := strconv.Atoi(val); numErr != nil {
				fallback = val
			}
		}
	}
	return fallback
}

func detectVirtualization() string {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "Docker"
	}
	if b, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		s := strings.ToLower(string(b))
		if strings.Contains(s, "docker") || strings.Contains(s, "containerd") {
			return "Docker"
		}
		if strings.Contains(s, "lxc") {
			return "LXC"
		}
	}
	if _, err := os.Stat("/proc/user_beancounters"); err == nil {
		return "OpenVZ"
	}
	for _, p := range []string{"/sys/class/dmi/id/product_name", "/sys/class/dmi/id/sys_vendor", "/sys/hypervisor/type"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		s := strings.ToLower(strings.TrimSpace(string(b)))
		switch {
		case strings.Contains(s, "kvm"), strings.Contains(s, "qemu"):
			return "KVM"
		case strings.Contains(s, "vmware"):
			return "VMware"
		case strings.Contains(s, "xen"):
			return "Xen"
		case strings.Contains(s, "microsoft") || strings.Contains(s, "hyper-v"):
			return "Hyper-V"
		case strings.Contains(s, "virtualbox"):
			return "VirtualBox"
		case strings.Contains(s, "bhyve"):
			return "Bhyve"
		case strings.Contains(s, "google"):
			return "GCE"
		case strings.Contains(s, "amazon"), strings.Contains(s, "ec2"):
			return "AWS"
		}
	}
	return "Bare Metal"
}

func readProcCPU() (idle uint64, total uint64, ok bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return 0, 0, false
	}
	fields := strings.Fields(sc.Text())
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	for i := 1; i < len(fields); i++ {
		v, err := strconv.ParseUint(fields[i], 10, 64)
		if err != nil {
			continue
		}
		total += v
		if i == 4 || i == 5 { // idle + iowait
			idle += v
		}
	}
	return idle, total, total > 0
}

func readProcMemAndSwap() (used, total, swapUsed, swapTotal uint64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, 0, 0
	}
	defer func() { _ = f.Close() }()
	var memTotal, memAvail, memFree, buffers, cached, swTotal, swFree uint64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		val, _ := strconv.ParseUint(fields[1], 10, 64)
		bytesVal := val * 1024
		switch fields[0] {
		case "MemTotal:":
			memTotal = bytesVal
		case "MemAvailable:":
			memAvail = bytesVal
		case "MemFree:":
			memFree = bytesVal
		case "Buffers:":
			buffers = bytesVal
		case "Cached:":
			cached = bytesVal
		case "SwapTotal:":
			swTotal = bytesVal
		case "SwapFree:":
			swFree = bytesVal
		}
	}
	if memTotal > 0 {
		avail := memAvail
		if avail == 0 {
			avail = memFree + buffers + cached
		}
		if avail > memTotal {
			avail = memTotal
		}
		used = memTotal - avail
		total = memTotal
	}
	if swTotal > 0 {
		if swFree > swTotal {
			swFree = swTotal
		}
		swapUsed = swTotal - swFree
		swapTotal = swTotal
	}
	return used, total, swapUsed, swapTotal
}

func readRootDisk() (used, total uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		return 0, 0
	}
	bsize := uint64(st.Bsize)
	total = st.Blocks * bsize
	free := st.Bfree * bsize
	if free > total {
		free = total
	}
	return total - free, total
}

var wholeDiskRe = regexp.MustCompile(`^(?:sd[a-z]+|vd[a-z]+|xvd[a-z]+|hd[a-z]+|nvme\d+n\d+|mmcblk\d+)$`)

func readProcDiskStats() (diskCounters, bool) {
	f, err := os.Open("/proc/diskstats")
	if err != nil {
		return diskCounters{}, false
	}
	defer func() { _ = f.Close() }()
	var out diskCounters
	matched := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 14 {
			continue
		}
		name := fields[2]
		if !wholeDiskRe.MatchString(name) {
			continue
		}
		reads, _ := strconv.ParseUint(fields[3], 10, 64)
		secRead, _ := strconv.ParseUint(fields[5], 10, 64)
		writes, _ := strconv.ParseUint(fields[7], 10, 64)
		secWritten, _ := strconv.ParseUint(fields[9], 10, 64)
		ioMs, _ := strconv.ParseUint(fields[12], 10, 64)
		out.readsCompleted += reads
		out.sectorsRead += secRead
		out.writesCompleted += writes
		out.sectorsWritten += secWritten
		out.ioTimeMs += ioMs
		matched = true
	}
	return out, matched
}

func readProcLoadAndProcs() (l1, l5, l15 float64, procs int) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, 0, 0, 0
	}
	fields := strings.Fields(string(b))
	if len(fields) >= 3 {
		l1, _ = strconv.ParseFloat(fields[0], 64)
		l5, _ = strconv.ParseFloat(fields[1], 64)
		l15, _ = strconv.ParseFloat(fields[2], 64)
	}
	if len(fields) >= 4 {
		if idx := strings.IndexByte(fields[3], '/'); idx >= 0 && idx+1 < len(fields[3]) {
			procs, _ = strconv.Atoi(fields[3][idx+1:])
		}
	}
	return l1, l5, l15, procs
}

func readProcSockStat() (tcpConns, udpConns int) {
	parseFile := func(path string) {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 3 {
				continue
			}
			switch fields[0] {
			case "TCP:", "TCP6:":
				for i := 1; i+1 < len(fields); i += 2 {
					if fields[i] == "inuse" {
						v, _ := strconv.Atoi(fields[i+1])
						tcpConns += v
					}
				}
			case "UDP:", "UDP6:":
				for i := 1; i+1 < len(fields); i += 2 {
					if fields[i] == "inuse" {
						v, _ := strconv.Atoi(fields[i+1])
						udpConns += v
					}
				}
			}
		}
	}
	parseFile("/proc/net/sockstat")
	parseFile("/proc/net/sockstat6")
	return tcpConns, udpConns
}

func readProcUptime() uint64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return uint64(v)
}

func isExcludedVirtualNIC(iface string) bool {
	if iface == "lo" {
		return true
	}
	for _, p := range []string{
		"docker", "veth", "br-", "virbr", "tun", "tap", "wg",
		"warp", "tailscale", "zt", "cni", "flannel", "cali", "podman", "bond",
	} {
		if strings.HasPrefix(iface, p) {
			return true
		}
	}
	return false
}

func readProcNetDev(nicFilter []string) (rxBytes, txBytes uint64, ok bool) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = f.Close() }()
	filterSet := make(map[string]struct{}, len(nicFilter))
	for _, n := range nicFilter {
		filterSet[n] = struct{}{}
	}
	parsed := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		iface := strings.TrimSpace(line[:idx])
		if len(filterSet) > 0 {
			if _, ok := filterSet[iface]; !ok {
				continue
			}
		} else if isExcludedVirtualNIC(iface) {
			continue
		}
		fields := strings.Fields(line[idx+1:])
		if len(fields) < 10 {
			continue
		}
		rx, _ := strconv.ParseUint(fields[0], 10, 64)
		tx, _ := strconv.ParseUint(fields[8], 10, 64)
		rxBytes += rx
		txBytes += tx
		parsed = true
	}
	return rxBytes, txBytes, parsed
}

func sampleNvidiaGPU() (gpuSnapshot, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nvidia-smi",
		"--query-gpu=name,utilization.gpu,memory.used,memory.total,temperature.gpu",
		"--format=csv,noheader,nounits",
	)
	out, err := cmd.Output()
	if err != nil {
		return gpuSnapshot{}, false
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return gpuSnapshot{}, false
	}
	parts := strings.Split(lines[0], ",")
	if len(parts) < 5 {
		return gpuSnapshot{}, false
	}
	util, _ := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	memUsedMiB, _ := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
	memTotalMiB, _ := strconv.ParseFloat(strings.TrimSpace(parts[3]), 64)
	tempC, _ := strconv.ParseFloat(strings.TrimSpace(parts[4]), 64)
	return gpuSnapshot{
		Name:     strings.TrimSpace(parts[0]),
		UtilPct:  math.Round(util*10) / 10,
		MemUsed:  uint64(memUsedMiB * 1024 * 1024),
		MemTotal: uint64(memTotalMiB * 1024 * 1024),
		TempC:    math.Round(tempC*10) / 10,
	}, true
}
