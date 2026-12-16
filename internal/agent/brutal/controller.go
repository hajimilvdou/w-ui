package brutal

import (
	"fmt"
	"hash/fnv"
	"math"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"w-ui/pkg/protocol"
)

const (
	globalPoolGroupID      uint64 = 1
	tickIdleOrSingleMs            = 500
	tickMultiUserMs               = 250
	tickHighConcurrencyMs         = 350
	highConcurrencyConnCap        = 120
	activeWindow                  = 1500 * time.Millisecond
	newConnWarmup                 = 450 * time.Millisecond
	notsentActiveThreshB          = 16 * 1024 // 16 KiB queued in kernel marks connection active immediately
	notsentDemandingThresh        = 48 * 1024 // 48 KiB queued in kernel identifies genuinely demanding flows (<1 RTT)
)

type trackedConn struct {
	id                uint64
	rawConn           syscall.RawConn
	opts              AttachOptions
	closed            atomic.Bool
	createdAt         time.Time
	clientKey         string
	engineReq         string
	engineAct         string // brutal | fallback
	strategy          protocol.BrutalStrategy
	inheritStrategy   bool
	groupID           uint64
	needsGroupMigrate bool
	migrateGen        uint64
	customPool        bool // true when port has explicit RateMbps in 5..20000
	isLoopback        bool // true when RemoteAddr is 127.0.0.1 / ::1 (e.g. Mode C shared 443)
	countedConflict   bool // true while counted in portConflictConns[opts.ListenPort]

	// Last applied brutal parameters (avoid redundant syscalls).
	appliedRateBps uint64
	appliedGain    uint32
	appliedGen     uint64

	// TCP_INFO delta tracking.
	hasPrev        bool
	prevSampleTime time.Time
	prevBytesAcked uint64
	prevBytesSent  uint64
	prevRetrans    uint32

	// Latest computed metrics.
	lastActiveAt     time.Time
	deliveryRateMbps float64
	ewmaDeliveryMbps float64
	rttMs            float64
	minRTTMs         float64
	retransPct       float64
	lastSentBytes    uint64
	lastRetransBytes uint64
	lastErr          string
}

type registeredPort struct {
	key        string
	kind       string
	name       string
	listenPort int
	targetAddr string
	engineReq  string
	strategy   string
	rateMbps   int
	cwndGain   int
}

// smartClientAgg aggregates live per-client TCP_INFO signals for S13 elastic water-filling.
type smartClientAgg struct {
	clientKey       string
	groupID         uint64
	flows           []*trackedConn
	instMbps        float64
	ewmaMbps        float64
	notsentBytes    uint64
	maxUnackedRatio float64
	active          bool
	newestConnAge   time.Duration
	appliedRateBps  uint64
	overrideGain    int
	needsMigrate    bool
}

// guardEvalState captures the mutable closed-loop state of the triple-trigger anti-collapse
// guard and 3-tier loss-adaptive cwnd_gain controller.
type guardEvalState struct {
	effectivePoolMbps float64
	effectiveGain     int
	ewmaRetransPct    float64
	ewmaRTTRatio      float64
	collapseStreak    int
	healthyStreak     int

	lastProbeUpAt        time.Time
	antiCollapseCount    uint64
	antiCollapseHitCount uint64
	guardState           string
}

// Controller manages all active TCP Brutal v2 connections across W-UI inbounds, AnyTLS listeners,
// and custom external ports. It runs the S13 adaptive closed-loop scheduler (250/350/500ms) that
// reads kernel TCP_INFO send-queue pressure, dynamically redistributes bandwidth via elastic
// water-filling, adapts cwnd_gain across 3 loss tiers, and enforces triple-trigger anti-collapse.
type Controller struct {
	mu                    sync.Mutex
	cfg                   protocol.NodeBrutalConfig
	conns                 map[uint64]*trackedConn
	activeByClient        map[string]int
	ports                 map[string]registeredPort
	nextConnID            atomic.Uint64
	closingConns          atomic.Int64 // 已置位 closed 但尚未在锁内移除的连接数，用于 O(1) 周期计算
	brutalV1Fallback      atomic.Bool
	paramUnverifiedWrites atomic.Uint64 // R09: EPERM compatibility writes where kernel rate confirmation is unverified
	stopCh                chan struct{}
	stopOnce              sync.Once
	rebalanceCh           chan struct{}
	availCCCache          struct {
		checkedAt time.Time
		hasBrutal bool
	}

	// Dynamic closed-loop state.
	policyGen             uint64
	lastConfirmedPoolMbps float64     // F04: preserves last explicitly confirmed shared pool ceiling so unconfigured fallback never jumps to 200 Mbps
	portConflictConns     map[int]int // F06: live non-brutal/loopback connection count keyed by real TCP listenPort
	guard                 guardEvalState
	startedAt             time.Time
	sample                AccelerationSample
	currentTickMs         int
	demandingGroups       int
	appLimitedGroups      int
	onPortsChanged        func()
	portsSyncSuspend      int
	portsSyncDirty        bool
	onGuardChange         func() error
	lastNotifiedPool      float64
	lastNotifiedProt      bool
	hasNotifiedGuard      bool

	// Optional injectable hooks for deterministic zero-network unit tests (B04/F14).
	readTCPInfoFn func(fd int) (SocketMetrics, error)
	applyParamsFn func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error)
	nowFn         func() time.Time
}

func newControllerBase() *Controller {
	def := protocol.DefaultNodeBrutalConfig()
	return &Controller{
		cfg:               def,
		startedAt:         time.Now(),
		conns:             make(map[uint64]*trackedConn),
		activeByClient:    make(map[string]int),
		ports:             make(map[string]registeredPort),
		portConflictConns: make(map[int]int),
		stopCh:            make(chan struct{}),
		rebalanceCh:       make(chan struct{}, 1),
		currentTickMs:     tickIdleOrSingleMs,
		guard: guardEvalState{
			effectivePoolMbps: 0, // F04: 0 until a rate is explicitly confirmed
			effectiveGain:     def.CwndGain,
			guardState:        "idle",
		},
	}
}

// NewController constructs and starts a new S13 TCP Brutal v2 runtime controller.
func NewController() *Controller {
	c := newControllerBase()
	go c.loop()
	return c
}

// newControllerForTest constructs a Controller without launching the background ticker loop
// so deterministic step() unit tests never race with asynchronous wakeups (F14).
func newControllerForTest() *Controller {
	return newControllerBase()
}

// Stop shuts down the background controller ticker.
func (c *Controller) Stop() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
	})
}

func (c *Controller) sharedPoolCeilingLocked() float64 {
	if c.cfg.RateConfigured && c.cfg.TotalRateMbps >= protocol.MinBrutalRateMbps {
		return float64(c.cfg.TotalRateMbps)
	}
	if c.lastConfirmedPoolMbps >= float64(protocol.MinBrutalRateMbps) {
		return c.lastConfirmedPoolMbps
	}
	return 0
}

// WithStagedConfig 让新监听立即使用候选策略，核心拒绝配置时一并恢复上次确认值和保护状态。
// 返回值沿用核心应用结果，附属端口局部失败不会撤回已经生效的核心配置。
func (c *Controller) WithStagedConfig(cfg *protocol.NodeBrutalConfig, apply func() (bool, error)) (bool, error) {
	var applied bool
	var err error
	c.WithForcedFinalSync(func() {
		c.mu.Lock()
		prev, ceiling, guard := c.cfg, c.lastConfirmedPoolMbps, c.guard
		c.mu.Unlock()
		c.UpdateConfig(cfg)
		applied, err = apply()
		if !applied {
			c.mu.Lock()
			c.cfg, c.lastConfirmedPoolMbps, c.guard = prev, ceiling, guard
			c.policyGen++
			c.refreshInheritedGroupsLocked()
			c.mu.Unlock()
		}
	})
	c.triggerRebalance()
	return applied, err
}

// UpdateConfig 更新共享策略和继承节点策略的连接。
func (c *Controller) UpdateConfig(cfg *protocol.NodeBrutalConfig) {
	next := protocol.DefaultNodeBrutalConfig()
	if cfg != nil {
		next = cfg.Clone()
	}
	next.Normalize()

	c.mu.Lock()
	c.policyGen++
	prevConfirmed := c.lastConfirmedPoolMbps
	c.cfg = next
	c.hasNotifiedGuard = false
	if next.RateConfigured && next.TotalRateMbps >= protocol.MinBrutalRateMbps {
		c.lastConfirmedPoolMbps = float64(next.TotalRateMbps)
		if c.guard.effectivePoolMbps <= 0 || prevConfirmed != float64(next.TotalRateMbps) || c.guard.effectivePoolMbps > float64(next.TotalRateMbps) {
			c.guard.effectivePoolMbps = float64(next.TotalRateMbps)
		}
	} else {
		// F04: Never raise existing Brutal connections to unconfirmed default 200 Mbps!
		// Keep lastConfirmedPoolMbps while old shared Brutal conns drain; release to 0 if none exist.
		if !c.hasLiveSharedBrutalConnLocked() {
			c.lastConfirmedPoolMbps = 0
			c.guard.effectivePoolMbps = 0
		} else if c.lastConfirmedPoolMbps > 0 && (c.guard.effectivePoolMbps <= 0 || c.guard.effectivePoolMbps > c.lastConfirmedPoolMbps) {
			c.guard.effectivePoolMbps = c.lastConfirmedPoolMbps
		}
	}
	c.guard.effectiveGain = next.CwndGain
	c.guard.collapseStreak = 0
	c.guard.healthyStreak = 0

	// --- 显式关闭保护立即恢复共享池，不必等到下一次有效传输 ---
	if !next.AutoProtectEnabled() {
		c.guard.effectivePoolMbps = c.sharedPoolCeilingLocked()
		c.guard.guardState = "idle"
	}
	c.refreshInheritedGroupsLocked()
	batched := c.portsSyncSuspend > 0
	c.mu.Unlock()
	if !batched {
		c.triggerRebalance()
	}
}

func (c *Controller) refreshInheritedGroupsLocked() {
	next := c.cfg
	for _, tc := range c.conns {
		if tc.closed.Load() || !tc.inheritStrategy {
			continue
		}
		if tc.strategy != next.Strategy {
			tc.strategy = next.Strategy
			newGID := computeGroupID(tc.strategy, tc.opts.PortKey, tc.clientKey, tc.customPool)
			if newGID != tc.groupID {
				tc.groupID = newGID
				tc.needsGroupMigrate = true
				tc.migrateGen = c.policyGen
			}
		}
	}
}

// --- 连接接入与热更新使用同一份端口策略 ---
func (c *Controller) currentPortOptionsLocked(opts AttachOptions) AttachOptions {
	if p, ok := c.ports[opts.PortKey]; ok && p.listenPort == opts.ListenPort {
		opts.Engine, opts.Strategy, opts.RateMbps, opts.CwndGain = p.engineReq, p.strategy, p.rateMbps, p.cwndGain
	}
	return opts
}

func (c *Controller) setConnPolicyLocked(tc *trackedConn, opts AttachOptions) {
	tc.opts = opts
	tc.engineReq = string(protocol.BrutalEngineBrutal)
	tc.strategy = protocol.NormalizeBrutalStrategy(opts.Strategy, true)
	tc.inheritStrategy = tc.strategy == ""
	if tc.inheritStrategy {
		tc.strategy = c.cfg.Strategy
	}
	tc.customPool = protocol.IsIndependentBrutalRate(opts.RateMbps)
	if protocol.IsInvalidLegacyPortRate(opts.RateMbps) {
		tc.engineAct, tc.lastErr = resolveEffectiveEngine(true, c.cfg.RateConfigured, false, opts.RateMbps)
		return
	}
	group := computeGroupID(tc.strategy, opts.PortKey, tc.clientKey, tc.customPool)
	if group != tc.groupID {
		tc.groupID = group
		tc.needsGroupMigrate = true
		tc.migrateGen = c.policyGen
	}
}

// trackConflictLocked 仅在第一个不适合复制的连接加入时刷新白名单。
func (c *Controller) trackConflictLocked(tc *trackedConn) bool {
	port := tc.opts.ListenPort
	if tc.countedConflict || port <= 0 || tc.engineAct == "brutal" {
		return false
	}
	tc.countedConflict = true
	c.portConflictConns[port]++
	return c.portConflictConns[port] == 1
}

func (c *Controller) portsChangedLocked() func() {
	if c.portsSyncSuspend > 0 {
		c.portsSyncDirty = true
		return nil
	}
	return c.onPortsChanged
}

// UpdatePortPolicy 热更新现有连接的分组、限速和增益。
func (c *Controller) UpdatePortPolicy(portKey, engine, strategy string, rateMbps, cwndGain int) {
	rateMbps = max(0, min(protocol.MaxBrutalRateMbps, rateMbps))
	strategy = string(protocol.NormalizeBrutalStrategy(strategy, true))
	c.mu.Lock()
	c.policyGen++
	rp, registered := c.ports[portKey]
	if registered {
		rp.engineReq, rp.strategy, rp.rateMbps, rp.cwndGain = engine, strategy, rateMbps, cwndGain
		c.ports[portKey] = rp
	}
	changed, syncPorts := false, registered
	for _, tc := range c.conns {
		if tc.closed.Load() || tc.opts.PortKey != portKey {
			continue
		}
		opts := tc.opts
		opts.Engine, opts.Strategy, opts.RateMbps, opts.CwndGain = engine, strategy, rateMbps, cwndGain
		c.setConnPolicyLocked(tc, opts)
		if c.trackConflictLocked(tc) {
			syncPorts = true
		}
		changed = true
	}
	var cb func()
	if syncPorts {
		cb = c.portsChangedLocked()
	}
	c.mu.Unlock()
	if cb != nil {
		cb()
	}
	if changed {
		c.triggerRebalance()
	}
}

// Config returns a normalized copy of the active node Brutal config.
func (c *Controller) Config() protocol.NodeBrutalConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.Clone()
}

// SetPortsChangedHook registers a callback invoked whenever accelerated listen ports change.
func (c *Controller) SetPortsChangedHook(fn func()) {
	c.mu.Lock()
	c.onPortsChanged = fn
	c.mu.Unlock()
}

// SetGuardChangeHook registers a callback invoked whenever S13 effectivePoolMbps or protecting state changes (K04/B05).
func (c *Controller) SetGuardChangeHook(fn func() error) {
	c.mu.Lock()
	c.onGuardChange = fn
	c.hasNotifiedGuard = false
	c.mu.Unlock()
}

// GuardBudgetState returns the live effective first-packet budget base (strictly derived from
// eligible shared + independent pools, never unconfirmed 200 Mbps, F07) and whether S13 protection is active.
func (c *Controller) GuardBudgetState() (poolMbps float64, protecting bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.firstPacketBudgetStateLocked()
}

// firstPacketBudgetStateLocked computes the exact budget base for built-in TC eBPF first-packet
// duplication via the SAME per-listenPort deduplicated planner as ActiveFirstPacketPorts (F07/R08).
func (c *Controller) firstPacketBudgetStateLocked() (poolMbps float64, protecting bool) {
	prot := c.guard.guardState == "protecting"
	if len(c.ports) == 0 {
		sharedCeiling := c.sharedPoolCeilingLocked()
		effShared := c.guard.effectivePoolMbps
		if effShared <= 0 || effShared > sharedCeiling {
			effShared = sharedCeiling
		}
		return effShared, prot
	}
	_, budget, _ := c.computeFirstPacketPlanLocked()
	return budget, prot
}

// --- 周期调度只比较两个标量。端口或策略变化由完整同步处理 ---
func (c *Controller) prepareGuardNotifyLocked() (func() error, float64, bool) {
	if c.onGuardChange == nil || !c.cfg.FirstPacketRedundancyEnabled() {
		return nil, 0, false
	}
	pool, prot := c.guard.effectivePoolMbps, c.guard.guardState == "protecting"
	if c.hasNotifiedGuard && pool == c.lastNotifiedPool && prot == c.lastNotifiedProt {
		return nil, 0, false
	}
	return c.onGuardChange, pool, prot
}

// dispatchGuardNotify invokes the runtime budget hook outside c.mu and ONLY records notified state
// when the write succeeds so failed BPF map updates automatically retry on the next tick (B05).
func (c *Controller) dispatchGuardNotify(fn func() error, pool float64, prot bool) {
	if fn == nil {
		return
	}
	if err := fn(); err != nil {
		return
	}
	c.mu.Lock()
	c.hasNotifiedGuard = c.guard.effectivePoolMbps == pool && (c.guard.guardState == "protecting") == prot
	c.lastNotifiedPool = pool
	c.lastNotifiedProt = prot
	c.mu.Unlock()
}

// WithDeferredPortsSync batches multiple RegisterPort/UnregisterPort calls into a single callback (K10).
func (c *Controller) WithDeferredPortsSync(fn func()) {
	c.withDeferredPortsSync(fn, false)
}

// WithForcedFinalSync batches all nested port registrations and policy updates into a single
// callback upon exiting the outermost deferred scope — guaranteeing policy-only changes sync
// once while avoiding duplicate scans across core reload + custom port sync (M03).
func (c *Controller) WithForcedFinalSync(fn func()) {
	c.withDeferredPortsSync(fn, true)
}

func (c *Controller) withDeferredPortsSync(fn func(), forceDirty bool) {
	c.mu.Lock()
	c.portsSyncSuspend++
	if forceDirty {
		c.portsSyncDirty = true
	}
	c.mu.Unlock()

	defer func() {
		var cb func()
		c.mu.Lock()
		c.portsSyncSuspend--
		if c.portsSyncSuspend == 0 && c.portsSyncDirty {
			c.portsSyncDirty = false
			cb = c.onPortsChanged
		}
		c.mu.Unlock()
		if cb != nil {
			cb()
		}
	}()

	fn()
}

// resolveEffectiveEngine determines whether a port/connection may activate S13 TCP Brutal v2
// or must fail open to system default TCP ("fallback") when Brutal is unloaded, rate is unconfirmed,
// or a legacy DB port rate falls in the invalid 1..4 Mbps range (B03/F04/R02).
func resolveEffectiveEngine(hasBrutal, rateConfigured, customPool bool, rawPortRate int) (engineAct string, errMsg string) {
	if protocol.IsInvalidLegacyPortRate(rawPortRate) {
		return "fallback", fmt.Sprintf("旧配置的 %d Mbps 无效，已暂停调度。请改为 0（共享）或 %d–%d Mbps 后保存", rawPortRate, protocol.MinBrutalRateMbps, protocol.MaxBrutalRateMbps)
	}
	if hasBrutal && (rateConfigured || customPool) {
		return "brutal", ""
	}
	if hasBrutal {
		return "fallback", "未确认服务器目标带宽，已保持系统默认拥塞控制（请先填写服务器带宽或为端口设置独立限速）"
	}
	return "fallback", "TCP Brutal 内核模块未加载，已自动回退系统默认拥塞控制"
}

// --- 预算与内核白名单共用相同的端口升序前缀 ---
func selectedFirstPacketPorts(sorted []int) []int {
	return sorted[:min(len(sorted), firstPktPortsMapMaxEntries)]
}

const firstPacketBrutalUnavailable = "TCP Brutal 内核模块未加载，暂不挂载内置首包双发"

// ActiveFirstPacketPorts 返回可写入内核的监听端口及其对应的副本预算基数。
func (c *Controller) ActiveFirstPacketPorts(hasBrutal bool) (ports []int, budgetPoolMbps float64, blockedReason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !hasBrutal && len(c.ports) > 0 {
		return nil, 0, firstPacketBrutalUnavailable
	}
	ports, budgetPoolMbps, blockedReason = c.computeFirstPacketPlanLocked()
	return selectedFirstPacketPorts(ports), budgetPoolMbps, blockedReason
}

// --- 仅汇总策略，内核能力由调用方在锁外探测。超出容量的端口只用于提示 ---
func (c *Controller) computeFirstPacketPlanLocked() (ports []int, budgetPoolMbps float64, blockedReason string) {
	if len(c.ports) == 0 {
		return nil, 0, ""
	}

	type portAgg struct {
		blocked       bool
		usesShared    bool
		customRateMax float64
	}
	byPort := make(map[int]portAgg, len(c.ports))
	skippedConflict := 0
	for _, p := range c.ports {
		if p.listenPort <= 0 || p.listenPort > 65535 {
			continue
		}
		agg := byPort[p.listenPort]
		customPool := protocol.IsIndependentBrutalRate(p.rateMbps)
		engAct, _ := resolveEffectiveEngine(true, c.cfg.RateConfigured, customPool, p.rateMbps)
		switch {
		case engAct != "brutal":
			agg.blocked = true
		case customPool:
			agg.customRateMax = max(agg.customRateMax, float64(p.rateMbps))
		default:
			agg.usesShared = true
		}
		byPort[p.listenPort] = agg
	}

	sharedCeiling := c.sharedPoolCeilingLocked()
	effShared := c.guard.effectivePoolMbps
	if effShared <= 0 || effShared > sharedCeiling {
		effShared = sharedCeiling
	}

	out := make([]int, 0, len(byPort))
	for lp, agg := range byPort {
		if c.portConflictConns[lp] > 0 || agg.blocked {
			skippedConflict++
			continue
		}
		out = append(out, lp)
	}
	sort.Ints(out)
	if len(out) == 0 {
		if skippedConflict > 0 {
			return nil, 0, "当前端口存在非 Brutal（未设带宽/回退/回环）连接或策略冲突，暂不挂载内置首包双发"
		}
		return nil, 0, ""
	}
	// --- 白名单按端口升序截取，未入选端口不能贡献副本预算 ---
	var budget float64
	anyUsesShared := false
	for _, port := range selectedFirstPacketPorts(out) {
		agg := byPort[port]
		anyUsesShared = anyUsesShared || agg.usesShared
		budget += agg.customRateMax
	}
	if anyUsesShared {
		budget += effShared
	}
	return out, budget, ""
}

// RegisterPort records a taken-over port so it appears in RuntimeSnapshot even with 0 active connections.
func (c *Controller) RegisterPort(key, kind, name string, listenPort int, targetAddr, engine, strategy string, rateMbps, cwndGain int) {
	rateMbps = max(0, min(rateMbps, protocol.MaxBrutalRateMbps))
	next := registeredPort{
		key:        key,
		kind:       kind,
		name:       name,
		listenPort: listenPort,
		targetAddr: targetAddr,
		engineReq:  strings.ToLower(strings.TrimSpace(engine)),
		strategy:   string(protocol.NormalizeBrutalStrategy(strategy, true)),
		rateMbps:   rateMbps,
		cwndGain:   cwndGain,
	}
	var cb func()
	c.mu.Lock()
	if prev, ok := c.ports[key]; !ok || prev != next {
		c.ports[key] = next
		cb = c.portsChangedLocked()
	}
	c.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// UnregisterPort removes a stopped port listener from telemetry tracking.
func (c *Controller) UnregisterPort(key string) {
	var cb func()
	c.mu.Lock()
	if _, ok := c.ports[key]; ok {
		delete(c.ports, key)
		cb = c.portsChangedLocked()
	}
	c.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// ClearPortsByKind removes all registered ports of the given kind ("inbound" or "custom").
func (c *Controller) ClearPortsByKind(kind string) {
	var cb func()
	c.mu.Lock()
	deleted := false
	for k, p := range c.ports {
		if p.kind == kind {
			delete(c.ports, k)
			deleted = true
		}
	}
	if deleted {
		cb = c.portsChangedLocked()
	}
	c.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (c *Controller) triggerRebalance() {
	select {
	case c.rebalanceCh <- struct{}{}:
	default:
	}
}

func readAvailableCCProc() (hasBrutal bool) {
	raw, err := os.ReadFile("/proc/sys/net/ipv4/tcp_available_congestion_control")
	if err == nil {
		for _, tok := range strings.Fields(string(raw)) {
			if tok == "brutal" {
				return true
			}
		}
	}
	return false
}

func (c *Controller) probeAvailableCC() bool {
	c.mu.Lock()
	if time.Since(c.availCCCache.checkedAt) < 3*time.Second {
		hb := c.availCCCache.hasBrutal
		c.mu.Unlock()
		return hb
	}
	c.mu.Unlock()

	hasBrutal := readAvailableCCProc()

	c.mu.Lock()
	c.availCCCache.checkedAt = time.Now()
	c.availCCCache.hasBrutal = hasBrutal
	c.mu.Unlock()
	return hasBrutal
}

// InvalidateCCCache forces an immediate refresh of available congestion control algorithms
// (called right after installing or uninstalling tcp-brutal).
func (c *Controller) InvalidateCCCache() {
	c.mu.Lock()
	c.availCCCache.checkedAt = time.Time{}
	c.mu.Unlock()
}

// AttachConn configures TCP_CONGESTION & initial TCP_BRUTAL_PARAMS on an accepted client TCPConn
// and registers it for live TCP_INFO closed-loop scheduling. Always fails open if kernel module
// is not loaded yet or rate is unconfirmed so user proxy connections are never disrupted.
func (c *Controller) AttachConn(conn *net.TCPConn, opts AttachOptions) func() {
	if conn == nil {
		return func() {}
	}
	_ = conn.SetNoDelay(true)
	rc, err := conn.SyscallConn()
	if err != nil {
		return func() {}
	}
	_, detach := c.attachRawConn(rc, conn.RemoteAddr(), opts)
	return detach
}

func (c *Controller) attachRawConn(rc syscall.RawConn, remoteAddr net.Addr, opts AttachOptions) (uint64, func()) {
	if rc == nil {
		return 0, func() {}
	}
	hasBrutal := c.probeAvailableCC()

	clientKey := strings.TrimSpace(opts.ClientKey)
	isLoopback := false
	if ta, ok := remoteAddr.(*net.TCPAddr); ok && ta != nil && ta.IP != nil {
		isLoopback = ta.IP.IsLoopback()
		if clientKey == "" {
			clientKey = ta.IP.String()
		}
	} else if clientKey == "" && remoteAddr != nil {
		clientKey = remoteAddr.String()
	}

	c.mu.Lock()
	cfg := c.cfg
	curGen := c.policyGen
	opts = c.currentPortOptionsLocked(opts)
	sharedCeiling := c.sharedPoolCeilingLocked()
	effPoolMbps := c.guard.effectivePoolMbps
	if effPoolMbps <= 0 || effPoolMbps > sharedCeiling {
		effPoolMbps = sharedCeiling
	}
	effGain := c.guard.effectiveGain
	if effGain <= 0 {
		effGain = cfg.CwndGain
	}

	reqEngine := string(protocol.BrutalEngineBrutal)
	rawStrat := protocol.NormalizeBrutalStrategy(opts.Strategy, true)
	inheritStrat := rawStrat == ""
	reqStrategy := rawStrat
	if inheritStrat {
		reqStrategy = protocol.NormalizeBrutalStrategy(string(cfg.Strategy), false)
	}

	opts.RateMbps = max(0, min(opts.RateMbps, protocol.MaxBrutalRateMbps))
	customPool := protocol.IsIndependentBrutalRate(opts.RateMbps)
	groupID := computeGroupID(reqStrategy, opts.PortKey, clientKey, customPool)

	initRateMbps := effPoolMbps
	if customPool {
		initRateMbps = float64(opts.RateMbps)
	} else {
		initRateMbps = sharedRateCap(initRateMbps, cfg.PerClientMaxMbps)
	}
	initGain := effGain
	if opts.CwndGain >= MinBrutalCwndGain && opts.CwndGain <= MaxBrutalCwndGain {
		initGain = opts.CwndGain
	}
	ceilingRateBps := mbpsToBytesPerSec(initRateMbps)
	initRateBps := ceilingRateBps
	connAppliedGen := curGen

	// --- 同组连接沿用已分配额度。保留原策略版本，下轮才能绕开 5% 抖动过滤 ---
	for _, existing := range c.conns {
		if !existing.closed.Load() && existing.engineAct == "brutal" && existing.groupID == groupID && existing.appliedRateBps > 0 {
			initRateBps = min(existing.appliedRateBps, ceilingRateBps)
			if opts.CwndGain < MinBrutalCwndGain && existing.appliedGain >= MinBrutalCwndGain {
				initGain = int(existing.appliedGain)
			}
			connAppliedGen = existing.appliedGen
			break
		}
	}
	c.mu.Unlock()

	// F06: Mode C shared-443 loopback legs do NOT represent public-Internet RTT or client isolation;
	// keep them cleanly on system default TCP instead of attaching Brutal to 127.0.0.1!
	var engineAct, lastErr string
	if isLoopback {
		engineAct = "fallback"
		lastErr = "回环分流入口（如共用 443），不在回环段启用 Brutal"
	} else {
		engineAct, lastErr = resolveEffectiveEngine(hasBrutal, cfg.RateConfigured, customPool, opts.RateMbps)
	}
	if engineAct == "brutal" {
		var setErr error
		var usedV2 bool
		var unverified bool
		applyFn := c.applyParamsFn
		ctrlErr := rc.Control(func(fd uintptr) {
			if applyFn != nil {
				usedV2, setErr = applyFn(int(fd), initRateBps, uint32(initGain), groupID)
				return
			}
			if err := SetTCPCongestion(int(fd), "brutal"); err != nil {
				setErr = err
				return
			}
			usedV2, unverified, setErr = setBrutalParamsDetailed(int(fd), initRateBps, uint32(initGain), groupID)
		})
		if ctrlErr != nil {
			engineAct = "fallback"
			lastErr = ctrlErr.Error()
		} else if setErr != nil {
			engineAct = "fallback"
			lastErr = setErr.Error()
		} else {
			if unverified {
				c.paramUnverifiedWrites.Add(1)
			}
			if !usedV2 {
				c.brutalV1Fallback.Store(true)
			}
		}
	}
	if engineAct != "brutal" {
		initRateBps = 0
		initGain = 0
	}

	id := c.nextConnID.Add(1)
	now := time.Now()
	tc := &trackedConn{
		id:              id,
		rawConn:         rc,
		opts:            opts,
		createdAt:       now,
		lastActiveAt:    now,
		clientKey:       clientKey,
		engineReq:       reqEngine,
		engineAct:       engineAct,
		strategy:        reqStrategy,
		inheritStrategy: inheritStrat,
		groupID:         groupID,
		customPool:      customPool,
		isLoopback:      isLoopback,
		appliedRateBps:  initRateBps,
		appliedGain:     uint32(initGain),
		appliedGen:      connAppliedGen,
		lastErr:         lastErr,
	}

	var portsChangedCB func()
	c.mu.Lock()
	// --- 首写不占用控制器锁。接入途中发生换代时，禁止把旧策略登记成最新策略 ---
	latest := c.currentPortOptionsLocked(opts)
	stale := curGen != c.policyGen || latest.RateMbps != opts.RateMbps || latest.Strategy != opts.Strategy || latest.CwndGain != opts.CwndGain
	if stale {
		c.setConnPolicyLocked(tc, latest)
		tc.appliedGen = 0
	}
	c.conns[id] = tc
	c.activeByClient[clientKey]++
	if c.trackConflictLocked(tc) {
		portsChangedCB = c.portsChangedLocked()
	}
	needWake := stale || (c.currentTickMs > tickMultiUserMs && len(c.activeByClient) >= 2)
	c.mu.Unlock()

	if portsChangedCB != nil {
		go portsChangedCB()
	}
	if needWake {
		c.triggerRebalance()
	}

	var detachOnce sync.Once
	return id, func() {
		detachOnce.Do(func() {
			c.closingConns.Add(1)
			tc.closed.Store(true)
			var detachPortsCB func()
			c.mu.Lock()
			if _, ok := c.conns[id]; ok {
				delete(c.conns, id)
				if cnt := c.activeByClient[clientKey]; cnt <= 1 {
					delete(c.activeByClient, clientKey)
				} else {
					c.activeByClient[clientKey] = cnt - 1
				}
				if tc.countedConflict {
					tc.countedConflict = false
					if cnt := c.portConflictConns[opts.ListenPort]; cnt <= 1 {
						delete(c.portConflictConns, opts.ListenPort)
						detachPortsCB = c.portsChangedLocked()
					} else {
						c.portConflictConns[opts.ListenPort] = cnt - 1
					}
				}
				// F04: Release drained lastConfirmedPoolMbps once the last live shared Brutal connection exits!
				if !c.cfg.RateConfigured && !c.hasLiveSharedBrutalConnLocked() {
					c.lastConfirmedPoolMbps = 0
					c.guard.effectivePoolMbps = 0
				}
			}
			c.closingConns.Add(-1)
			c.mu.Unlock()
			if detachPortsCB != nil {
				go detachPortsCB()
			}
		})
	}
}

func (c *Controller) hasLiveSharedBrutalConnLocked() bool {
	for _, tc := range c.conns {
		if !tc.closed.Load() && !tc.isLoopback && !tc.customPool && tc.engineAct == "brutal" {
			return true
		}
	}
	return false
}

// computeAdaptiveTickMs chooses the empirically optimal S13 scheduling cadence:
// 500ms when idle or single-client, 250ms for agile multi-client scheduling (> 1 transpacific RTT),
// and 350ms above 120 concurrent connections to keep single-vCPU overhead minimal.
func computeAdaptiveTickMs(totalConns, uniqueClients int) int {
	if totalConns == 0 || uniqueClients <= 1 {
		return tickIdleOrSingleMs
	}
	if totalConns > highConcurrencyConnCap {
		return tickHighConcurrencyMs
	}
	return tickMultiUserMs
}

func (c *Controller) nextAdaptiveTickMs() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var total, unique int
	// 无并发关闭中连接或活跃客户端不超过 1 时，直接读取已维护计数，避免持锁扫描和 map 分配。
	if len(c.activeByClient) <= 1 || c.closingConns.Load() == 0 {
		total = len(c.conns)
		unique = len(c.activeByClient)
	} else {
		seen := make(map[string]struct{}, len(c.activeByClient))
		for _, tc := range c.conns {
			if tc.closed.Load() {
				continue
			}
			total++
			seen[tc.clientKey] = struct{}{}
		}
		unique = len(seen)
	}
	nextMs := computeAdaptiveTickMs(total, unique)
	c.currentTickMs = nextMs
	return nextMs
}

func (c *Controller) loop() {
	timer := time.NewTimer(time.Duration(tickIdleOrSingleMs) * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-timer.C:
			c.step()
			nextMs := c.nextAdaptiveTickMs()
			timer.Reset(time.Duration(nextMs) * time.Millisecond)
		case <-c.rebalanceCh:
			c.step()
			nextMs := c.nextAdaptiveTickMs()
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(time.Duration(nextMs) * time.Millisecond)
		}
	}
}

// evaluateGuardAndGain updates the smoothed S13 Triple-Trigger Anti-Collapse guard and 3-tier
// loss-adaptive cwnd_gain based on aggregate TCP_INFO metrics.
func evaluateGuardAndGain(
	st *guardEvalState,
	ceilingMbps float64,
	baseGain int,
	autoProtect bool,
	hasActiveTraffic bool,
	aggDeliveryMbps float64,
	instRetransPct float64,
	instRTTRatio float64,
	now time.Time,
) {
	if st.effectivePoolMbps <= 0 || st.effectivePoolMbps > ceilingMbps {
		st.effectivePoolMbps = ceilingMbps
	}
	if baseGain < MinBrutalCwndGain {
		baseGain = 20
	}

	if !hasActiveTraffic {
		st.collapseStreak = 0
		st.healthyStreak = 0
		st.effectiveGain = baseGain
		st.ewmaRetransPct *= 0.5
		if st.ewmaRetransPct < 0.1 {
			st.ewmaRetransPct = 0
		}
		st.ewmaRTTRatio = 0
		// B05: If S13 is actively protecting with a contracted pool, do NOT prematurely exit "protecting"
		// on a brief zero-delta/sub-50ms tick (which would re-enable first-packet data copies too early!).
		// True zero-connection idle is reset directly in Controller.step() when len(c.conns) == 0.
		if !autoProtect || st.guardState != "protecting" || st.effectivePoolMbps >= ceilingMbps {
			st.guardState = "idle"
		}
		return
	}

	// Smooth instantaneous RTT ratio and retransmit % across ticks to suppress sub-RTT jitter spikes.
	if st.ewmaRetransPct == 0 {
		st.ewmaRetransPct = instRetransPct
	} else {
		st.ewmaRetransPct = 0.5*instRetransPct + 0.5*st.ewmaRetransPct
	}
	if instRTTRatio > 0 {
		if st.ewmaRTTRatio == 0 {
			st.ewmaRTTRatio = instRTTRatio
		} else {
			st.ewmaRTTRatio = 0.5*instRTTRatio + 0.5*st.ewmaRTTRatio
		}
	}

	// 3-tier loss-adaptive cwnd_gain (always respects admin's baseGain floor and queue bloat gate).
	computeAdaptiveGain := func() int {
		if st.ewmaRTTRatio < 1.65 && st.ewmaRetransPct >= 10.0 && st.ewmaRetransPct <= 28.0 {
			return minInt(MaxBrutalCwndGain, maxInt(baseGain, 30))
		}
		if st.ewmaRTTRatio < 1.65 && st.ewmaRetransPct >= 4.0 && st.ewmaRetransPct < 10.0 {
			return minInt(MaxBrutalCwndGain, maxInt(baseGain, 25))
		}
		return baseGain
	}

	if !autoProtect {
		st.effectivePoolMbps = ceilingMbps
		st.collapseStreak = 0
		st.healthyStreak = 0
		st.effectiveGain = computeAdaptiveGain()
		st.guardState = "aggressive"

		return
	}

	// Triple-Trigger Smoothed Anti-Collapse (scale-invariant from 5 Mbps to 10 Gbps):
	// Trigger A (Classic Congestion Collapse): smoothed retrans > 30% AND smoothed RTT > 1.60x minRTT (2 ticks)
	// Trigger B (Small-Buffer Tail-Drop Policer): smoothed retrans > 40% AND delivery < 60% of effPool (2 ticks)
	// Trigger C (Large-Buffer Oversubscription Bloat): smoothed RTT > 2.40x minRTT AND delivery < 32% of effPool (3 ticks)
	minDeliverySignal := math.Min(5.0, math.Max(0.5, ceilingMbps*0.15))
	triggerA := st.ewmaRetransPct > 30.0 && st.ewmaRTTRatio > 1.60
	triggerB := st.ewmaRetransPct > 40.0 && aggDeliveryMbps > minDeliverySignal && aggDeliveryMbps < st.effectivePoolMbps*0.60
	triggerC := st.ewmaRTTRatio > 2.40 && aggDeliveryMbps > minDeliverySignal && aggDeliveryMbps < st.effectivePoolMbps*0.32

	if triggerA || triggerB || triggerC {
		st.collapseStreak++
		st.healthyStreak = 0
		needStreak := 2
		if !triggerA && !triggerB && triggerC {
			needStreak = 3
		}
		if st.collapseStreak >= needStreak {
			minPoolFloor := math.Min(15.0, math.Max(1.0, ceilingMbps*0.25))
			floorMbps := math.Max(minPoolFloor, aggDeliveryMbps*1.18)
			factor := 0.80
			if st.ewmaRetransPct > 50.0 || (triggerC && aggDeliveryMbps < st.effectivePoolMbps*0.26) {
				factor = 0.68
			}
			prevPool := st.effectivePoolMbps
			nextPool := math.Min(ceilingMbps, math.Max(floorMbps, st.effectivePoolMbps*factor))
			st.effectivePoolMbps = nextPool
			st.antiCollapseHitCount++
			if nextPool < prevPool-0.01 {
				st.antiCollapseCount++
			}
			st.collapseStreak = 0
			st.guardState = "protecting"
			st.effectiveGain = baseGain
		}
	} else {
		st.collapseStreak = 0
		st.effectiveGain = computeAdaptiveGain()
		if st.effectivePoolMbps < ceilingMbps {
			if st.ewmaRetransPct < 24.0 && st.ewmaRTTRatio < 1.45 {
				st.healthyStreak++
				if st.healthyStreak >= 8 && now.Sub(st.lastProbeUpAt) >= 2*time.Second {
					st.effectivePoolMbps = math.Min(ceilingMbps, math.Max(st.effectivePoolMbps*1.08, aggDeliveryMbps*1.25))
					st.lastProbeUpAt = now
					st.healthyStreak = 0
					st.guardState = "recovering"
				}
			} else {
				st.healthyStreak = 0
			}
		} else {
			st.guardState = "aggressive"
		}
	}

}

// --- 调度和观察使用同一套需求判定，避免两处阈值漂移。 ---
func (ca *smartClientAgg) underPressure() bool {
	capMbps := float64(ca.appliedRateBps) * 8 / 1e6
	return ca.notsentBytes >= notsentDemandingThresh || ca.maxUnackedRatio >= 0.72 ||
		capMbps <= 0.6 || math.Max(ca.ewmaMbps, ca.instMbps) >= capMbps*0.72
}

func measureSharing(clients map[string]*smartClientAgg) SharingSample {
	var s SharingSample
	var sum, squares float64
	for _, ca := range clients {
		// 新增一条短连接不应让同一来源正在下载的长连接退出统计。
		if !ca.active || !ca.underPressure() || (ca.newestConnAge < newConnWarmup && ca.ewmaMbps == 0) {
			continue
		}
		rate := ca.ewmaMbps
		if s.Sources == 0 || rate < s.MinMbps {
			s.MinMbps = rate
		}
		s.MaxMbps = math.Max(s.MaxMbps, rate)
		s.Sources++
		sum += rate
		squares += rate * rate
	}
	// Jain 公平指数。没有速度样本或没有竞争时不打分。
	if s.Sources >= 2 && squares > 0 {
		s.FairnessPct = round1(100 * sum * sum / (float64(s.Sources) * squares))
	}
	return s
}

// allocateSmartAutoRates executes the S13 Kernel-Queue-Pressure-Aware Elastic Water-Filling
// algorithm across a slice of clients sharing poolMbps (scale-invariant from 5 Mbps to 10 Gbps).
func allocateSmartAutoRates(
	poolMbps float64,
	perClientMaxMbps float64,
	ewmaRetransPct float64,
	clients []*smartClientAgg,
) (targets map[uint64]float64, demandingCnt int, appLimitedCnt int) {
	targets = make(map[uint64]float64, len(clients))
	if len(clients) == 0 {
		return targets, 0, 0
	}
	clampMax := func(rate float64) float64 {
		if rate < 0.5 {
			rate = 0.5
		}
		if perClientMaxMbps > 0 && rate > perClientMaxMbps {
			return perClientMaxMbps
		}
		return rate
	}

	var active []*smartClientAgg
	for _, ca := range clients {
		if ca.active {
			active = append(active, ca)
		}
	}
	nAct := len(active)
	if nAct == 0 {
		for _, ca := range clients {
			targets[ca.groupID] = clampMax(poolMbps)
		}
		return targets, 0, 0
	}

	fair := poolMbps / float64(nAct)
	minBurstFloor := math.Min(10.0, math.Max(0.8, poolMbps*0.40))
	maxBurstFloor := math.Min(poolMbps, math.Max(poolMbps*0.16, math.Min(14.0, poolMbps*0.45)))
	burstFloor := math.Min(math.Max(fair, minBurstFloor), maxBurstFloor)
	padMbps := math.Min(4.0, math.Max(0.5, poolMbps*0.15))

	var demanding, appLimited []*smartClientAgg
	appActualSum := 0.0

	for _, ca := range active {
		if ca.newestConnAge < newConnWarmup || ca.underPressure() {
			demanding = append(demanding, ca)
		} else {
			appLimited = append(appLimited, ca)
			appActualSum += ca.ewmaMbps * 1.08
		}
	}

	// Loss-adaptive overbooking: crisp 1.02x on clean links (JFI ~0.99, minimal bloat),
	// rising to 1.12x under >=5% loss so concurrent flows mask each other's random loss holes.
	dynOverbook := 1.02
	if ewmaRetransPct >= 5.0 {
		dynOverbook = 1.12
	}

	heavyShare := poolMbps
	if len(demanding) > 0 {
		budget := poolMbps
		if len(demanding) > 1 {
			budget = poolMbps * dynOverbook
		}
		perDemFloor := math.Max(0.5, math.Min(4.0, (poolMbps/float64(len(demanding)))*0.50))
		rem := math.Max(float64(len(demanding))*perDemFloor, budget-appActualSum)
		heavyShare = math.Min(poolMbps, rem/float64(len(demanding)))
		for _, ca := range demanding {
			targets[ca.groupID] = clampMax(heavyShare)
		}
	}

	for _, ca := range appLimited {
		desiredBurst := math.Max(burstFloor, ca.ewmaMbps*2.2+padMbps)
		capM := math.Min(math.Max(heavyShare, fair), desiredBurst)
		if ca.ewmaMbps >= fair*0.75 {
			capM = math.Max(capM, math.Min(poolMbps, ca.ewmaMbps*1.6+padMbps))
		}
		targets[ca.groupID] = clampMax(capM)
	}

	for _, ca := range clients {
		if !ca.active {
			idleCap := math.Min(poolMbps, math.Max(burstFloor, fair))
			targets[ca.groupID] = clampMax(idleCap)
		}
	}

	return targets, len(demanding), len(appLimited)
}

func (c *Controller) step() {
	c.mu.Lock()
	if c.portsSyncSuspend > 0 {
		c.mu.Unlock()
		return
	}
	if len(c.conns) == 0 {
		c.sample.Sharing = SharingSample{}
		// Restore effectivePoolMbps when idle ONLY from a confirmed ceiling (F04: release if unconfigured!).
		if c.cfg.RateConfigured && c.cfg.TotalRateMbps >= protocol.MinBrutalRateMbps {
			c.lastConfirmedPoolMbps = float64(c.cfg.TotalRateMbps)
			if c.guard.effectivePoolMbps < float64(c.cfg.TotalRateMbps) {
				c.guard.effectivePoolMbps = float64(c.cfg.TotalRateMbps)
			}
		} else {
			c.lastConfirmedPoolMbps = 0
			c.guard.effectivePoolMbps = 0
		}
		c.guard.effectiveGain = c.cfg.CwndGain
		c.guard.collapseStreak = 0
		c.guard.healthyStreak = 0
		c.guard.ewmaRetransPct = 0
		c.guard.ewmaRTTRatio = 0
		c.guard.guardState = "idle"
		c.demandingGroups = 0
		c.appLimitedGroups = 0
		guardFn, guardPool, guardProt := c.prepareGuardNotifyLocked()
		c.mu.Unlock()
		c.dispatchGuardNotify(guardFn, guardPool, guardProt)
		return
	}
	snapshot := make([]*trackedConn, 0, len(c.conns))
	for _, tc := range c.conns {
		snapshot = append(snapshot, tc)
	}
	tickMs := c.currentTickMs
	if tickMs <= 0 {
		tickMs = tickMultiUserMs
	}
	readInfo := c.readTCPInfoFn
	if readInfo == nil {
		readInfo = ReadTCPInfo
	}
	applyParams := c.applyParamsFn
	if applyParams == nil {
		applyParams = func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error) {
			usedV2, unverified, err := setBrutalParamsDetailed(fd, rateBps, cwndGain, groupID)
			if err == nil && unverified {
				c.paramUnverifiedWrites.Add(1)
			}
			return usedV2, err
		}
	}
	nowClock := c.nowFn
	c.mu.Unlock()

	now := time.Now()
	if nowClock != nil {
		now = nowClock()
	}
	type sampleResult struct {
		tc         *trackedConn
		metrics    SocketMetrics
		dtSec      float64
		tooShortDt bool
		dAcked     uint64
		dSent      uint64
		dRetrans   uint32
	}
	samples := make([]sampleResult, 0, len(snapshot))
	for _, tc := range snapshot {
		if tc.closed.Load() || tc.rawConn == nil {
			continue
		}
		var m SocketMetrics
		var readErr error
		ctrlErr := tc.rawConn.Control(func(fd uintptr) {
			m, readErr = readInfo(int(fd))
		})
		if ctrlErr != nil || readErr != nil {
			continue
		}
		sr := sampleResult{tc: tc, metrics: m}
		if tc.hasPrev {
			dt := now.Sub(tc.prevSampleTime).Seconds()
			if dt >= 0.05 {
				sr.dtSec = dt
				if m.BytesAcked >= tc.prevBytesAcked {
					sr.dAcked = m.BytesAcked - tc.prevBytesAcked
				}
				if m.BytesSent >= tc.prevBytesSent {
					sr.dSent = m.BytesSent - tc.prevBytesSent
				}
				if m.TotalRetrans >= tc.prevRetrans {
					sr.dRetrans = m.TotalRetrans - tc.prevRetrans
				}
			} else {
				sr.tooShortDt = true
			}
		}
		samples = append(samples, sr)
	}

	// Update per-connection metrics and aggregate per-client signals.
	// B04: Always read the LATEST c.cfg and c.policyGen AFTER re-acquiring c.mu so any concurrent
	// UpdateConfig during TCP_INFO sampling is applied with its matching generation (never tagging stale values!).
	c.mu.Lock()
	if c.portsSyncSuspend > 0 {
		c.mu.Unlock()
		return
	}
	cfg := c.cfg
	curGen := c.policyGen

	// Scale active byte threshold cleanly with current adaptive tick cadence (~256 Kbps equivalent).
	activeMinDeltaB := uint64(math.Max(4096, (float64(tickMs)/500.0)*16384.0))

	// K06: Isolate S13 anti-collapse guard input strictly to shared-pool Brutal connections
	// (exclude fallback, loopback, and independent customPool ports so non-shared traffic never distorts the shared pool).
	var sharedDeliveryMbps float64
	var sharedSentBytes uint64
	var sharedRetransBytes uint64
	var sharedRTTSum, sharedMinRTTSum float64
	var sharedRTTCount int

	sharedSmartClients := make(map[string]*smartClientAgg)

	var sharedGlobalAgg *smartClientAgg

	type customPortBucket struct {
		rateMbps float64

		globalGID    uint64
		globalFlows  []*trackedConn
		globalMig    bool
		globalGain   int
		smartClients map[string]*smartClientAgg
		sentBytes    uint64
		retransBytes uint64
	}
	customBuckets := make(map[string]*customPortBucket)

	addToSmartMap := func(m map[string]*smartClientAgg, tc *trackedConn, sm SocketMetrics, isActive bool) {
		ca, ok := m[tc.clientKey]
		if !ok {
			ca = &smartClientAgg{
				clientKey:      tc.clientKey,
				groupID:        tc.groupID,
				newestConnAge:  time.Hour,
				appliedRateBps: tc.appliedRateBps,
			}
			m[tc.clientKey] = ca
		}
		ca.flows = append(ca.flows, tc)
		ca.instMbps += tc.deliveryRateMbps
		ca.ewmaMbps += tc.ewmaDeliveryMbps
		ca.notsentBytes += uint64(sm.NotsentBytes)
		if sm.SndCwnd > 0 {
			ur := float64(sm.Unacked) / float64(sm.SndCwnd)
			if ur > ca.maxUnackedRatio {
				ca.maxUnackedRatio = ur
			}
		}
		if isActive {
			ca.active = true
		}
		age := now.Sub(tc.createdAt)
		if age < ca.newestConnAge {
			ca.newestConnAge = age
		}
		if tc.needsGroupMigrate {
			ca.needsMigrate = true
		}
		ca.overrideGain = groupGain(ca.overrideGain, tc.opts.CwndGain)
	}

	for _, sr := range samples {
		tc := sr.tc
		if tc.closed.Load() {
			continue
		}
		m := sr.metrics
		// B05/K11: When a wake-up happens <50ms after the previous sample, keep previous byte baseline intact
		// so accumulated deltas are preserved for the next valid tick instead of being dropped!
		if !sr.tooShortDt {
			tc.prevBytesAcked = m.BytesAcked
			tc.prevBytesSent = m.BytesSent
			tc.prevRetrans = m.TotalRetrans
			tc.prevSampleTime = now
			tc.hasPrev = true
		}

		if m.RTTMs > 0 {
			tc.rttMs = m.RTTMs
		}
		if m.MinRTTMs > 0 {
			tc.minRTTMs = m.MinRTTMs
		}

		// Delivery rate estimation: prefer dAcked/dt, falling back to kernel DeliveryRateBps on sub-RTT ticks.
		var delivMbps float64
		if sr.dtSec > 0 && sr.dAcked > 0 {
			delivMbps = (float64(sr.dAcked) * 8.0 / sr.dtSec) / 1e6
		} else if m.DeliveryRateBps > 0 && sr.dSent > 0 {
			delivMbps = (float64(m.DeliveryRateBps) * 8.0) / 1e6
		}
		tc.deliveryRateMbps = delivMbps
		if tc.ewmaDeliveryMbps == 0 {
			tc.ewmaDeliveryMbps = delivMbps
		} else {
			// Asymmetric EWMA: faster upward tracking (0.65) for instant burst promotion,
			// gentler downward decay (0.40) so single-RTT loss dips do not prematurely steal quota.
			alpha := 0.40
			if delivMbps > tc.ewmaDeliveryMbps {
				alpha = 0.65
			}
			tc.ewmaDeliveryMbps = alpha*delivMbps + (1-alpha)*tc.ewmaDeliveryMbps
		}

		if sr.dSent >= activeMinDeltaB || sr.dAcked >= activeMinDeltaB || m.NotsentBytes >= notsentActiveThreshB {
			tc.lastActiveAt = now
		}

		if sr.dSent > 0 {
			retransB := uint64(sr.dRetrans) * uint64(m.SndMSS)
			pct := (float64(retransB) / float64(sr.dSent)) * 100.0
			if pct > 100 {
				pct = 100
			}
			tc.retransPct = pct
			tc.lastSentBytes = sr.dSent
			tc.lastRetransBytes = retransB
		} else {
			tc.retransPct *= 0.7
			tc.lastSentBytes = 0
			tc.lastRetransBytes = 0
		}

		isActive := now.Sub(tc.lastActiveAt) <= activeWindow

		if tc.engineAct != "brutal" {
			continue
		}
		// B07: Mode C shared-443 loopback legs do NOT represent public-Internet RTT or client separation;
		// exclude them from shared S13 pool guard signals and group scheduling!
		if tc.isLoopback {
			continue
		}

		c.sample.AckedBytes += sr.dAcked
		c.sample.SentBytes += sr.dSent
		c.sample.RetransBytes += tc.lastRetransBytes

		if tc.customPool {
			b, ok := customBuckets[tc.opts.PortKey]
			if !ok {
				b = &customPortBucket{
					rateMbps: float64(tc.opts.RateMbps),

					globalGID:    tc.groupID,
					smartClients: make(map[string]*smartClientAgg),
				}
				customBuckets[tc.opts.PortKey] = b
			}
			b.sentBytes += tc.lastSentBytes
			b.retransBytes += tc.lastRetransBytes
			if tc.strategy == protocol.BrutalStrategyGlobalPool {
				b.globalFlows = append(b.globalFlows, tc)
				if tc.needsGroupMigrate {
					b.globalMig = true
				}
				b.globalGain = groupGain(b.globalGain, tc.opts.CwndGain)
			} else {
				addToSmartMap(b.smartClients, tc, m, isActive)
			}
		} else {
			sharedSentBytes += tc.lastSentBytes
			sharedRetransBytes += tc.lastRetransBytes
			if isActive {
				sharedDeliveryMbps += tc.deliveryRateMbps
				if tc.rttMs > 0 {
					sharedRTTSum += tc.rttMs
					if tc.minRTTMs > 0 {
						sharedMinRTTSum += tc.minRTTMs
					} else {
						sharedMinRTTSum += tc.rttMs
					}
					sharedRTTCount++
				}
			}
			if tc.strategy == protocol.BrutalStrategyGlobalPool {

				if sharedGlobalAgg == nil {
					sharedGlobalAgg = &smartClientAgg{
						clientKey:      "__global_pool__",
						groupID:        globalPoolGroupID,
						newestConnAge:  time.Hour,
						appliedRateBps: tc.appliedRateBps,
					}
				}
				sharedGlobalAgg.flows = append(sharedGlobalAgg.flows, tc)
				sharedGlobalAgg.instMbps += tc.deliveryRateMbps
				sharedGlobalAgg.ewmaMbps += tc.ewmaDeliveryMbps
				sharedGlobalAgg.notsentBytes += uint64(m.NotsentBytes)
				if m.SndCwnd > 0 {
					ur := float64(m.Unacked) / float64(m.SndCwnd)
					if ur > sharedGlobalAgg.maxUnackedRatio {
						sharedGlobalAgg.maxUnackedRatio = ur
					}
				}
				if isActive {
					sharedGlobalAgg.active = true
				}
				if age := now.Sub(tc.createdAt); age < sharedGlobalAgg.newestConnAge {
					sharedGlobalAgg.newestConnAge = age
				}
				if tc.needsGroupMigrate {

					sharedGlobalAgg.needsMigrate = true
				}
				sharedGlobalAgg.overrideGain = groupGain(sharedGlobalAgg.overrideGain, tc.opts.CwndGain)
			} else {
				addToSmartMap(sharedSmartClients, tc, m, isActive)
			}
		}
	}

	// Closed-loop triple-trigger anti-collapse & 3-tier loss-adaptive cwnd_gain (shared Brutal pool only, K06).
	var instRetransPct float64
	if sharedSentBytes > 0 {
		instRetransPct = math.Min(100.0, (float64(sharedRetransBytes)/float64(sharedSentBytes))*100.0)
	}
	var instRTTRatio float64
	if sharedRTTCount > 0 {
		avgRTT := sharedRTTSum / float64(sharedRTTCount)
		avgMinRTT := sharedMinRTTSum / float64(sharedRTTCount)
		instRTTRatio = avgRTT / math.Max(avgMinRTT, 5.0)
	}
	hasActiveTraffic := sharedSentBytes >= activeMinDeltaB
	sharedCeiling := c.sharedPoolCeilingLocked()
	if sharedCeiling > 0 {
		evaluateGuardAndGain(
			&c.guard,
			sharedCeiling,
			cfg.CwndGain,
			cfg.AutoProtectEnabled(),
			hasActiveTraffic,
			sharedDeliveryMbps,
			instRetransPct,
			instRTTRatio,
			now,
		)
	} else {
		c.guard.effectivePoolMbps = 0
		c.guard.guardState = "idle"
	}

	type groupUpdate struct {
		flows      []*trackedConn
		rateBps    uint64
		gain       uint32
		groupID    uint64
		migrate    bool
		migrateGen uint64
		policyGen  uint64
	}
	var updates []groupUpdate
	enqueueGroup := func(flows []*trackedConn, gid uint64, targetMbps float64, overrideGain int, migrate bool) {
		if len(flows) == 0 {
			return
		}
		targetGain := c.guard.effectiveGain
		if overrideGain >= MinBrutalCwndGain && overrideGain <= MaxBrutalCwndGain {
			targetGain = overrideGain
		}
		targetBps := mbpsToBytesPerSec(targetMbps)
		needUpdate := migrate
		var maxMigGen uint64
		for _, f := range flows {
			if f.closed.Load() {
				continue
			}
			if f.migrateGen > maxMigGen {
				maxMigGen = f.migrateGen
			}
			if !needUpdate {
				// Bypass 5% deadband when an explicit admin config change occurred (K11).
				if f.appliedGen != curGen {
					needUpdate = true
				} else {
					rateDiff := math.Abs(float64(targetBps)-float64(f.appliedRateBps)) / math.Max(1.0, float64(f.appliedRateBps))
					if rateDiff > 0.05 || uint32(targetGain) != f.appliedGain {
						needUpdate = true
					}
				}
			}
		}
		if needUpdate {
			updates = append(updates, groupUpdate{
				flows:      flows,
				rateBps:    targetBps,
				gain:       uint32(targetGain),
				groupID:    gid,
				migrate:    migrate,
				migrateGen: maxMigGen,
				policyGen:  curGen,
			})
		}
	}

	// 1. Shared-pool S13 smart_auto + optional global_pool unified budget allocation (F04, R09).
	// When smart_auto and global_pool coexist on the same shared pool, allocate from the SAME
	// effectivePoolMbps via S13 elastic water-filling so mixed strategies never double-book 2x pool.
	totalDemanding := 0
	totalAppLimited := 0
	c.sample.Sharing = measureSharing(sharedSmartClients)
	if len(sharedSmartClients) > 0 && sharedCeiling > 0 && c.guard.effectivePoolMbps > 0 {
		list := make([]*smartClientAgg, 0, len(sharedSmartClients)+1)
		for _, ca := range sharedSmartClients {
			list = append(list, ca)
		}
		if sharedGlobalAgg != nil {
			list = append(list, sharedGlobalAgg)
		}
		targets, dCnt, aCnt := allocateSmartAutoRates(
			c.guard.effectivePoolMbps,
			float64(cfg.PerClientMaxMbps),
			c.guard.ewmaRetransPct,
			list,
		)
		totalDemanding += dCnt
		totalAppLimited += aCnt
		for _, ca := range list {
			enqueueGroup(ca.flows, ca.groupID, targets[ca.groupID], ca.overrideGain, ca.needsMigrate)
		}
	} else if sharedGlobalAgg != nil && sharedCeiling > 0 {
		enqueueGroup(sharedGlobalAgg.flows, globalPoolGroupID, sharedRateCap(c.guard.effectivePoolMbps, cfg.PerClientMaxMbps), sharedGlobalAgg.overrideGain, sharedGlobalAgg.needsMigrate)
	}

	// 3. Per-port custom-capped pools (use each bucket's own loss ratio, isolated from shared pool, K06).
	for _, b := range customBuckets {
		if len(b.globalFlows) > 0 {
			enqueueGroup(b.globalFlows, b.globalGID, b.rateMbps, b.globalGain, b.globalMig)
		}
		if len(b.smartClients) > 0 {
			list := make([]*smartClientAgg, 0, len(b.smartClients))
			for _, ca := range b.smartClients {
				list = append(list, ca)
			}
			var bucketRetransPct float64
			if b.sentBytes > 0 {
				bucketRetransPct = math.Min(100.0, (float64(b.retransBytes)/float64(b.sentBytes))*100.0)
			}
			targets, dCnt, aCnt := allocateSmartAutoRates(b.rateMbps, 0, bucketRetransPct, list)
			totalDemanding += dCnt
			totalAppLimited += aCnt
			for _, ca := range list {
				enqueueGroup(ca.flows, ca.groupID, targets[ca.groupID], ca.overrideGain, ca.needsMigrate)
			}
		}
	}

	c.demandingGroups = totalDemanding
	c.appLimitedGroups = totalAppLimited
	isV1 := c.brutalV1Fallback.Load()
	guardFn, guardPool, guardProt := c.prepareGuardNotifyLocked()
	c.mu.Unlock()

	c.dispatchGuardNotify(guardFn, guardPool, guardProt)

	// Apply syscalls cleanly OUTSIDE c.mu so new accepts/detaches never block on kernel setsockopt.
	// On tcp-brutal v2, updating 1 live representative socket updates the entire kernel group_id;
	// on group_id migration or legacy v1 fallback, update every live socket in u.flows.
	type appliedFlowCommit struct {
		tc         *trackedConn
		rateBps    uint64
		gain       uint32
		clearMig   bool
		migrateGen uint64
		policyGen  uint64
		groupFlows []*trackedConn
	}
	commits := make([]appliedFlowCommit, 0, len(updates))

	for _, u := range updates {
		if u.migrate || isV1 {
			for _, tc := range u.flows {
				if tc.closed.Load() || tc.rawConn == nil {
					continue
				}
				var applyErr error
				var usedV2 bool
				ctrlErr := tc.rawConn.Control(func(fd uintptr) {
					usedV2, applyErr = applyParams(int(fd), u.rateBps, u.gain, u.groupID)
				})
				if ctrlErr == nil && applyErr == nil {
					if !usedV2 && !isV1 {
						c.brutalV1Fallback.Store(true)
						isV1 = true
					}
					commits = append(commits, appliedFlowCommit{
						tc:         tc,
						rateBps:    u.rateBps,
						gain:       u.gain,
						clearMig:   u.migrate,
						migrateGen: u.migrateGen,
						policyGen:  u.policyGen,
					})
				}
			}
			continue
		}

		// Try live flows in the v2 group until one socket succeeds (handles concurrent FD close gracefully).

		for idx, tc := range u.flows {
			if tc.closed.Load() || tc.rawConn == nil {
				continue
			}
			var applyErr error
			var usedV2 bool
			ctrlErr := tc.rawConn.Control(func(fd uintptr) {
				usedV2, applyErr = applyParams(int(fd), u.rateBps, u.gain, u.groupID)
			})
			if ctrlErr != nil || applyErr != nil {
				continue
			}
			if !usedV2 {
				// Kernel module is legacy v1 (no kernel group_id): mark v1 mode and also update remaining flows now.
				c.brutalV1Fallback.Store(true)
				isV1 = true
				commits = append(commits, appliedFlowCommit{tc: tc, rateBps: u.rateBps, gain: u.gain, policyGen: u.policyGen})
				for _, rest := range u.flows[idx+1:] {
					if rest.closed.Load() || rest.rawConn == nil {
						continue
					}
					var rErr error
					rCtrlErr := rest.rawConn.Control(func(fd uintptr) {
						_, rErr = applyParams(int(fd), u.rateBps, u.gain, u.groupID)
					})
					if rCtrlErr == nil && rErr == nil {
						commits = append(commits, appliedFlowCommit{tc: rest, rateBps: u.rateBps, gain: u.gain, policyGen: u.policyGen})
					}
				}

				break
			}
			commits = append(commits, appliedFlowCommit{
				rateBps:    u.rateBps,
				gain:       u.gain,
				policyGen:  u.policyGen,
				groupFlows: u.flows,
			})

			break
		}

	}

	needFollowUpRebalance := false
	if len(commits) > 0 {
		c.mu.Lock()
		// B04: If policyGen advanced while syscalls were running outside c.mu, do NOT tag appliedGen with
		// the newer generation; keep it older and trigger an immediate follow-up rebalance!
		latestGen := c.policyGen
		for _, cm := range commits {
			commitGen := cm.policyGen
			if commitGen != latestGen {
				needFollowUpRebalance = true
			}
			if cm.groupFlows != nil {
				for _, tc := range cm.groupFlows {
					tc.appliedRateBps = cm.rateBps
					tc.appliedGain = cm.gain
					if commitGen == latestGen {
						tc.appliedGen = commitGen
					}
				}
			} else if cm.tc != nil {
				cm.tc.appliedRateBps = cm.rateBps
				cm.tc.appliedGain = cm.gain
				if commitGen == latestGen {
					cm.tc.appliedGen = commitGen
				}
				if cm.clearMig && cm.tc.migrateGen <= cm.migrateGen {
					cm.tc.needsGroupMigrate = false
				}
			}
		}
		c.mu.Unlock()
	}
	if needFollowUpRebalance {
		c.triggerRebalance()
	}
}

// Snapshot returns live node-wide and per-port telemetry for the panel UI.
func (c *Controller) Snapshot() RuntimeSnapshot {
	hasBrutal := c.probeAvailableCC()

	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	configuredMbps := 0
	if c.cfg.RateConfigured {
		configuredMbps = c.cfg.TotalRateMbps
	}

	sample := c.sample
	sample.Session = c.startedAt.UTC().Format(time.RFC3339Nano)
	sample.ElapsedMS = now.Sub(c.startedAt).Milliseconds()
	sample.Policy = c.policyGen
	snap := RuntimeSnapshot{
		Sample:                sample,
		Strategy:              string(c.cfg.Strategy),
		AutoProtect:           c.cfg.AutoProtectEnabled(),
		ConfiguredTotalMbps:   configuredMbps,
		EffectivePoolMbps:     round1(c.guard.effectivePoolMbps),
		EffectiveCwndGain:     c.guard.effectiveGain,
		CurrentTickMs:         c.currentTickMs,
		DemandingGroups:       c.demandingGroups,
		AppLimitedGroups:      c.appLimitedGroups,
		AntiCollapseCount:     c.guard.antiCollapseCount,
		AntiCollapseHitCount:  c.guard.antiCollapseHitCount,
		GuardState:            c.guard.guardState,
		UnverifiedParamWrites: c.paramUnverifiedWrites.Load(),
		Ports:                 make([]PortRuntimeMetric, 0, len(c.ports)),
	}

	type portAcc struct {
		metric       PortRuntimeMetric
		groups       map[uint64]struct{}
		rttSum       float64
		minSum       float64
		rttCnt       int
		sentBytes    uint64
		retransBytes uint64
		rateSum      float64
		rateCnt      int
	}
	portMap := make(map[string]*portAcc, len(c.ports))
	for key, rp := range c.ports {
		engReq := string(protocol.BrutalEngineBrutal)
		strat := rp.strategy
		if strat == "" {
			strat = string(c.cfg.Strategy)
		}
		customPool := protocol.IsIndependentBrutalRate(rp.rateMbps)
		engAct, engErr := resolveEffectiveEngine(hasBrutal, c.cfg.RateConfigured, customPool, rp.rateMbps)
		targetRate := 0.0
		if engAct == "brutal" {
			targetRate = c.guard.effectivePoolMbps
			if customPool {
				targetRate = float64(rp.rateMbps)
			}
		}
		portMap[key] = &portAcc{
			metric: PortRuntimeMetric{
				Key:                rp.key,
				Kind:               rp.kind,
				Name:               rp.name,
				ListenPort:         rp.listenPort,
				TargetAddr:         rp.targetAddr,
				EngineRequested:    engReq,
				EngineActive:       engAct,
				Strategy:           strat,
				CustomPool:         customPool,
				ConfiguredRateMbps: rp.rateMbps,
				ConfiguredGain:     rp.cwndGain,
				TargetRateMbps:     round1(targetRate),
				LastError:          engErr,
			},
			groups: make(map[uint64]struct{}),
		}
	}

	globalGroups := make(map[uint64]struct{})
	sharedGroupRates := make(map[uint64]uint64) // R09: deduplicated per-group target rate for overbook visibility
	var globalRTTSum, globalMinSum float64
	var globalRTTCnt int
	var globalSentBytes, globalRetransBytes uint64

	for _, tc := range c.conns {
		if tc.closed.Load() {
			continue
		}
		if !tc.isLoopback && !tc.customPool && tc.engineAct == "brutal" && tc.appliedRateBps > 0 {
			if tc.appliedRateBps > sharedGroupRates[tc.groupID] {
				sharedGroupRates[tc.groupID] = tc.appliedRateBps
			}
		}
		snap.TotalConns++
		isActive := now.Sub(tc.lastActiveAt) <= activeWindow
		if isActive {
			snap.ActiveConns++
			globalGroups[tc.groupID] = struct{}{}
			snap.AggregateDeliveryMbs += tc.deliveryRateMbps
		}
		if tc.rttMs > 0 {
			globalRTTSum += tc.rttMs
			if tc.minRTTMs > 0 {
				globalMinSum += tc.minRTTMs
			} else {
				globalMinSum += tc.rttMs
			}
			globalRTTCnt++
		}
		if tc.lastSentBytes > 0 {
			globalSentBytes += tc.lastSentBytes
			globalRetransBytes += tc.lastRetransBytes
		}

		acc, ok := portMap[tc.opts.PortKey]
		if !ok {
			acc = &portAcc{
				metric: PortRuntimeMetric{
					Key:                tc.opts.PortKey,
					Kind:               tc.opts.PortKind,
					Name:               tc.opts.PortName,
					ListenPort:         tc.opts.ListenPort,
					TargetAddr:         tc.opts.TargetAddr,
					EngineRequested:    tc.engineReq,
					EngineActive:       tc.engineAct,
					Strategy:           string(tc.strategy),
					ConfiguredRateMbps: tc.opts.RateMbps,
					ConfiguredGain:     tc.opts.CwndGain,
				},
				groups: make(map[uint64]struct{}),
			}
			portMap[tc.opts.PortKey] = acc
		}
		acc.metric.ActiveConns++
		if tc.engineAct == "brutal" {
			acc.metric.BrutalConns++
		} else {
			acc.metric.FallbackConns++
		}
		if tc.isLoopback {
			acc.metric.LoopbackConns++
		}
		if tc.lastErr != "" {
			acc.metric.LastError = tc.lastErr
		}
		acc.groups[tc.groupID] = struct{}{}
		acc.metric.DeliveryRateMbps += tc.deliveryRateMbps
		if tc.engineAct == "brutal" && tc.appliedRateBps > 0 {
			acc.rateSum += (float64(tc.appliedRateBps) * 8.0) / 1e6
			acc.rateCnt++
		}
		if tc.rttMs > 0 {
			acc.rttSum += tc.rttMs
			if tc.minRTTMs > 0 {
				acc.minSum += tc.minRTTMs
			} else {
				acc.minSum += tc.rttMs
			}
			acc.rttCnt++
		}
		if tc.lastSentBytes > 0 {
			acc.sentBytes += tc.lastSentBytes
			acc.retransBytes += tc.lastRetransBytes
		}
	}

	snap.ActiveGroups = len(globalGroups)
	var sharedGroupSumBps uint64
	for _, bps := range sharedGroupRates {
		sharedGroupSumBps += bps
	}
	if sharedGroupSumBps > 0 {
		snap.GroupFloorSumMbps = round1((float64(sharedGroupSumBps) * 8.0) / 1e6)
		if len(sharedGroupRates) > 1 && snap.EffectivePoolMbps > 0 && snap.GroupFloorSumMbps > snap.EffectivePoolMbps*1.05 {
			snap.GroupFloorOverbooked = true
		}
	}
	snap.AggregateDeliveryMbs = round1(snap.AggregateDeliveryMbs)
	if globalRTTCnt > 0 {
		snap.AvgRTTMs = round1(globalRTTSum / float64(globalRTTCnt))
		snap.AvgMinRTTMs = round1(globalMinSum / float64(globalRTTCnt))
	}
	// --- 面板按当前样本统计全部端口。共享池的平滑值只用于调度，不替代观测值 ---
	snap.AvgRetransPct, snap.RetransSampled = retransmissionSample(globalSentBytes, globalRetransBytes)

	for _, acc := range portMap {
		if acc.metric.ActiveConns > 0 {
			if acc.metric.BrutalConns > 0 {
				acc.metric.EngineActive = "brutal"
			} else {
				acc.metric.EngineActive = "fallback"
			}
		}
		acc.metric.ActiveGroups = len(acc.groups)
		acc.metric.DeliveryRateMbps = round1(acc.metric.DeliveryRateMbps)
		if acc.rateCnt > 0 {
			acc.metric.TargetRateMbps = round1(acc.rateSum / float64(acc.rateCnt))
		} else if acc.metric.EngineActive != "brutal" {
			acc.metric.TargetRateMbps = 0
		}
		if acc.rttCnt > 0 {
			acc.metric.AvgRTTMs = round1(acc.rttSum / float64(acc.rttCnt))
			acc.metric.MinRTTMs = round1(acc.minSum / float64(acc.rttCnt))
		}
		acc.metric.RetransPct, acc.metric.RetransSampled = retransmissionSample(acc.sentBytes, acc.retransBytes)
		snap.Ports = append(snap.Ports, acc.metric)
	}
	sort.Slice(snap.Ports, func(i, j int) bool {
		if snap.Ports[i].Kind != snap.Ports[j].Kind {
			return snap.Ports[i].Kind < snap.Ports[j].Kind
		}
		return snap.Ports[i].ListenPort < snap.Ports[j].ListenPort
	})
	return snap
}

// --- 同一组只有一份内核参数，多个显式增益冲突时取较低值 ---
func groupGain(current, next int) int {
	if next < MinBrutalCwndGain || next > MaxBrutalCwndGain {
		return current
	}
	if current == 0 {
		return next
	}
	return min(current, next)
}

func sharedRateCap(pool float64, limit int) float64 {
	if limit > 0 {
		return min(pool, float64(limit))
	}
	return pool
}

func computeGroupID(strategy protocol.BrutalStrategy, portKey, clientKey string, customPool bool) uint64 {
	if strategy == protocol.BrutalStrategyGlobalPool && !customPool {
		return globalPoolGroupID
	}
	h := fnv.New64a()
	if customPool {
		_, _ = h.Write([]byte(portKey))
		_, _ = h.Write([]byte("|"))
		if strategy == protocol.BrutalStrategyGlobalPool {
			// Port-wide shared pool.
			return h.Sum64() | 2
		}
	}
	_, _ = h.Write([]byte(clientKey))
	return h.Sum64() | 2
}

func mbpsToBytesPerSec(mbps float64) uint64 {
	if mbps <= 0 {
		return MinBrutalRateBytesPerSec
	}
	bps := uint64(math.Round(mbps * 125000.0)) // 1 Mbps = 1,000,000 bits/s = 125,000 bytes/s
	if bps < MinBrutalRateBytesPerSec {
		bps = MinBrutalRateBytesPerSec
	}
	return bps
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// FormatSummary returns a compact human-readable one-line summary for logs.
func (s RuntimeSnapshot) FormatSummary() string {
	return fmt.Sprintf("strategy=%s tick=%dms pool=%.0f/%dMbps active=%d conns/%d groups(demand=%d,app=%d) delivery=%.1fMbps rtt=%.1fms retrans=%.1f%% guard=%s",
		s.Strategy, s.CurrentTickMs, s.EffectivePoolMbps, s.ConfiguredTotalMbps, s.ActiveConns, s.ActiveGroups, s.DemandingGroups, s.AppLimitedGroups, s.AggregateDeliveryMbs, s.AvgRTTMs, s.AvgRetransPct, s.GuardState)
}
