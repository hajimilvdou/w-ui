package brutal

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"w-ui/pkg/protocol"
	"w-ui/scripts"
)

const (
	brutalRepoURL           = "https://github.com/HyNetworks/tcp-brutal.git"
	brutalTarballURL        = "https://github.com/HyNetworks/tcp-brutal/archive/refs/heads/master.tar.gz"
	profileMetaPath         = "/etc/w-ui/brutal_profile.json"
	modulesLoadPath         = "/etc/modules-load.d/brutal.conf"
	brutalctlPath           = "/usr/local/bin/brutalctl"
	rollbackBackupDir       = "/var/backups/w-ui"
	maxTaskLogLines         = 250
	maxFirstPktDriftRetries = 3
)

type brutalHostPaths struct {
	usrSrcDir         string
	libModulesDir     string
	brutalctlPath     string
	modulesLoadPath   string
	etcModulesPath    string
	profileMetaPath   string
	rollbackBackupDir string
	memInfoPath       string
}

func defaultBrutalHostPaths() brutalHostPaths {
	return brutalHostPaths{
		usrSrcDir:         "/usr/src",
		libModulesDir:     "/lib/modules",
		brutalctlPath:     brutalctlPath,
		modulesLoadPath:   modulesLoadPath,
		etcModulesPath:    "/etc/modules",
		profileMetaPath:   profileMetaPath,
		rollbackBackupDir: rollbackBackupDir,
		memInfoPath:       "/proc/meminfo",
	}
}

type profileMeta struct {
	Profile           string            `json:"profile"` // standard | extreme
	MinAckPct         int               `json:"min_ack_pct"`
	InstalledAt       string            `json:"installed_at"`
	ManagedBy         string            `json:"managed_by,omitempty"`
	PreExisting       *bool             `json:"pre_existing,omitempty"`
	InstalledVer      string            `json:"installed_ver,omitempty"`
	InstallMethod     string            `json:"install_method,omitempty"`   // "dkms" | "direct"
	OwnedSourceDir    string            `json:"owned_source_dir,omitempty"` // exact "<usrSrcDir>/tcp-brutal-<ver>"
	OwnedKernels      []string          `json:"owned_kernels,omitempty"`    // exact kernels registered/installed by W-UI
	OwnedModules      map[string]string `json:"owned_modules,omitempty"`    // 模块绝对路径 -> 对应内核的 SHA-256
	OwnedModulesEntry bool              `json:"owned_modules_entry"`
	BrutalctlSHA256   string            `json:"brutalctl_sha256,omitempty"`
	OwnedBrutalctl    bool              `json:"owned_brutalctl"`    // true iff W-UI installed /usr/local/bin/brutalctl
	OwnedModulesLoad  bool              `json:"owned_modules_load"` // true iff W-UI owns /etc/modules-load.d/brutal.conf
}

func boolPtr(v bool) *bool { return &v }

// Manager coordinates the TCP Brutal v2 kernel lifecycle, built-in TC eBPF first-packet dual-send,
// custom external transparent port wrappers, and the shared Controller used by Xray & AnyTLS inbounds.
type Manager struct {
	dataDir                 string
	controller              *Controller
	customPorts             *CustomPortManager
	firstPkt                *firstPacketAccelerator
	suggestedRateFn         func() (int, string)
	detectExternalSkylineFn func() bool

	firstPktSyncMu   sync.Mutex
	firstPktRetryCnt int
	firstPktRetryTmr *time.Timer

	taskCtx      context.Context
	taskCancel   context.CancelFunc
	taskWG       sync.WaitGroup
	taskSeq      atomic.Uint64
	stopped      atomic.Bool
	stopTimedOut atomic.Bool

	taskMu   sync.Mutex
	stopping bool
	task     InstallTaskState
}

// NewManager creates a unified Agent TCP acceleration manager.
func NewManager(dataDir string) *Manager {
	ctrl := NewController()
	taskCtx, taskCancel := context.WithCancel(context.Background())
	m := &Manager{
		dataDir:     dataDir,
		controller:  ctrl,
		customPorts: NewCustomPortManager(ctrl),
		firstPkt:    newFirstPacketAccelerator(dataDir),
		taskCtx:     taskCtx,
		taskCancel:  taskCancel,
		task:        InstallTaskState{Status: "idle"},
	}
	ctrl.SetPortsChangedHook(m.syncFirstPacket)
	ctrl.SetGuardChangeHook(m.syncFirstPacketBudget)
	return m
}

func (m *Manager) hasExternalSkylineCC() bool {
	if m.detectExternalSkylineFn != nil {
		return m.detectExternalSkylineFn()
	}
	avail := strings.Fields(readTextFile("/proc/sys/net/ipv4/tcp_available_congestion_control"))
	return hasExternalSkylineToken(avail)
}

func hasExternalSkylineToken(avail []string) bool {
	for _, tok := range avail {
		low := strings.ToLower(strings.TrimSpace(tok))
		if low == "skyline_cc" || low == "skyline" {
			return true
		}
	}
	return false
}

// --- 完整同步失败后由同一把锁串行重试，避免依赖下一次带宽变化 ---
func (m *Manager) syncFirstPacket() {
	m.firstPktSyncMu.Lock()
	defer m.firstPktSyncMu.Unlock()
	if m.stopped.Load() {
		return
	}
	m.cancelFirstPacketRetryLocked()
	m.firstPktRetryCnt = 0
	m.applyFirstPacketLocked()
}

// --- 预算通知只表达“发生变化”，排到完整同步之后时必须重读当前策略 ---
func (m *Manager) syncFirstPacketBudget() error {
	m.firstPktSyncMu.Lock()
	defer m.firstPktSyncMu.Unlock()
	c := m.controller
	c.mu.Lock()
	if m.stopped.Load() || c.portsSyncSuspend > 0 || !c.cfg.FirstPacketRedundancyEnabled() {
		c.mu.Unlock()
		return nil
	}
	pool, protecting := c.firstPacketBudgetStateLocked()
	c.mu.Unlock()
	err := m.firstPkt.UpdateRuntimeBudget(pool, protecting)
	if err != nil && m.firstPktRetryTmr == nil && m.firstPkt.NeedsFullResync() {
		m.scheduleFirstPacketRetryLocked()
	}
	return err
}

func (m *Manager) cancelFirstPacketRetryLocked() {
	if m.firstPktRetryTmr != nil {
		m.firstPktRetryTmr.Stop()
		m.firstPktRetryTmr = nil
	}
}

func (m *Manager) applyFirstPacketLocked() {
	m.syncFirstPacketLocked()
	if m.firstPkt.NeedsFullResync() {
		m.scheduleFirstPacketRetryLocked()
	}
}

func (m *Manager) scheduleFirstPacketRetryLocked() {
	if m.firstPktRetryCnt >= maxFirstPktDriftRetries {
		return
	}
	m.firstPktRetryCnt++
	var timer *time.Timer
	timer = time.AfterFunc(time.Duration(m.firstPktRetryCnt)*2*time.Second, func() {
		m.firstPktSyncMu.Lock()
		defer m.firstPktSyncMu.Unlock()
		if m.stopped.Load() || m.firstPktRetryTmr != timer {
			return
		}
		m.firstPktRetryTmr = nil
		m.applyFirstPacketLocked()
	})
	m.firstPktRetryTmr = timer
}

func (m *Manager) syncFirstPacketLocked() {
	c := m.controller
	c.mu.Lock()
	if c.portsSyncSuspend > 0 {
		c.portsSyncDirty = true
		c.mu.Unlock()
		return
	}
	if !c.cfg.FirstPacketRedundancyEnabled() {
		c.mu.Unlock()
		m.firstPkt.Sync(false, nil, 0, false, "")
		return
	}
	// --- 在探测内核前一次读完开关、端口和预算，避免混用暂存中的新策略 ---
	ports, budgetPoolMbps, blockedReason := c.computeFirstPacketPlanLocked()
	protecting := c.guard.guardState == "protecting"
	c.mu.Unlock()

	// --- 可用算法列表只能证明模块存在，不能判断外部冗余是否已启用 ---
	if m.hasExternalSkylineCC() {
		m.firstPkt.Sync(true, nil, 0, false, "检测到主机仍提供 skyline_cc，已暂停内置双发。请先完成外部组件迁移，再重新开启双发")
		return
	}
	if len(ports) > 0 && !c.probeAvailableCC() {
		m.firstPkt.Sync(true, nil, 0, false, firstPacketBrutalUnavailable)
		return
	}
	if m.stopped.Load() {
		return
	}
	m.firstPkt.Sync(true, ports, budgetPoolMbps, protecting, blockedReason)
}

// Controller exposes the shared multi-user TCP Brutal v2 runtime controller.
func (m *Manager) Controller() *Controller {
	return m.controller
}

// SetSuggestedRateProvider hooks TCPFit's measured bandwidth into Brutal host detection.
func (m *Manager) SetSuggestedRateProvider(fn func() (int, string)) {
	m.suggestedRateFn = fn
}

// SyncCustomPorts 将已规范化的控制器策略应用到外部端口。
func (m *Manager) SyncCustomPorts(ctx context.Context) error {
	cfg := m.controller.Config()
	return m.customPorts.Sync(ctx, &cfg)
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

// Stop atomically fences new background tasks under taskMu, clears hooks to prevent re-attach,
// cancels running install/uninstall tasks & cleanups (B09), closes custom port wrappers, detaches
// TC eBPF, stops the controller, and waits boundedly for background goroutines.
func (m *Manager) Stop() {
	m.taskMu.Lock()
	m.stopping = true
	m.stopped.Store(true)
	m.taskMu.Unlock()

	m.firstPktSyncMu.Lock()
	m.cancelFirstPacketRetryLocked()
	m.firstPktSyncMu.Unlock()

	m.controller.SetPortsChangedHook(nil)
	m.controller.SetGuardChangeHook(nil)
	if m.taskCancel != nil {
		m.taskCancel()
	}
	m.customPorts.Stop()
	if m.firstPkt != nil {
		m.firstPkt.Close()
	}
	m.controller.Stop()

	done := make(chan struct{})
	go func() {
		m.taskWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		m.stopTimedOut.Store(true)
		log.Printf("[brutal] warning: Manager.Stop timed out waiting for background task goroutines")
	}
}

// StopTimedOut reports whether Manager.Stop hit the 5-second grace timeout while waiting for tasks (F14).
func (m *Manager) StopTimedOut() bool {
	return m.stopTimedOut.Load()
}

// TaskStatus returns a snapshot of the active or most recent kernel install/uninstall task.
func (m *Manager) TaskStatus() InstallTaskState {
	m.taskMu.Lock()
	defer m.taskMu.Unlock()
	cp := m.task
	cp.Logs = append([]string(nil), m.task.Logs...)
	return cp
}

// Detect inspects the host kernel, virtualization, qdisc, TCP Brutal v2 module,
// built-in first-packet dual-send telemetry, TCPFit suggested bandwidth, and live runtime metrics.
func (m *Manager) Detect() HostStatus {
	cfg := m.controller.Config()
	st := HostStatus{
		OS:       detectOSPretty(),
		Arch:     runtime.GOARCH,
		IsRoot:   os.Geteuid() == 0,
		Config:   &cfg,
		VirtType: detectVirtType(),
	}
	st.KernelVersion, st.KernelMajor, st.KernelMinor = detectKernelVersion()
	st.IsContainer = isContainerVirt(st.VirtType)
	st.HasHeaders = st.KernelVersion != "" && dirExists(filepath.Join("/lib/modules", st.KernelVersion, "build"))
	st.DefaultCC = strings.TrimSpace(readTextFile("/proc/sys/net/ipv4/tcp_congestion_control"))
	st.AvailableCC = strings.Fields(readTextFile("/proc/sys/net/ipv4/tcp_available_congestion_control"))
	st.ExternalSkylineDetected = hasExternalSkylineToken(st.AvailableCC)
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

	st.Runtime = m.controller.Snapshot()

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

	// Report built-in TC eBPF first-packet dual-send status (Linux >= 5.10 + non-container + root).
	st.FirstPacketSupported = st.BrutalSupported && st.IsRoot
	if m.firstPkt != nil {
		fp := m.firstPkt.Stats()
		st.FirstPacketActive = fp.Active
		st.FirstPacketDegraded = fp.Degraded
		st.FirstPacketIfaces = fp.Ifaces
		st.FirstPacketActivePorts = fp.ActivePortCount
		st.FirstPacketClonedPkts = fp.Counters.ClonedPkts
		st.FirstPacketClonedBytes = fp.Counters.ClonedBytes
		st.FirstPacketCloneErrors = fp.Counters.CloneErrors
		st.FirstPacketBudgetSkipped = fp.Counters.BudgetSkipped
		st.FirstPacketLenSkipped = fp.Counters.LenSkipped
		st.FirstPacketParseSkipped = fp.Counters.ParseSkipped
		st.FirstPacketAttachedAt = fp.AttachedAt
		st.FirstPacketError = fp.LastError
		st.Runtime.FirstPacketActive = fp.Active
		st.Runtime.FirstPacketStatsReady = fp.StatsReady
		st.Runtime.FirstPacketDegraded = fp.Degraded
		st.Runtime.FirstPacketActivePorts = fp.ActivePortCount
		st.Runtime.FirstPacketClonedPkts = fp.Counters.ClonedPkts
		st.Runtime.FirstPacketClonedBytes = fp.Counters.ClonedBytes
		st.Runtime.FirstPacketCloneErrors = fp.Counters.CloneErrors
		st.Runtime.FirstPacketBudgetSkipped = fp.Counters.BudgetSkipped
		st.Runtime.FirstPacketLenSkipped = fp.Counters.LenSkipped
		st.Runtime.FirstPacketParseSkipped = fp.Counters.ParseSkipped
		st.Runtime.FirstPacketAttachedAt = fp.AttachedAt
	}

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
	go func() {
		defer m.taskWG.Done()
		m.runBrutalInstall(profile)
	}()
	return m.TaskStatus(), nil
}

// StartBrutalUninstall launches an asynchronous removal task for tcp-brutal.
func (m *Manager) StartBrutalUninstall() (InstallTaskState, error) {
	if err := m.beginTask("brutal", "uninstall", "", "正在卸载 TCP Brutal 内核模块..."); err != nil {
		return m.TaskStatus(), err
	}
	go func() {
		defer m.taskWG.Done()
		m.runBrutalUninstall()
	}()
	return m.TaskStatus(), nil
}

func (m *Manager) beginTask(engine, op, profile, stage string) error {
	m.taskMu.Lock()
	defer m.taskMu.Unlock()
	if m.stopping || m.stopped.Load() || (m.taskCtx != nil && m.taskCtx.Err() != nil) {
		return errors.New("代理加速管理器正在停止，无法启动新任务")
	}
	if m.task.Status == "running" {
		return fmt.Errorf("已有正在执行的任务 (%s %s)，请稍候完成", m.task.Engine, m.task.Op)
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	seq := m.taskSeq.Add(1)
	m.task = InstallTaskState{
		TaskID:      fmt.Sprintf("%s-%s-%d-%d-%s", engine, op, time.Now().UnixMilli(), seq, hex.EncodeToString(rnd[:])),
		Engine:      engine,
		Op:          op,
		Profile:     profile,
		Status:      "running",
		Stage:       stage,
		ProgressPct: 5,
		Logs:        []string{fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), stage)},
		StartedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	// B09: Register with taskWG under the SAME lock that Stop() sets stopping=true,
	// eliminating any race between beginTask check and taskWG.Wait().
	m.taskWG.Add(1)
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
func buildShellEnv(base []string, isRoot bool) []string {
	out := make([]string, 0, len(base)+6)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "DEBIAN_FRONTEND", "NEEDRESTART_SUSPEND", "NEEDRESTART_MODE":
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
	cmd.WaitDelay = 3 * time.Second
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

	// B09: Unblock scanner promptly if ctx is cancelled while a grandchild still holds stdout open.
	scanDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = pr.Close()
		case <-scanDone:
		}
	}()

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
	close(scanDone)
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
	ctx, cancel := context.WithTimeout(m.taskCtx, 45*time.Minute)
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
	// F02/R01: Record exact module & helper ownership truthfully before mutating anything.
	paths := defaultBrutalHostPaths()
	preExisting := st.BrutalLoaded || hasExistingBrutalArtifacts(st.KernelVersion)
	preBrutalctl := fileExists(paths.brutalctlPath)
	preModulesLoad := fileExists(paths.modulesLoadPath)
	modules := readTextFile(paths.etcModulesPath)
	ownedEntry := fileExists(paths.etcModulesPath) && !sliceContains(splitNonEmptyLines(modules), "brutal")
	if existingMeta := readProfileMeta(); existingMeta != nil && existingMeta.ManagedBy == "w-ui" && existingMeta.PreExisting != nil {
		preExisting = *existingMeta.PreExisting
		if existingMeta.OwnedBrutalctl {
			preBrutalctl = false
		}
		ownedEntry = ownedEntry || existingMeta.OwnedModulesEntry
		if existingMeta.OwnedModulesLoad {
			preModulesLoad = false
		}
	}

	minAckPct := 80
	if profile == "extreme" {
		minAckPct = 55
	}

	// Step 1: Install kernel headers + compiler toolchain if missing (B11: do NOT alter qdisc until compile succeeds).
	m.updateTask(22, "检查并安装内核头文件与编译工具链...", fmt.Sprintf("目标内核: %s (headers=%v)", st.KernelVersion, st.HasHeaders))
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
	buildCmd := buildBrutalInstallScript(srcDir, workDir, extraMakeFlags, paths)

	if err := m.runLoggedShell(ctx, buildCmd); err != nil {
		m.finishTask(fmt.Errorf("编译/加载 brutal.ko 失败: %w", err), "")
		return
	}

	// Step 6: Live-verify via loopback getsockopt(TCP_BRUTAL_VERSION) BEFORE mutating host qdisc,
	// boot-load files, or writing profile metadata (D04/R07).
	m.updateTask(92, "校验 TCP Brutal v2 内核 ABI 与分组支持...", "正在执行回环 socket 实测校验")
	m.controller.InvalidateCCCache()

	moduleBusy := fileExists(filepath.Join(workDir, "old_module_busy"))
	directFallback := fileExists(filepath.Join(workDir, "direct_fallback"))
	installedVer := strings.TrimSpace(readTextFile(filepath.Join(workDir, "detected_ver")))
	installMethod := strings.TrimSpace(readTextFile(filepath.Join(workDir, "install_method")))
	ownedSourceDir := strings.TrimSpace(readTextFile(filepath.Join(workDir, "owned_source_dir")))
	ownedKernels := splitNonEmptyLines(readTextFile(filepath.Join(workDir, "owned_kernels")))
	ownedModules := make(map[string]string)
	for _, path := range splitNonEmptyLines(readTextFile(filepath.Join(workDir, "owned_module_paths"))) {
		digest, err := fileSHA256(path)
		if err != nil {
			m.finishTask(fmt.Errorf("读取模块文件摘要失败: %w", err), "")
			return
		}
		ownedModules[path] = digest
	}
	installedBrutalctl := fileExists(filepath.Join(workDir, "installed_brutalctl"))

	verStr, loaded, isV2 := ProbeBrutalModuleVersion()
	if !loaded {
		m.finishTask(errors.New("模块编译完成但探测 TCP_CONGESTION=brutal 失败，系统队列与开机配置保持不变，请检查 dmesg 日志"), "")
		return
	}
	if moduleBusy {
		m.syncFirstPacket()
		m.finishTask(errors.New("新版 brutal.ko 已编译写入磁盘，但旧版模块正被活跃 TCP 连接占用未能热替换；系统队列与开机配置未改动，请先短暂关闭加速连接或重启服务器以激活新版本/新档位"), "")
		return
	}
	if !isV2 {
		m.finishTask(errors.New("模块已加载但内核仍报告旧版 v1 ABI（不支持 group_id 共享池），系统队列与开机配置未改动，请检查是否残留旧模块或重启后重试"), "")
		return
	}

	// R07: Persist verified ownership manifest FIRST and fail loudly if writing fails!
	meta := profileMeta{
		Profile:           profile,
		MinAckPct:         minAckPct,
		InstalledAt:       time.Now().UTC().Format(time.RFC3339),
		ManagedBy:         "w-ui",
		PreExisting:       boolPtr(preExisting),
		InstalledVer:      installedVer,
		InstallMethod:     installMethod,
		OwnedSourceDir:    ownedSourceDir,
		OwnedKernels:      ownedKernels,
		OwnedModules:      ownedModules,
		OwnedBrutalctl:    !preBrutalctl && installedBrutalctl,
		OwnedModulesLoad:  !preModulesLoad,
		OwnedModulesEntry: ownedEntry,
	}
	if meta.OwnedBrutalctl {
		digest, err := fileSHA256(paths.brutalctlPath)
		if err != nil {
			m.finishTask(fmt.Errorf("读取 brutalctl 摘要失败: %w", err), "")
			return
		}
		meta.BrutalctlSHA256 = digest
	}
	if err := writeProfileMeta(meta); err != nil {
		m.finishTask(fmt.Errorf("Brutal v2 模块已验证加载，但写入归属清单 %s 失败（系统队列与开机配置未改动）: %w", profileMetaPath, err), "")
		return
	}

	// R07: Only AFTER v2 ABI verification AND manifest persistence succeed, configure boot load & fq qdisc!
	m.updateTask(96, "配置开机加载与 fq 队列调度...", "已通过 v2 ABI 校验，正在写入模块开机加载并启用 fq 队列")
	if err := m.runLoggedShell(ctx, buildBrutalPostVerifyScript(paths.modulesLoadPath, paths.etcModulesPath)); err != nil {
		m.updateTask(0, "", fmt.Sprintf("警告：开机加载或 fq 队列设置未完全生效（不影响当前已加载的 Brutal v2）: %v", err))
	}
	m.syncFirstPacket()

	vTag := verStr
	if vTag == "" {
		vTag = "loaded"
	}
	profileLabel := "标准原版 (80% / 1.25x)"
	if profile == "extreme" {
		profileLabel = "极限抢占版 (55% / 1.82x)"
	}
	extraNote := ""
	if directFallback {
		extraNote = "（注：当前以直接拷贝 brutal.ko 兜底安装，未注册 DKMS，后续升级内核需重新安装）"
	}
	m.finishTask(nil, fmt.Sprintf("TCP Brutal v%s 已就绪 · %s · group_id=%v%s", vTag, profileLabel, isV2, extraNote))
}

func splitNonEmptyLines(raw string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, line := range strings.Split(raw, "\n") {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func buildBrutalInstallScript(srcDir, workDir, extraMakeFlags string, paths brutalHostPaths) string {
	return fmt.Sprintf(`
set -e
USR_SRC_DIR=%q
LIB_MODULES_DIR=%q
BRUTALCTL_PATH=%q
ROLLBACK_BACKUP_DIR=%q
WORK_DIR=%q
SRC_DIR=%q
MEMINFO=%q
TEMP_SWAP=""
cleanup_build_swap() {
  if [ -n "$TEMP_SWAP" ] && [ -f "$TEMP_SWAP" ]; then
    swapoff "$TEMP_SWAP" >/dev/null 2>&1 || true
    rm -f "$TEMP_SWAP" >/dev/null 2>&1 || true
  fi
}
trap cleanup_build_swap EXIT

# Guard low-RAM hosts (<900MB RAM+Swap) with a temporary 512MB swapfile during compilation to avoid OOM-kill.
MEM_KB=$(awk '/^MemTotal:/{print $2}' "$MEMINFO" 2>/dev/null || echo 1048576)
SWAP_KB=$(awk '/^SwapTotal:/{print $2}' "$MEMINFO" 2>/dev/null || echo 0)
TOTAL_MB=$(( (MEM_KB + SWAP_KB) / 1024 ))
MAKE_JOBS="-j$(nproc 2>/dev/null || echo 1)"
if [ $(( MEM_KB / 1024 )) -lt 1536 ]; then
  MAKE_JOBS="-j1"
fi
if [ "$TOTAL_MB" -lt 900 ]; then
  AVAIL_MB=$(df -m -P "$WORK_DIR" 2>/dev/null | tail -n1 | awk '{print $4}')
  if [ -n "$AVAIL_MB" ] && [ "$AVAIL_MB" -ge 1024 ]; then
    TEMP_SWAP="$WORK_DIR/build-swap"
    echo "Low-RAM host detected (${TOTAL_MB}MB RAM+Swap); enabling temporary 512MB build swap..."
    if dd if=/dev/zero of="$TEMP_SWAP" bs=1M count=512 status=none 2>/dev/null && chmod 600 "$TEMP_SWAP" && mkswap "$TEMP_SWAP" >/dev/null 2>&1 && swapon "$TEMP_SWAP" >/dev/null 2>&1; then
      echo "Temporary build swap active"
    else
      rm -f "$TEMP_SWAP" >/dev/null 2>&1 || true
      TEMP_SWAP=""
    fi
  fi
fi

cd "$SRC_DIR"
VER=$(grep -E '^#define[[:space:]]+BRUTAL_VERSION_(MAJOR|MINOR|PATCH)[[:space:]]' brutal.h 2>/dev/null | awk '{print $3}' | paste -sd. -)
case "$VER" in ""|*[!0-9.]*|*..*) echo "无法读取 Brutal 版本号" >&2; exit 1 ;; esac
printf '%%s' "$VER" > "$WORK_DIR/detected_ver"
echo "Detected tcp-brutal version: $VER"

# F10: Pre-build brutal.ko in isolated staging directory FIRST before modifying DKMS or host files.
echo "Running isolated pre-build check in staging directory..."
make ${MAKE_JOBS} %s
if [ ! -f brutal.ko ]; then
  echo "ERROR: isolated pre-build did not produce brutal.ko" >&2
  exit 1
fi
cp -f brutal.ko "$WORK_DIR/brutal.prebuilt.ko"
make %s clean >/dev/null 2>&1 || true

CUR_KVER=$(uname -r)
: > "$WORK_DIR/owned_kernels"
: > "$WORK_DIR/owned_module_paths"

collect_kernel_module_paths() {
  kv="$1"
  found=0
  for cand in \
    "${LIB_MODULES_DIR}/${kv}/extra/brutal.ko" \
    "${LIB_MODULES_DIR}/${kv}/extra/brutal.ko.xz" \
    "${LIB_MODULES_DIR}/${kv}/extra/brutal.ko.zst" \
    "${LIB_MODULES_DIR}/${kv}/extra/brutal.ko.gz" \
    "${LIB_MODULES_DIR}/${kv}/updates/dkms/brutal.ko" \
    "${LIB_MODULES_DIR}/${kv}/updates/dkms/brutal.ko.xz" \
    "${LIB_MODULES_DIR}/${kv}/updates/dkms/brutal.ko.zst" \
    "${LIB_MODULES_DIR}/${kv}/updates/dkms/brutal.ko.gz"; do
    if [ -f "$cand" ]; then
      printf '%%s\n' "$cand" >> "$WORK_DIR/owned_module_paths"
      found=$((found+1))
    fi
  done
  if [ "$found" != 1 ]; then
    echo "无法确认内核 $kv 的唯一模块文件，实际找到 $found 个" >&2
    return 1
  fi
}

rollback_prev_dkms() {
  echo "ERROR: DKMS build/install failed; rolling back tcp-brutal/${VER}..." >&2
  dkms remove "tcp-brutal/${VER}" --all >/dev/null 2>&1 || true
  rm -rf "$DEST" >/dev/null 2>&1 || true
  if [ "$HAD_PREV_DEST" != "1" ] || [ ! -d "$BACKUP_SRC" ]; then
    return 1
  fi
  ROLLBACK_FAILED=0
  FAILED_RESTORE_KERNELS=""
  if ! cp -a "$BACKUP_SRC" "$DEST"; then
    echo "ERROR: rollback failed to restore $DEST from backup" >&2
    ROLLBACK_FAILED=1
  elif ! dkms add -m tcp-brutal -v "$VER"; then
    echo "ERROR: rollback failed on dkms add tcp-brutal/${VER}" >&2
    ROLLBACK_FAILED=1
  else
    RESTORE_LIST="$PREV_DKMS_KERNELS"
    [ -z "$RESTORE_LIST" ] && RESTORE_LIST="$CUR_KVER"
    for kv in $RESTORE_LIST; do
      if ! dkms build -m tcp-brutal -v "$VER" -k "$kv" || ! dkms install -m tcp-brutal -v "$VER" -k "$kv" --force; then
        echo "ERROR: rollback failed for kernel $kv" >&2
        ROLLBACK_FAILED=1
        FAILED_RESTORE_KERNELS="${FAILED_RESTORE_KERNELS} ${kv}"
      fi
    done
  fi
  if [ "$ROLLBACK_FAILED" != "0" ]; then
    PRESERVED_DIR="${ROLLBACK_BACKUP_DIR}/tcp-brutal-${VER}-rollback-backup"
    mkdir -p "$ROLLBACK_BACKUP_DIR"
    if [ -e "$PRESERVED_DIR" ]; then
      PRESERVED_DIR=$(mktemp -d "$PRESERVED_DIR.XXXXXX")
    fi
    cp -a "$BACKUP_SRC/." "$PRESERVED_DIR"
    echo "ERROR: rollback incomplete (failed kernels:${FAILED_RESTORE_KERNELS:- unknown}); preserved previous source backup at $PRESERVED_DIR" >&2
    exit 1
  fi
  echo "Restored previous DKMS source and kernel registrations for tcp-brutal/${VER}: ${RESTORE_LIST}" >&2
  exit 1
}

install_dkms_version() {
  rm -rf "$DEST" || return 1
  mkdir -p "$DEST" || return 1
  cp -a . "$DEST"/ || return 1
  if [ ! -f "$DEST/dkms.conf" ]; then
    cat > "$DEST/dkms.conf" <<DKMSEOF || return 1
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
  dkms add -m tcp-brutal -v "$VER" || return 1
  for kv in $TARGET_KERNELS; do
    dkms build -m tcp-brutal -v "$VER" -k "$kv" || return 1
    dkms install -m tcp-brutal -v "$VER" -k "$kv" --force || return 1
    collect_kernel_module_paths "$kv" || return 1
    printf '%%s\n' "$kv" >> "$WORK_DIR/owned_kernels"
  done
  return 0
}

BUILT_VIA_DKMS=0
if command -v dkms >/dev/null 2>&1; then
  DEST="${USR_SRC_DIR}/tcp-brutal-${VER}"
  BACKUP_SRC="${WORK_DIR}/prev-dkms-src"
  HAD_PREV_DEST=0
  PREV_DKMS_KERNELS=""
  [ ! -L "$DEST" ] || exit 1
  if [ -d "$DEST" ]; then
    HAD_PREV_DEST=1
    # F10/R07: Abort immediately if previous DKMS source cannot be backed up cleanly!
    if ! cp -a "$DEST" "$BACKUP_SRC"; then
      echo "ERROR: failed to back up existing $DEST before same-version replacement; aborting" >&2
      exit 1
    fi
  fi
  # --- 精确匹配模块与版本，第二种旧格式同样保留原内核列表 ---
  DKMS_STATUS=$(dkms status)
  DKMS_ROWS=$(printf '%%s\n' "$DKMS_STATUS" | awk -F'[,/ :]+' -v v="$VER" '$1=="tcp-brutal" && ("v" $2)==("v" v)')
  PREV_DKMS_KERNELS=$(printf '%%s\n' "$DKMS_ROWS" | awk -F'[,/ :]+' '$3 ~ /^[0-9]/ {print $3}' | sort -u)
  # R07: Build & install for BOTH current running kernel AND every previously registered kernel for this version.
  TARGET_KERNELS=$(printf '%%s\n%%s\n' "$CUR_KVER" "$PREV_DKMS_KERNELS" | awk 'NF && !seen[$0]++')
  if [ -n "$DKMS_ROWS" ]; then
    # 旧注册移除失败时尚未动源码，无须执行回滚。
    dkms remove "tcp-brutal/${VER}" --all
  fi
  if install_dkms_version; then
    echo "DKMS build & install succeeded for kernels: $(printf '%%s' "$TARGET_KERNELS" | tr '\n' ' ')"
    BUILT_VIA_DKMS=1
    printf 'dkms' > "$WORK_DIR/install_method"
    printf '%%s' "$DEST" > "$WORK_DIR/owned_source_dir"
  else
    if [ "$HAD_PREV_DEST" = "1" ]; then
      rollback_prev_dkms
    fi
    dkms remove "tcp-brutal/${VER}" --all >/dev/null 2>&1 || true
    rm -rf "$DEST" >/dev/null 2>&1 || true
  fi
fi
if [ "$BUILT_VIA_DKMS" = 0 ]; then
  echo "未使用 DKMS，直接安装当前内核的模块"
  mkdir -p "${LIB_MODULES_DIR}/${CUR_KVER}/extra"
  target="${LIB_MODULES_DIR}/${CUR_KVER}/extra/brutal.ko"
  cp -f "$WORK_DIR/brutal.prebuilt.ko" "$target"
  depmod -a
  printf 'direct' > "$WORK_DIR/install_method"
  printf '%%s\n' "$CUR_KVER" > "$WORK_DIR/owned_kernels"
  printf '%%s\n' "$target" > "$WORK_DIR/owned_module_paths"
  touch "$WORK_DIR/direct_fallback"
fi

# Build & install brutalctl helper if tools/Makefile exists.
if [ -d tools ] && [ -f tools/Makefile ]; then
  if make -C tools; then
    mkdir -p "$(dirname "$BRUTALCTL_PATH")"
    if install -m 0755 tools/brutalctl "$BRUTALCTL_PATH" 2>/dev/null || (cp -f tools/brutalctl "$BRUTALCTL_PATH" && chmod 0755 "$BRUTALCTL_PATH"); then
      touch "$WORK_DIR/installed_brutalctl"
      echo "Installed $BRUTALCTL_PATH"
    fi
  fi
fi

# D04/R07: Attempt clean module reload ONLY. Do NOT mutate /etc/modules-load.d or host qdisc here;
# Go Step 6 runs buildBrutalPostVerifyScript ONLY AFTER loopback v2 ABI verification & manifest write succeed!
if lsmod 2>/dev/null | grep -qw '^brutal'; then
  modprobe -r brutal >/dev/null 2>&1 || rmmod brutal >/dev/null 2>&1 || true
fi
if lsmod 2>/dev/null | grep -qw '^brutal'; then
  echo "WARN: existing brutal kernel module is busy (held by active sockets); new build is on disk pending reload"
  touch "$WORK_DIR/old_module_busy"
else
  modprobe brutal
fi
`, paths.usrSrcDir, paths.libModulesDir, paths.brutalctlPath, paths.rollbackBackupDir, workDir, srcDir, paths.memInfoPath, extraMakeFlags, extraMakeFlags, extraMakeFlags)
}

func buildBrutalPostVerifyScript(modLoadPath, etcModulesPath string) string {
	return fmt.Sprintf(`
set -e
MOD_LOAD_PATH=%q
ETC_MODULES_PATH=%q
mkdir -p "$(dirname "$MOD_LOAD_PATH")"
if [ ! -e "$MOD_LOAD_PATH" ]; then echo "brutal" > "$MOD_LOAD_PATH"; fi
if [ -f "$ETC_MODULES_PATH" ] && ! grep -qx "brutal" "$ETC_MODULES_PATH" 2>/dev/null; then
  echo "brutal" >> "$ETC_MODULES_PATH"
fi
sysctl -w net.core.default_qdisc=fq >/dev/null 2>&1 || true
IFACE=$(ip route show default 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="dev"){print $(i+1); exit}}')
if [ -n "$IFACE" ]; then
  CUR_QDISC=$(tc qdisc show dev "$IFACE" 2>/dev/null | head -n1)
  if ! echo "$CUR_QDISC" | grep -qE 'qdisc (fq|htb) '; then
    tc qdisc replace dev "$IFACE" root fq >/dev/null 2>&1 || true
  fi
  echo "default_iface=$IFACE qdisc=$(tc qdisc show dev "$IFACE" 2>/dev/null | head -n1)"
fi
`, modLoadPath, etcModulesPath)
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// --- 清理规则来自独立卸载脚本，两个入口读取同一份磁盘清单 ---
func buildBrutalUninstallScript(paths brutalHostPaths) string {
	return fmt.Sprintf(`set -eu
USR_SRC_DIR=%s
LIB_MODULES_DIR=%s
BRUTALCTL_PATH=%s
MOD_LOAD_PATH=%s
ETC_MODULES_PATH=%s
META_PATH=%s
PROC_MODULES_PATH=/proc/modules
host_cmd_available() { command -v "$1" >/dev/null 2>&1; }
run_host_cmd() { "$@"; }
%s
read_brutal_manifest || { echo "缺少完整自管清单，已保留模块" >&2; exit 1; }
remove_owned_brutal
`, shellSingleQuote(paths.usrSrcDir), shellSingleQuote(paths.libModulesDir),
		shellSingleQuote(paths.brutalctlPath), shellSingleQuote(paths.modulesLoadPath),
		shellSingleQuote(paths.etcModulesPath), shellSingleQuote(paths.profileMetaPath),
		scripts.BrutalCleanupShell())
}

func (m *Manager) runBrutalUninstall() {
	ctx, cancel := context.WithTimeout(m.taskCtx, 5*time.Minute)
	defer cancel()

	if os.Geteuid() != 0 {
		m.finishTask(errors.New("卸载内核模块需要 root 权限"), "")
		return
	}
	meta := readProfileMeta()
	if meta == nil || meta.ManagedBy != "w-ui" || meta.PreExisting == nil || *meta.PreExisting || len(meta.OwnedModules) == 0 {
		m.finishTask(errors.New("没有完整的 W-UI 自管模块清单，已保留主机模块"), "")
		return
	}
	cmd := buildBrutalUninstallScript(defaultBrutalHostPaths())
	m.updateTask(35, "按归属清单精准移除 W-UI 自管 Brutal 模块...", fmt.Sprintf("仅移除已登记版本 %s (%s)", meta.InstalledVer, meta.InstallMethod))
	if err := m.runLoggedShell(ctx, cmd); err != nil {
		m.finishTask(fmt.Errorf("卸载未完成（已保留清单便于核查/重试）: %w", err), "")
		return
	}
	m.controller.InvalidateCCCache()
	m.syncFirstPacket()
	_, stillLoaded, _ := ProbeBrutalModuleVersion()
	if stillLoaded {
		m.finishTask(errors.New("已移除清单内自管文件，但内核中 brutal 模块仍被活跃连接占用，断开活跃连接或重启后将彻底卸载"), "")
		return
	}
	m.finishTask(nil, fmt.Sprintf("W-UI 自管 TCP Brutal v%s 已按清单精准卸载，其他版本与系统默认拥塞控制保持不变", meta.InstalledVer))
}

func hasExistingBrutalArtifacts(kernelVer string) bool {
	if matches, err := filepath.Glob("/usr/src/tcp-brutal-*"); err == nil && len(matches) > 0 {
		return true
	}
	if kernelVer != "" && fileExists(filepath.Join("/lib/modules", kernelVer, "extra", "brutal.ko")) {
		return true
	}
	return fileExists(modulesLoadPath)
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

func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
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
	out, _ := runQuickCmdStatus(name, args...)
	return out
}

func runQuickCmdStatus(name string, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Stderr = io.Discard
	out, err := c.Output()
	if err != nil {
		return "", false
	}
	return string(out), true
}
