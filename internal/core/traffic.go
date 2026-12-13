package core

import (
	"sync"
	"sync/atomic"
)

type counterKey struct {
	UserID    uint
	InboundID uint
	IsChain   bool
}

type userInboundKey struct {
	UserID    uint
	InboundID uint
}

// InboundUserCounter holds lock-free atomic counters for one (user, inbound, chain) tuple.
// A single monotonic atomic counter per direction serves both live speed sampling (2s)
// and billing deltas (30s, via high-water mark diffing), reducing per-packet atomics from 3 to 1.
// Cache-line padding prevents false sharing across concurrent users on multi-core hosts.
type InboundUserCounter struct {
	up       atomic.Int64
	down     atomic.Int64
	billedUp atomic.Int64
	billedDn atomic.Int64
	// --- 采样基线由 TrafficTracker.mu 保护，复用缓存行内的填充空间 ---
	sampledUp int64
	sampledDn int64
	_         [16]byte
}

// AddUp records n uploaded bytes (client -> proxy -> target) with a single lock-free atomic add.
func (c *InboundUserCounter) AddUp(n int64) {
	if n > 0 {
		c.up.Add(n)
	}
}

// AddDown records n downloaded bytes (target -> proxy -> client) with a single lock-free atomic add.
func (c *InboundUserCounter) AddDown(n int64) {
	if n > 0 {
		c.down.Add(n)
	}
}

// TrafficTracker manages lock-free atomic byte counters across all users and inbounds.
type TrafficTracker struct {
	mu       sync.RWMutex
	counters map[counterKey]*InboundUserCounter

	proxyDelta atomic.Int64
	chainDelta atomic.Int64
}

// NewTrafficTracker initializes an empty TrafficTracker.
func NewTrafficTracker() *TrafficTracker {
	return &TrafficTracker{
		counters: make(map[counterKey]*InboundUserCounter),
	}
}

// Counter returns (creating if needed) the lock-free non-chain counter for (userID, inboundID).
func (t *TrafficTracker) Counter(userID, inboundID uint) *InboundUserCounter {
	return t.CounterFor(userID, inboundID, false)
}

// CounterFor returns (creating if needed) the lock-free counter for (userID, inboundID, isChain).
func (t *TrafficTracker) CounterFor(userID, inboundID uint, isChain bool) *InboundUserCounter {
	key := counterKey{UserID: userID, InboundID: inboundID, IsChain: isChain}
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

// AddProxyBytes records extra node-level proxy transfer bytes (L2 layer) outside a session counter.
func (t *TrafficTracker) AddProxyBytes(n int64) {
	if n > 0 {
		t.proxyDelta.Add(n)
	}
}

// AddChainBytes records extra node-level chain transit transfer bytes outside a session counter.
func (t *TrafficTracker) AddChainBytes(n int64) {
	if n > 0 {
		t.chainDelta.Add(n)
	}
}

// SnapshotBillingDelta atomically drains all non-zero per-(user, inbound) billing deltas
// along with node-wide proxy and chain byte deltas for a 30s TrafficReport batch.
func (t *TrafficTracker) SnapshotBillingDelta() (deltas []TrafficDelta, proxyBytes int64, chainBytes int64) {
	return t.billingDelta(true)
}

// --- 提前上报检查与正式快照共用入站合并规则，预览不能推进计费基线 ---
func (t *TrafficTracker) billingDelta(drain bool) (deltas []TrafficDelta, proxyBytes int64, chainBytes int64) {
	if drain {
		proxyBytes = t.proxyDelta.Swap(0)
		chainBytes = t.chainDelta.Swap(0)
		t.mu.Lock()
		defer t.mu.Unlock()
	} else {
		t.mu.RLock()
		defer t.mu.RUnlock()
	}

	var merged map[userInboundKey]int
	for k, c := range t.counters {
		curUp := c.up.Load()
		prevUp := c.billedUp.Load()
		up := max(curUp-prevUp, 0)
		if drain && up > 0 {
			c.billedUp.Store(curUp)
		}

		curDn := c.down.Load()
		prevDn := c.billedDn.Load()
		dn := max(curDn-prevDn, 0)
		if drain && dn > 0 {
			c.billedDn.Store(curDn)
		}

		if up == 0 && dn == 0 {
			continue
		}
		if k.IsChain {
			chainBytes += up + dn
		} else {
			proxyBytes += up + dn
		}
		if k.UserID == 0 {
			continue
		}

		uiKey := userInboundKey{UserID: k.UserID, InboundID: k.InboundID}
		if merged == nil {
			merged = make(map[userInboundKey]int, min(len(t.counters), 256))
		}
		if idx, exists := merged[uiKey]; exists {
			deltas[idx].UpBytes += up
			deltas[idx].DownBytes += dn
		} else {
			merged[uiKey] = len(deltas)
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

	// --- 读取计数和推进基线必须同序，避免并发采样用旧值覆盖新基线 ---
	speeds := make(map[uint][2]int64)
	t.mu.Lock()
	for k, c := range t.counters {
		if k.UserID == 0 {
			continue
		}
		up, dn := c.up.Load(), c.down.Load()
		du, dd := up-c.sampledUp, dn-c.sampledDn
		if du == 0 && dd == 0 {
			continue
		}
		c.sampledUp, c.sampledDn = up, dn
		total := speeds[k.UserID]
		speeds[k.UserID] = [2]int64{total[0] + du, total[1] + dd}
	}
	t.mu.Unlock()

	// --- 仅对本轮活跃用户换算速率，跨入站汇总后再取整 ---
	for uid, total := range speeds {
		up := int64(float64(total[0]) / elapsedSeconds)
		dn := int64(float64(total[1]) / elapsedSeconds)
		if up == 0 && dn == 0 {
			delete(speeds, uid)
		} else {
			speeds[uid] = [2]int64{up, dn}
		}
	}
	return speeds
}

// PendingUserBytes returns the currently unbilled (since last SnapshotBillingDelta) byte sum per userID.
func (t *TrafficTracker) PendingUserBytes() map[uint]int64 {
	deltas, _, _ := t.billingDelta(false)
	out := make(map[uint]int64)
	for _, d := range deltas {
		out[d.UserID] += d.UpBytes + d.DownBytes
	}
	return out
}
