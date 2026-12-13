package sysctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"w-ui/pkg/sysenv"
)

const (
	defaultDropInPath = "/etc/sysctl.d/99-w-ui-tuning.conf"
	defaultSysctlConf = "/etc/sysctl.conf"
	metaFileName      = "tcpfit-meta.json"
)

type persistedMeta struct {
	Role           string   `json:"role"`
	BWMbps         int      `json:"bw_mbps"`
	RTTMs          int      `json:"rtt_ms"`
	EnableInitCWND bool     `json:"enable_initcwnd"`
	SkippedKeys    []string `json:"skipped_keys,omitempty"`
}

// Status reports current detected kernel parameters, TCPFit hardware profile, derived plan, archives, and live task state.
type Status struct {
	Applied      bool              `json:"applied"`
	BackupExists bool              `json:"backup_exists"`
	Current      map[string]string `json:"current"`
	Profile      MachineProfile    `json:"profile"`
	Derived      DerivedPlan       `json:"derived"`
	SkippedKeys  []string          `json:"skipped_keys,omitempty"`
	Archives     []ArchiveSummary  `json:"archives,omitempty"`
	ActiveTask   *TaskState        `json:"active_task,omitempty"`
}

// Tuner manages the full TCPFit Detect -> Derive -> Backup -> Apply -> Shape -> Sweep -> Verify -> Archive -> Rollback engine.
type Tuner struct {
	dropInPath   string
	sysctlConf   string
	backupDir    string
	dryRunSystem bool // true in unit tests to skip live tc/ip/modprobe system calls
	runApply     func() (string, error)
	readParam    func(key string) string
	writeParam   func(key, val string) error

	opMu         sync.Mutex
	taskMu       sync.Mutex
	activeTask   *TaskState
	activeCancel context.CancelFunc
	taskDone     chan struct{}
	sink         nativeSink
}

// NewTuner initializes a production Tuner writing to /etc/sysctl.d/99-w-ui-tuning.conf and backing up under backupDir.
func NewTuner(backupDir string) *Tuner {
	return &Tuner{
		dropInPath: defaultDropInPath,
		sysctlConf: defaultSysctlConf,
		backupDir:  backupDir,
		runApply: func() (string, error) {
			if _, err := exec.LookPath("sysctl"); err != nil {
				return applySysctlDropInDirect(defaultDropInPath)
			}
			// Apply our dedicated drop-in directly so unrelated broken sysctl.d files elsewhere on the VPS cannot block W-UI.
			out, err := exec.Command("sysctl", "-p", defaultDropInPath).CombinedOutput()
			if err != nil {
				// --- 只回退到本面板的参数，避免重载系统其他配置 ---
				out3, err3 := applySysctlDropInDirect(defaultDropInPath)
				return string(out) + "\n" + out3, err3
			}
			return string(out), nil
		},
		readParam: readProcSysctl,
		writeParam: func(key, val string) error {
			if _, err := exec.LookPath("sysctl"); err == nil {
				if err := exec.Command("sysctl", "-w", fmt.Sprintf("%s=%s", key, val)).Run(); err == nil {
					return nil
				}
			}
			return writeProcSysctl(key, val)
		},
	}
}

func (t *Tuner) loadMeta() persistedMeta {
	var m persistedMeta
	if b, err := os.ReadFile(filepath.Join(t.backupDir, metaFileName)); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	if m.Role == "" {
		m.Role = "proxy"
	}
	if m.RTTMs <= 0 {
		m.RTTMs = 150
	}
	return m
}

func (t *Tuner) saveMeta(m persistedMeta) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return sysenv.WriteFileAtomic(filepath.Join(t.backupDir, metaFileName), b, 0600)
}

// Detect inspects current kernel parameters, hardware profile, BDP derivation, archives, and active task without mutating state.
func (t *Tuner) Detect() Status {
	t.opMu.Lock()
	defer t.opMu.Unlock()
	st := Status{
		Current: make(map[string]string, len(AllTunedKeys)),
	}
	if _, err := os.Stat(t.dropInPath); err == nil {
		st.Applied = true
	}
	if _, err := t.factoryBaseline(); err == nil {
		st.BackupExists = true
	}

	if t.readParam != nil {
		for _, k := range AllTunedKeys {
			st.Current[k] = t.readParam(k)
		}
		if sw := t.readParam("vm.swappiness"); sw != "" {
			st.Current["vm.swappiness"] = sw
		}
	}

	var prof MachineProfile
	if t.dryRunSystem {
		prof = MachineProfile{RAMMB: 1024, Cores: 2, BBRAvailable: true, Iface: "eth0", ActiveQdisc: "fq", IsRoot: true}
	} else {
		prof = t.detectMachineProfile()
	}
	st.Profile = prof

	meta := t.loadMeta()
	bw := meta.BWMbps
	if bw <= 0 {
		if prof.ShaperRateMbit > 0 {
			bw = prof.ShaperRateMbit
		} else if prof.LinkMbps > 0 && prof.LinkMbps <= 10000 {
			bw = prof.LinkMbps
		} else {
			bw = 1000
		}
	}
	enableIC := meta.EnableInitCWND
	if !st.Applied {
		enableIC = true
	}
	st.Derived = DeriveParams(TuneOptions{
		Role:           meta.Role,
		BWMbps:         bw,
		RTTMs:          meta.RTTMs,
		EnableInitCWND: &enableIC,
	}, prof.RAMMB, prof.BBRAvailable)
	st.SkippedKeys = meta.SkippedKeys
	st.Archives = t.listArchives(ArchiveEntry{
		ArchiveSummary: ArchiveSummary{ShaperRateMbit: prof.ShaperRateMbit, InitCWND: prof.InitCWND},
		SysctlValues:   st.Current, InitRWND: &prof.InitRWND,
	})
	st.ActiveTask = t.GetTaskStatus()
	return st
}

// Apply is the backward-compatible zero-argument entry point using TCPFit proxy defaults (role=proxy, RTT=150ms, BDP-derived).
func (t *Tuner) Apply() (string, error) {
	_, out, err := t.Tune(TuneOptions{Role: "proxy", RTTMs: 150})
	return out, err
}

// --- 启动任务和手动变更都先拿 opMu，再查 taskMu。任务收尾前不允许保存临时队列 ---
func (t *Tuner) lockManual() error {
	t.opMu.Lock()
	t.taskMu.Lock()
	busy := t.activeCancel != nil && t.activeTask.Mode != "verify"
	t.taskMu.Unlock()
	if busy {
		t.opMu.Unlock()
		return errors.New("TCPFit 正在调整或恢复队列，请在任务结束后重试")
	}
	return nil
}

// Tune backs up factory state (0000), derives 31 hardware- and BDP-matched kernel parameters,
// probes per-key kernel support, atomically writes the drop-in, applies sysctl + live FQ + initcwnd=32, and optionally saves an archive.
func (t *Tuner) Tune(opts TuneOptions) (DerivedPlan, string, error) {
	if err := t.lockManual(); err != nil {
		return DerivedPlan{}, "", err
	}
	defer t.opMu.Unlock()
	return t.tuneLocked(opts)
}

func (t *Tuner) tuneLocked(opts TuneOptions) (DerivedPlan, string, error) {
	if err := os.MkdirAll(t.backupDir, 0o750); err != nil {
		return DerivedPlan{}, "", fmt.Errorf("create backup dir: %w", err)
	}

	// --- 系统主文件只备份，回滚时仅还原面板管理的参数 ---
	backupPath := filepath.Join(t.backupDir, "sysctl.conf.bak")
	if _, err := os.Stat(backupPath); errors.Is(err, os.ErrNotExist) {
		if orig, readErr := os.ReadFile(t.sysctlConf); readErr == nil {
			if err := sysenv.WriteFileAtomic(backupPath, orig, 0o600); err != nil {
				return DerivedPlan{}, "", fmt.Errorf("backup sysctl.conf: %w", err)
			}
		}
	}

	if err := t.ensureFactoryArchive(); err != nil {
		return DerivedPlan{}, "", fmt.Errorf("保存出厂基线失败: %w", err)
	}

	// 2. Profile hardware & load tcp_bbr module if available.
	var prof MachineProfile
	bbrAvail := true
	if t.dryRunSystem {
		prof = MachineProfile{RAMMB: 1024, Cores: 2, BBRAvailable: true, Iface: "eth0"}
	} else {
		prof = t.detectMachineProfile()
		bbrAvail = ensureBBRModule(t.readParam)
		prof.BBRAvailable = bbrAvail
	}

	if opts.BWMbps <= 0 {
		if prof.ShaperRateMbit > 0 {
			opts.BWMbps = prof.ShaperRateMbit
		} else if prof.LinkMbps > 0 && prof.LinkMbps <= 10000 {
			opts.BWMbps = prof.LinkMbps
		} else {
			opts.BWMbps = 1000
		}
	}
	plan := DeriveParams(opts, prof.RAMMB, bbrAvail)

	// 3. Build atomic drop-in with per-key kernel support probe so unsupported keys are commented out cleanly.
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# Managed by W-UI TCPFit Engine (role=%s bw=%dMbps rtt=%dms ram=%dMB bdp=%dB)\n",
		plan.Role, plan.BWMbps, plan.RTTMs, plan.RAMMB, plan.BDPBytes)
	fmt.Fprintf(&buf, "# Safe to rollback to 0000 factory baseline at any time via W-UI panel.\n\n")

	var skipped []string
	for _, p := range plan.Params {
		supported := true
		if !t.dryRunSystem {
			procPath := filepath.Join("/proc/sys", strings.ReplaceAll(p.Key, ".", string(os.PathSeparator)))
			if _, statErr := os.Stat(procPath); statErr != nil {
				supported = false
			}
		}
		if !supported {
			skipped = append(skipped, p.Key)
			fmt.Fprintf(&buf, "# [skipped: unsupported on this kernel] %s = %s\n", p.Key, p.Value)
			continue
		}
		fmt.Fprintf(&buf, "# %s - %s\n%s = %s\n", p.Label, p.Note, p.Key, p.Value)
	}

	// Preserve vm.swappiness=10 if swap hardening was enabled
	if _, err := os.Stat(filepath.Join(t.backupDir, swapMarkerFile)); err == nil {
		buf.WriteString("\n# Low-RAM Swap hardening\nvm.swappiness = 10\n")
	}

	if err := os.MkdirAll(filepath.Dir(t.dropInPath), 0o755); err != nil {
		return plan, "", fmt.Errorf("ensure sysctl.d dir: %w", err)
	}
	before, err := t.captureConfig()
	if err != nil {
		return plan, "", err
	}
	if err := sysenv.WriteFileAtomic(t.dropInPath, buf.Bytes(), 0644); err != nil {
		return plan, "", fmt.Errorf("保存调优配置失败: %w", err)
	}
	var out string
	if t.runApply != nil {
		out, err = t.runApply()
		if err != nil {
			// --- 保留受限容器的逐项回退能力。全部失败时恢复上一次可用配置 ---
			appliedAny := false
			if t.writeParam != nil {
				for _, p := range plan.Params {
					if t.writeParam(p.Key, p.Value) == nil {
						appliedAny = true
					}
				}
			}
			if !appliedAny {
				return plan, out, t.undoConfig(before, fmt.Errorf("sysctl reload failed: %w", err))
			}
			out += "\n[fallback] applied supported keys individually"
		}
	}

	var notes []string
	if !t.dryRunSystem {
		// Activate pure FQ on live NIC immediately if no HTB shaper is active
		if prof.ShaperRateMbit == 0 && prof.HasTC {
			if qErr := setPureFQ(prof.Iface, prof.RxQueues); qErr != nil {
				notes = append(notes, "live qdisc warning: "+qErr.Error())
			} else {
				notes = append(notes, fmt.Sprintf("live qdisc set to fq on %s", prof.Iface))
			}
		}
		// Apply or reset initcwnd/initrwnd=32 on default route
		if plan.EnableInitCWND {
			if rErr := applyInitCWND(32, 32); rErr != nil {
				notes = append(notes, "initcwnd note: "+rErr.Error())
			} else {
				notes = append(notes, "default route initcwnd=32 initrwnd=32 applied & persisted")
			}
		} else {
			removeInitCWND()
			notes = append(notes, "default route initcwnd reset to kernel default")
		}
	}

	if err := t.saveMeta(persistedMeta{
		Role:           plan.Role,
		BWMbps:         plan.BWMbps,
		RTTMs:          plan.RTTMs,
		EnableInitCWND: plan.EnableInitCWND,
		SkippedKeys:    skipped,
	}); err != nil {
		return plan, out, fmt.Errorf("调优已应用，保存调优信息失败: %w", err)
	}

	if strings.TrimSpace(opts.SaveName) != "" {
		arch, err := t.saveArchiveLocked(opts.SaveName, plan.Role, plan.BWMbps, plan.RTTMs)
		if err != nil {
			return plan, out, fmt.Errorf("调优已应用，保存存档失败: %w", err)
		}
		notes = append(notes, fmt.Sprintf("saved archive #%s (%s)", arch.ID, arch.Name))
	}

	if len(notes) > 0 {
		out = strings.TrimSpace(out + "\n" + strings.Join(notes, "\n"))
	}
	return plan, out, nil
}

// Shape configures persistent HTB + FQ egress shaping at rateMbit on the default NIC.
func (t *Tuner) Shape(rateMbit int) (string, error) {
	if err := t.lockManual(); err != nil {
		return "", err
	}
	defer t.opMu.Unlock()
	if err := t.ensureFactoryArchive(); err != nil {
		return "", err
	}
	return t.shapeLocked(rateMbit)
}

func (t *Tuner) shapeLocked(rateMbit int) (string, error) {
	iface := detectDefaultIface()
	if err := applyHTBShaper(iface, rateMbit); err != nil {
		return "", err
	}
	writeQdiscSystemdUnit(iface, rateMbit)
	burst := CalcBurst(rateMbit)
	return fmt.Sprintf("已在网卡 %s 上应用持久化 HTB + FQ 出向整形：%d Mbit (burst %d B)", iface, rateMbit, burst), nil
}

// ShapeOff removes HTB egress shaping and restores clean multi-queue-aware pure FQ pacing.
func (t *Tuner) ShapeOff() (string, error) {
	if err := t.lockManual(); err != nil {
		return "", err
	}
	defer t.opMu.Unlock()
	if err := t.ensureFactoryArchive(); err != nil {
		return "", err
	}
	return t.shapeOffLocked()
}

func (t *Tuner) shapeOffLocked() (string, error) {
	iface := detectDefaultIface()
	_, rxQ, _ := detectNICDetails(iface)
	removeQdiscSystemdUnit()
	if err := setPureFQ(iface, rxQ); err != nil {
		return "", err
	}
	return fmt.Sprintf("已移除网卡 %s 上的出向限速整形并恢复纯 FQ 调度", iface), nil
}

// Rollback restores the original kernel configuration (0000 factory baseline) without removing Swap.
func (t *Tuner) Rollback() (string, error) {
	return t.RollbackWithOptions(false)
}

func readProcSysctl(key string) string {
	p := filepath.Join("/proc/sys", strings.ReplaceAll(key, ".", string(os.PathSeparator)))
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeProcSysctl(key, val string) error {
	p := filepath.Join("/proc/sys", strings.ReplaceAll(key, ".", string(os.PathSeparator)))
	return os.WriteFile(p, []byte(strings.TrimSpace(val)+"\n"), 0o644)
}

func applySysctlDropInDirect(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var applied int
	var errs []string
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		k := strings.TrimSpace(parts[0])
		v := strings.TrimSpace(parts[1])
		if k == "" {
			continue
		}
		if werr := writeProcSysctl(k, v); werr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", k, werr))
		} else {
			applied++
		}
	}
	if len(errs) > 0 {
		return strings.Join(errs, "\n"), fmt.Errorf("有 %d 个内核参数写入失败", len(errs))
	}
	return fmt.Sprintf("[direct /proc/sys] applied %d keys", applied), nil
}
