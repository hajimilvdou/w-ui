package core

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"w-ui/internal/billing"
	"w-ui/pkg/protocol"
)

const (
	// IPWindowDuration defines the 60-second sliding window for counting concurrent online devices.
	IPWindowDuration = 60 * time.Second
	minBucketBurst   = 32 * 1024 // 32 KiB burst prevents stalling small TCP packets
)

var (
	ErrUserBlocked          = errors.New("user is disabled, expired, or over traffic quota")
	ErrMaxConnectionsExceed = errors.New("user max concurrent connections exceeded")
	ErrMaxOnlineIPsExceed   = errors.New("user max online device IPs exceeded")

	closedSessionChan = func() chan struct{} {
		ch := make(chan struct{})
		close(ch)
		return ch
	}()
)

// SessionHandle represents one admitted proxied connection (either a net.Conn or an Xray transport.Link).
// It directly implements context.Context to avoid allocating a separate cancelCtx per connection.
type SessionHandle struct {
	enforcer  *PolicyEnforcer
	state     *userState
	userID    uint
	inboundID uint
	clientIP  string
	isChain   bool
	seq       uint64
	counter   *InboundUserCounter

	onClose func()
	closed  atomic.Bool
	evicted atomic.Bool

	cleanupMu sync.Mutex
	done      chan struct{}
	cleanups  []func()
	cleanedUp bool
}

// Context is cancelled immediately if the user gets blocked/disabled or the session closes.
func (h *SessionHandle) Context() context.Context { return h }

func (h *SessionHandle) Deadline() (time.Time, bool) { return time.Time{}, false }
func (h *SessionHandle) Value(any) any               { return nil }

func (h *SessionHandle) Err() error {
	if h.closed.Load() {
		return context.Canceled
	}
	return nil
}

func (h *SessionHandle) Done() <-chan struct{} {
	h.cleanupMu.Lock()
	defer h.cleanupMu.Unlock()
	if h.cleanedUp {
		return closedSessionChan
	}
	if h.done == nil {
		h.done = make(chan struct{})
	}
	return h.done
}

// WaitUp enforces shared per-user uplink token-bucket pacing (smooth throttling without dropping).
func (h *SessionHandle) WaitUp(n int) error {
	if h.state == nil {
		return nil
	}
	lim := h.state.upLimiter.Load()
	if lim == nil || n <= 0 {
		return nil
	}
	return waitChunked(h, lim, n)
}

// WaitDown enforces shared per-user downlink token-bucket pacing (smooth throttling without dropping).
func (h *SessionHandle) WaitDown(n int) error {
	if h.state == nil {
		return nil
	}
	lim := h.state.downLimiter.Load()
	if lim == nil || n <= 0 {
		return nil
	}
	return waitChunked(h, lim, n)
}

// RecordUp atomically adds n uplink bytes to user counter (which also feeds node-level proxy/chain totals).
func (h *SessionHandle) RecordUp(n int64) {
	if n > 0 {
		h.counter.AddUp(n)
	}
}

// RecordDown atomically adds n downlink bytes to user counter (which also feeds node-level proxy/chain totals).
func (h *SessionHandle) RecordDown(n int64) {
	if n > 0 {
		h.counter.AddDown(n)
	}
}

// SetCleanup registers a resource teardown callback (such as stopping a context.AfterFunc)
// that runs exactly once when the session closes or releases.
func (h *SessionHandle) SetCleanup(fn func()) {
	if fn == nil {
		return
	}
	h.cleanupMu.Lock()
	if h.cleanedUp {
		h.cleanupMu.Unlock()
		fn()
		return
	}
	h.cleanups = append(h.cleanups, fn)
	h.cleanupMu.Unlock()
}

func (h *SessionHandle) finish(invokeOnClose bool) {
	if !h.closed.CompareAndSwap(false, true) {
		return
	}

	h.cleanupMu.Lock()
	h.cleanedUp = true
	if h.done != nil {
		close(h.done)
	}
	fns := h.cleanups
	h.cleanups = nil
	h.cleanupMu.Unlock()

	h.enforcer.releaseSession(h)

	for _, fn := range fns {
		fn()
	}

	if invokeOnClose && h.onClose != nil {
		h.onClose()
	}
}

// Close releases active connection/IP refcounts and fires onClose (forced disconnect / policy kick) exactly once.
func (h *SessionHandle) Close() {
	h.finish(true)
}

// Release releases active connection/IP refcounts and cleanups without invoking forced-disconnect onClose.
func (h *SessionHandle) Release() {
	h.finish(false)
}

type cachedCounterKey struct {
	inboundID uint
	isChain   bool
}

type userState struct {
	mu          sync.Mutex // Lock ordering: ALWAYS acquire PolicyEnforcer.mu before userState.mu.
	policy      protocol.UserPolicy
	quotaRem    atomic.Int64
	upLimiter   atomic.Pointer[rate.Limiter]
	downLimiter atomic.Pointer[rate.Limiter]
	sessions    map[*SessionHandle]struct{}
	ipActive    map[string]int       // clientIP -> count of currently open connections
	ipLastSeen  map[string]time.Time // clientIP -> last activity timestamp (60s window)
	counters    map[cachedCounterKey]*InboundUserCounter
	lastPrune   time.Time
}

func (st *userState) applySpeedLimit(prevKbps, nextKbps int, isNew bool) {
	if !isNew && prevKbps == nextKbps {
		return
	}
	up, dn := buildRateLimiters(nextKbps)
	st.upLimiter.Store(up)
	st.downLimiter.Store(dn)
}

// PolicyEnforcer enforces per-user W-UI traffic control policies in-process:
//   - Over speed limit: smooth shared token-bucket pacing (never drops connections).
//   - Over max connections / 60s online IP quota: reject new device/connection without kicking existing ones.
//   - Disabled / expired / over traffic quota (or listed in blocked_clients): immediately disconnect & reject.
type PolicyEnforcer struct {
	mu           sync.RWMutex
	usersByID    map[uint]*userState
	userIDByUUID map[string]uint
	blockedUUIDs map[string]struct{}
	tracker      *TrafficTracker
	nowFn        func() time.Time
	seqGen       atomic.Uint64
}

// NewPolicyEnforcer creates a PolicyEnforcer wired to the shared TrafficTracker.
func NewPolicyEnforcer(tracker *TrafficTracker) *PolicyEnforcer {
	return &PolicyEnforcer{
		usersByID:    make(map[uint]*userState),
		userIDByUUID: make(map[string]uint),
		blockedUUIDs: make(map[string]struct{}),
		tracker:      tracker,
		nowFn:        time.Now,
	}
}

// --- 旧协议继续按原始流量阈值判断。负数始终表示已耗尽 ---
func (st *userState) setQuota(raw, billed int64) {
	st.policy.QuotaRemainingBytes = raw
	st.policy.QuotaBilledBytes = billed
	if st.policy.QuotaRule != nil && raw >= 0 && billed > 0 {
		st.quotaRem.Store(billed)
	} else {
		st.quotaRem.Store(raw)
	}
}

// UpdateQuotaRemaining 兼容仅包含原始流量阈值的回执。
func (e *PolicyEnforcer) UpdateQuotaRemaining(rem map[uint]int64) {
	e.UpdateQuotaBalances(rem, nil)
}

// UpdateQuotaBalances 应用完整回执，缺省条目归零，不改写用户长期启用配置。
func (e *PolicyEnforcer) UpdateQuotaBalances(rem, billed map[uint]int64) {
	var toClose []*SessionHandle
	e.mu.Lock()
	for uid, st := range e.usersByID {
		if st == nil {
			continue
		}
		val := rem[uid]
		st.mu.Lock()
		st.setQuota(val, billed[uid])
		if val < 0 {
			if st.policy.UUID != "" {
				e.blockedUUIDs[st.policy.UUID] = struct{}{}
			}
			for sh := range st.sessions {
				toClose = append(toClose, sh)
			}
		}
		st.mu.Unlock()
	}
	e.mu.Unlock()
	for _, sh := range toClose {
		sh.Close()
	}
}

// ShouldFlushQuotaEarly reports whether any quota-limited user has pending unbilled traffic
// reaching their local remaining quota threshold, so Agent flushes billing early (<=2s cutoff).
func (e *PolicyEnforcer) ShouldFlushQuotaEarly() bool {
	if e.tracker == nil {
		return false
	}
	pending, _, _ := e.tracker.billingDelta(false)
	if len(pending) == 0 {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	rates := make(billing.Rates)
	used := make(map[uint]int64)
	for _, d := range pending {
		st := e.usersByID[d.UserID]
		if st == nil {
			continue
		}
		rem := st.quotaRem.Load()
		if rem == 0 {
			continue
		}
		if rem < 0 {
			return true
		}
		mode, mult := "", 1.0
		if rule := st.policy.QuotaRule; rule != nil {
			mode, mult = rule.Mode, rule.Multiplier
			if value, ok := rule.Inbounds[d.InboundID]; ok {
				mult = value
			}
		}
		charge, err := rates.Charge(mode, d.UpBytes, d.DownBytes, mult)
		if err != nil || charge >= rem-used[d.UserID] {
			return true
		}
		used[d.UserID] += charge
	}
	return false
}

// SyncUsers replaces or updates user policies and disconnects anyone disabled or newly blocked.
func (e *PolicyEnforcer) SyncUsers(users []protocol.UserPolicy, blockedUUIDs []string) {
	var toClose []*SessionHandle

	e.mu.Lock()
	e.blockedUUIDs = make(map[string]struct{}, len(blockedUUIDs))
	for _, id := range blockedUUIDs {
		e.blockedUUIDs[id] = struct{}{}
	}

	seen := make(map[uint]struct{}, len(users))
	for _, u := range users {
		seen[u.UserID] = struct{}{}
		st, ok := e.usersByID[u.UserID]
		prevKbps := 0
		uuidChanged := false
		if !ok {
			st = &userState{
				sessions:   make(map[*SessionHandle]struct{}),
				ipActive:   make(map[string]int),
				ipLastSeen: make(map[string]time.Time),
			}
			e.usersByID[u.UserID] = st
		}
		st.mu.Lock()
		if ok {
			prevKbps = st.policy.SpeedLimitKbps
			if st.policy.UUID != "" && st.policy.UUID != u.UUID {
				delete(e.userIDByUUID, st.policy.UUID)
				uuidChanged = true
			}
		}
		e.userIDByUUID[u.UUID] = u.UserID
		st.policy = u
		st.setQuota(u.QuotaRemainingBytes, u.QuotaBilledBytes)
		st.applySpeedLimit(prevKbps, u.SpeedLimitKbps, !ok)

		_, isBlocked := e.blockedUUIDs[u.UUID]
		if !u.Enabled || isBlocked || uuidChanged {
			for sh := range st.sessions {
				toClose = append(toClose, sh)
			}
		}
		st.mu.Unlock()
	}

	// Disconnect users removed from authoritative set.
	for uid, st := range e.usersByID {
		if _, keep := seen[uid]; !keep {
			st.mu.Lock()
			for sh := range st.sessions {
				toClose = append(toClose, sh)
			}
			oldUUID := st.policy.UUID
			st.mu.Unlock()
			delete(e.userIDByUUID, oldUUID)
			delete(e.usersByID, uid)
		}
	}
	e.mu.Unlock()

	for _, sh := range toClose {
		sh.Close()
	}
}

// UpsertUser hot-updates a single user's speed/connection/IP policy without disrupting other users.
func (e *PolicyEnforcer) UpsertUser(u protocol.UserPolicy) {
	var toClose []*SessionHandle
	e.mu.Lock()
	st, ok := e.usersByID[u.UserID]
	prevKbps := 0
	uuidChanged := false
	if !ok {
		st = &userState{
			sessions:   make(map[*SessionHandle]struct{}),
			ipActive:   make(map[string]int),
			ipLastSeen: make(map[string]time.Time),
		}
		e.usersByID[u.UserID] = st
	}
	st.mu.Lock()
	if ok {
		prevKbps = st.policy.SpeedLimitKbps
		if st.policy.UUID != "" && st.policy.UUID != u.UUID {
			delete(e.userIDByUUID, st.policy.UUID)
			uuidChanged = true
		}
	}
	e.userIDByUUID[u.UUID] = u.UserID
	st.policy = u
	st.setQuota(u.QuotaRemainingBytes, u.QuotaBilledBytes)
	st.applySpeedLimit(prevKbps, u.SpeedLimitKbps, !ok)
	if u.Enabled {
		delete(e.blockedUUIDs, u.UUID)
		if uuidChanged {
			for sh := range st.sessions {
				toClose = append(toClose, sh)
			}
		}
	} else {
		e.blockedUUIDs[u.UUID] = struct{}{}
		for sh := range st.sessions {
			toClose = append(toClose, sh)
		}
	}
	st.mu.Unlock()
	e.mu.Unlock()

	for _, sh := range toClose {
		sh.Close()
	}
}

// RemoveUser removes a user by ID and immediately terminates all of their active sessions.
func (e *PolicyEnforcer) RemoveUser(userID uint) (uuid string) {
	var toClose []*SessionHandle
	e.mu.Lock()
	if st, ok := e.usersByID[userID]; ok {
		st.mu.Lock()
		uuid = st.policy.UUID
		for sh := range st.sessions {
			toClose = append(toClose, sh)
		}
		st.mu.Unlock()
		delete(e.userIDByUUID, uuid)
		delete(e.usersByID, userID)
	}
	e.mu.Unlock()

	for _, sh := range toClose {
		sh.Close()
	}
	return uuid
}

// KickUserInbounds terminates only a user's active sessions belonging to inboundIDs,
// keeping the user active and leaving sessions on other allowed inbounds undisturbed.
func (e *PolicyEnforcer) KickUserInbounds(userID uint, inboundIDs map[uint]struct{}) (uuid string) {
	if len(inboundIDs) == 0 {
		return ""
	}
	var toClose []*SessionHandle
	e.mu.RLock()
	if st, ok := e.usersByID[userID]; ok && st != nil {
		st.mu.Lock()
		uuid = st.policy.UUID
		for sh := range st.sessions {
			if _, match := inboundIDs[sh.inboundID]; match {
				toClose = append(toClose, sh)
			}
		}
		st.mu.Unlock()
	}
	e.mu.RUnlock()

	for _, sh := range toClose {
		sh.Close()
	}
	return uuid
}

// BlockQuotaUser adds a user UUID to the authoritative quota blocklist and terminates active
// sessions without clearing their persistent Enabled flag or revoking inbound credentials.
func (e *PolicyEnforcer) BlockQuotaUser(userUUID string) {
	if userUUID == "" {
		return
	}
	var toClose []*SessionHandle
	e.mu.Lock()
	e.blockedUUIDs[userUUID] = struct{}{}
	if uid, ok := e.userIDByUUID[userUUID]; ok {
		if st, exists := e.usersByID[uid]; exists && st != nil {
			st.mu.Lock()
			st.setQuota(-1, 0)
			for sh := range st.sessions {
				toClose = append(toClose, sh)
			}
			st.mu.Unlock()
		}
	}
	e.mu.Unlock()

	for _, sh := range toClose {
		sh.Close()
	}
}

// SetBlockedUUIDs updates the authoritative blocked_clients fallback set and immediately kicks active sessions.
func (e *PolicyEnforcer) SetBlockedUUIDs(blockedUUIDs []string) {
	var toClose []*SessionHandle
	e.mu.Lock()
	e.blockedUUIDs = make(map[string]struct{}, len(blockedUUIDs))
	for _, uuid := range blockedUUIDs {
		e.blockedUUIDs[uuid] = struct{}{}
		if uid, ok := e.userIDByUUID[uuid]; ok {
			if st, exists := e.usersByID[uid]; exists {
				st.mu.Lock()
				for sh := range st.sessions {
					toClose = append(toClose, sh)
				}
				st.mu.Unlock()
			}
		}
	}
	e.mu.Unlock()

	for _, sh := range toClose {
		sh.Close()
	}
}

// IsBlockedUUID reports whether uuid is currently in the authoritative fallback blocklist.
func (e *PolicyEnforcer) IsBlockedUUID(uuid string) bool {
	e.mu.RLock()
	_, blocked := e.blockedUUIDs[uuid]
	e.mu.RUnlock()
	return blocked
}

// AcquireSession validates user policy (blocklist, max connections, 60s online IP sliding window)
// and registers a SessionHandle whose onClose callback is invoked immediately if the user is kicked.
func (e *PolicyEnforcer) AcquireSession(userUUID string, inboundID uint, clientAddr string, isChain bool, onClose func()) (*SessionHandle, error) {
	ip := normalizeIP(clientAddr)
	now := e.nowFn()
	var toKick []*SessionHandle

	// Hold e.mu.RLock so concurrent sessions across different users run completely in parallel,
	// while still preventing concurrent policy mutations (e.mu.Lock) from racing on st.
	e.mu.RLock()
	if _, blocked := e.blockedUUIDs[userUUID]; blocked {
		e.mu.RUnlock()
		return nil, ErrUserBlocked
	}
	uid, ok := e.userIDByUUID[userUUID]
	if !ok {
		e.mu.RUnlock()
		return nil, ErrUserBlocked
	}
	st := e.usersByID[uid]
	if st == nil {
		e.mu.RUnlock()
		return nil, ErrUserBlocked
	}

	st.mu.Lock()
	if !st.policy.Enabled {
		st.mu.Unlock()
		e.mu.RUnlock()
		return nil, ErrUserBlocked
	}

	ck := cachedCounterKey{inboundID: inboundID, isChain: isChain}
	counter := st.counters[ck]
	if counter == nil {
		counter = e.tracker.CounterFor(uid, inboundID, isChain)
		if st.counters == nil {
			st.counters = make(map[cachedCounterKey]*InboundUserCounter, 2)
		}
		st.counters[ck] = counter
	}

	// 1. Lazily prune expired IPs only when needed for IP quota check or periodic map hygiene.
	action := st.policy.OverLimitAction
	if action == "" {
		action = "reject_new"
	}

	// 2. Check concurrent connection limit.
	if st.policy.MaxConnections > 0 && len(st.sessions) >= st.policy.MaxConnections {
		switch action {
		case "warn_only":
			// Allow without blocking
		case "kick_oldest":
			var oldest *SessionHandle
			for s := range st.sessions {
				if oldest == nil || s.seq < oldest.seq {
					oldest = s
				}
			}
			if oldest != nil {
				delete(st.sessions, oldest)
				toKick = append(toKick, oldest)
			}
		default: // reject_new
			st.mu.Unlock()
			e.mu.RUnlock()
			return nil, ErrMaxConnectionsExceed
		}
	}

	// 3. Check 60-second online device IP limit.
	if ip != "" && st.policy.MaxOnlineIPs > 0 {
		_, knownIP := st.ipLastSeen[ip]
		if !knownIP && len(st.ipLastSeen) >= st.policy.MaxOnlineIPs {
			pruneExpiredIPs(st, now)
		}
		if !knownIP && len(st.ipLastSeen) >= st.policy.MaxOnlineIPs {
			switch action {
			case "warn_only":
				// Allow without blocking
			case "kick_oldest":
				// Evict oldest IP so roaming devices (e.g., WiFi -> 5G) seamlessly take over.
				for len(st.ipLastSeen) >= st.policy.MaxOnlineIPs {
					var oldestIP string
					var oldestTime time.Time
					for candIP, t := range st.ipLastSeen {
						if oldestIP == "" || t.Before(oldestTime) {
							oldestIP = candIP
							oldestTime = t
						}
					}
					if oldestIP == "" {
						break
					}
					delete(st.ipLastSeen, oldestIP)
					delete(st.ipActive, oldestIP)
					for s := range st.sessions {
						if s.clientIP == oldestIP {
							s.evicted.Store(true)
							delete(st.sessions, s)
							toKick = append(toKick, s)
						}
					}
					for _, s := range toKick {
						if s.clientIP == oldestIP {
							s.evicted.Store(true)
						}
					}
				}
			default: // reject_new
				st.mu.Unlock()
				e.mu.RUnlock()
				return nil, ErrMaxOnlineIPsExceed
			}
		}
	} else if len(st.ipLastSeen) > 32 && now.Sub(st.lastPrune) >= IPWindowDuration {
		pruneExpiredIPs(st, now)
	}

	sh := &SessionHandle{
		enforcer:  e,
		state:     st,
		userID:    uid,
		inboundID: inboundID,
		clientIP:  ip,
		isChain:   isChain,
		seq:       e.seqGen.Add(1),
		counter:   counter,
		onClose:   onClose,
	}

	st.sessions[sh] = struct{}{}
	if ip != "" {
		st.ipActive[ip]++
		st.ipLastSeen[ip] = now
	}
	st.mu.Unlock()
	e.mu.RUnlock()

	for _, old := range toKick {
		old.Close()
	}
	return sh, nil
}

// WrapConn adapts a standard net.Conn to PolicyEnforcer via SessionHandle.
func (e *PolicyEnforcer) WrapConn(raw net.Conn, userUUID string, inboundID uint, clientAddr string, isChain bool) (*MeteredConn, error) {
	sh, err := e.AcquireSession(userUUID, inboundID, clientAddr, isChain, func() {
		if raw != nil {
			_ = raw.Close()
		}
	})
	if err != nil {
		return nil, err
	}
	return &MeteredConn{Conn: raw, handle: sh}, nil
}

// ActiveSummary returns live node-wide active connections, online user count, and per-user counts.
func (e *PolicyEnforcer) ActiveSummary() (totalConns int, onlineUsers int, perUser map[uint][2]int) {
	now := e.nowFn()
	e.mu.RLock()
	defer e.mu.RUnlock()

	// --- 只为在线用户分配条目，避免按全部配置用户预留空间 ---
	perUser = make(map[uint][2]int)
	for uid, st := range e.usersByID {
		st.mu.Lock()
		pruneExpiredIPs(st, now)
		c := len(st.sessions)
		ips := len(st.ipLastSeen)
		st.mu.Unlock()

		totalConns += c
		if uid == 0 {
			continue
		}
		if c > 0 || ips > 0 {
			onlineUsers++
			perUser[uid] = [2]int{c, ips}
		}
	}
	return totalConns, onlineUsers, perUser
}

func (e *PolicyEnforcer) releaseSession(sh *SessionHandle) {
	now := e.nowFn()
	st := sh.state
	if st == nil {
		return
	}
	st.mu.Lock()
	delete(st.sessions, sh)
	if sh.clientIP != "" && !sh.evicted.Load() {
		if cnt := st.ipActive[sh.clientIP]; cnt <= 1 {
			delete(st.ipActive, sh.clientIP)
		} else {
			st.ipActive[sh.clientIP] = cnt - 1
		}
		// Keep IP in the 60s window until IPWindowDuration after last activity.
		st.ipLastSeen[sh.clientIP] = now
	}
	st.mu.Unlock()
}

// MeteredConn wraps a proxied net.Conn with per-user rate limiting and lock-free byte accounting.
type MeteredConn struct {
	net.Conn
	handle *SessionHandle
}

func (m *MeteredConn) Read(p []byte) (int, error) {
	n, err := m.Conn.Read(p)
	if n > 0 {
		m.handle.RecordUp(int64(n))
		if waitErr := m.handle.WaitUp(n); waitErr != nil {
			return n, waitErr
		}
	}
	return n, err
}

func (m *MeteredConn) Write(p []byte) (int, error) {
	if len(p) > 0 {
		if err := m.handle.WaitDown(len(p)); err != nil {
			return 0, err
		}
	}
	n, err := m.Conn.Write(p)
	if n > 0 {
		m.handle.RecordDown(int64(n))
	}
	return n, err
}

func (m *MeteredConn) Close() error {
	m.handle.Close()
	return nil
}

func waitChunked(ctx context.Context, lim *rate.Limiter, n int) error {
	if lim == nil || n <= 0 {
		return nil
	}
	burst := lim.Burst()
	if burst <= 0 {
		burst = minBucketBurst
	}
	rem := n
	for rem > 0 {
		step := rem
		if step > burst {
			step = burst
		}
		if err := lim.WaitN(ctx, step); err != nil {
			return err
		}
		rem -= step
	}
	return nil
}

func buildRateLimiters(speedLimitKbps int) (*rate.Limiter, *rate.Limiter) {
	if speedLimitKbps <= 0 {
		return nil, nil
	}
	// Convert kilobits/sec (Kbps) to bytes/sec: Kbps * 1000 / 8 = Kbps * 125.
	bytesPerSec := float64(speedLimitKbps) * 125.0
	burst := int(bytesPerSec / 4)
	if burst < minBucketBurst {
		burst = minBucketBurst
	}
	return rate.NewLimiter(rate.Limit(bytesPerSec), burst), rate.NewLimiter(rate.Limit(bytesPerSec), burst)
}

func pruneExpiredIPs(st *userState, now time.Time) {
	cutoff := now.Add(-IPWindowDuration)
	for ip, last := range st.ipLastSeen {
		if st.ipActive[ip] == 0 && last.Before(cutoff) {
			delete(st.ipLastSeen, ip)
		}
	}
	st.lastPrune = now
}

func normalizeIP(addr string) string {
	if addr == "" {
		return ""
	}
	// Zero-allocation fast path for canonical IPv4 "a.b.c.d:port" or bare IPv4.
	if ap, err := netip.ParseAddrPort(addr); err == nil {
		a := ap.Addr()
		if a.Is4() {
			if colon := strings.LastIndexByte(addr, ':'); colon > 0 {
				return addr[:colon]
			}
		}
		return a.Unmap().String()
	}
	if a, err := netip.ParseAddr(addr); err == nil {
		if a.Is4() {
			return addr
		}
		return a.Unmap().String()
	}
	if h, _, err := net.SplitHostPort(addr); err == nil {
		if a, err := netip.ParseAddr(h); err == nil {
			if a.Is4() {
				return h
			}
			return a.Unmap().String()
		}
		return h
	}
	return addr
}
