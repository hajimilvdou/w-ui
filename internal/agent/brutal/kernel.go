package brutal

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"w-ui/pkg/protocol"
)

const (
	brutalRepoURL    = "https://github.com/HyNetworks/tcp-brutal.git"
	brutalTarballURL = "https://github.com/HyNetworks/tcp-brutal/archive/refs/heads/master.tar.gz"
	skylineBootstrap = "https://raw.githubusercontent.com/CYBERVERSE-Research/skyline-speeder/main/scripts/bootstrap.sh"
	profileMetaPath  = "/etc/w-ui/brutal_profile.json"
	modulesLoadPath  = "/etc/modules-load.d/brutal.conf"
	maxTaskLogLines  = 250
)

type profileMeta struct {
	Profile     string `json:"profile"` // standard | extreme
	MinAckPct   int    `json:"min_ack_pct"`
	InstalledAt string `json:"installed_at"`
}

// Manager coordinates the TCP Brutal v2 / Skyline Speeder kernel lifecycle, custom external
// transparent port wrappers, and the shared Controller used by Xray & AnyTLS inbounds.
type Manager struct {
	dataDir         string
	controller      *Controller
	customPorts     *CustomPortManager
	suggestedRateFn func() (int, string)

	taskMu sync.Mutex
	task   InstallTaskState
}

// NewManager creates a unified Agent TCP acceleration manager.
func NewManager(dataDir string) *Manager {
	ctrl := NewController()
	return &Manager{
		dataDir:     dataDir,
		controller:  ctrl,
		customPorts: NewCustomPortManager(ctrl),
		task:        InstallTaskState{Status: "idle"},
	}
}

// Controller exposes the shared multi-user TCP Brutal/Skyline runtime controller.
func (m *Manager) Controller() *Controller {
	return m.controller
}

// SetSuggestedRateProvider hooks TCPFit's measured bandwidth into Brutal host detection.
func (m *Manager) SetSuggestedRateProvider(fn func() (int, string)) {
	m.suggestedRateFn = fn
}

// ApplyConfig hot-updates the controller policy and reconciles external custom transparent ports.
func (m *Manager) ApplyConfig(ctx context.Context, cfg *protocol.NodeBrutalConfig) error {
	m.controller.UpdateConfig(cfg)
	// --- 端口规则与控制器使用同一份规范化结果 ---
	normalized := m.controller.Config()
	return m.customPorts.Sync(ctx, &normalized)
}

// ActiveCustomPorts 返回已启动的自定义监听，与控制器中待重试的目标配置分开。
func (m *Manager) ActiveCustomPorts() map[string]protocol.CustomBrutalPort {
	ports := m.customPorts
	ports.mu.Lock()
	defer ports.mu.Unlock()
	return maps.Clone(ports.specs)
}

// WithInboundPorts 在内核重启期间串行处理端口移交，失败时只补回暂停的旧规则。
func (m *Manager) WithInboundPorts(ctx context.Context, inbounds []protocol.InboundRuntimeSpec, restart func() error) error {
	ports := m.customPorts
	ports.mu.Lock()
	defer ports.mu.Unlock()
	return withPortHandoff(ctx, inbounds, ports.specs, ports.removeLocked, restart, func(paused map[string]protocol.CustomBrutalPort) error {
		return ports.upsertLocked(ctx, paused)
	})
}

// Stop shuts down custom port wrappers and the controller ticker.
func (m *Manager) Stop() {
	m.customPorts.Stop()
	m.controller.Stop()
}

// TaskStatus returns a snapshot of the active or most recent kernel install/uninstall task.
func (m *Manager) TaskStatus() InstallTaskState {
	m.taskMu.Lock()
	defer m.taskMu.Unlock()
	cp := m.task
	cp.Logs = append([]string(nil), m.task.Logs...)
	return cp
}

// Detect inspects the host kernel, virtualization, qdisc, TCP Brutal v2 module, Skyline Speeder,
// TCPFit suggested bandwidth, and live runtime telemetry.
func (m *Manager) Detect() HostStatus {
	cfg := m.controller.Config()
	st := HostStatus{
		OS:       detectOSPretty(),
		Arch:     runtime.GOARCH,
		IsRoot:   os.Geteuid() == 0,
		Config:   &cfg,
		Runtime:  m.controller.Snapshot(),
		VirtType: detectVirtType(),
		HasBTF:   fileExists("/sys/kernel/btf/vmlinux"),
	}
	st.KernelVersion, st.KernelMajor, st.KernelMinor = detectKernelVersion()
	st.IsContainer = isContainerVirt(st.VirtType)
	st.HasHeaders = st.KernelVersion != "" && dirExists(filepath.Join("/lib/modules", st.KernelVersion, "build"))
	st.DefaultCC = strings.TrimSpace(readTextFile("/proc/sys/net/ipv4/tcp_congestion_control"))
	st.AvailableCC = strings.Fields(readTextFile("/proc/sys/net/ipv4/tcp_available_congestion_control"))
	st.ActiveQdisc = detectDefaultQdisc()
	st.QdiscIsFQ = strings.Contains(st.ActiveQdisc, "fq") && !strings.Contains(st.ActiveQdisc, "fq_codel")

	// Evaluate TCP Brutal v2 support (Linux >= 5.10 + KVM/bare-metal).
	if runtime.GOOS != "linux" {
		st.BrutalUnsupportedReason = "仅 Linux 服务器支持 TCP Brutal 内核模块"
	} else if st.IsContainer {
		st.BrutalUnsupportedReason = fmt.Sprintf("当前为容器虚拟化 (%s)，无法加载自定义内核模块（需 KVM / 独立服务器）", st.VirtType)
	} else if st.KernelMajor < 5 || (st.KernelMajor == 5 && st.KernelMinor < 10) {
		st.BrutalUnsupportedReason = fmt.Sprintf("当前内核 %s 低于 TCP Brutal v2 最低要求 5.10，请升级内核（如 Ubuntu HWE 5.15+ 或 Debian 12/13）", st.KernelVersion)
	} else {
		st.BrutalSupported = true
	}

	// Probe live Brutal module via loopback getsockopt(TCP_BRUTAL_VERSION).
	verStr, loaded, isV2 := ProbeBrutalModuleVersion()
	st.BrutalLoaded = loaded || sliceContains(st.AvailableCC, "brutal")
	st.BrutalV2 = isV2
	st.BrutalVersion = verStr
	if meta := readProfileMeta(); meta != nil {
		st.BrutalProfile = meta.Profile
		st.BrutalMinAckPct = meta.MinAckPct
	} else if st.BrutalLoaded {
		st.BrutalProfile = "standard"
		st.BrutalMinAckPct = 80
	}

	// Evaluate Skyline Speeder eBPF support (Linux >= 6.12 + BTF + KVM/bare-metal).
	if runtime.GOOS != "linux" {
		st.SkylineUnsupportedReason = "仅 Linux 服务器支持 Skyline Speeder eBPF"
	} else if st.IsContainer {
		st.SkylineUnsupportedReason = fmt.Sprintf("容器环境 (%s) 不支持加载 eBPF struct_ops 拥塞控制", st.VirtType)
	} else if st.KernelMajor < 6 || (st.KernelMajor == 6 && st.KernelMinor < 12) {
		st.SkylineUnsupportedReason = fmt.Sprintf("当前内核 %s 低于 6.12 最低要求；升级至 Linux ≥ 6.12（如 Debian 13 / XanMod 6.12+）即可自动解锁", st.KernelVersion)
	} else if !st.HasBTF {
		st.SkylineUnsupportedReason = "内核未开启 BTF (/sys/kernel/btf/vmlinux 不存在)，无法挂载 Skyline eBPF"
	} else {
		st.SkylineSupported = true
	}

	// Detect Skyline installed / active status.
	_, ssctlErr := exec.LookPath("ssctl")
	st.SkylineInstalled = ssctlErr == nil || fileExists("/usr/local/bin/ssctl") || fileExists("/usr/bin/ssctl")
	st.SkylineActive = sliceContains(st.AvailableCC, "skyline_cc")
	if st.SkylineInstalled {
		out := runQuickCmd("ssctl", "status")
		if strings.Contains(out, "ACCELERATING") {
			st.SkylineActive = true
		}
		if strings.Contains(strings.ToLower(out), "redundancy") && strings.Contains(strings.ToLower(out), "off") {
			st.SkylineRedundancy = false
		} else {
			st.SkylineRedundancy = true
		}
	}
	st.SkylinePreset = cfg.SkylinePreset

	// Surface TCPFit suggested bandwidth when available.
	if m.suggestedRateFn != nil {
		if mbps, src := m.suggestedRateFn(); mbps > 0 {
			st.SuggestedRateMbps = mbps
			st.SuggestedRateSource = src
		}
	}

	taskSnap := m.TaskStatus()
	if taskSnap.Status != "" && taskSnap.Status != "idle" {
		st.ActiveTask = &taskSnap
	}
	return st
}

// StartBrutalInstall launches an asynchronous DKMS build & load task for HyNetworks/tcp-brutal v2.
// profile: "standard" (official MIN_ACK_RATE_PERCENT=80, max 1.25x) or "extreme" (MIN_ACK_RATE_PERCENT=55, max 1.82x).
func (m *Manager) StartBrutalInstall(profile string) (InstallTaskState, error) {
	if strings.ToLower(strings.TrimSpace(profile)) == "extreme" {
		profile = "extreme"
	} else {
		profile = "standard"
	}
	if err := m.beginTask("brutal", "install", profile, "正在预检内核与编译环境..."); err != nil {
		return m.TaskStatus(), err
	}
	go m.runBrutalInstall(profile)
	return m.TaskStatus(), nil
}

// StartBrutalUninstall launches an asynchronous removal task for tcp-brutal.
func (m *Manager) StartBrutalUninstall() (InstallTaskState, error) {
	if err := m.beginTask("brutal", "uninstall", "", "正在卸载 TCP Brutal 内核模块..."); err != nil {
		return m.TaskStatus(), err
	}
	go m.runBrutalUninstall()
	return m.TaskStatus(), nil
}

// StartSkylineInstall launches an asynchronous install task for CYBERVERSE-Research/skyline-speeder.
func (m *Manager) StartSkylineInstall(preset string, redundancy bool) (InstallTaskState, error) {
	preset = normalizeSkylinePreset(preset)
	if err := m.beginTask("skyline", "install", preset, "正在预检 Linux ≥ 6.12 + BTF 环境..."); err != nil {
		return m.TaskStatus(), err
	}
	go m.runSkylineInstall(preset, redundancy)
	return m.TaskStatus(), nil
}

// StartSkylineUninstall launches an asynchronous uninstall task for skyline-speeder.
func (m *Manager) StartSkylineUninstall() (InstallTaskState, error) {
	if err := m.beginTask("skyline", "uninstall", "", "正在卸载 Skyline Speeder 并恢复原拥塞控制..."); err != nil {
		return m.TaskStatus(), err
	}
	go m.runSkylineUninstall()
	return m.TaskStatus(), nil
}

// ConfigureSkyline applies live ssctl runtime settings (preset, redundancy, enable/drain).
func (m *Manager) ConfigureSkyline(ctx context.Context, action, preset string, redundancy *bool, maxPacingMbps int) (string, error) {
	if os.Geteuid() != 0 {
		return "", errors.New("需要 root 权限操作 Skyline Speeder")
	}
	ssctlPath, err := exec.LookPath("ssctl")
	if err != nil {
		return "", errors.New("未检测到 ssctl，请先安装 Skyline Speeder")
	}
	var logs []string
	run := func(args ...string) error {
		c := exec.CommandContext(ctx, ssctlPath, args...)
		out, err := c.CombinedOutput()
		line := strings.TrimSpace(string(out))
		if line != "" {
			logs = append(logs, line)
		}
		return err
	}

	switch strings.ToLower(strings.TrimSpace(action)) {
	case "drain":
		if err := run("drain"); err != nil {
			return strings.Join(logs, "\n"), fmt.Errorf("ssctl drain 失败: %w (%s)", err, strings.Join(logs, " "))
		}
	case "enable":
		if err := run("enable"); err != nil {
			return strings.Join(logs, "\n"), fmt.Errorf("ssctl enable 失败: %w (%s)", err, strings.Join(logs, " "))
		}
	}

	if redundancy != nil {
		flag := "--enable"
		if !*redundancy {
			flag = "--disable"
		}
		if err := run("set-redundancy", flag); err != nil {
			logs = append(logs, "set-redundancy 提示: "+err.Error())
		}
	}

	if preset != "" || maxPacingMbps > 0 {
		args := []string{"set-module-config"}
		switch normalizeSkylinePreset(preset) {
		case "aggressive":
			args = append(args, "--startup-gain", "4.0", "--guardrail-gain", "1.0", "--max-queue-delay-ms", "200")
		case "high_loss":
			args = append(args, "--startup-gain", "3.5", "--guardrail-gain", "0.9", "--max-queue-delay-ms", "150")
		default:
			args = append(args, "--startup-gain", "3.0", "--guardrail-gain", "0.8", "--max-queue-delay-ms", "70")
		}
		if maxPacingMbps > 0 {
			args = append(args, "--max-pacing-mbps", strconv.Itoa(maxPacingMbps))
		}
		if err := run(args...); err != nil {
			logs = append(logs, "set-module-config 提示: "+err.Error())
		}
	}

	m.controller.InvalidateCCCache()
	if len(logs) == 0 {
		return "Skyline Speeder 参数已应用", nil
	}
	return strings.Join(logs, "\n"), nil
}

func (m *Manager) beginTask(engine, op, profile, stage string) error {
	m.taskMu.Lock()
	defer m.taskMu.Unlock()
	if m.task.Status == "running" {
		return fmt.Errorf("已有正在执行的任务 (%s %s)，请稍候完成", m.task.Engine, m.task.Op)
	}
	m.task = InstallTaskState{
		TaskID:      fmt.Sprintf("%s-%s-%d", engine, op, time.Now().Unix()),
		Engine:      engine,
		Op:          op,
		Profile:     profile,
		Status:      "running",
		Stage:       stage,
		ProgressPct: 5,
		Logs:        []string{fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), stage)},
		StartedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	return nil
}

func (m *Manager) updateTask(pct int, stage, logLine string) {
	m.taskMu.Lock()
	defer m.taskMu.Unlock()
	if pct > 0 {
		m.task.ProgressPct = pct
	}
	if stage != "" {
		m.task.Stage = stage
	}
	if strings.TrimSpace(logLine) != "" {
		m.task.Logs = append(m.task.Logs, fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), strings.TrimSpace(logLine)))
		if len(m.task.Logs) > maxTaskLogLines {
			m.task.Logs = m.task.Logs[len(m.task.Logs)-maxTaskLogLines:]
		}
	}
}

func (m *Manager) finishTask(err error, doneStage string) {
	m.taskMu.Lock()
	defer m.taskMu.Unlock()
	m.task.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if err != nil {
		m.task.Status = "error"
		m.task.Error = err.Error()
		m.task.Stage = "执行失败：" + err.Error()
		m.task.Logs = append(m.task.Logs, fmt.Sprintf("[%s] ERROR: %s", time.Now().Format("15:04:05"), err.Error()))
	} else {
		m.task.Status = "done"
		m.task.ProgressPct = 100
		m.task.Stage = doneStage
		m.task.Logs = append(m.task.Logs, fmt.Sprintf("[%s] DONE: %s", time.Now().Format("15:04:05"), doneStage))
	}
	if len(m.task.Logs) > maxTaskLogLines {
		m.task.Logs = m.task.Logs[len(m.task.Logs)-maxTaskLogLines:]
	}
}

// buildShellEnv normalizes child shell env for systemd/OpenRC agent processes.
// When running as root, systemd services often leave HOME unset; installers like
// Skyline Speeder's Rust toolchain explicitly require HOME=/root owned by root.
func buildShellEnv(base []string, isRoot bool) []string {
	out := make([]string, 0, len(base)+7)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "DEBIAN_FRONTEND", "NEEDRESTART_SUSPEND", "NEEDRESTART_MODE", "SKYLINE_FEEDBACK":
			continue
		case "HOME", "USER", "LOGNAME":
			if isRoot {
				continue
			}
		}
		out = append(out, kv)
	}
	if isRoot {
		out = append(out,
			"HOME=/root",
			"USER=root",
			"LOGNAME=root",
		)
	}
	out = append(out,
		"DEBIAN_FRONTEND=noninteractive",
		"NEEDRESTART_SUSPEND=1",
		"NEEDRESTART_MODE=l",
		"SKYLINE_FEEDBACK=no",
	)
	return out
}

func (m *Manager) runLoggedShell(ctx context.Context, cmdStr string) error {
	isRoot := os.Geteuid() == 0
	if isRoot {
		_ = os.MkdirAll("/root", 0o700)
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", cmdStr)
	cmd.Env = buildShellEnv(os.Environ(), isRoot)
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return err
	}
	_ = pw.Close()

	var lastLines []string
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for sc.Scan() {
		raw := sc.Text()
		if idx := strings.LastIndexByte(raw, '\r'); idx >= 0 {
			raw = raw[idx+1:]
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		m.updateTask(0, "", line)
		lastLines = append(lastLines, line)
		if len(lastLines) > 6 {
			lastLines = lastLines[len(lastLines)-6:]
		}
	}
	_ = pr.Close()
	if err := cmd.Wait(); err != nil {
		tail := strings.Join(lastLines, " | ")
		if tail != "" {
			return fmt.Errorf("%w (%s)", err, tail)
		}
		return err
	}
	return nil
}

func (m *Manager) runBrutalInstall(profile string) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()

	st := m.Detect()
	if !st.IsRoot {
		m.finishTask(errors.New("w-ui-agent 需要 root 权限才能编译和加载内核模块"), "")
		return
	}
	if !st.BrutalSupported {
		m.finishTask(errors.New(st.BrutalUnsupportedReason), "")
		return
	}

	minAckPct := 80
	if profile == "extreme" {
		minAckPct = 55
	}

	// Step 1: Ensure fq qdisc (required by Brutal EDT pacing; never overrides system default CC).
	m.updateTask(12, "确保 FQ 队列调度生效（Brutal EDT 必需）...", "正在检查默认网卡 qdisc 与 default_qdisc=fq")
	_ = m.runLoggedShell(ctx, `
sysctl -w net.core.default_qdisc=fq >/dev/null 2>&1 || true
IFACE=$(ip route show default 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="dev"){print $(i+1); exit}}')
if [ -n "$IFACE" ]; then
  CUR_QDISC=$(tc qdisc show dev "$IFACE" 2>/dev/null | head -n1)
  if ! echo "$CUR_QDISC" | grep -qE 'qdisc (fq|htb) '; then
    tc qdisc replace dev "$IFACE" root fq >/dev/null 2>&1 || true
  fi
  echo "default_iface=$IFACE qdisc=$(tc qdisc show dev "$IFACE" 2>/dev/null | head -n1)"
fi
`)

	// Step 2: Install kernel headers + compiler toolchain if missing.
	m.updateTask(26, "检查并安装内核头文件与编译工具链...", fmt.Sprintf("目标内核: %s (headers=%v)", st.KernelVersion, st.HasHeaders))
	procVer := readTextFile("/proc/version")
	needClang := strings.Contains(strings.ToLower(procVer), "clang")
	gccMajor := detectKernelGCCMajor(procVer)
	installDepsCmd := buildDepsInstallScript(st.KernelVersion, needClang, gccMajor)
	if err := m.runLoggedShell(ctx, installDepsCmd); err != nil {
		m.finishTask(fmt.Errorf("安装内核头文件/编译依赖失败: %w", err), "")
		return
	}
	if !dirExists(filepath.Join("/lib/modules", st.KernelVersion, "build")) {
		m.finishTask(fmt.Errorf("未找到内核头文件目录 /lib/modules/%s/build，请确认当前内核版本在软件源中有对应 linux-headers/kernel-devel 包（若刚升级过内核请先重启）", st.KernelVersion), "")
		return
	}

	// Step 3: Fetch HyNetworks/tcp-brutal source into clean staging dir.
	m.updateTask(48, "下载 HyNetworks/tcp-brutal v2 源码...", "从 GitHub 获取最新 tcp-brutal v2 源码")
	workDir := filepath.Join(os.TempDir(), fmt.Sprintf("wui-tcp-brutal-%d", time.Now().UnixNano()))
	defer func() { _ = os.RemoveAll(workDir) }()
	fetchCmd := fmt.Sprintf(`
set -e
mkdir -p %q
if command -v git >/dev/null 2>&1 && git clone --depth=1 %q %q/src 2>&1; then
  echo "cloned tcp-brutal via git"
else
  echo "git clone fallback -> downloading tarball"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL %q -o %q/src.tar.gz
  else
    wget -qO %q/src.tar.gz %q
  fi
  mkdir -p %q/src
  tar -xzf %q/src.tar.gz --strip-components=1 -C %q/src
fi
`, workDir, brutalRepoURL, workDir, brutalTarballURL, workDir, workDir, brutalTarballURL, workDir, workDir, workDir)
	if err := m.runLoggedShell(ctx, fetchCmd); err != nil {
		m.finishTask(fmt.Errorf("拉取 tcp-brutal 源码失败: %w", err), "")
		return
	}
	srcDir := filepath.Join(workDir, "src")

	// Step 4: Optional Extreme High-Loss Compensation Patch (MIN_ACK_RATE_PERCENT 80 -> 55 => up to 1.82x).
	if profile == "extreme" {
		m.updateTask(60, "应用极限高丢包补偿补丁 (MIN_ACK_RATE_PERCENT=55)...", "将内核最低 ACK 补偿阈值从 80% 放宽至 55%（最高 1.82x 丢包补偿）")
		ccPath := filepath.Join(srcDir, "brutal_cc.c")
		rawCC, err := os.ReadFile(ccPath)
		if err != nil {
			m.finishTask(fmt.Errorf("读取 brutal_cc.c 失败: %w", err), "")
			return
		}
		re := regexp.MustCompile(`(?m)^#define\s+MIN_ACK_RATE_PERCENT\s+\d+`)
		if !re.Match(rawCC) {
			m.finishTask(errors.New("未在 brutal_cc.c 中找到 MIN_ACK_RATE_PERCENT 定义，已中止极限补丁"), "")
			return
		}
		patched := re.ReplaceAll(rawCC, []byte("#define MIN_ACK_RATE_PERCENT 55"))
		if err := os.WriteFile(ccPath, patched, 0o644); err != nil {
			m.finishTask(fmt.Errorf("写入 brutal_cc.c 补丁失败: %w", err), "")
			return
		}
		m.updateTask(62, "", "已将 MIN_ACK_RATE_PERCENT 从 80 修改为 55（极端丢包场景最高 1.82x 补偿发包）")
	}

	// Step 5: Build & install kernel module (DKMS preferred, direct install fallback) + brutalctl.
	// Includes automatic low-RAM temporary swapfile guard and -j1 throttling to prevent cc1 OOM on 512MB VPSes.
	m.updateTask(74, "编译并安装 brutal.ko 内核模块与 brutalctl...", "正在编译内核模块，约需 15~45 秒...")
	extraMakeFlags := ""
	if needClang {
		extraMakeFlags = "LLVM=1"
	} else if gccMajor != "" {
		if _, err := exec.LookPath("gcc-" + gccMajor); err == nil {
			extraMakeFlags = "CC=gcc-" + gccMajor
		}
	}
	buildCmd := fmt.Sprintf(`
set -e
TEMP_SWAP=""
cleanup_build_swap() {
  if [ -n "$TEMP_SWAP" ] && [ -f "$TEMP_SWAP" ]; then
    swapoff "$TEMP_SWAP" >/dev/null 2>&1 || true
    rm -f "$TEMP_SWAP" >/dev/null 2>&1 || true
  fi
}
trap cleanup_build_swap EXIT

# Guard low-RAM hosts (<900MB RAM+Swap) with a temporary 512MB swapfile during compilation to avoid OOM-kill.
MEM_KB=$(awk '/^MemTotal:/{print $2}' /proc/meminfo 2>/dev/null || echo 1048576)
SWAP_KB=$(awk '/^SwapTotal:/{print $2}' /proc/meminfo 2>/dev/null || echo 0)
TOTAL_MB=$(( (MEM_KB + SWAP_KB) / 1024 ))
MAKE_JOBS="-j$(nproc 2>/dev/null || echo 1)"
if [ $(( MEM_KB / 1024 )) -lt 1536 ]; then
  MAKE_JOBS="-j1"
fi
if [ "$TOTAL_MB" -lt 900 ]; then
  AVAIL_MB=$(df -m -P /tmp 2>/dev/null | tail -n1 | awk '{print $4}')
  if [ -n "$AVAIL_MB" ] && [ "$AVAIL_MB" -ge 1024 ]; then
    TEMP_SWAP="/tmp/.wui-brutal-build-swap-$$"
    echo "Low-RAM host detected (${TOTAL_MB}MB RAM+Swap); enabling temporary 512MB build swap..."
    if dd if=/dev/zero of="$TEMP_SWAP" bs=1M count=512 status=none 2>/dev/null && chmod 600 "$TEMP_SWAP" && mkswap "$TEMP_SWAP" >/dev/null 2>&1 && swapon "$TEMP_SWAP" >/dev/null 2>&1; then
      echo "Temporary build swap active"
    else
      rm -f "$TEMP_SWAP" >/dev/null 2>&1 || true
      TEMP_SWAP=""
    fi
  fi
fi

cd %q
# Unload existing brutal module if not held by active sockets (ignore busy; new install still lands on disk).
modprobe -r brutal >/dev/null 2>&1 || rmmod brutal >/dev/null 2>&1 || true

# Clean previous W-UI / official DKMS registrations if dkms is present.
if command -v dkms >/dev/null 2>&1; then
  for entry in $(dkms status 2>/dev/null | grep -i 'tcp-brutal' | awk -F'[:,/ ]+' '{print $1"/"$2}' | sort -u); do
    dkms remove "$entry" --all >/dev/null 2>&1 || true
  done
  rm -rf /usr/src/tcp-brutal-* >/dev/null 2>&1 || true
fi

VER=$(grep -E '^#define[[:space:]]+BRUTAL_VERSION_(MAJOR|MINOR|PATCH)[[:space:]]' brutal.h 2>/dev/null | awk '{print $3}' | paste -sd. -)
[ -z "$VER" ] && VER="2.0.1"
echo "Detected tcp-brutal version: $VER"

if command -v dkms >/dev/null 2>&1; then
  DEST="/usr/src/tcp-brutal-${VER}"
  mkdir -p "$DEST"
  cp -a . "$DEST"/
  if [ ! -f "$DEST/dkms.conf" ]; then
    cat > "$DEST/dkms.conf" <<DKMSEOF
PACKAGE_NAME="tcp-brutal"
PACKAGE_VERSION="${VER}"
BUILT_MODULE_NAME[0]="brutal"
DEST_MODULE_LOCATION[0]="/extra"
AUTOINSTALL="yes"
MAKE[0]="make ${MAKE_JOBS} %s KERNELDIR=\${kernel_source_dir}"
CLEAN="make clean"
DKMSEOF
  else
    sed -i "s/@PKGVER@/${VER}/g" "$DEST/dkms.conf" 2>/dev/null || true
  fi
  if dkms add -m tcp-brutal -v "$VER" && dkms build -m tcp-brutal -v "$VER" && dkms install -m tcp-brutal -v "$VER" --force; then
    echo "DKMS build & install succeeded"
  else
    echo "DKMS failed, falling back to direct kbuild make"
    make %s clean >/dev/null 2>&1 || true
    make ${MAKE_JOBS} %s
    mkdir -p "/lib/modules/$(uname -r)/extra"
    cp -f brutal.ko "/lib/modules/$(uname -r)/extra/brutal.ko"
    depmod -a
  fi
else
  make ${MAKE_JOBS} %s
  mkdir -p "/lib/modules/$(uname -r)/extra"
  cp -f brutal.ko "/lib/modules/$(uname -r)/extra/brutal.ko"
  depmod -a
fi

# Build & install brutalctl helper if tools/Makefile exists.
if [ -d tools ] && [ -f tools/Makefile ]; then
  if make -C tools; then
    install -m 0755 tools/brutalctl /usr/local/bin/brutalctl 2>/dev/null || cp -f tools/brutalctl /usr/local/bin/brutalctl && chmod 0755 /usr/local/bin/brutalctl
    echo "Installed /usr/local/bin/brutalctl"
  fi
fi

mkdir -p /etc/modules-load.d
echo "brutal" > %q
if [ -f /etc/modules ] && ! grep -qx "brutal" /etc/modules 2>/dev/null; then
  echo "brutal" >> /etc/modules
fi
modprobe brutal
`, srcDir, extraMakeFlags, extraMakeFlags, extraMakeFlags, extraMakeFlags, modulesLoadPath)

	if err := m.runLoggedShell(ctx, buildCmd); err != nil {
		m.cleanupBrutalOnFailure()
		m.finishTask(fmt.Errorf("编译/加载 brutal.ko 失败（已自动清理失败残留）: %w", err), "")
		return
	}

	// Step 6: Persist profile metadata & live-verify via loopback getsockopt(TCP_BRUTAL_VERSION).
	m.updateTask(92, "校验 TCP Brutal v2 内核 ABI 与分组支持...", "正在执行回环 socket 实测校验")
	_ = writeProfileMeta(profileMeta{
		Profile:     profile,
		MinAckPct:   minAckPct,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	})
	m.controller.InvalidateCCCache()

	verStr, loaded, isV2 := ProbeBrutalModuleVersion()
	if !loaded {
		m.finishTask(errors.New("模块编译完成但探测 TCP_CONGESTION=brutal 失败，请检查 dmesg 日志"), "")
		return
	}
	vTag := verStr
	if vTag == "" {
		vTag = "loaded"
	}
	profileLabel := "标准原版 (80% / 1.25x)"
	if profile == "extreme" {
		profileLabel = "极限抢占版 (55% / 1.82x)"
	}
	if !isV2 {
		m.updateTask(96, "", "警告：当前探测为 v1 模块（不支持 group_id），请检查是否残留旧模块")
	}
	m.finishTask(nil, fmt.Sprintf("TCP Brutal v%s 已就绪 · %s · group_id=%v", vTag, profileLabel, isV2))
}

func (m *Manager) runBrutalUninstall() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if os.Geteuid() != 0 {
		m.finishTask(errors.New("卸载内核模块需要 root 权限"), "")
		return
	}
	m.updateTask(35, "移除 brutal 模块与开机加载配置...", "执行 modprobe -r / dkms remove")
	cmd := fmt.Sprintf(`
modprobe -r brutal >/dev/null 2>&1 || rmmod brutal >/dev/null 2>&1 || true
if command -v dkms >/dev/null 2>&1; then
  for entry in $(dkms status 2>/dev/null | grep -i 'tcp-brutal' | awk -F'[:,/ ]+' '{print $1"/"$2}' | sort -u); do
    dkms remove "$entry" --all >/dev/null 2>&1 || true
  done
fi
rm -f %q %q "/lib/modules/$(uname -r)/extra/brutal.ko" /usr/local/bin/brutalctl
if [ -f /etc/modules ]; then
  sed -i '/^brutal$/d' /etc/modules 2>/dev/null || true
fi
depmod -a >/dev/null 2>&1 || true
echo "tcp-brutal removed"
`, modulesLoadPath, profileMetaPath)
	if err := m.runLoggedShell(ctx, cmd); err != nil {
		m.finishTask(fmt.Errorf("卸载失败: %w", err), "")
		return
	}
	m.controller.InvalidateCCCache()
	m.finishTask(nil, "TCP Brutal 内核模块已卸载，系统默认拥塞控制保持不变")
}

func (m *Manager) cleanupBrutalOnFailure() {
	cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cleanCancel()
	m.updateTask(0, "", "编译失败，正在清理未完成的 tcp-brutal DKMS 源码残留...")
	cleanCmd := `
if ! lsmod 2>/dev/null | grep -qw '^brutal'; then
  if command -v dkms >/dev/null 2>&1; then
    for entry in $(dkms status 2>/dev/null | grep -i 'tcp-brutal' | awk -F'[:,/ ]+' '{print $1"/"$2}' | sort -u); do
      dkms remove "$entry" --all >/dev/null 2>&1 || true
    done
  fi
  rm -rf /usr/src/tcp-brutal-* >/dev/null 2>&1 || true
fi
echo "tcp-brutal failed build cleanup done"
`
	_ = m.runLoggedShell(cleanCtx, cleanCmd)
}

func buildSkylineInstallScript(bootstrapURL string) string {
	return fmt.Sprintf(`
set -e
export HOME=/root
export USER=root
export LOGNAME=root
export SKYLINE_FEEDBACK=no

TEMP_SWAP=""
cleanup_skyline_swap() {
  if [ -n "$TEMP_SWAP" ] && [ -f "$TEMP_SWAP" ]; then
    swapoff "$TEMP_SWAP" >/dev/null 2>&1 || true
    rm -f "$TEMP_SWAP" >/dev/null 2>&1 || true
  fi
}
trap cleanup_skyline_swap EXIT

# Low-RAM / ARM64 source-build guard: Rust compilation can OOM small VPSes without swap / -j1 throttling.
ARCH_NOW=$(uname -m 2>/dev/null || echo x86_64)
MEM_KB=$(awk '/^MemTotal:/{print $2}' /proc/meminfo 2>/dev/null || echo 1048576)
SWAP_KB=$(awk '/^SwapTotal:/{print $2}' /proc/meminfo 2>/dev/null || echo 0)
TOTAL_MB=$(( (MEM_KB + SWAP_KB) / 1024 ))
if [ $(( MEM_KB / 1024 )) -lt 2048 ]; then
  export CARGO_BUILD_JOBS=1
fi
if [ "$ARCH_NOW" != "x86_64" ] && [ "$TOTAL_MB" -lt 2048 ]; then
  AVAIL_MB=$(df -m -P /var/tmp 2>/dev/null | tail -n1 | awk '{print $4}')
  if [ -n "$AVAIL_MB" ] && [ "$AVAIL_MB" -ge 1536 ]; then
    TEMP_SWAP="/var/tmp/.wui-skyline-build-swap-$$"
    echo "Low-RAM ARM host detected (${TOTAL_MB}MB RAM+Swap); enabling temporary 1024MB build swap..."
    if dd if=/dev/zero of="$TEMP_SWAP" bs=1M count=1024 status=none 2>/dev/null && chmod 600 "$TEMP_SWAP" && mkswap "$TEMP_SWAP" >/dev/null 2>&1 && swapon "$TEMP_SWAP" >/dev/null 2>&1; then
      echo "Temporary build swap active"
    else
      rm -f "$TEMP_SWAP" >/dev/null 2>&1 || true
      TEMP_SWAP=""
    fi
  fi
fi

# Ensure bpffs is mounted at /sys/fs/bpf (required by skyline-speederd on minimal cloud images & Alpine).
if ! grep -qE '[[:space:]]/sys/fs/bpf[[:space:]]+bpf[[:space:]]' /proc/mounts 2>/dev/null; then
  mkdir -p /sys/fs/bpf
  if mount -t bpf bpf /sys/fs/bpf 2>/dev/null; then
    echo "Mounted bpffs at /sys/fs/bpf"
    if [ -f /etc/fstab ] && ! grep -qE '[[:space:]]/sys/fs/bpf[[:space:]]' /etc/fstab 2>/dev/null; then
      echo "bpf /sys/fs/bpf bpf defaults 0 0" >> /etc/fstab
    fi
  fi
fi
if ! command -v curl >/dev/null 2>&1 || ! command -v bash >/dev/null 2>&1; then
  if command -v apt-get >/dev/null 2>&1; then apt-get update -qq && apt-get install -y -qq --no-install-recommends curl ca-certificates bash;
  elif command -v dnf >/dev/null 2>&1; then dnf install -y -q curl ca-certificates bash;
  elif command -v yum >/dev/null 2>&1; then yum install -y -q curl ca-certificates bash;
  elif command -v apk >/dev/null 2>&1; then apk add --no-cache curl ca-certificates bash; fi
fi
if command -v curl >/dev/null 2>&1; then
  curl -fsSL %q | HOME=/root SKYLINE_FEEDBACK=no bash
else
  wget -qO- %q | HOME=/root SKYLINE_FEEDBACK=no bash
fi
`, bootstrapURL, bootstrapURL)
}

func buildSkylineFailureCleanupScript() string {
	return `
export HOME=/root
export USER=root
export LOGNAME=root
export SKYLINE_FEEDBACK=no

INST=""
if [ -f /usr/local/src/skyline-speeder/install.sh ]; then
  INST="/usr/local/src/skyline-speeder/install.sh"
elif [ -f /usr/local/src/skyline-speeder/scripts/install.sh ]; then
  INST="/usr/local/src/skyline-speeder/scripts/install.sh"
fi
if [ -n "$INST" ]; then
  echo "Running Skyline official --uninstall to remove build packages & partial state..."
  bash "$INST" --uninstall || true
fi
for sw in /var/tmp/.wui-skyline-build-swap-*; do
  if [ -f "$sw" ]; then
    swapoff "$sw" >/dev/null 2>&1 || true
    rm -f "$sw" >/dev/null 2>&1 || true
  fi
done
rm -rf /usr/local/src/skyline-speeder /tmp/skyline-* >/dev/null 2>&1 || true
echo "Skyline failed-install cleanup finished"
`
}

func (m *Manager) cleanupSkylineOnFailure() {
	cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cleanCancel()
	m.updateTask(0, "安装失败，正在自动清理 Skyline 残留源码与编译包...", "开始回滚清理残留编译工具链与临时目录")
	if err := m.runLoggedShell(cleanCtx, buildSkylineFailureCleanupScript()); err != nil {
		m.updateTask(0, "", "自动清理遇到非致命提示: "+err.Error())
		return
	}
	m.updateTask(0, "", "已自动清理 Skyline 残留源码与编译包")
}

func (m *Manager) runSkylineInstall(preset string, redundancy bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Minute)
	defer cancel()

	st := m.Detect()
	if !st.IsRoot {
		m.finishTask(errors.New("安装 Skyline Speeder 需要 root 权限"), "")
		return
	}
	if !st.SkylineSupported {
		m.finishTask(errors.New(st.SkylineUnsupportedReason), "")
		return
	}

	if runtime.GOARCH != "amd64" {
		m.updateTask(18, "检测到 ARM 架构，将执行源码编译安装 Skyline...", fmt.Sprintf("当前架构 %s 暂无官方预编译包，本次将自动本地编译 Rust/eBPF（通常需要 3~8 分钟，失败会自动清理残留）", runtime.GOARCH))
	}
	m.updateTask(25, "拉取并安装 Skyline Speeder...", "预检 bpffs 挂载并设定 HOME=/root，执行官方无人值守安装")
	installCmd := buildSkylineInstallScript(skylineBootstrap)
	if err := m.runLoggedShell(ctx, installCmd); err != nil {
		m.cleanupSkylineOnFailure()
		m.finishTask(fmt.Errorf("安装 Skyline Speeder 失败（已自动清理残留源码与构建包）: %w", err), "")
		return
	}

	m.updateTask(80, "应用 Skyline 预设与首包双发配置...", fmt.Sprintf("preset=%s redundancy=%v", preset, redundancy))
	_, _ = m.ConfigureSkyline(ctx, "enable", preset, &redundancy, 0)
	m.controller.InvalidateCCCache()

	after := m.Detect()
	if !after.SkylineActive {
		m.cleanupSkylineOnFailure()
		m.finishTask(errors.New("Skyline Speeder 安装完成但未成功激活，已自动清理残留，请查看 /var/log/skyline-speeder-install.log"), "")
		return
	}
	m.finishTask(nil, fmt.Sprintf("Skyline Speeder 已就绪 · 预设 %s · 首包双发=%v", preset, redundancy))
}

func (m *Manager) runSkylineUninstall() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if os.Geteuid() != 0 {
		m.finishTask(errors.New("卸载 Skyline Speeder 需要 root 权限"), "")
		return
	}
	m.updateTask(40, "卸载 Skyline Speeder 并还原原网络配置...", "执行 --uninstall 并清理源码目录")
	uninstallCmd := fmt.Sprintf(`
export HOME=/root
export USER=root
export LOGNAME=root
export SKYLINE_FEEDBACK=no
if ! command -v bash >/dev/null 2>&1 && command -v apk >/dev/null 2>&1; then
  apk add --no-cache bash >/dev/null 2>&1 || true
fi
if [ -f /usr/local/src/skyline-speeder/install.sh ]; then
  bash /usr/local/src/skyline-speeder/install.sh --uninstall
elif [ -f /usr/local/src/skyline-speeder/scripts/install.sh ]; then
  bash /usr/local/src/skyline-speeder/scripts/install.sh --uninstall
elif command -v curl >/dev/null 2>&1; then
  curl -fsSL %q | HOME=/root SKYLINE_FEEDBACK=no bash -s -- --uninstall
else
  wget -qO- %q | HOME=/root SKYLINE_FEEDBACK=no bash -s -- --uninstall
fi
rm -rf /usr/local/src/skyline-speeder /tmp/skyline-* >/dev/null 2>&1 || true
`, skylineBootstrap, skylineBootstrap)
	if err := m.runLoggedShell(ctx, uninstallCmd); err != nil {
		m.finishTask(fmt.Errorf("卸载 Skyline Speeder 失败: %w", err), "")
		return
	}
	m.controller.InvalidateCCCache()
	m.finishTask(nil, "Skyline Speeder 已卸载并恢复原网络配置")
}

func detectKernelGCCMajor(procVersion string) string {
	re := regexp.MustCompile(`gcc-(\d+)`)
	if m := re.FindStringSubmatch(strings.ToLower(procVersion)); len(m) == 2 {
		return m[1]
	}
	return ""
}

func buildDepsInstallScript(kernelVer string, needClang bool, gccMajor string) string {
	clangApt := ""
	clangDnf := ""
	if needClang {
		clangApt = "clang lld llvm"
		clangDnf = "clang lld llvm"
	}
	gccExtraApt := ""
	if gccMajor != "" {
		gccExtraApt = "gcc-" + gccMajor
	}
	return fmt.Sprintf(`
set -e
KVER=%q
NEED_HEADERS=0
[ ! -d "/lib/modules/${KVER}/build" ] && NEED_HEADERS=1
ARCH_DEB=$(dpkg --print-architecture 2>/dev/null || uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
if command -v apt-get >/dev/null 2>&1; then
  export DEBIAN_FRONTEND=noninteractive
  export APT_LISTCHANGES_FRONTEND=none
  export NEEDRESTART_SUSPEND=1
  export NEEDRESTART_MODE=l
  # Exclude /usr/share/man/* for build-dep installation only so dpkg does not trigger man-db
  # reindexing (which can stall 1-vCPU low-spec VPSes for 10+ minutes) without altering /etc/dpkg.
  apt_run() {
    apt-get -o DPkg::Lock::Timeout=120 \
      -o Acquire::Languages=none \
      -o 'DPkg::Options::=--path-exclude=/usr/share/man/*' \
      "$@"
  }
  PKGS="make gcc dkms libc6-dev %s"
  if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1 && ! command -v git >/dev/null 2>&1; then
    PKGS="$PKGS curl"
  fi
  [ -f /etc/ssl/certs/ca-certificates.crt ] || PKGS="$PKGS ca-certificates"
  command -v tar >/dev/null 2>&1 || PKGS="$PKGS tar"
  command -v ip >/dev/null 2>&1 || PKGS="$PKGS iproute2"
  if [ "$NEED_HEADERS" = "1" ]; then
    PKGS="linux-headers-${KVER} ${PKGS}"
  fi
  apt_run update -qq --allow-releaseinfo-change 2>/dev/null || apt_run update -qq || true
  apt_run install -y -qq --no-install-recommends $PKGS || {
    # Refresh indices once in case of mirror sync 404 and retry cleanly without leaving broken dpkg state
    apt_run update -qq --allow-releaseinfo-change 2>/dev/null || apt_run update -qq || true
    apt_run install -y -qq --no-install-recommends $PKGS || true
  }
  # Debian EOL archive fallback (e.g., Debian 11 Bullseye after LTS EOL when security.debian.org returns 404):
  # Uses a temporary sourcelist without modifying the host's /etc/apt/sources.list.
  if [ "$NEED_HEADERS" = "1" ] && [ ! -d "/lib/modules/${KVER}/build" ] && [ -f /etc/os-release ]; then
    OS_ID=$(. /etc/os-release 2>/dev/null && printf '%%s' "${ID:-}")
    OS_CODE=$(. /etc/os-release 2>/dev/null && printf '%%s' "${VERSION_CODENAME:-}")
    if [ "$OS_ID" = "debian" ] && [ -n "$OS_CODE" ]; then
      ARCH_SRC=$(mktemp /tmp/wui-deb-archive-XXXXXX.list)
      ARCH_SEC_DIST="${OS_CODE}-security"
      [ "$OS_CODE" = "buster" ] && ARCH_SEC_DIST="buster/updates"
      printf 'deb http://archive.debian.org/debian %%s main\ndeb http://archive.debian.org/debian %%s-updates main\ndeb http://archive.debian.org/debian-security %%s main\n' "$OS_CODE" "$OS_CODE" "$ARCH_SEC_DIST" > "$ARCH_SRC"
      echo "Attempting Debian archive fallback for ${OS_CODE} (${KVER})..."
      dpkg --configure -a >/dev/null 2>&1 || true
      apt_run -o Acquire::Check-Valid-Until=false -o "Dir::Etc::sourcelist=$ARCH_SRC" -o Dir::Etc::sourceparts=- update -qq 2>/dev/null || true
      apt_run -o Acquire::Check-Valid-Until=false -o "Dir::Etc::sourcelist=$ARCH_SRC" -o Dir::Etc::sourceparts=- install -y -qq -f >/dev/null 2>&1 || true
      apt_run -o Acquire::Check-Valid-Until=false -o "Dir::Etc::sourcelist=$ARCH_SRC" -o Dir::Etc::sourceparts=- install -y -qq --no-install-recommends $PKGS 2>&1 || true
      rm -f "$ARCH_SRC"
    fi
  fi
  if [ "$NEED_HEADERS" = "1" ] && [ ! -d "/lib/modules/${KVER}/build" ]; then
    HDR_FALLBACK="linux-headers-${ARCH_DEB}"
    case "$KVER" in
      *-cloud-*) HDR_FALLBACK="linux-headers-cloud-${ARCH_DEB}" ;;
      *-generic*) HDR_FALLBACK="linux-headers-generic" ;;
    esac
    apt_run install -y -qq --no-install-recommends "$HDR_FALLBACK" make gcc dkms libc6-dev %s 2>/dev/null || \
      apt_run install -y -qq --no-install-recommends make gcc dkms libc6-dev %s || true
  fi
  if [ -n %q ] && ! command -v %q >/dev/null 2>&1; then
    apt_run install -y -qq --no-install-recommends %q 2>/dev/null || true
  fi
elif command -v dnf >/dev/null 2>&1; then
  # Rocky/Alma/RHEL 9 require elfutils-libelf-devel (objtool) and EPEL for dkms.
  # Use perl-interpreter (2 RPMs) instead of the perl metapackage (160+ RPMs on RHEL/Rocky 9),
  # and export HARDLINK=no to skip kernel-devel's post-install 16,952-file shell hardlink loop.
  export HARDLINK=no
  DNF_OPTS="--setopt=install_weak_deps=False --setopt=tsflags=nodocs --setopt=max_parallel_downloads=2"
  PKGS="make gcc elfutils-libelf-devel %s"
  command -v perl >/dev/null 2>&1 || PKGS="$PKGS perl-interpreter"
  command -v tar >/dev/null 2>&1 || PKGS="$PKGS tar"
  command -v curl >/dev/null 2>&1 || PKGS="$PKGS curl"
  command -v ip >/dev/null 2>&1 || PKGS="$PKGS iproute"
  [ "$NEED_HEADERS" = "1" ] && PKGS="kernel-devel-${KVER} ${PKGS}"
  # On low-RAM RHEL/Rocky 9 hosts (<768MB RAM), skip EPEL metadata download and use direct kbuild make to avoid dnf OOM/slowness.
  MEM_MB_DNF=$(awk '/^MemTotal:/{print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 1024)
  if [ "$MEM_MB_DNF" -ge 768 ]; then
    dnf $DNF_OPTS install -y -q epel-release 2>/dev/null || true
    dnf $DNF_OPTS install -y -q dkms $PKGS || dnf $DNF_OPTS install -y -q $PKGS || dnf $DNF_OPTS install -y -q kernel-devel make gcc elfutils-libelf-devel perl-interpreter %s || dnf $DNF_OPTS install -y -q kernel-devel make gcc elfutils-libelf-devel perl %s
  else
    dnf $DNF_OPTS install -y -q $PKGS || dnf $DNF_OPTS install -y -q kernel-devel make gcc elfutils-libelf-devel perl-interpreter %s || dnf $DNF_OPTS install -y -q kernel-devel make gcc elfutils-libelf-devel perl %s
  fi
elif command -v yum >/dev/null 2>&1; then
  export HARDLINK=no
  YUM_OPTS="--setopt=tsflags=nodocs"
  yum $YUM_OPTS install -y -q epel-release 2>/dev/null || true
  PKGS="make gcc elfutils-libelf-devel perl tar git curl ca-certificates glibc-headers iproute %s"
  [ "$NEED_HEADERS" = "1" ] && PKGS="kernel-devel-${KVER} kernel-headers ${PKGS}"
  yum $YUM_OPTS install -y -q dkms $PKGS || yum $YUM_OPTS install -y -q $PKGS || yum $YUM_OPTS install -y -q kernel-devel make gcc elfutils-libelf-devel perl tar git curl ca-certificates iproute %s
elif command -v apk >/dev/null 2>&1; then
  HDR_APK="linux-lts-dev"
  case "$KVER" in
    *-virt*) HDR_APK="linux-virt-dev" ;;
    *-edge*) HDR_APK="linux-edge-dev" ;;
  esac
  apk add --no-cache build-base "$HDR_APK" git curl ca-certificates tar iproute2 elfutils-dev perl 2>/dev/null || \
    apk add --no-cache build-base linux-lts-dev git curl ca-certificates tar iproute2
elif command -v pacman >/dev/null 2>&1; then
  pacman -Sy --noconfirm --needed base-devel dkms linux-headers git curl tar iproute2
elif command -v zypper >/dev/null 2>&1; then
  zypper --non-interactive install -y make gcc kernel-default-devel git curl tar iproute2
fi
`, kernelVer, clangApt, clangApt, clangApt, gccExtraApt, gccExtraApt, gccExtraApt, clangDnf, clangDnf, clangDnf, clangDnf, clangDnf, clangDnf, clangDnf)
}

func normalizeSkylinePreset(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "default", "high_loss", "aggressive":
		return strings.ToLower(strings.TrimSpace(p))
	default:
		return "aggressive"
	}
}

func detectKernelVersion() (raw string, major int, minor int) {
	raw = strings.TrimSpace(readTextFile("/proc/sys/kernel/osrelease"))
	if raw == "" {
		raw = strings.TrimSpace(runQuickCmd("uname", "-r"))
	}
	parts := strings.SplitN(raw, ".", 3)
	if len(parts) >= 2 {
		major, _ = strconv.Atoi(parts[0])
		// Minor may have trailing suffix like "12-xanmod1"
		mStr := parts[1]
		for i := 0; i < len(mStr); i++ {
			if mStr[i] < '0' || mStr[i] > '9' {
				mStr = mStr[:i]
				break
			}
		}
		minor, _ = strconv.Atoi(mStr)
	}
	return raw, major, minor
}

func detectOSPretty() string {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
		}
	}
	return runtime.GOOS
}

func detectVirtType() string {
	if out := strings.TrimSpace(runQuickCmd("systemd-detect-virt")); out != "" {
		return strings.ToLower(out)
	}
	if fileExists("/proc/user_beancounters") && !fileExists("/proc/bc") {
		return "openvz"
	}
	if fileExists("/.dockerenv") {
		return "docker"
	}
	cg := strings.ToLower(readTextFile("/proc/1/cgroup"))
	if strings.Contains(cg, "lxc") {
		return "lxc"
	}
	if strings.Contains(cg, "docker") || strings.Contains(cg, "containerd") {
		return "docker"
	}
	prod := strings.ToLower(strings.TrimSpace(readTextFile("/sys/class/dmi/id/product_name")))
	switch {
	case strings.Contains(prod, "kvm"), strings.Contains(prod, "qemu"):
		return "kvm"
	case strings.Contains(prod, "vmware"):
		return "vmware"
	case strings.Contains(prod, "virtualbox"):
		return "oracle"
	case strings.Contains(prod, "hyper-v"), strings.Contains(prod, "virtual machine"):
		return "microsoft"
	case prod != "":
		return "kvm"
	}
	return "none"
}

func isContainerVirt(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "openvz", "lxc", "lxc-libvirt", "docker", "podman", "systemd-nspawn", "wsl", "container-other":
		return true
	default:
		return false
	}
}

func detectDefaultQdisc() string {
	def := strings.TrimSpace(readTextFile("/proc/sys/net/core/default_qdisc"))
	out := runQuickCmd("sh", "-c", `IFACE=$(ip route show default 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="dev"){print $(i+1); exit}}'); [ -n "$IFACE" ] && tc qdisc show dev "$IFACE" 2>/dev/null | head -n1`)
	fields := strings.Fields(out)
	if len(fields) >= 2 && fields[0] == "qdisc" {
		return fields[1]
	}
	return def
}

func readProfileMeta() *profileMeta {
	b, err := os.ReadFile(profileMetaPath)
	if err != nil {
		return nil
	}
	var meta profileMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil
	}
	return &meta
}

func writeProfileMeta(meta profileMeta) error {
	if err := os.MkdirAll(filepath.Dir(profileMetaPath), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(meta, "", "  ")
	return os.WriteFile(profileMetaPath, b, 0o644)
}

func readTextFile(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func sliceContains(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func runQuickCmd(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Stderr = io.Discard
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return string(out)
}
