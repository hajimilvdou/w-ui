package core

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net"
	"net/netip"
	"slices"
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
	counter   *InboundUserCounter

	// --- 直接串联同一用户的会话，按接入顺序排列，由 state.mu 保护 ---
	prev, next *SessionHandle

	onClose  func()
	closed   atomic.Bool
	retiring atomic.Bool // 策略已撤销，等待外层解锁后执行断开回调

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

// WaitUp 按当前用户的共享上行速率等待。
func (h *SessionHandle) WaitUp(n int) error {
	return h.waitBytes(n, true)
}

// WaitDown 按当前用户的共享下行速率等待。
func (h *SessionHandle) WaitDown(n int) error {
	return h.waitBytes(n, false)
}

// RecordUp atomically adds n uplink bytes to user counter (which also feeds node-level proxy/chain totals).
func (h *SessionHandle) RecordUp(n int64) {
	h.counter.AddUp(n)
	h.recordSpeed(n)
}

// RecordDown atomically adds n downlink bytes to user counter (which also feeds node-level proxy/chain totals).
func (h *SessionHandle) RecordDown(n int64) {
	h.counter.AddDown(n)
	h.recordSpeed(n)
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

type deviceActivity struct {
	active   int
	lastSeen time.Time
}

type userState struct {
	mu          sync.Mutex // Lock ordering: ALWAYS acquire PolicyEnforcer.mu before userState.mu.
	policy      protocol.UserPolicy
	quotaRem    int64 // 与 metered 一同由 PolicyEnforcer.mu 保护
	speed       atomic.Pointer[userSpeedLimit]
	limits      atomic.Pointer[planRuntime]
	first, last *SessionHandle
	expiryTimer *time.Timer
	connections int
	devices     map[string]deviceActivity
	lastPrune   time.Time
}

// --- 上下行共用一次策略切换通知，两个方向独立消耗令牌 ---
type userSpeedLimit struct {
	up, down *rate.Limiter
	burst    int
	changed  chan struct{}
}

// PolicyEnforcer 执行用户限速、连接与设备上限，以及停用和额度阻断策略。
// 超限时按套餐配置拒绝新连接、替换最早的会话或仅记录统计。
type PolicyEnforcer struct {
	mu           sync.RWMutex
	usersByID    map[uint]*userState
	userIDByUUID map[string]uint
	blockedUUIDs map[string]struct{}
	access       inboundAccess
	tracker      *TrafficTracker
	lineMetered  int
	metered      int // 需要预判额度的用户数，包含已耗尽但可能还有尾流的用户
	nowFn        func() time.Time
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
func (e *PolicyEnforcer) setQuotaLocked(st *userState, raw, billed int64) {
	// --- 旧快照可能只保存了负余额，恢复时也必须执行阻断 ---
	if raw < 0 {
		billed = 0
		if st.policy.UUID != "" {
			e.blockedUUIDs[st.policy.UUID] = struct{}{}
		}
	}
	st.policy.QuotaRemainingBytes = raw
	st.policy.QuotaBilledBytes = billed
	next := raw
	if st.policy.QuotaRule != nil && raw >= 0 && billed > 0 {
		next = billed
	}
	if st.quotaRem == 0 && next != 0 {
		e.metered++
	} else if st.quotaRem != 0 && next == 0 {
		e.metered--
	}
	st.quotaRem = next
}

// UpdateQuotaRemaining 兼容仅包含原始流量阈值的回执。
func (e *PolicyEnforcer) UpdateQuotaRemaining(rem map[uint]int64) {
	e.UpdateQuotaBalances(rem, nil)
}

// UpdateQuotaBalances 兼容单独传递余额的调用方，保留已有阻断名单。
func (e *PolicyEnforcer) UpdateQuotaBalances(rem, billed map[uint]int64) {
	e.mu.Lock()
	toClose := e.updateBalancesLocked(&protocol.TrafficAckPayload{QuotaRemaining: rem, QuotaBilled: billed}, nil)
	e.mu.Unlock()
	closeSessions(toClose)
}

// ShouldFlushQuotaEarly 逐入站检查未上报流量，任一用户达到余额即停止。
func (e *PolicyEnforcer) ShouldFlushQuotaEarly() bool {
	return e.ShouldFlushQuotaWithPending(nil)
}

// ShouldFlushQuotaWithPending 将未确认批次纳入上报预判，不修改主控余额或阻断状态。
func (e *PolicyEnforcer) ShouldFlushQuotaWithPending(pending [][]protocol.UserTrafficDelta) bool {
	// --- 与会话接入保持同一锁顺序：用户策略在前，流量跟踪器在后 ---
	e.mu.RLock()
	defer e.mu.RUnlock()
	if (e.metered == 0 && e.lineMetered == 0) || e.tracker == nil {
		return false
	}
	rates := make(billing.Rates)
	used := make(map[uint]int64)
	var lineUsed map[counterKey]int64
	if e.lineMetered > 0 {
		lineUsed = make(map[counterKey]int64)
	}
	reached := func(d TrafficDelta, queued bool) bool {
		prev := used[d.UserID]
		// --- 只为本轮有新增扣量的用户补算旧批次，避免队列本身反复触发上报 ---
		if queued && prev == 0 {
			return false
		}
		st := e.usersByID[d.UserID]
		if st == nil {
			return false
		}
		rem := st.quotaRem
		lineRem := lineRemaining(&st.policy, d.InboundID)
		if rem == 0 && lineRem == 0 {
			return false
		}
		if rem < 0 || lineRem < 0 {
			return true
		}
		mode, mult := "", 1.0
		if rule := st.policy.QuotaRule; rule != nil {
			mode, mult = rule.Mode, rule.Multiplier
			if value, ok := rule.Inbounds[d.InboundID]; ok {
				mult = value
			}
		}
		charge, err := rates.Charge(mode, max(0, d.UpBytes), max(0, d.DownBytes), mult)
		if err != nil {
			return true
		}
		if charge == 0 {
			return false
		}
		if lineRem > 0 {
			key := counterKey{d.UserID, d.InboundID}
			if charge >= lineRem-lineUsed[key] {
				return true
			}
			lineUsed[key] += charge
		}
		if rem > 0 && charge >= rem-prev {
			return true
		}
		used[d.UserID] = prev + charge
		return false
	}
	for d := range e.tracker.pendingDeltas {
		if reached(d, false) {
			return true
		}
	}
	if len(used) == 0 {
		return false
	}
	// --- 主控按批次和入站分别舍入。先计算各笔扣量，再按用户求和 ---
	for _, batch := range pending {
		for _, d := range batch {
			if reached(TrafficDelta(d), true) {
				return true
			}
		}
	}
	return false
}

// SyncUsers 应用完整用户策略，关闭已移除、停用、被阻断或更换标识的会话。
func (e *PolicyEnforcer) SyncUsers(users []protocol.UserPolicy, blockedUUIDs []string) {
	e.syncUsers(users, blockedUUIDs, nil)()
}

func (e *PolicyEnforcer) syncUsers(users []protocol.UserPolicy, blockedUUIDs []string, access inboundAccess) func() {
	var toClose []*SessionHandle
	e.mu.Lock()
	if access != nil {
		e.access = access
	}
	e.blockedUUIDs = blockedSet(blockedUUIDs)
	seen := make(map[uint]struct{}, len(users))
	for _, u := range users {
		seen[u.UserID] = struct{}{}
		toClose = e.applyUserLocked(u, toClose)
	}
	for uid, st := range e.usersByID {
		if _, keep := seen[uid]; !keep {
			toClose = e.removeUserLocked(uid, st, toClose)
		}
	}
	e.mu.Unlock()
	return func() { closeSessions(toClose) }
}

// CheckUserIdentity 检查增量中的 ID 和 UUID 是否与现有归属冲突。新用户可以尚未登记。
func (e *PolicyEnforcer) CheckUserIdentity(uid uint, uuid string) error {
	e.mu.RLock()
	defer e.mu.RUnlock()
	owner, known := e.userIDByUUID[uuid]
	st := e.usersByID[uid]
	if (known && owner != uid) || (st != nil && st.policy.UUID != uuid) {
		return errors.New("用户标识发生变更，需要完整同步")
	}
	return nil
}

// UpsertUser 应用单用户策略，保留其他用户的阻断状态。
func (e *PolicyEnforcer) UpsertUser(u protocol.UserPolicy) {
	e.mu.Lock()
	toClose := e.upsertUserLocked(u)
	e.mu.Unlock()
	closeSessions(toClose)
}

func (e *PolicyEnforcer) upsertUserLocked(u protocol.UserPolicy) []*SessionHandle {
	if u.Enabled {
		delete(e.blockedUUIDs, u.UUID)
	} else {
		e.blockedUUIDs[u.UUID] = struct{}{}
	}
	return e.applyUserLocked(u, nil)
}

// --- 完整同步与增量更新共用策略写入，调用方持有 e.mu 写锁 ---
func (e *PolicyEnforcer) applyUserLocked(u protocol.UserPolicy, toClose []*SessionHandle) []*SessionHandle {
	st, exists := e.usersByID[u.UserID]
	if !exists {
		st = &userState{devices: make(map[string]deviceActivity)}
		e.usersByID[u.UserID] = st
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	changed := exists && st.policy.UUID != u.UUID
	if changed {
		e.unlinkUUIDLocked(u.UserID, st.policy.UUID)
	}
	e.userIDByUUID[u.UUID] = u.UserID
	speedChanged := st.policy.SpeedLimitKbps != u.SpeedLimitKbps
	expiryChanged := !st.policy.ExpiresAt.Equal(u.ExpiresAt)
	previous := len(toClose)
	oldLimits, recount := e.changeLimitsLocked(st, u.Limits)
	st.policy = u
	e.setQuotaLocked(st, u.QuotaRemainingBytes, u.QuotaBilledBytes)
	// --- 已经在线的用户可能刚被缩短有效期，必须在当前同步中完成撤权 ---
	var now time.Time
	if st.first != nil && !u.ExpiresAt.IsZero() {
		now = e.nowFn()
	}
	_, blocked := e.blockedUUIDs[u.UUID]
	revoke := !u.Enabled || blocked || changed || st.expiredAt(now)
	if revoke {
		st.stopExpiryLocked()
	} else if expiryChanged && st.first != nil {
		st.scheduleExpiryLocked(now)
	}
	limits := st.limits.Load()
	if revoke || e.access != nil || u.Limits != nil {
		for sh := st.first; sh != nil; sh = sh.next {
			if revoke || !e.access.allows(sh.inboundID, u.UserID) || lineRemaining(&u, sh.inboundID) < 0 || recount && limits.full(sh.inboundID) {
				toClose = append(toClose, sh)
				continue
			}
			if recount {
				limits.count(sh.inboundID, 1)
			}
		}
	}
	// --- 先标记本轮撤销的会话，再唤醒限速等待，避免解除限速时放行被撤销的连接 ---
	for _, h := range toClose[previous:] {
		h.retiring.Store(true)
		// --- 先为保留的会话分配名额，再补记待关闭的连接，与解锁后的 detach 成对 ---
		if recount {
			limits.count(h.inboundID, 1)
		}
	}
	if oldLimits != nil {
		oldLimits.stop(limits)
	}
	if speedChanged {
		replaceSpeed(&st.speed, buildRateLimiters(u.SpeedLimitKbps, accountSpeed))
	}
	return toClose
}

// --- 同一批内 UUID 可能已经转给另一个用户，只允许原归属者解除映射 ---
func (e *PolicyEnforcer) unlinkUUIDLocked(uid uint, uuid string) {
	if e.userIDByUUID[uuid] == uid {
		delete(e.userIDByUUID, uuid)
	}
}

// RemoveUser 移除用户并在解锁后关闭其会话。
func (e *PolicyEnforcer) RemoveUser(userID uint) (uuid string) {
	uuid, disconnect := e.RevokeUser(userID, nil)
	disconnect()
	return uuid
}

// RevokeUser 撤销指定入站的权限，nil 表示移除整个用户。解锁后再执行断开回调。
func (e *PolicyEnforcer) RevokeUser(userID uint, inboundIDs map[uint]struct{}) (string, func()) {
	if inboundIDs != nil {
		return e.changeUserInbounds(userID, inboundIDs, true)
	}
	var uuid string
	var toClose []*SessionHandle
	e.mu.Lock()
	if st, ok := e.usersByID[userID]; ok {
		uuid = st.policy.UUID
		toClose = e.removeUserLocked(userID, st, nil)
	}
	e.mu.Unlock()
	return uuid, func() { closeSessions(toClose) }
}

func (e *PolicyEnforcer) removeUserLocked(uid uint, st *userState, toClose []*SessionHandle) []*SessionHandle {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.stopExpiryLocked()
	e.unlinkUUIDLocked(uid, st.policy.UUID)
	e.setQuotaLocked(st, 0, 0)
	if p := st.limits.Load(); p != nil && p.metered {
		e.lineMetered--
	}
	delete(e.usersByID, uid)
	return st.appendSessionsLocked(toClose)
}

func (st *userState) appendSessionsLocked(dst []*SessionHandle) []*SessionHandle {
	for sh := st.first; sh != nil; sh = sh.next {
		dst = append(dst, sh)
	}
	return dst
}

// --- Close 会重新获取用户锁并执行回调，必须在两层锁都释放后调用 ---
func closeSessions(sessions []*SessionHandle) {
	for _, sh := range sessions {
		sh.Close()
	}
}

// KickUserInbounds terminates only a user's active sessions belonging to inboundIDs,
// keeping the user active and leaving sessions on other allowed inbounds undisturbed.
func (e *PolicyEnforcer) KickUserInbounds(userID uint, inboundIDs map[uint]struct{}) (uuid string) {
	uuid, disconnect := e.changeUserInbounds(userID, inboundIDs, false)
	disconnect()
	return uuid
}

func (e *PolicyEnforcer) changeUserInbounds(userID uint, inboundIDs map[uint]struct{}, revoke bool) (string, func()) {
	if len(inboundIDs) == 0 {
		return "", func() {}
	}
	var uuid string
	var toClose []*SessionHandle
	e.mu.Lock()
	if revoke {
		for id := range inboundIDs {
			e.access.set(id, userID, false)
		}
	}
	if st, ok := e.usersByID[userID]; ok && st != nil {
		st.mu.Lock()
		uuid = st.policy.UUID
		for sh := st.first; sh != nil; sh = sh.next {
			if _, match := inboundIDs[sh.inboundID]; match {
				toClose = append(toClose, sh)
			}
		}
		st.mu.Unlock()
	}
	e.mu.Unlock()
	return uuid, func() { closeSessions(toClose) }
}

// BlockQuotaUser adds a user UUID to the authoritative quota blocklist and terminates active
// sessions without clearing their persistent Enabled flag or revoking inbound credentials.
func (e *PolicyEnforcer) BlockQuotaUser(userUUID string) {
	e.ApplyQuotaBlock(userUUID)()
}

// ApplyQuotaBlock 只更新额度阻断，不改变入站授权。调用方解锁后断开会话。
func (e *PolicyEnforcer) ApplyQuotaBlock(userUUID string) func() {
	if userUUID == "" {
		return func() {}
	}
	var toClose []*SessionHandle
	e.mu.Lock()
	e.blockedUUIDs[userUUID] = struct{}{}
	if uid, ok := e.userIDByUUID[userUUID]; ok {
		if st, exists := e.usersByID[uid]; exists && st != nil {
			st.mu.Lock()
			e.setQuotaLocked(st, -1, 0)
			toClose = st.appendSessionsLocked(toClose)
			st.mu.Unlock()
		}
	}
	e.mu.Unlock()

	return func() { closeSessions(toClose) }
}

// SetBlockedUUIDs updates the authoritative blocked_clients fallback set and immediately kicks active sessions.
func (e *PolicyEnforcer) SetBlockedUUIDs(blockedUUIDs []string) {
	var toClose []*SessionHandle
	e.mu.Lock()
	e.blockedUUIDs = blockedSet(blockedUUIDs)
	for uuid := range e.blockedUUIDs {
		if uid, ok := e.userIDByUUID[uuid]; ok {
			if st, exists := e.usersByID[uid]; exists {
				st.mu.Lock()
				toClose = st.appendSessionsLocked(toClose)
				st.mu.Unlock()
			}
		}
	}
	e.mu.Unlock()

	closeSessions(toClose)
}

// IsBlockedUUID 同时检查主控阻断名单和节点已收到的到期时刻。
func (e *PolicyEnforcer) IsBlockedUUID(uuid string) bool {
	e.mu.RLock()
	_, blocked := e.blockedUUIDs[uuid]
	if uid, ok := e.userIDByUUID[uuid]; !blocked && ok {
		blocked = e.usersByID[uid].expiredAt(e.nowFn())
	}
	e.mu.RUnlock()
	return blocked
}

// AcquireSession validates user policy (blocklist, max connections, 60s online IP sliding window)
// and registers a SessionHandle whose onClose callback is invoked immediately if the user is kicked.
func (e *PolicyEnforcer) AcquireSession(userUUID string, inboundID uint, clientAddr string, isChain bool, onClose func()) (*SessionHandle, error) {
	ip := normalizeIP(clientAddr)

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
	if st == nil || !e.access.allows(inboundID, uid) {
		e.mu.RUnlock()
		return nil, ErrUserBlocked
	}

	st.mu.Lock()
	now := e.nowFn()
	if !st.policy.Enabled || st.expiredAt(now) || lineRemaining(&st.policy, inboundID) < 0 {
		st.mu.Unlock()
		e.mu.RUnlock()
		return nil, ErrUserBlocked
	}

	if st.limits.Load().full(inboundID) {
		st.mu.Unlock()
		e.mu.RUnlock()
		return nil, ErrMaxConnectionsExceed
	}
	// --- 常见的单连接替换复用栈空间 ---
	var single [1]*SessionHandle
	toKick, err := st.reserveLocked(ip, now, single[:0])
	if err != nil {
		st.mu.Unlock()
		e.mu.RUnlock()
		return nil, err
	}

	// --- 通过全部准入检查后才占用计数器，避免用户缓存长期持有历史入站 ---
	counter := e.tracker.counterFor(counterKey{uid, inboundID}, isChain, true)
	sh := &SessionHandle{
		enforcer:  e,
		state:     st,
		userID:    uid,
		inboundID: inboundID,
		clientIP:  ip,
		isChain:   isChain,
		counter:   counter,
		onClose:   onClose,
	}

	st.attachLocked(sh, now)
	if st.expiryTimer == nil && !st.policy.ExpiresAt.IsZero() {
		st.scheduleExpiryLocked(now)
	}
	st.mu.Unlock()
	e.mu.RUnlock()

	closeSessions(toKick)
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
		c := st.connections
		ips := len(st.devices)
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

// --- 先腾出设备名额，其关联会话也会释放连接名额，避免重复踢人 ---
func (st *userState) reserveLocked(ip string, now time.Time, toKick []*SessionHandle) ([]*SessionHandle, error) {
	maxConns, maxIPs := st.policy.MaxConnections, st.policy.MaxOnlineIPs
	action := st.policy.OverLimitAction
	if action == "warn_only" {
		maxConns, maxIPs = 0, 0
	}
	kick := action == "kick_oldest"
	if !kick && maxConns > 0 && st.connections >= maxConns {
		return nil, ErrMaxConnectionsExceed
	}

	if ip != "" && maxIPs > 0 {
		excess := st.excessDevicesLocked(ip, maxIPs)
		if excess > 0 {
			pruneExpiredIPs(st, now)
			excess = st.excessDevicesLocked(ip, maxIPs)
		}
		if excess > 0 {
			if kick {
				toKick = st.evictDevicesLocked(ip, excess, now, toKick)
			} else if _, known := st.devices[ip]; !known {
				return nil, ErrMaxOnlineIPsExceed
			}
		}
	} else if len(st.devices) > 32 && now.Sub(st.lastPrune) >= IPWindowDuration {
		pruneExpiredIPs(st, now)
	}
	// 套餐下调后可能需要一次腾出多个名额。
	for maxConns > 0 && st.connections >= maxConns {
		oldest := st.first
		st.detachLocked(oldest, now)
		toKick = append(toKick, oldest)
	}
	return toKick, nil
}

func (st *userState) excessDevicesLocked(ip string, limit int) int {
	n := len(st.devices)
	if _, known := st.devices[ip]; !known {
		n++
	}
	return n - limit
}

// --- 设备按最近接入或断开时间排序。保留正在接入的设备，批量下调时只扫描一遍会话 ---
func (st *userState) evictDevicesLocked(incoming string, count int, now time.Time, removed []*SessionHandle) []*SessionHandle {
	compare := func(a, b string) int {
		if order := st.devices[a].lastSeen.Compare(st.devices[b].lastSeen); order != 0 {
			return order
		}
		return cmp.Compare(a, b)
	}
	if count == 1 {
		oldest := ""
		for ip := range st.devices {
			if ip != incoming && (oldest == "" || compare(ip, oldest) < 0) {
				oldest = ip
			}
		}
		idle := st.devices[oldest].active == 0
		delete(st.devices, oldest)
		if idle {
			return removed
		}
	} else {
		for _, ip := range slices.SortedFunc(maps.Keys(st.devices), compare) {
			if ip == incoming {
				continue
			}
			delete(st.devices, ip)
			count--
			if count == 0 {
				break
			}
		}
	}
	for h := st.first; h != nil; {
		next := h.next
		if _, keep := st.devices[h.clientIP]; h.clientIP != "" && !keep {
			st.detachLocked(h, now)
			removed = append(removed, h)
		}
		h = next
	}
	return removed
}

func (st *userState) attachLocked(h *SessionHandle, now time.Time) {
	h.prev = st.last
	if st.last == nil {
		st.first = h
	} else {
		st.last.next = h
	}
	st.last = h
	st.connections++
	st.limits.Load().count(h.inboundID, 1)
	if ip := h.clientIP; ip != "" {
		device := st.devices[ip]
		device.active++
		device.lastSeen = now
		st.devices[ip] = device
	}
}

// --- 在用户锁内同步移除会话及设备引用。稍后执行的 Close 不能再次扣减或恢复旧设备 ---
func (st *userState) detachLocked(h *SessionHandle, now time.Time) {
	if h.prev != nil {
		h.prev.next = h.next
	} else if st.first == h {
		st.first = h.next
	} else {
		return
	}
	if h.next != nil {
		h.next.prev = h.prev
	} else {
		st.last = h.prev
	}
	h.prev, h.next = nil, nil
	st.connections--
	st.limits.Load().count(h.inboundID, -1)
	if st.connections == 0 {
		st.stopExpiryLocked()
	}
	if device, ok := st.devices[h.clientIP]; ok {
		device.active--
		device.lastSeen = now
		st.devices[h.clientIP] = device
	}
}

func (e *PolicyEnforcer) releaseSession(sh *SessionHandle) {
	sh.counter.sessions.Add(-1)
	st := sh.state
	st.mu.Lock()
	st.detachLocked(sh, e.nowFn())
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

// --- 每次只预留一块。调速时重算尚未通过的块，已通过的字节不再消耗新额度 ---
func (h *SessionHandle) waitBytes(n int, up bool) error {
	if h.state == nil {
		return nil
	}
	if err := h.waitBudget(n, up, accountSpeed); err != nil || h.state.limits.Load() == nil {
		return err
	}
	for scope := lineSpeed; scope <= penaltySpeed; scope++ {
		if err := h.waitBudget(n, up, scope); err != nil {
			return err
		}
	}
	return nil
}

func (h *SessionHandle) waitBudget(n int, up bool, scope speedScope) error {
	for n > 0 {
		speed := h.bucket(scope)
		if h.closed.Load() || h.retiring.Load() {
			return context.Canceled
		}
		if speed == nil {
			return nil
		}
		lim := speed.down
		if up {
			lim = speed.up
		}
		step := min(n, speed.burst)
		now := time.Now()
		reservation := lim.ReserveN(now, step)
		if delay := reservation.DelayFrom(now); delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-h.Done():
				timer.Stop()
				reservation.Cancel()
				return context.Canceled
			case <-speed.changed:
				timer.Stop()
				continue
			case <-timer.C:
			}
		}
		n -= step
	}
	return nil
}

func buildRateLimiters(speedLimitKbps int, scope speedScope) *userSpeedLimit {
	if speedLimitKbps <= 0 {
		return nil
	}
	// --- 千比特每秒换算为字节每秒，保留四分之一秒的突发容量 ---
	rateBps := rate.Limit(float64(speedLimitKbps) * 125)
	burst := max(minBucketBurst, int(rateBps/4))
	// --- 账号沿用上下行各自限速，线路、转发与临时降速按双向合计 ---
	up := rate.NewLimiter(rateBps, burst)
	down := up
	if scope == accountSpeed {
		down = rate.NewLimiter(rateBps, burst)
	}
	return &userSpeedLimit{
		up:      up,
		down:    down,
		burst:   burst,
		changed: make(chan struct{}),
	}
}

func pruneExpiredIPs(st *userState, now time.Time) {
	cutoff := now.Add(-IPWindowDuration)
	for ip, device := range st.devices {
		if device.active == 0 && !device.lastSeen.After(cutoff) {
			delete(st.devices, ip)
		}
	}
	st.lastPrune = now
}

func normalizeIP(addr string) string {
	if addr == "" {
		return ""
	}
	// --- Xray 传入裸 IPv4 或不带端口的 [IPv6]，其他调用方也可带端口 ---
	host := addr
	if addr[0] == '[' && addr[len(addr)-1] == ']' {
		host = addr[1 : len(addr)-1]
	} else if i := strings.IndexByte(addr, ':'); i >= 0 && (addr[0] == '[' || i == strings.LastIndexByte(addr, ':')) {
		if h, _, err := net.SplitHostPort(addr); err == nil {
			host = h
		}
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Is4() {
			return host
		}
		return a.Unmap().String()
	}
	return host
}
