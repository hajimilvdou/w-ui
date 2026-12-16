package core

import (
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"w-ui/pkg/protocol"
)

// --- 连接计数受 userState.mu 保护，收发路径仅读取已经发布的限速器 ---
type connectionBudget struct {
	max, active int
	speed       *userSpeedLimit
}

func newBudget(limit protocol.ConnectionLimit, scope speedScope) connectionBudget {
	return connectionBudget{max: limit.MaxConns, speed: buildRateLimiters(limit.SpeedKbps, scope)}
}

func (b *connectionBudget) full() bool { return b.max > 0 && b.active >= b.max }

type lineBudget struct {
	connectionBudget
	forward bool
}

type planRuntime struct {
	lines   map[uint]*lineBudget
	forward connectionBudget
	auto    *autoThrottle
	metered bool
}

func (p *planRuntime) count(id uint, delta int) {
	if p == nil {
		return
	}
	if line := p.lines[id]; line != nil {
		line.active += delta
		if line.forward {
			p.forward.active += delta
		}
	}
}

func (p *planRuntime) full(id uint) bool {
	if p == nil {
		return false
	}
	b := p.lines[id]
	return b != nil && (b.full() || b.forward && p.forward.full())
}

// --- 更新限速时唤醒排队的连接，由它们按新策略重新申请剩余字节 ---
func replaceSpeed(slot *atomic.Pointer[userSpeedLimit], next *userSpeedLimit) {
	if prev := slot.Swap(next); prev != nil {
		close(prev.changed)
	}
}

func (p *planRuntime) stop(next *planRuntime) {
	if p.auto != nil && (next == nil || p.auto != next.auto) {
		replaceSpeed(&p.auto.speed, nil)
	}
	if p.forward.speed != nil {
		close(p.forward.speed.changed)
	}
	for _, line := range p.lines {
		if line.speed != nil {
			close(line.speed.changed)
		}
	}
}

// --- 相同规则的全量同步保留令牌和降速时钟，防止刷新配置重置预算 ---
func (e *PolicyEnforcer) changeLimitsLocked(st *userState, next *protocol.PlanLimits) (*planRuntime, bool) {
	old := st.policy.Limits
	prev := st.limits.Load()
	if old == next || old != nil && next != nil && old.Forward == next.Forward &&
		maps.Equal(old.Lines, next.Lines) && slices.Equal(old.Throttle, next.Throttle) {
		return nil, false
	}
	var p *planRuntime
	if next != nil {
		p = &planRuntime{lines: make(map[uint]*lineBudget, len(next.Lines)), forward: newBudget(next.Forward, forwardSpeed)}
		for id, line := range next.Lines {
			p.lines[id] = &lineBudget{connectionBudget: newBudget(line.ConnectionLimit, lineSpeed), forward: line.Forward}
			p.metered = p.metered || line.QuotaBytes > 0
		}
		if p.metered {
			e.lineMetered++
		}
		if len(next.Throttle) > 0 {
			if prev != nil && slices.Equal(old.Throttle, next.Throttle) {
				p.auto = prev.auto
			} else {
				p.auto = &autoThrottle{rules: next.Throttle, windows: make([]throttleWindow, len(next.Throttle))}
			}
		}
	}
	if prev != nil && prev.metered {
		e.lineMetered--
	}
	st.limits.Store(p)
	return prev, true
}

func lineRemaining(u *protocol.UserPolicy, id uint) int64 {
	if u.Limits == nil {
		return 0
	}
	quota := u.Limits.Lines[id].QuotaBytes
	if quota == 0 {
		return 0
	}
	if u.LineUsed != nil {
		quota -= (*u.LineUsed)[id]
	}
	if quota <= 0 {
		return -1
	}
	return quota
}

// --- 按秒观察连续达标的区间。长时间无流量会中止连续计时，不计入触发时长 ---
type throttleWindow struct {
	above time.Duration
	until time.Time
}

type autoThrottle struct {
	rules   []protocol.ThrottleRule
	windows []throttleWindow
	bytes   atomic.Int64
	next    atomic.Int64
	speed   atomic.Pointer[userSpeedLimit]
	kbps    int
}

// 同一秒只有赢得 CAS 的连接推进窗口，其他连接只需一次原子累加。
func (a *autoThrottle) sample(now time.Time) {
	ns := now.UnixNano()
	next := a.next.Load()
	if ns < next || !a.next.CompareAndSwap(next, 1<<63-1) {
		return
	}
	elapsed := time.Duration(ns-next) + time.Second
	bytes := a.bytes.Swap(0)
	capKbps := 0
	for i, r := range a.rules {
		w := &a.windows[i]
		if !now.Before(w.until) {
			if next != 0 && elapsed < 2*time.Second && float64(bytes) >= r.ThresholdMbps*125000*elapsed.Seconds() {
				w.above += elapsed
			} else {
				w.above = 0
			}
			if w.above >= time.Duration(r.DurationSec)*time.Second {
				w.until = now.Add(time.Duration(r.PenaltyMin) * time.Minute)
				w.above = 0
			}
		}
		if now.Before(w.until) {
			limit := int(r.LimitMbps * 1000)
			if capKbps == 0 || limit < capKbps {
				capKbps = limit
			}
		}
	}
	if capKbps != a.kbps {
		a.kbps = capKbps
		replaceSpeed(&a.speed, buildRateLimiters(capKbps, penaltySpeed))
	}
	a.next.Store(ns + int64(time.Second))
}

func (h *SessionHandle) recordSpeed(n int64) {
	if h.state == nil {
		return
	}
	if p := h.state.limits.Load(); p != nil && p.auto != nil {
		p.auto.sample(h.enforcer.nowFn())
		p.auto.bytes.Add(n)
	}
}

type speedScope int

const (
	accountSpeed speedScope = iota
	lineSpeed
	forwardSpeed
	penaltySpeed
)

func (h *SessionHandle) bucket(scope speedScope) *userSpeedLimit {
	if scope == accountSpeed {
		return h.state.speed.Load()
	}
	p := h.state.limits.Load()
	if p == nil {
		return nil
	}
	if scope == penaltySpeed {
		if p.auto != nil {
			p.auto.sample(h.enforcer.nowFn())
			return p.auto.speed.Load()
		}
		return nil
	}
	line := p.lines[h.inboundID]
	if line != nil {
		if scope == lineSpeed {
			return line.speed
		}
		if line.forward {
			return p.forward.speed
		}
	}
	return nil
}
