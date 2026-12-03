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
	"time"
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
				// Fallback to --system (procps) and then direct /proc/sys writes (BusyBox/minimal Linux).
				if out2, err2 := exec.Command("sysctl", "--system").CombinedOutput(); err2 == nil {
					return string(out) + "\n" + string(out2), nil
				}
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

func (t *Tuner) saveMeta(m persistedMeta) {
	if err := os.MkdirAll(t.backupDir, 0o750); err != nil {
		return
	}
	if b, err := json.MarshalIndent(m, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(t.backupDir, metaFileName), b, 0o600)
	}
}

// Detect inspects current kernel parameters, hardware profile, BDP derivation, archives, and active task without mutating state.
func (t *Tuner) Detect() Status {
	st := Status{
		Current: make(map[string]string, len(AllTunedKeys)),
	}
	if _, err := os.Stat(t.dropInPath); err == nil {
		st.Applied = true
	}
	if _, err := os.Stat(filepath.Join(t.backupDir, "sysctl.conf.bak")); err == nil {
		st.BackupExists = true
	} else if _, err := os.Stat(filepath.Join(t.backupDir, "sysctl_prev.json")); err == nil {
		st.BackupExists = true
	} else if _, err := os.Stat(t.archivePath(factoryArchiveID)); err == nil {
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
	st.Archives = t.ListArchives()
	st.ActiveTask = t.GetTaskStatus()
	return st
}

// Apply is the backward-compatible zero-argument entry point using TCPFit proxy defaults (role=proxy, RTT=150ms, BDP-derived).
func (t *Tuner) Apply() (string, error) {
	_, out, err := t.Tune(TuneOptions{Role: "proxy", RTTMs: 150})
	return out, err
}

// Tune backs up factory state (0000), derives 31 hardware- and BDP-matched kernel parameters,
// probes per-key kernel support, atomically writes the drop-in, applies sysctl + live FQ + initcwnd=32, and optionally saves an archive.
func (t *Tuner) Tune(opts TuneOptions) (DerivedPlan, string, error) {
	t.opMu.Lock()
	defer t.opMu.Unlock()

	if err := os.MkdirAll(t.backupDir, 0o750); err != nil {
		return DerivedPlan{}, "", fmt.Errorf("create backup dir: %w", err)
	}

	// 1. Preserve original sysctl.conf, sysctl_prev.json, and immutable 0000 factory archive once.
	backupPath := filepath.Join(t.backupDir, "sysctl.conf.bak")
	if _, err := os.Stat(backupPath); errors.Is(err, os.ErrNotExist) {
		if orig, readErr := os.ReadFile(t.sysctlConf); readErr == nil {
			if err := os.WriteFile(backupPath, orig, 0o600); err != nil {
				return DerivedPlan{}, "", fmt.Errorf("backup sysctl.conf: %w", err)
			}
		}
	}

	prevPath := filepath.Join(t.backupDir, "sysctl_prev.json")
	if _, err := os.Stat(prevPath); errors.Is(err, os.ErrNotExist) && t.readParam != nil {
		prev := make(map[string]string, len(AllTunedKeys))
		for _, k := range AllTunedKeys {
			if v := strings.TrimSpace(t.readParam(k)); v != "" {
				prev[k] = v
			}
		}
		if b, merr := json.MarshalIndent(prev, "", "  "); merr == nil {
			_ = os.WriteFile(prevPath, b, 0o600)
		}
	}
	_ = t.ensureFactoryArchive()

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
	tmpDropIn := t.dropInPath + ".tmp"
	if err := os.WriteFile(tmpDropIn, buf.Bytes(), 0o644); err != nil {
		return plan, "", fmt.Errorf("write temp drop-in tuning file: %w", err)
	}
	if err := os.Rename(tmpDropIn, t.dropInPath); err != nil {
		_ = os.Remove(tmpDropIn)
		return plan, "", fmt.Errorf("commit drop-in tuning file: %w", err)
	}

	var out string
	var err error
	if t.runApply != nil {
		out, err = t.runApply()
		if err != nil {
			// Try individual sysctl -w fallback for partial container kernels so valid keys still apply.
			if t.writeParam != nil {
				appliedAny := false
				for _, p := range plan.Params {
					if t.writeParam(p.Key, p.Value) == nil {
						appliedAny = true
					}
				}
				if !appliedAny {
					_ = os.Remove(t.dropInPath)
					return plan, out, fmt.Errorf("sysctl reload failed: %w", err)
				}
				out += "\n[fallback] applied supported keys individually"
			} else {
				_ = os.Remove(t.dropInPath)
				return plan, out, fmt.Errorf("sysctl reload failed: %w", err)
			}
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

	t.saveMeta(persistedMeta{
		Role:           plan.Role,
		BWMbps:         plan.BWMbps,
		RTTMs:          plan.RTTMs,
		EnableInitCWND: plan.EnableInitCWND,
		SkippedKeys:    skipped,
	})

	if strings.TrimSpace(opts.SaveName) != "" {
		if arch, aerr := t.SaveArchive(opts.SaveName, plan.Role, plan.BWMbps, plan.RTTMs); aerr == nil && arch != nil {
			notes = append(notes, fmt.Sprintf("saved archive #%s (%s)", arch.ID, arch.Name))
		}
	}

	if len(notes) > 0 {
		out = strings.TrimSpace(out + "\n" + strings.Join(notes, "\n"))
	}
	return plan, out, nil
}

// Shape configures persistent HTB + FQ egress shaping at rateMbit on the default NIC.
func (t *Tuner) Shape(rateMbit int) (string, error) {
	t.opMu.Lock()
	defer t.opMu.Unlock()
	_ = t.ensureFactoryArchive()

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
	t.opMu.Lock()
	defer t.opMu.Unlock()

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

// RollbackWithOptions removes W-UI drop-ins, restores backed-up sysctl parameters, clears shaper/initcwnd persistence,
// and optionally removes W-UI-owned swapfile when purgeSwap is true.
func (t *Tuner) RollbackWithOptions(purgeSwap bool) (string, error) {
	t.opMu.Lock()
	defer t.opMu.Unlock()

	if err := os.Remove(t.dropInPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("remove drop-in tuning file: %w", err)
	}
	_ = os.Remove(filepath.Join(t.backupDir, metaFileName))

	backupPath := filepath.Join(t.backupDir, "sysctl.conf.bak")
	if orig, err := os.ReadFile(backupPath); err == nil {
		if writeErr := os.WriteFile(t.sysctlConf, orig, 0o644); writeErr != nil {
			return "", fmt.Errorf("restore sysctl.conf: %w", writeErr)
		}
	}

	// Restore live kernel params from 0000 factory archive or legacy sysctl_prev.json
	if t.writeParam != nil {
		restored := false
		if b, err := os.ReadFile(t.archivePath(factoryArchiveID)); err == nil {
			var arch ArchiveEntry
			if json.Unmarshal(b, &arch) == nil && len(arch.SysctlValues) > 0 {
				for _, k := range AllTunedKeys {
					if v, ok := arch.SysctlValues[k]; ok && v != "" {
						_ = t.writeParam(k, v)
					}
				}
				restored = true
			}
		}
		if !restored {
			prevPath := filepath.Join(t.backupDir, "sysctl_prev.json")
			if b, err := os.ReadFile(prevPath); err == nil {
				var prev map[string]string
				if json.Unmarshal(b, &prev) == nil {
					for _, k := range AllTunedKeys {
						if v, ok := prev[k]; ok && v != "" {
							_ = t.writeParam(k, v)
						}
					}
				}
			}
		}
	}

	if !t.dryRunSystem {
		removeQdiscSystemdUnit()
		removeInitCWND()
		iface := detectDefaultIface()
		clearRootQdisc(iface)
		if purgeSwap {
			t.purgeOwnedSwap()
		}
	}

	var out string
	var err error
	if t.runApply != nil {
		// Note: dropInPath is deleted, so reload system sysctl cleanly
		if t.dryRunSystem {
			out, err = t.runApply()
		} else if _, lpErr := exec.LookPath("sysctl"); lpErr == nil {
			out, err = runCmdTimeout(10*time.Second, "sysctl", "--system")
			if err != nil {
				// BusyBox sysctl (Alpine) does not support `--system`; live keys were already restored via writeParam above.
				if _, pErr := os.Stat(t.sysctlConf); pErr == nil {
					out2, _ := runCmdTimeout(10*time.Second, "sysctl", "-p", t.sysctlConf)
					out = strings.TrimSpace(out2)
				} else {
					out = "sysctl parameters restored directly via /proc/sys"
				}
				err = nil
			}
		}
		if err != nil {
			return out, fmt.Errorf("sysctl rollback reload failed: %w", err)
		}
	}
	return out, nil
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
	if applied == 0 && len(errs) > 0 {
		return strings.Join(errs, "\n"), errors.New("direct /proc/sys write failed for all keys")
	}
	return fmt.Sprintf("[direct /proc/sys] applied %d keys", applied), nil
}
