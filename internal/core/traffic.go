package core

import (
	"sync"
	"sync/atomic"
)

type counterKey struct {
	UserID    uint
	InboundID uint
}

// InboundUserCounter holds lock-free atomic counters for one (user, inbound) pair.
// Billing delta counters (swapped every 30s) are strictly separate from monotonic totals
// (diffed every 2s for live speed), preventing high-frequency UI watches from disturbing billing.
type InboundUserCounter struct {
	billingUp   atomic.Int64
	billingDown atomic.Int64
	totalUp     atomic.Int64
	totalDown   atomic.Int64
}

// AddUp records n uploaded bytes (client -> proxy -> target) with zero lock contention.
func (c *InboundUserCounter) AddUp(n int64) {
	if n <= 0 {
		return
	}
	c.billingUp.Add(n)
	c.totalUp.Add(n)
}

// AddDown records n downloaded bytes (target -> proxy -> client) with zero lock contention.
func (c *InboundUserCounter) AddDown(n int64) {
	if n <= 0 {
		return
	}
	c.billingDown.Add(n)
	c.totalDown.Add(n)
}

// TrafficTracker manages lock-free atomic byte counters across all users and inbounds.
type TrafficTracker struct {
	mu           sync.RWMutex
	counters     map[counterKey]*InboundUserCounter
	lastSampleUp map[uint]int64
	lastSampleDn map[uint]int64

	proxyDelta atomic.Int64
	chainDelta atomic.Int64
}

// NewTrafficTracker initializes an empty TrafficTracker.
func NewTrafficTracker() *TrafficTracker {
	return &TrafficTracker{
		counters:     make(map[counterKey]*InboundUserCounter),
		lastSampleUp: make(map[uint]int64),
		lastSampleDn: make(map[uint]int64),
	}
}

// Counter returns (creating if needed) the lock-free counter for (userID, inboundID).
func (t *TrafficTracker) Counter(userID, inboundID uint) *InboundUserCounter {
	key := counterKey{UserID: userID, InboundID: inboundID}
	t.mu.RLock()
	c, ok := t.counters[key]
	t.mu.RUnlock()
	if ok {
		return c
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if c, ok = t.counters[key]; ok {
		return c
	}
	c = &InboundUserCounter{}
	t.counters[key] = c
	return c
}

// AddProxyBytes records node-level proxy transfer bytes (L2 layer).
func (t *TrafficTracker) AddProxyBytes(n int64) {
	if n > 0 {
		t.proxyDelta.Add(n)
	}
}

// AddChainBytes records node-level chain transit transfer bytes.
func (t *TrafficTracker) AddChainBytes(n int64) {
	if n > 0 {
		t.chainDelta.Add(n)
	}
}

// SnapshotBillingDelta atomically drains all non-zero per-(user, inbound) billing deltas
// along with node-wide proxy and chain byte deltas for a 30s TrafficReport batch.
func (t *TrafficTracker) SnapshotBillingDelta() (deltas []TrafficDelta, proxyBytes int64, chainBytes int64) {
	proxyBytes = t.proxyDelta.Swap(0)
	chainBytes = t.chainDelta.Swap(0)

	t.mu.RLock()
	defer t.mu.RUnlock()
	for k, c := range t.counters {
		up := c.billingUp.Swap(0)
		dn := c.billingDown.Swap(0)
		if k.UserID == 0 {
			continue
		}
		if up > 0 || dn > 0 {
			deltas = append(deltas, TrafficDelta{
				UserID:    k.UserID,
				InboundID: k.InboundID,
				UpBytes:   up,
				DownBytes: dn,
			})
		}
	}
	return deltas, proxyBytes, chainBytes
}

// SampleUserSpeeds computes per-user live bytes/sec over elapsedSeconds without touching billing deltas.
func (t *TrafficTracker) SampleUserSpeeds(elapsedSeconds float64) map[uint][2]int64 {
	if elapsedSeconds <= 0 {
		elapsedSeconds = 1
	}

	// Aggregate current monotonic totals per user across all inbounds.
	curUp := make(map[uint]int64)
	curDn := make(map[uint]int64)

	t.mu.RLock()
	for k, c := range t.counters {
		if k.UserID == 0 {
			continue
		}
		curUp[k.UserID] += c.totalUp.Load()
		curDn[k.UserID] += c.totalDown.Load()
	}
	t.mu.RUnlock()

	t.mu.Lock()
	defer t.mu.Unlock()

	speeds := make(map[uint][2]int64, len(curUp))
	for uid, uTot := range curUp {
		dTot := curDn[uid]
		du := uTot - t.lastSampleUp[uid]
		dd := dTot - t.lastSampleDn[uid]
		t.lastSampleUp[uid] = uTot
		t.lastSampleDn[uid] = dTot
		if du < 0 {
			du = 0
		}
		if dd < 0 {
			dd = 0
		}
		upBps := int64(float64(du) / elapsedSeconds)
		dnBps := int64(float64(dd) / elapsedSeconds)
		if upBps > 0 || dnBps > 0 {
			speeds[uid] = [2]int64{upBps, dnBps}
		}
	}
	return speeds
}

// PendingUserBytes returns the currently unbilled (since last SnapshotBillingDelta) byte sum per userID.
func (t *TrafficTracker) PendingUserBytes() map[uint]int64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[uint]int64)
	for k, c := range t.counters {
		if k.UserID == 0 {
			continue
		}
		if tot := c.billingUp.Load() + c.billingDown.Load(); tot > 0 {
			out[k.UserID] += tot
		}
	}
	return out
}
