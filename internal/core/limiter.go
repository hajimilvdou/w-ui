package core

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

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
)

// SessionHandle represents one admitted proxied connection (either a net.Conn or an Xray transport.Link).
type SessionHandle struct {
	enforcer  *PolicyEnforcer
	state     *userState
	userID    uint
	inboundID uint
	clientIP  string
	isChain   bool
	seq       uint64
	counter   *InboundUserCounter

	ctx     context.Context
	cancel  context.CancelFunc
	onClose func()
	closed  atomic.Bool
	evicted atomic.Bool

	cleanupMu sync.Mutex
	cleanups  []func()
	cleanedUp bool
}

// Context is cancelled immediately if the user gets blocked/disabled or the session closes.
func (h *SessionHandle) Context() context.Context { return h.ctx }

// WaitUp enforces shared per-user uplink token-bucket pacing (smooth throttling without dropping).
func (h *SessionHandle) WaitUp(n int) error {
	if h.state == nil {
		return nil
	}
	return waitChunked(h.ctx, h.state.upLimiter.Load(), n)
}

// WaitDown enforces shared per-user downlink token-bucket pacing (smooth throttling without dropping).
func (h *SessionHandle) WaitDown(n int) error {
	if h.state == nil {
		return nil
	}
	return waitChunked(h.ctx, h.state.downLimiter.Load(), n)
}

// RecordUp atomically adds n uplink bytes to user counter and node-level L2 proxy or chain counter.
func (h *SessionHandle) RecordUp(n int64) {
	if n <= 0 {
		return
	}
	h.counter.AddUp(n)
	if h.isChain {
		h.enforcer.tracker.AddChainBytes(n)
	} else {
		h.enforcer.tracker.AddProxyBytes(n)
	}
}

// RecordDown atomically adds n downlink bytes to user counter and node-level L2 proxy or chain counter.
func (h *SessionHandle) RecordDown(n int64) {
	if n <= 0 {
		return
	}
	h.counter.AddDown(n)
	if h.isChain {
		h.enforcer.tracker.AddChainBytes(n)
	} else {
		h.enforcer.tracker.AddProxyBytes(n)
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
	h.cancel()
	h.enforcer.releaseSession(h)

	h.cleanupMu.Lock()
	h.cleanedUp = true
	fns := h.cleanups
	h.cleanups = nil
	h.cleanupMu.Unlock()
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

type userState struct {
	policy      protocol.UserPolicy
	upLimiter   atomic.Pointer[rate.Limiter]
	downLimiter atomic.Pointer[rate.Limiter]
	sessions    map[*SessionHandle]struct{}
	ipActive    map[string]int       // clientIP -> count of currently open connections
	ipLastSeen  map[string]time.Time // clientIP -> last activity timestamp (60s window)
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

// UpdateQuotaRemaining refreshes per-user remaining byte thresholds from Master TrafficAck.
func (e *PolicyEnforcer) UpdateQuotaRemaining(rem map[uint]int64) {
	if len(rem) == 0 {
		return
	}
	var toClose []*SessionHandle
	e.mu.Lock()
	for uid, val := range rem {
		st, ok := e.usersByID[uid]
		if !ok || st == nil {
			continue
		}
		st.policy.QuotaRemainingBytes = val
		if val < 0 {
			st.policy.Enabled = false
			if st.policy.UUID != "" {
				e.blockedUUIDs[st.policy.UUID] = struct{}{}
			}
			for sh := range st.sessions {
				toClose = append(toClose, sh)
			}
		}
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
	pending := e.tracker.PendingUserBytes()
	if len(pending) == 0 {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	for uid, used := range pending {
		if st, ok := e.usersByID[uid]; ok && st != nil {
			rem := st.policy.QuotaRemainingBytes
			if rem != 0 && used >= rem {
				return true
			}
		}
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
		} else {
			prevKbps = st.policy.SpeedLimitKbps
			if st.policy.UUID != "" && st.policy.UUID != u.UUID {
				delete(e.userIDByUUID, st.policy.UUID)
				uuidChanged = true
			}
		}
		e.userIDByUUID[u.UUID] = u.UserID
		st.policy = u
		st.applySpeedLimit(prevKbps, u.SpeedLimitKbps, !ok)

		_, isBlocked := e.blockedUUIDs[u.UUID]
		if !u.Enabled || isBlocked || uuidChanged {
			for sh := range st.sessions {
				toClose = append(toClose, sh)
			}
		}
	}

	// Disconnect users removed from authoritative set.
	for uid, st := range e.usersByID {
		if _, keep := seen[uid]; !keep {
			for sh := range st.sessions {
				toClose = append(toClose, sh)
			}
			delete(e.userIDByUUID, st.policy.UUID)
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
	} else {
		prevKbps = st.policy.SpeedLimitKbps
		if st.policy.UUID != "" && st.policy.UUID != u.UUID {
			delete(e.userIDByUUID, st.policy.UUID)
			uuidChanged = true
		}
	}
	e.userIDByUUID[u.UUID] = u.UserID
	st.policy = u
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
		uuid = st.policy.UUID
		for sh := range st.sessions {
			toClose = append(toClose, sh)
		}
		delete(e.userIDByUUID, uuid)
		delete(e.usersByID, userID)
	}
	e.mu.Unlock()

	for _, sh := range toClose {
		sh.Close()
	}
	return uuid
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
				for sh := range st.sessions {
					toClose = append(toClose, sh)
				}
			}
		}
	}
	e.mu.Unlock()

	for _, sh := range toClose {
		sh.Close()
	}
}

// AcquireSession validates user policy (blocklist, max connections, 60s online IP sliding window)
// and registers a SessionHandle whose onClose callback is invoked immediately if the user is kicked.
func (e *PolicyEnforcer) AcquireSession(userUUID string, inboundID uint, clientAddr string, isChain bool, onClose func()) (*SessionHandle, error) {
	ip := normalizeIP(clientAddr)
	now := e.nowFn()
	var toKick []*SessionHandle

	e.mu.Lock()
	if _, blocked := e.blockedUUIDs[userUUID]; blocked {
		e.mu.Unlock()
		return nil, ErrUserBlocked
	}
	uid, ok := e.userIDByUUID[userUUID]
	if !ok {
		e.mu.Unlock()
		return nil, ErrUserBlocked
	}
	st := e.usersByID[uid]
	if st == nil || !st.policy.Enabled {
		e.mu.Unlock()
		return nil, ErrUserBlocked
	}

	// 1. Prune expired IPs (> 60s idle with zero active connections).
	pruneExpiredIPs(st, now)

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
			e.mu.Unlock()
			return nil, ErrMaxConnectionsExceed
		}
	}

	// 3. Check 60-second online device IP limit.
	if ip != "" && st.policy.MaxOnlineIPs > 0 {
		_, knownIP := st.ipLastSeen[ip]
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
				e.mu.Unlock()
				return nil, ErrMaxOnlineIPsExceed
			}
		}
	}

	sh := &SessionHandle{
		enforcer:  e,
		state:     st,
		userID:    uid,
		inboundID: inboundID,
		clientIP:  ip,
		isChain:   isChain,
		seq:       e.seqGen.Add(1),
		counter:   e.tracker.Counter(uid, inboundID),
		onClose:   onClose,
	}
	sh.ctx, sh.cancel = context.WithCancel(context.Background())

	st.sessions[sh] = struct{}{}
	if ip != "" {
		st.ipActive[ip]++
		st.ipLastSeen[ip] = now
	}
	e.mu.Unlock()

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
	e.mu.Lock()
	defer e.mu.Unlock()

	perUser = make(map[uint][2]int, len(e.usersByID))
	for uid, st := range e.usersByID {
		pruneExpiredIPs(st, now)
		c := len(st.sessions)
		ips := len(st.ipLastSeen)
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
	e.mu.Lock()
	if st, ok := e.usersByID[sh.userID]; ok {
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
	}
	e.mu.Unlock()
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
}

func normalizeIP(addr string) string {
	if addr == "" {
		return ""
	}
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	if parsed, err := netip.ParseAddr(host); err == nil {
		return parsed.Unmap().String()
	}
	return host
}
