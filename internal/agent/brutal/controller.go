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
	engineAct         string // brutal | skyline | fallback
	strategy          protocol.BrutalStrategy
	inheritStrategy   bool
	groupID           uint64
	needsGroupMigrate bool
	customPool        bool // true when port has explicit RateMbps > 0

	// Last applied brutal parameters (avoid redundant syscalls).
	appliedRateBps uint64
	appliedGain    uint32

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
	lastGoodputMbps   float64
	lastProbeUpAt     time.Time
	antiCollapseCount uint64
	guardState        string
}

// Controller manages all active Brutal/Skyline connections across W-UI inbounds, AnyTLS listeners,
// and custom external ports. It runs the S13 adaptive closed-loop scheduler (250/350/500ms) that
// reads kernel TCP_INFO send-queue pressure, dynamically redistributes bandwidth via elastic
// water-filling, adapts cwnd_gain across 3 loss tiers, and enforces triple-trigger anti-collapse.
type Controller struct {
	mu               sync.Mutex
	cfg              protocol.NodeBrutalConfig
	conns            map[uint64]*trackedConn
	activeByClient   map[string]int
	ports            map[string]registeredPort
	nextConnID       atomic.Uint64
	closingConns     atomic.Int64 // 已置位 closed 但尚未在锁内移除的连接数，用于 O(1) 周期计算
	brutalV1Fallback atomic.Bool
	stopCh           chan struct{}
	stopOnce         sync.Once
	rebalanceCh      chan struct{}
	availCCCache     struct {
		checkedAt time.Time
		hasBrutal bool
		hasSky    bool
	}

	// Dynamic closed-loop state.
	guard            guardEvalState
	currentTickMs    int
	demandingGroups  int
	appLimitedGroups int
}

// NewController constructs and starts a new TCP Brutal / Skyline runtime controller.
func NewController() *Controller {
	def := protocol.DefaultNodeBrutalConfig()
	c := &Controller{
		cfg:            def,
		conns:          make(map[uint64]*trackedConn),
		activeByClient: make(map[string]int),
		ports:          make(map[string]registeredPort),
		stopCh:         make(chan struct{}),
		rebalanceCh:    make(chan struct{}, 1),
		currentTickMs:  tickIdleOrSingleMs,
		guard: guardEvalState{
			effectivePoolMbps: float64(def.TotalRateMbps),
			effectiveGain:     def.CwndGain,
			guardState:        "idle",
		},
	}
	go c.loop()
	return c
}

// Stop shuts down the background controller ticker.
func (c *Controller) Stop() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
	})
}

// UpdateConfig hot-updates the node-wide Brutal/Skyline strategy, pool ceiling, and gain
// with zero disconnects, live-migrating group_ids when switching between smart_auto and global_pool.
func (c *Controller) UpdateConfig(cfg *protocol.NodeBrutalConfig) {
	next := protocol.DefaultNodeBrutalConfig()
	if cfg != nil {
		next = cfg.Clone()
	}
	next.Normalize()

	c.mu.Lock()
	prevTotal := c.cfg.TotalRateMbps
	c.cfg = next
	// Reset ceiling immediately if admin changed total_rate_mbps or raised it.
	if c.guard.effectivePoolMbps <= 0 || prevTotal != next.TotalRateMbps || c.guard.effectivePoolMbps > float64(next.TotalRateMbps) {
		c.guard.effectivePoolMbps = float64(next.TotalRateMbps)
	}
	c.guard.effectiveGain = next.CwndGain
	c.guard.collapseStreak = 0
	c.guard.healthyStreak = 0

	// Live-migrate inheriting connections if strategy switched (e.g., smart_auto <-> global_pool).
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
			}
		}
	}
	c.mu.Unlock()

	c.triggerRebalance()
}

// UpdatePortPolicy hot-updates live tracked connections belonging to portKey when an operator
// edits a custom port's engine, strategy, rate cap, or cwnd_gain without dropping active streams.
func (c *Controller) UpdatePortPolicy(portKey, engine, strategy string, rateMbps, cwndGain int) {
	c.mu.Lock()
	cfg := c.cfg
	reqEngine := strings.ToLower(strings.TrimSpace(engine))
	if reqEngine == "" || reqEngine == "inherit" {
		reqEngine = string(cfg.DefaultEngine)
	}
	rawStrat := protocol.NormalizeBrutalStrategy(strategy, true)
	inheritStrat := rawStrat == ""
	reqStrategy := rawStrat
	if inheritStrat {
		reqStrategy = protocol.NormalizeBrutalStrategy(string(cfg.Strategy), false)
	}
	customPool := rateMbps > 0

	changed := false
	for _, tc := range c.conns {
		if tc.closed.Load() || tc.opts.PortKey != portKey {
			continue
		}
		tc.opts.Engine = engine
		tc.opts.Strategy = strategy
		tc.opts.RateMbps = rateMbps
		tc.opts.CwndGain = cwndGain
		tc.engineReq = reqEngine
		tc.inheritStrategy = inheritStrat
		tc.strategy = reqStrategy
		tc.customPool = customPool
		newGID := computeGroupID(reqStrategy, portKey, tc.clientKey, customPool)
		if newGID != tc.groupID {
			tc.groupID = newGID
			tc.needsGroupMigrate = true
		}
		changed = true
	}
	c.mu.Unlock()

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

// RegisterPort records a taken-over port so it appears in RuntimeSnapshot even with 0 active connections.
func (c *Controller) RegisterPort(key, kind, name string, listenPort int, targetAddr, engine, strategy string, rateMbps, cwndGain int) {
	c.mu.Lock()
	c.ports[key] = registeredPort{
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
	c.mu.Unlock()
}

// UnregisterPort removes a stopped port listener from telemetry tracking.
func (c *Controller) UnregisterPort(key string) {
	c.mu.Lock()
	delete(c.ports, key)
	c.mu.Unlock()
}

// ClearPortsByKind removes all registered ports of the given kind ("inbound" or "custom").
func (c *Controller) ClearPortsByKind(kind string) {
	c.mu.Lock()
	for k, p := range c.ports {
		if p.kind == kind {
			delete(c.ports, k)
		}
	}
	c.mu.Unlock()
}

func (c *Controller) triggerRebalance() {
	select {
	case c.rebalanceCh <- struct{}{}:
	default:
	}
}

func readAvailableCCProc() (hasBrutal, hasSky bool) {
	raw, err := os.ReadFile("/proc/sys/net/ipv4/tcp_available_congestion_control")
	if err == nil {
		for _, tok := range strings.Fields(string(raw)) {
			switch tok {
			case "brutal":
				hasBrutal = true
			case "skyline_cc":
				hasSky = true
			}
		}
	}
	return hasBrutal, hasSky
}

func (c *Controller) probeAvailableCC() (hasBrutal, hasSky bool) {
	c.mu.Lock()
	if time.Since(c.availCCCache.checkedAt) < 3*time.Second {
		hb, hs := c.availCCCache.hasBrutal, c.availCCCache.hasSky
		c.mu.Unlock()
		return hb, hs
	}
	c.mu.Unlock()

	hasBrutal, hasSky = readAvailableCCProc()

	c.mu.Lock()
	c.availCCCache.checkedAt = time.Now()
	c.availCCCache.hasBrutal = hasBrutal
	c.availCCCache.hasSky = hasSky
	c.mu.Unlock()
	return hasBrutal, hasSky
}

// InvalidateCCCache forces an immediate refresh of available congestion control algorithms
// (called right after installing or uninstalling tcp-brutal / skyline-speeder).
func (c *Controller) InvalidateCCCache() {
	c.mu.Lock()
	c.availCCCache.checkedAt = time.Time{}
	c.mu.Unlock()
}

// AttachConn configures TCP_CONGESTION & initial TCP_BRUTAL_PARAMS on an accepted client TCPConn
// and registers it for live TCP_INFO closed-loop scheduling. Always fails open if kernel module
// is not loaded yet so user proxy connections are never disrupted.
func (c *Controller) AttachConn(conn *net.TCPConn, opts AttachOptions) func() {
	if conn == nil {
		return func() {}
	}
	_ = conn.SetNoDelay(true)
	rc, err := conn.SyscallConn()
	if err != nil {
		return func() {}
	}

	hasBrutal, hasSky := c.probeAvailableCC()

	clientKey := strings.TrimSpace(opts.ClientKey)
	if clientKey == "" {
		if ta, ok := conn.RemoteAddr().(*net.TCPAddr); ok && ta != nil && ta.IP != nil {
			clientKey = ta.IP.String()
		} else if conn.RemoteAddr() != nil {
			clientKey = conn.RemoteAddr().String()
		}
	}

	c.mu.Lock()
	cfg := c.cfg
	effPoolMbps := c.guard.effectivePoolMbps
	if effPoolMbps <= 0 {
		effPoolMbps = float64(cfg.TotalRateMbps)
	}
	effGain := c.guard.effectiveGain
	if effGain <= 0 {
		effGain = cfg.CwndGain
	}

	reqEngine := strings.ToLower(strings.TrimSpace(opts.Engine))
	if reqEngine == "" || reqEngine == "inherit" {
		reqEngine = string(cfg.DefaultEngine)
	}
	rawStrat := protocol.NormalizeBrutalStrategy(opts.Strategy, true)
	inheritStrat := rawStrat == ""
	reqStrategy := rawStrat
	if inheritStrat {
		reqStrategy = protocol.NormalizeBrutalStrategy(string(cfg.Strategy), false)
	}

	customPool := opts.RateMbps > 0
	groupID := computeGroupID(reqStrategy, opts.PortKey, clientKey, customPool)

	initRateMbps := effPoolMbps
	if customPool {
		initRateMbps = float64(opts.RateMbps)
	} else if cfg.PerClientMaxMbps > 0 && float64(cfg.PerClientMaxMbps) < initRateMbps {
		initRateMbps = float64(cfg.PerClientMaxMbps)
	}
	initGain := effGain
	if opts.CwndGain >= MinBrutalCwndGain && opts.CwndGain <= MaxBrutalCwndGain {
		initGain = opts.CwndGain
	}
	initRateBps := mbpsToBytesPerSec(initRateMbps)

	// If another live socket already belongs to this kernel v2 group_id, inherit its current
	// scheduled rate so opening a parallel connection (e.g. browser tab / multi-thread download)
	// never clobbers the kernel group's pacing ceiling back to effPoolMbps.
	for _, existing := range c.conns {
		if !existing.closed.Load() && existing.engineAct == "brutal" && existing.groupID == groupID && existing.appliedRateBps > 0 {
			initRateBps = existing.appliedRateBps
			if opts.CwndGain < MinBrutalCwndGain && existing.appliedGain >= MinBrutalCwndGain {
				initGain = int(existing.appliedGain)
			}
			break
		}
	}
	c.mu.Unlock()

	// Resolve active engine with graceful fail-open.
	engineAct := "fallback"
	switch reqEngine {
	case string(protocol.BrutalEngineSkyline):
		if hasSky {
			engineAct = "skyline"
		} else if hasBrutal {
			engineAct = "brutal"
		}
	case string(protocol.BrutalEngineAuto):
		if hasBrutal {
			engineAct = "brutal"
		} else if hasSky {
			engineAct = "skyline"
		}
	default: // brutal
		if hasBrutal {
			engineAct = "brutal"
		} else if hasSky {
			engineAct = "skyline"
		}
	}

	var lastErr string
	if engineAct == "brutal" {
		var setErr error
		var usedV2 bool
		ctrlErr := rc.Control(func(fd uintptr) {
			if err := SetTCPCongestion(int(fd), "brutal"); err != nil {
				setErr = err
				return
			}
			usedV2, setErr = setBrutalParamsAware(int(fd), initRateBps, uint32(initGain), groupID)
		})
		if ctrlErr != nil {
			engineAct = "fallback"
			lastErr = ctrlErr.Error()
		} else if setErr != nil {
			engineAct = "fallback"
			lastErr = setErr.Error()
		} else if !usedV2 {
			c.brutalV1Fallback.Store(true)
		}
	} else if engineAct == "skyline" {
		var setErr error
		ctrlErr := rc.Control(func(fd uintptr) {
			setErr = SetTCPCongestion(int(fd), "skyline_cc")
		})
		if ctrlErr != nil {
			engineAct = "fallback"
			lastErr = ctrlErr.Error()
		} else if setErr != nil {
			engineAct = "fallback"
			lastErr = setErr.Error()
		}
	} else {
		lastErr = "内核加速模块未加载，已自动回退系统默认拥塞控制"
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
		appliedRateBps:  initRateBps,
		appliedGain:     uint32(initGain),
		lastErr:         lastErr,
	}

	c.mu.Lock()
	c.conns[id] = tc
	c.activeByClient[clientKey]++
	needWake := c.currentTickMs > tickMultiUserMs && len(c.activeByClient) >= 2
	c.mu.Unlock()

	if needWake {
		c.triggerRebalance()
	}

	var detachOnce sync.Once
	return func() {
		detachOnce.Do(func() {
			c.closingConns.Add(1)
			tc.closed.Store(true)
			c.mu.Lock()
			if _, ok := c.conns[id]; ok {
				delete(c.conns, id)
				if cnt := c.activeByClient[clientKey]; cnt <= 1 {
					delete(c.activeByClient, clientKey)
				} else {
					c.activeByClient[clientKey] = cnt - 1
				}
			}
			c.closingConns.Add(-1)
			c.mu.Unlock()
		})
	}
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
		st.guardState = "idle"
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
		st.lastGoodputMbps = aggDeliveryMbps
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
			st.effectivePoolMbps = math.Min(ceilingMbps, math.Max(floorMbps, st.effectivePoolMbps*factor))
			st.antiCollapseCount++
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
	st.lastGoodputMbps = aggDeliveryMbps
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
		curCapMbps := float64(ca.appliedRateBps) * 8.0 / 1e6
		isNew := ca.newestConnAge < 450*time.Millisecond
		peakDemand := math.Max(ca.ewmaMbps, ca.instMbps)
		// Kernel queue backlog (>=48 KiB) or window saturation (>=72%) identifies greedy/burst
		// flows before the first cross-ocean RTT ACK returns, while ignoring brief web page loads.
		kernelHungry := ca.notsentBytes >= notsentDemandingThresh || ca.maxUnackedRatio >= 0.72
		// Scale-invariant rate saturation check (works smoothly from 5 Mbps to 10 Gbps and 2 to 200+ users).
		rateSaturated := curCapMbps <= 0.6 || peakDemand >= curCapMbps*0.72
		if isNew || kernelHungry || rateSaturated {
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
	if len(c.conns) == 0 {
		// Restore effectivePoolMbps when idle so new traffic starts at full configured speed.
		if c.guard.effectivePoolMbps < float64(c.cfg.TotalRateMbps) {
			c.guard.effectivePoolMbps = float64(c.cfg.TotalRateMbps)
		}
		c.guard.effectiveGain = c.cfg.CwndGain
		c.guard.collapseStreak = 0
		c.guard.healthyStreak = 0
		c.guard.ewmaRetransPct = 0
		c.guard.ewmaRTTRatio = 0
		c.guard.guardState = "idle"
		c.demandingGroups = 0
		c.appLimitedGroups = 0
		c.mu.Unlock()
		return
	}
	snapshot := make([]*trackedConn, 0, len(c.conns))
	for _, tc := range c.conns {
		snapshot = append(snapshot, tc)
	}
	cfg := c.cfg
	tickMs := c.currentTickMs
	if tickMs <= 0 {
		tickMs = tickMultiUserMs
	}
	c.mu.Unlock()

	now := time.Now()
	type sampleResult struct {
		tc       *trackedConn
		metrics  SocketMetrics
		dtSec    float64
		dAcked   uint64
		dSent    uint64
		dRetrans uint32
	}
	samples := make([]sampleResult, 0, len(snapshot))
	for _, tc := range snapshot {
		if tc.closed.Load() || tc.rawConn == nil {
			continue
		}
		var m SocketMetrics
		var readErr error
		ctrlErr := tc.rawConn.Control(func(fd uintptr) {
			m, readErr = ReadTCPInfo(int(fd))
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
			}
		}
		samples = append(samples, sr)
	}

	// Update per-connection metrics and aggregate per-client signals.
	c.mu.Lock()

	// Scale active byte threshold cleanly with current adaptive tick cadence (~256 Kbps equivalent).
	activeMinDeltaB := uint64(math.Max(4096, (float64(tickMs)/500.0)*16384.0))

	var aggDeliveryMbps float64
	var aggSentBytes uint64
	var aggRetransBytes uint64
	var rttSum, minRTTSum float64
	var rttCount int

	sharedSmartClients := make(map[string]*smartClientAgg)
	sharedGlobalFlows := make([]*trackedConn, 0)
	var sharedGlobalMigrate bool
	var sharedGlobalOverrideGain int

	type customPortBucket struct {
		rateMbps     float64
		globalPool   bool
		globalGID    uint64
		globalFlows  []*trackedConn
		globalMig    bool
		globalGain   int
		smartClients map[string]*smartClientAgg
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
		if tc.opts.CwndGain >= MinBrutalCwndGain && tc.opts.CwndGain <= MaxBrutalCwndGain && ca.overrideGain == 0 {
			ca.overrideGain = tc.opts.CwndGain
		}
	}

	for _, sr := range samples {
		tc := sr.tc
		if tc.closed.Load() {
			continue
		}
		m := sr.metrics
		tc.prevBytesAcked = m.BytesAcked
		tc.prevBytesSent = m.BytesSent
		tc.prevRetrans = m.TotalRetrans
		tc.prevSampleTime = now
		tc.hasPrev = true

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
			aggSentBytes += sr.dSent
			aggRetransBytes += retransB
		} else {
			tc.retransPct *= 0.7
			tc.lastSentBytes = 0
			tc.lastRetransBytes = 0
		}

		isActive := now.Sub(tc.lastActiveAt) <= activeWindow
		if isActive {
			aggDeliveryMbps += tc.deliveryRateMbps
			if tc.rttMs > 0 {
				rttSum += tc.rttMs
				if tc.minRTTMs > 0 {
					minRTTSum += tc.minRTTMs
				} else {
					minRTTSum += tc.rttMs
				}
				rttCount++
			}
		}

		if tc.engineAct != "brutal" {
			continue
		}

		if tc.customPool {
			b, ok := customBuckets[tc.opts.PortKey]
			if !ok {
				b = &customPortBucket{
					rateMbps:     float64(tc.opts.RateMbps),
					globalPool:   tc.strategy == protocol.BrutalStrategyGlobalPool,
					globalGID:    tc.groupID,
					smartClients: make(map[string]*smartClientAgg),
				}
				customBuckets[tc.opts.PortKey] = b
			}
			if tc.strategy == protocol.BrutalStrategyGlobalPool {
				b.globalFlows = append(b.globalFlows, tc)
				if tc.needsGroupMigrate {
					b.globalMig = true
				}
				if tc.opts.CwndGain >= MinBrutalCwndGain && tc.opts.CwndGain <= MaxBrutalCwndGain && b.globalGain == 0 {
					b.globalGain = tc.opts.CwndGain
				}
			} else {
				addToSmartMap(b.smartClients, tc, m, isActive)
			}
		} else if tc.strategy == protocol.BrutalStrategyGlobalPool {
			sharedGlobalFlows = append(sharedGlobalFlows, tc)
			if tc.needsGroupMigrate {
				sharedGlobalMigrate = true
			}
			if tc.opts.CwndGain >= MinBrutalCwndGain && tc.opts.CwndGain <= MaxBrutalCwndGain && sharedGlobalOverrideGain == 0 {
				sharedGlobalOverrideGain = tc.opts.CwndGain
			}
		} else {
			addToSmartMap(sharedSmartClients, tc, m, isActive)
		}
	}

	// Closed-loop triple-trigger anti-collapse & 3-tier loss-adaptive cwnd_gain.
	var instRetransPct float64
	if aggSentBytes > 0 {
		instRetransPct = math.Min(100.0, (float64(aggRetransBytes)/float64(aggSentBytes))*100.0)
	}
	var instRTTRatio float64
	if rttCount > 0 {
		avgRTT := rttSum / float64(rttCount)
		avgMinRTT := minRTTSum / float64(rttCount)
		instRTTRatio = avgRTT / math.Max(avgMinRTT, 5.0)
	}
	hasActiveTraffic := aggSentBytes >= activeMinDeltaB
	evaluateGuardAndGain(
		&c.guard,
		float64(cfg.TotalRateMbps),
		cfg.CwndGain,
		cfg.AutoProtectEnabled(),
		hasActiveTraffic,
		aggDeliveryMbps,
		instRetransPct,
		instRTTRatio,
		now,
	)

	type groupUpdate struct {
		flows   []*trackedConn
		rateBps uint64
		gain    uint32
		groupID uint64
		migrate bool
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
		if !needUpdate {
			for _, f := range flows {
				if f.closed.Load() {
					continue
				}
				rateDiff := math.Abs(float64(targetBps)-float64(f.appliedRateBps)) / math.Max(1.0, float64(f.appliedRateBps))
				if rateDiff > 0.05 || uint32(targetGain) != f.appliedGain {
					needUpdate = true
					break
				}
			}
		}
		if needUpdate {
			updates = append(updates, groupUpdate{
				flows:   flows,
				rateBps: targetBps,
				gain:    uint32(targetGain),
				groupID: gid,
				migrate: migrate,
			})
		}
	}

	// 1. Shared-pool S13 smart_auto clients.
	totalDemanding := 0
	totalAppLimited := 0
	if len(sharedSmartClients) > 0 {
		list := make([]*smartClientAgg, 0, len(sharedSmartClients))
		for _, ca := range sharedSmartClients {
			list = append(list, ca)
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
	}

	// 2. Shared-pool optional global_pool clients (still protected by triple-trigger guard & 3-tier gain).
	if len(sharedGlobalFlows) > 0 {
		enqueueGroup(sharedGlobalFlows, globalPoolGroupID, c.guard.effectivePoolMbps, sharedGlobalOverrideGain, sharedGlobalMigrate)
	}

	// 3. Per-port custom-capped pools.
	for _, b := range customBuckets {
		if len(b.globalFlows) > 0 {
			enqueueGroup(b.globalFlows, b.globalGID, b.rateMbps, b.globalGain, b.globalMig)
		}
		if len(b.smartClients) > 0 {
			list := make([]*smartClientAgg, 0, len(b.smartClients))
			for _, ca := range b.smartClients {
				list = append(list, ca)
			}
			targets, dCnt, aCnt := allocateSmartAutoRates(b.rateMbps, 0, c.guard.ewmaRetransPct, list)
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
	c.mu.Unlock()

	// Apply syscalls cleanly OUTSIDE c.mu so new accepts/detaches never block on kernel setsockopt.
	// On tcp-brutal v2, updating 1 live representative socket updates the entire kernel group_id;
	// on group_id migration or legacy v1 fallback, update every live socket in u.flows.
	type appliedFlowCommit struct {
		tc         *trackedConn
		rateBps    uint64
		gain       uint32
		clearMig   bool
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
					usedV2, applyErr = setBrutalParamsAware(int(fd), u.rateBps, u.gain, u.groupID)
				})
				if ctrlErr == nil && applyErr == nil {
					if !usedV2 && !isV1 {
						c.brutalV1Fallback.Store(true)
						isV1 = true
					}
					commits = append(commits, appliedFlowCommit{
						tc:       tc,
						rateBps:  u.rateBps,
						gain:     u.gain,
						clearMig: u.migrate,
					})
				}
			}
			continue
		}

		// Try live flows in the v2 group until one socket succeeds (handles concurrent FD close gracefully).
		appliedV2 := false
		for idx, tc := range u.flows {
			if tc.closed.Load() || tc.rawConn == nil {
				continue
			}
			var applyErr error
			var usedV2 bool
			ctrlErr := tc.rawConn.Control(func(fd uintptr) {
				usedV2, applyErr = setBrutalParamsAware(int(fd), u.rateBps, u.gain, u.groupID)
			})
			if ctrlErr != nil || applyErr != nil {
				continue
			}
			if !usedV2 {
				// Kernel module is legacy v1 (no kernel group_id): mark v1 mode and also update remaining flows now.
				c.brutalV1Fallback.Store(true)
				isV1 = true
				commits = append(commits, appliedFlowCommit{tc: tc, rateBps: u.rateBps, gain: u.gain})
				for _, rest := range u.flows[idx+1:] {
					if rest.closed.Load() || rest.rawConn == nil {
						continue
					}
					var rErr error
					rCtrlErr := rest.rawConn.Control(func(fd uintptr) {
						_, rErr = setBrutalParamsAware(int(fd), u.rateBps, u.gain, u.groupID)
					})
					if rCtrlErr == nil && rErr == nil {
						commits = append(commits, appliedFlowCommit{tc: rest, rateBps: u.rateBps, gain: u.gain})
					}
				}
				appliedV2 = true
				break
			}
			commits = append(commits, appliedFlowCommit{
				rateBps:    u.rateBps,
				gain:       u.gain,
				groupFlows: u.flows,
			})
			appliedV2 = true
			break
		}
		_ = appliedV2
	}

	if len(commits) > 0 {
		c.mu.Lock()
		for _, cm := range commits {
			if cm.groupFlows != nil {
				for _, tc := range cm.groupFlows {
					tc.appliedRateBps = cm.rateBps
					tc.appliedGain = cm.gain
				}
			} else if cm.tc != nil {
				cm.tc.appliedRateBps = cm.rateBps
				cm.tc.appliedGain = cm.gain
				if cm.clearMig {
					cm.tc.needsGroupMigrate = false
				}
			}
		}
		c.mu.Unlock()
	}
}

// Snapshot returns live node-wide and per-port telemetry for the panel UI.
func (c *Controller) Snapshot() RuntimeSnapshot {
	hasBrutal, hasSky := c.probeAvailableCC()

	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()

	snap := RuntimeSnapshot{
		Strategy:            string(c.cfg.Strategy),
		AutoProtect:         c.cfg.AutoProtectEnabled(),
		ConfiguredTotalMbps: c.cfg.TotalRateMbps,
		EffectivePoolMbps:   round1(c.guard.effectivePoolMbps),
		EffectiveCwndGain:   c.guard.effectiveGain,
		CurrentTickMs:       c.currentTickMs,
		DemandingGroups:     c.demandingGroups,
		AppLimitedGroups:    c.appLimitedGroups,
		AntiCollapseCount:   c.guard.antiCollapseCount,
		GuardState:          c.guard.guardState,
		Ports:               make([]PortRuntimeMetric, 0, len(c.ports)),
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
		engReq := rp.engineReq
		if engReq == "" {
			engReq = string(c.cfg.DefaultEngine)
		}
		strat := rp.strategy
		if strat == "" {
			strat = string(c.cfg.Strategy)
		}
		engAct := "fallback"
		if engReq == "skyline" && hasSky {
			engAct = "skyline"
		} else if hasBrutal {
			engAct = "brutal"
		} else if hasSky {
			engAct = "skyline"
		}
		targetRate := c.guard.effectivePoolMbps
		if rp.rateMbps > 0 {
			targetRate = float64(rp.rateMbps)
		}
		portMap[key] = &portAcc{
			metric: PortRuntimeMetric{
				Key:             rp.key,
				Kind:            rp.kind,
				Name:            rp.name,
				ListenPort:      rp.listenPort,
				TargetAddr:      rp.targetAddr,
				EngineRequested: engReq,
				EngineActive:    engAct,
				Strategy:        strat,
				TargetRateMbps:  round1(targetRate),
			},
			groups: make(map[uint64]struct{}),
		}
	}

	globalGroups := make(map[uint64]struct{})
	var globalRTTSum, globalMinSum float64
	var globalRTTCnt int
	var globalSentBytes, globalRetransBytes uint64

	for _, tc := range c.conns {
		if tc.closed.Load() {
			continue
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
					Key:             tc.opts.PortKey,
					Kind:            tc.opts.PortKind,
					Name:            tc.opts.PortName,
					ListenPort:      tc.opts.ListenPort,
					TargetAddr:      tc.opts.TargetAddr,
					EngineRequested: tc.engineReq,
					EngineActive:    tc.engineAct,
					Strategy:        string(tc.strategy),
				},
				groups: make(map[uint64]struct{}),
			}
			portMap[tc.opts.PortKey] = acc
		}
		acc.metric.ActiveConns++
		acc.metric.EngineActive = tc.engineAct
		if tc.engineAct == "fallback" {
			acc.metric.FallbackConns++
		}
		if tc.lastErr != "" {
			acc.metric.LastError = tc.lastErr
		}
		acc.groups[tc.groupID] = struct{}{}
		acc.metric.DeliveryRateMbps += tc.deliveryRateMbps
		if tc.appliedRateBps > 0 {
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
	snap.AggregateDeliveryMbs = round1(snap.AggregateDeliveryMbs)
	if globalRTTCnt > 0 {
		snap.AvgRTTMs = round1(globalRTTSum / float64(globalRTTCnt))
		snap.AvgMinRTTMs = round1(globalMinSum / float64(globalRTTCnt))
	}
	// Prefer smoothed byte-weighted guard EWMA when active; fall back to instant byte-weighted sum.
	if c.guard.guardState != "idle" && c.guard.ewmaRetransPct > 0 {
		snap.AvgRetransPct = round1(math.Min(100.0, c.guard.ewmaRetransPct))
	} else if globalSentBytes > 0 {
		snap.AvgRetransPct = round1(math.Min(100.0, (float64(globalRetransBytes)/float64(globalSentBytes))*100.0))
	}

	for _, acc := range portMap {
		acc.metric.ActiveGroups = len(acc.groups)
		acc.metric.DeliveryRateMbps = round1(acc.metric.DeliveryRateMbps)
		if acc.rateCnt > 0 {
			acc.metric.TargetRateMbps = round1(acc.rateSum / float64(acc.rateCnt))
		}
		if acc.rttCnt > 0 {
			acc.metric.AvgRTTMs = round1(acc.rttSum / float64(acc.rttCnt))
			acc.metric.MinRTTMs = round1(acc.minSum / float64(acc.rttCnt))
		}
		if acc.sentBytes > 0 {
			acc.metric.RetransPct = round1(math.Min(100.0, (float64(acc.retransBytes)/float64(acc.sentBytes))*100.0))
		}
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
			v := h.Sum64() | 2
			if v == globalPoolGroupID {
				v = 3
			}
			return v
		}
	}
	_, _ = h.Write([]byte(clientKey))
	v := h.Sum64() | 2 // Always non-zero and never collides with globalPoolGroupID (1).
	if v == globalPoolGroupID {
		v = 3
	}
	return v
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

func round1(v float64) float64 {
	return math.Round(v*10) / 10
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
