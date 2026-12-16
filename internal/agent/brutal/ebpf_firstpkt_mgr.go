package brutal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const firstPktOwnerFileName = "firstpkt-owner.json"

type firstPacketStatus struct {
	StatsReady      bool
	Active          bool
	Degraded        bool
	Ifaces          []string
	ActivePortCount int
	Counters        firstPacketCounters
	AttachedAt      string
	LastError       string
}

type firstPktLinkDesc struct {
	Index int
	Name  string
	HasFQ bool
}

type firstPktFilterDesc struct {
	LinkIndex int
	Priority  uint16
	Handle    uint32
	Name      string
	ProgID    uint32
	Type      string
}

type firstPktOwnerRecord struct {
	PID         int    `json:"pid"`
	ProgID      uint32 `json:"prog_id"`
	LinkIndices []int  `json:"link_indices"`
	UpdatedAt   string `json:"updated_at"`
	Released    bool   `json:"released,omitempty"` // 旧实例已关闭，仅留下待清理的过滤器
}

type attachedTCFilter struct {
	linkIndex int
	linkName  string
	filter    firstPktFilterDesc
}

// firstPktBackend abstracts Linux netlink + BPF syscalls so the full TC ownership,
// multi-instance, failure-retention, and port-reconciliation state machine can be
// verified deterministically offline without touching the host kernel (B06).
type firstPktBackend interface {
	IsRoot() bool
	PID() int
	ProcessAlive(pid int) bool
	DiscoverDefaultLinks() ([]firstPktLinkDesc, error)
	ListFilters(linkIndex int) ([]firstPktFilterDesc, error)
	EnsureClsact(linkIndex int) error
	LoadProgram(name string) (progFD int, progID uint32, err error)
	FilterAdd(linkIndex int, progFD int, progID uint32) error
	FilterDel(linkIndex int, flt firstPktFilterDesc) error
	WriteConfig(cfg firstPacketRuntimeConfig) error
	PutPort(port uint32) error
	DeletePort(port uint32) error
	ReadStats() (firstPacketCounters, error)
	CloseRuntime()
}

// firstPacketAccelerator manages W-UI's built-in TC eBPF first-packet dual-send hook.
// Fixes K01/K03/K04/K08/B05/B06/F08/F14: PID+ProgID instance ownership, permanent Close() fence,
// explicit armed gate blocking UpdateRuntimeBudget when disarmed/failed, separate error buckets
// so unrelated budget writes never clear port/detach/owner errors, and never blind-deleting on
// ListFilters failure (because Linux netlink@v1.3.1 FilterDel does not match TCA_BPF_ID).
type firstPacketAccelerator struct {
	mu             sync.Mutex
	dataDir        string
	backend        firstPktBackend
	closed         bool // F14: permanent fence set by Close()
	armed          bool // F08: true ONLY when attached + config + ports are cleanly synced
	progFD         int
	progID         uint32
	attached       []attachedTCFilter
	activePorts    map[uint32]struct{}
	attachedAt     time.Time
	lastCfg        firstPacketRuntimeConfig
	hasCfg         bool
	attachWarnings []string
	capNotice      string
	blockedReason  string
	attachErr      string
	portsErr       string
	budgetErr      string
	ownerErr       string
	detachErr      string
	degraded       bool
	lastErr        string
	orphanSwept    bool
}

func (f *firstPacketAccelerator) rebuildStatusLocked() {
	var parts []string
	for _, s := range []string{f.detachErr, f.attachErr, f.portsErr, f.budgetErr, f.ownerErr, f.capNotice} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	parts = append(parts, f.attachWarnings...)
	if len(parts) > 0 {
		f.degraded = true
		f.lastErr = strings.Join(parts, "；")
		return
	}
	f.degraded = false
	f.lastErr = f.blockedReason
}

func newFirstPacketAcceleratorWithBackend(dataDir string, backend firstPktBackend) *firstPacketAccelerator {
	return &firstPacketAccelerator{
		dataDir:     strings.TrimSpace(dataDir),
		backend:     backend,
		progFD:      -1,
		activePorts: make(map[uint32]struct{}),
	}
}

func isOwnedFirstPktFilterDesc(flt firstPktFilterDesc, expectedProgID uint32) bool {
	if flt.Type != "bpf" {
		return false
	}
	if flt.Priority != firstPktTCPrio || flt.Handle != firstPktTCHandle || flt.Name != firstPktFilterName {
		return false
	}
	if expectedProgID > 0 {
		return flt.ProgID == expectedProgID
	}
	return true
}

func (f *firstPacketAccelerator) ownerFilePath() string {
	if f.dataDir == "" {
		return ""
	}
	return filepath.Join(f.dataDir, firstPktOwnerFileName)
}

func (f *firstPacketAccelerator) readOwnerRecord() (*firstPktOwnerRecord, error) {
	p := f.ownerFilePath()
	if p == "" {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var rec firstPktOwnerRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (f *firstPacketAccelerator) writeOwnerRecordLocked() error {
	p := f.ownerFilePath()
	if p == "" || f.backend == nil || f.progID == 0 || len(f.attached) == 0 {
		f.ownerErr = ""
		return nil
	}
	linkIndices := make([]int, 0, len(f.attached))
	for _, a := range f.attached {
		linkIndices = append(linkIndices, a.linkIndex)
	}
	rec := firstPktOwnerRecord{
		PID:         f.backend.PID(),
		Released:    f.closed,
		ProgID:      f.progID,
		LinkIndices: linkIndices,
		UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	b, err := json.Marshal(rec)
	if err != nil {
		f.ownerErr = fmt.Sprintf("序列化首包双发归属记录失败: %v", err)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		f.ownerErr = fmt.Sprintf("创建首包双发归属目录失败: %v", err)
		return err
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		f.ownerErr = fmt.Sprintf("写入首包双发归属文件失败: %v", err)
		return err
	}
	f.ownerErr = ""
	return nil
}

func (f *firstPacketAccelerator) clearOwnerRecordLocked() {
	p := f.ownerFilePath()
	if p == "" {
		f.ownerErr = ""
		return
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		f.ownerErr = fmt.Sprintf("清理首包双发归属文件失败: %v", err)
		return
	}
	f.ownerErr = ""
}

// --- 仅清理旧进程退出或实例关闭时交接的过滤器，核对程序 ID 后处理 ---
func (f *firstPacketAccelerator) sweepOrphanedFirstPktFiltersLocked() error {
	if f.backend == nil || !f.backend.IsRoot() {
		return nil
	}
	rec, err := f.readOwnerRecord()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			f.orphanSwept = true
			return nil
		}
		return fmt.Errorf("读取首包双发归属记录失败: %w", err)
	}
	if rec.PID <= 0 || rec.ProgID == 0 {
		f.clearOwnerRecordLocked()
		f.orphanSwept = true
		return nil
	}
	// --- 同进程重建节点时只接管已明确交出的规则，仍逐接口核对程序 ID ---
	if !rec.Released && f.backend.ProcessAlive(rec.PID) {
		f.orphanSwept = true
		return nil
	}

	linkSet := make(map[int]struct{}, len(rec.LinkIndices)+2)
	for _, idx := range rec.LinkIndices {
		if idx > 0 {
			linkSet[idx] = struct{}{}
		}
	}
	if links, derr := f.backend.DiscoverDefaultLinks(); derr == nil {
		for _, lnk := range links {
			linkSet[lnk.Index] = struct{}{}
		}
	}

	var errs []string
	for linkIdx := range linkSet {
		flts, lerr := f.backend.ListFilters(linkIdx)
		if lerr != nil {
			errs = append(errs, fmt.Sprintf("查询接口 #%d TC 规则失败: %v", linkIdx, lerr))
			continue
		}
		for _, flt := range flts {
			if isOwnedFirstPktFilterDesc(flt, rec.ProgID) {
				if derr := f.backend.FilterDel(linkIdx, flt); derr != nil {
					errs = append(errs, fmt.Sprintf("清理接口 #%d 残留规则 (prog_id=%d) 失败: %v", linkIdx, rec.ProgID, derr))
				}
			}
		}
	}
	if len(errs) > 0 {
		// Do NOT mark orphanSwept or remove owner file until cleanup succeeds!
		return errors.New(strings.Join(errs, "；"))
	}
	f.clearOwnerRecordLocked()
	f.orphanSwept = true
	return nil
}

func (f *firstPacketAccelerator) Sync(enabled bool, ports []int, poolMbps float64, protecting bool, blockedReason string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.closed || f.backend == nil {
		return
	}

	if !enabled || blockedReason != "" || len(ports) == 0 {
		f.armed = false
		f.blockedReason = blockedReason
		f.capNotice = ""
		f.attachErr = ""
		f.portsErr = ""
		f.budgetErr = ""
		detErr := f.detachLocked()
		if !f.orphanSwept && f.backend.IsRoot() {
			if sweepErr := f.sweepOrphanedFirstPktFiltersLocked(); sweepErr != nil && detErr == nil {
				detErr = sweepErr
			}
		}
		if detErr != nil {
			f.detachErr = detErr.Error()
		} else {
			f.detachErr = ""
		}
		f.rebuildStatusLocked()
		return
	}

	f.blockedReason = ""

	if !f.backend.IsRoot() {
		f.armed = false
		if detErr := f.detachLocked(); detErr != nil {
			f.detachErr = detErr.Error()
		} else {
			f.detachErr = ""
		}
		f.attachErr = "开启首包双发秒开需要 root 权限"
		f.rebuildStatusLocked()
		return
	}

	// Clean up ONLY our own dead-PID orphan record before attaching/verifying.
	if !f.orphanSwept {
		if sweepErr := f.sweepOrphanedFirstPktFiltersLocked(); sweepErr != nil {
			f.armed = false
			f.detachErr = sweepErr.Error()
			f.rebuildStatusLocked()
			return
		}
	}

	// Verify live egress interfaces & exact ProgID filter presence on every reconcile (B06/K08).
	if f.progFD >= 0 && len(f.attached) > 0 {
		if !f.verifyAttachedLinksMatchDefaultLocked() {
			f.armed = false
			if detErr := f.detachLocked(); detErr != nil {
				f.detachErr = detErr.Error()
				f.rebuildStatusLocked()
				return
			}
			f.detachErr = ""
		}
	}

	if f.progFD < 0 || len(f.attached) == 0 {
		if err := f.attachLocked(); err != nil {
			f.armed = false
			if detErr := f.detachLocked(); detErr != nil {
				f.detachErr = detErr.Error()
			}
			f.attachErr = err.Error()
			f.rebuildStatusLocked()
			return
		}
	}
	f.attachErr = ""
	f.detachErr = ""

	// B06: If desired ports exceed map capacity (1024), deterministically cap to 1024 AND
	// still run reconcilePortsLocked so stale ports are ALWAYS evicted first!
	// --- 控制器已按监听端口去重并排序 ---
	selected := selectedFirstPacketPorts(ports)
	desiredSet := make(map[uint32]struct{}, len(selected))
	for _, port := range selected {
		desiredSet[uint32(port)] = struct{}{}
	}
	skippedCount := len(ports) - len(selected)
	if skippedCount > 0 {
		f.capNotice = fmt.Sprintf("加速端口数 (%d) 超出内置首包双发容量上限 (%d)，已撤销失效端口并忽略超出上限的 %d 个端口", len(ports), firstPktPortsMapMaxEntries, skippedCount)
	} else {
		f.capNotice = ""
	}

	portsChanged := !portSetsEqual(f.activePorts, desiredSet)
	rtCfg := defaultFirstPacketConfig(poolMbps, protecting)

	// --- 先暂停复制再换端口，写零失败时尝试卸下本实例的过滤器 ---
	if portsChanged && len(f.activePorts) > 0 {
		f.armed = false
		if err := f.writeConfigLocked(firstPacketRuntimeConfig{}); err != nil {
			f.stopAfterBudgetErrorLocked(err)
			return
		}
		f.budgetErr = ""
	}

	if err := f.reconcilePortsLocked(desiredSet); err != nil {
		// R04/F08: Keep portsErr latched & disarmed; kernel config_map is already zeroed (or fresh zero)
		// so neither stale nor partial ports can duplicate packets while degraded.
		f.armed = false
		f.portsErr = err.Error()
		f.rebuildStatusLocked()
		return
	}
	f.portsErr = ""

	if err := f.applyBudgetLocked(rtCfg); err != nil {
		f.armed = false
		return
	}
	f.armed = true
}

func portSetsEqual(a, b map[uint32]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

// NeedsFullResync reports whether the accelerator is disarmed with a latched port/budget/detach error
// that warrants a bounded full Sync retry once transient kernel map faults recover (R04).
func (f *firstPacketAccelerator) NeedsFullResync() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.closed && !f.armed && (f.portsErr != "" || f.detachErr != "" || f.budgetErr != "")
}

// UpdateRuntimeBudget hot-updates config_map without detaching TC filters (B05/K04/F08/R04).
// Refuses to arm or write active budget when closed or disarmed; when still attached in kernel
// while disarmed, returns an explicit error (NEVER nil) so Controller does NOT falsely record
// protection as applied, while attempting fail-safe zeroing if any non-zero budget remained.
func (f *firstPacketAccelerator) UpdateRuntimeBudget(poolMbps float64, protecting bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.backend == nil || f.progFD < 0 || len(f.attached) == 0 {
		return nil
	}
	if !f.armed {
		if f.hasCfg && (f.lastCfg.BudgetBytesPerSec != 0 || f.lastCfg.DataEnabled != 0) {
			_ = f.writeConfigLocked(firstPacketRuntimeConfig{DataEnabled: 0, BudgetBytesPerSec: 0})
		}
		return errors.New("首包双发处于降级未就绪状态，保护/预算更新未应用，等待完整同步恢复")
	}
	next := defaultFirstPacketConfig(poolMbps, protecting)
	if f.hasCfg && next == f.lastCfg && f.budgetErr == "" {
		return nil
	}
	return f.applyBudgetLocked(next)
}

// --- 缩额或停止数据副本失败时，旧配置仍在内核中。按原归属精确卸载后再完整同步 ---
func (f *firstPacketAccelerator) applyBudgetLocked(next firstPacketRuntimeConfig) error {
	if err := f.writeConfigLocked(next); err != nil {
		if f.hasCfg && (next.BudgetBytesPerSec < f.lastCfg.BudgetBytesPerSec || next.DataEnabled < f.lastCfg.DataEnabled) {
			f.stopAfterBudgetErrorLocked(err)
		} else {
			f.budgetErr = err.Error()
			f.rebuildStatusLocked()
		}
		return err
	}
	f.budgetErr = ""
	f.rebuildStatusLocked()
	return nil
}

func (f *firstPacketAccelerator) stopAfterBudgetErrorLocked(err error) {
	detErr := f.detachLocked()
	f.detachErr = ""
	if len(f.attached) > 0 && detErr != nil {
		f.detachErr = fmt.Sprintf("旧规则可能仍生效，卸载过滤器失败: %v", detErr)
	}
	f.budgetErr = fmt.Sprintf("双发预算更新失败，等待重新同步: %v", err)
	f.rebuildStatusLocked()
}

func (f *firstPacketAccelerator) Stats() firstPacketStatus {
	f.mu.Lock()
	defer f.mu.Unlock()

	st := firstPacketStatus{
		Active:          f.progFD >= 0 && len(f.attached) > 0,
		Degraded:        f.degraded,
		ActivePortCount: len(f.activePorts),
		LastError:       f.lastErr,
	}
	if !f.attachedAt.IsZero() && st.Active {
		st.AttachedAt = f.attachedAt.UTC().Format(time.RFC3339Nano)
	}
	if len(f.attached) > 0 {
		st.Ifaces = make([]string, 0, len(f.attached))
		for _, a := range f.attached {
			st.Ifaces = append(st.Ifaces, a.linkName)
		}
	}
	if f.backend != nil && f.progFD >= 0 {
		if counters, err := f.backend.ReadStats(); err == nil {
			st.Counters = counters
			st.StatsReady = true
		}
	}
	return st
}

func (f *firstPacketAccelerator) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	// F14: Permanently fence future Sync and UpdateRuntimeBudget calls even if detach fails.
	if f.closed {
		return
	}
	f.closed = true
	f.armed = false
	if f.backend == nil {
		return
	}
	if err := f.detachLocked(); err != nil {
		f.detachErr = err.Error()
		if f.progFD >= 0 {
			// 终止实例不再重试，过滤器引用由下一实例根据归属记录释放。
			f.backend.CloseRuntime()
			f.progFD = -1
		}
	} else {
		f.detachErr = ""
	}
	f.rebuildStatusLocked()
}

func (f *firstPacketAccelerator) writeConfigLocked(cfg firstPacketRuntimeConfig) error {
	if f.backend == nil || f.progFD < 0 {
		return nil
	}
	if err := f.backend.WriteConfig(cfg); err != nil {
		return fmt.Errorf("更新首包双发预算配置失败: %w", err)
	}
	f.lastCfg = cfg
	f.hasCfg = true
	return nil
}

func (f *firstPacketAccelerator) verifyAttachedLinksMatchDefaultLocked() bool {
	ifaces, err := f.backend.DiscoverDefaultLinks()
	if err != nil || len(ifaces) == 0 {
		return false
	}
	want := make(map[int]struct{}, len(ifaces))
	for _, lnk := range ifaces {
		want[lnk.Index] = struct{}{}
	}
	if len(want) != len(f.attached) {
		return false
	}
	for _, a := range f.attached {
		if _, ok := want[a.linkIndex]; !ok {
			return false
		}
		flts, lerr := f.backend.ListFilters(a.linkIndex)
		if lerr != nil {
			return false
		}
		found := false
		for _, flt := range flts {
			if isOwnedFirstPktFilterDesc(flt, f.progID) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (f *firstPacketAccelerator) attachLocked() error {
	if len(f.attached) > 0 || f.progFD >= 0 {
		if err := f.detachLocked(); err != nil {
			return err
		}
	}

	ifaces, err := f.backend.DiscoverDefaultLinks()
	if err != nil || len(ifaces) == 0 {
		if err != nil {
			return fmt.Errorf("未找到可用出口网卡: %w", err)
		}
		return errors.New("未找到可用默认出口网卡")
	}

	progFD, progID, err := f.backend.LoadProgram(firstPktFilterName)
	if err != nil {
		return err
	}
	f.progFD = progFD
	f.progID = progID

	var warnings []string
	for _, lnk := range ifaces {
		flts, lerr := f.backend.ListFilters(lnk.Index)
		if lerr != nil {
			warnings = append(warnings, fmt.Sprintf("%s 查询现有 TC 规则失败 (%v)，已跳过挂载", lnk.Name, lerr))
			continue
		}
		// B06/K01: Refuse to overwrite ANY existing filter at (prio=4219, handle=1),
		// including another live W-UI instance's wui_firstpkt filter!
		conflictDesc := ""
		for _, existing := range flts {
			if existing.Priority == firstPktTCPrio && existing.Handle == firstPktTCHandle {
				if existing.Type == "bpf" && existing.Name == firstPktFilterName {
					conflictDesc = fmt.Sprintf("wui_firstpkt prog_id=%d", existing.ProgID)
				} else {
					conflictDesc = fmt.Sprintf("type=%s prio=%d handle=%#x", existing.Type, existing.Priority, existing.Handle)
				}
				break
			}
		}
		if conflictDesc != "" {
			warnings = append(warnings, fmt.Sprintf("%s 存在 TC 规则占用冲突 (%s)，已跳过覆盖", lnk.Name, conflictDesc))
			continue
		}

		if err := f.backend.EnsureClsact(lnk.Index); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s 准备 clsact 失败: %v", lnk.Name, err))
			continue
		}
		if err := f.backend.FilterAdd(lnk.Index, progFD, progID); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s 挂载 BPF 失败: %v", lnk.Name, err))
			continue
		}
		if !lnk.HasFQ {
			warnings = append(warnings, fmt.Sprintf("%s 未检测到 fq 队列，+10ms 间隔调度可能退化为即时发送", lnk.Name))
		}
		f.attached = append(f.attached, attachedTCFilter{
			linkIndex: lnk.Index,
			linkName:  lnk.Name,
			filter: firstPktFilterDesc{
				LinkIndex: lnk.Index,
				Priority:  firstPktTCPrio,
				Handle:    firstPktTCHandle,
				Name:      firstPktFilterName,
				ProgID:    progID,
				Type:      "bpf",
			},
		})
	}

	if len(f.attached) == 0 {
		if len(warnings) > 0 {
			return errors.New(strings.Join(warnings, "；"))
		}
		return errors.New("无法在出口网卡挂载 TC clsact eBPF（请确认内核已开启 CONFIG_NET_CLS_BPF / CONFIG_NET_SCH_INGRESS）")
	}

	f.attachedAt = time.Now()
	f.attachWarnings = warnings
	_ = f.writeOwnerRecordLocked()
	f.rebuildStatusLocked()
	return nil
}

// detachLocked safely stops duplication FIRST (disarm + zero budget + clear ports_map) and then removes
// ONLY the exact owned filter matching f.progID confirmed by ListFilters.
// F08: NEVER blind-call FilterDel when ListFilters fails (Linux netlink@v1.3.1 FilterDel does not match
// TCA_BPF_ID); keep budget=0 + ports cleared + residual handles alive so next Sync retries safely.
func (f *firstPacketAccelerator) detachLocked() error {
	f.armed = false
	if f.backend == nil || (len(f.attached) == 0 && f.progFD < 0) {
		return nil
	}
	var errs []string
	// Step 1: Fail-safe disarm BEFORE attempting TC FilterDel.
	if f.progFD >= 0 {
		if err := f.writeConfigLocked(firstPacketRuntimeConfig{
			DataEnabled:       0,
			BudgetBytesPerSec: 0,
		}); err != nil {
			errs = append(errs, fmt.Sprintf("停用首包双发预算置零失败: %v", err))
		}
		for port := range f.activePorts {
			if err := f.backend.DeletePort(port); err == nil {
				delete(f.activePorts, port)
			} else {
				errs = append(errs, fmt.Sprintf("停用时移除端口 %d 失败: %v", port, err))
			}
		}
	}

	hadAttachment := len(f.attached) > 0
	var kept []attachedTCFilter
	for _, a := range f.attached {
		flts, lerr := f.backend.ListFilters(a.linkIndex)
		if lerr != nil {
			// F08: Listing failed — NEVER blind-delete because real Linux FilterDel cannot verify ProgID!
			errs = append(errs, fmt.Sprintf("TC 卸载待重试，%s 读表失败 (%v)，已停止双发并暂不盲删", a.linkName, lerr))
			kept = append(kept, a)
			continue
		}
		var owned []firstPktFilterDesc
		for _, flt := range flts {
			if isOwnedFirstPktFilterDesc(flt, f.progID) {
				owned = append(owned, flt)
			}
		}
		if len(owned) == 0 {
			// Confirmed already removed (or replaced by third party — do NOT touch foreign filter!).
			continue
		}
		linkFailed := false
		for _, flt := range owned {
			if derr := f.backend.FilterDel(a.linkIndex, flt); derr != nil {
				errs = append(errs, fmt.Sprintf("TC 卸载失败，%s 规则可能残留 (prog_id=%d): %v", a.linkName, flt.ProgID, derr))
				linkFailed = true
			}
		}
		if linkFailed {
			kept = append(kept, a)
		}
	}

	f.attached = kept
	if len(kept) > 0 {
		// Residual filters remain in kernel: KEEP FDs & owner record so Stats stays truthful and next Sync retries!
		_ = f.writeOwnerRecordLocked()
		return errors.New(strings.Join(errs, "；"))
	}

	// All owned TC filters confirmed gone -> safe to close maps/prog FDs and delete owner record.
	clear(f.activePorts)
	f.hasCfg = false
	f.attachedAt = time.Time{}
	f.attachWarnings = nil
	f.backend.CloseRuntime()
	f.progFD = -1
	f.progID = 0
	if hadAttachment {
		f.clearOwnerRecordLocked()
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "；"))
	}
	return nil
}

func (f *firstPacketAccelerator) reconcilePortsLocked(desired map[uint32]struct{}) error {
	if f.backend == nil || f.progFD < 0 {
		return nil
	}
	// Phase 1 (R04): Remove ALL stale ports FIRST. If ANY stale deletion fails, abort immediately
	// BEFORE adding any new ports so the whitelist never ends up holding stale + new simultaneously!
	var delErrs []string
	for oldPort := range f.activePorts {
		if _, keep := desired[oldPort]; !keep {
			if err := f.backend.DeletePort(oldPort); err != nil {
				delErrs = append(delErrs, fmt.Sprintf("移除旧端口 %d 失败: %v", oldPort, err))
				continue
			}
			delete(f.activePorts, oldPort)
		}
	}
	if len(delErrs) > 0 {
		return errors.New(strings.Join(delErrs, "；"))
	}

	// Phase 2: Only after all stale ports are confirmed removed, add new desired ports.
	var addErrs []string
	for port := range desired {
		if _, exists := f.activePorts[port]; !exists {
			if err := f.backend.PutPort(port); err != nil {
				addErrs = append(addErrs, fmt.Sprintf("添加新端口 %d 失败: %v", port, err))
				continue
			}
			f.activePorts[port] = struct{}{}
		}
	}
	if len(addErrs) > 0 {
		return errors.New(strings.Join(addErrs, "；"))
	}
	return nil
}
