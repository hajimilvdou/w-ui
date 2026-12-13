package core

import (
	"maps"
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

// InboundUserCounter 为一个用户、入站和链路类型计数。活跃会话写入不加锁。
type InboundUserCounter struct {
	up   atomic.Int64
	down atomic.Int64
	// --- 两组基线均由 TrafficTracker.mu 保护，复用原有填充保持 64 字节 ---
	billedUp  int64
	billedDn  int64
	sampledUp int64
	sampledDn int64
	sessions  atomic.Int64
	retired   atomic.Pointer[retiredCounter]
}

type retiredCounter struct {
	tracker *TrafficTracker
	key     counterKey
}

// AddUp 记录上行字节，包括连接关闭后才返回的读取结果。
func (c *InboundUserCounter) AddUp(n int64) {
	c.add(&c.up, n)
}

// AddDown 记录下行字节，包括连接关闭后才返回的写入结果。
func (c *InboundUserCounter) AddDown(n int64) {
	c.add(&c.down, n)
}

func (c *InboundUserCounter) add(direction *atomic.Int64, n int64) {
	if n > 0 {
		direction.Add(n)
		if r := c.retired.Load(); r != nil {
			r.restore(c)
		}
	}
}

// --- 旧句柄迟到的流量只补一次。若同键已重连，只转移回收后新增的字节 ---
func (r *retiredCounter) restore(c *InboundUserCounter) {
	t := r.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if c.retired.Load() != r {
		return
	}
	if current := t.counters[r.key]; current != nil {
		current.up.Add(c.up.Swap(c.billedUp) - c.billedUp)
		current.down.Add(c.down.Swap(c.billedDn) - c.billedDn)
		return
	}
	t.counters[r.key] = c
	c.retired.Store(nil)
}

// TrafficTracker 汇总用户和入站流量，分别维护计费和实时速率基线。
type TrafficTracker struct {
	mu        sync.RWMutex
	counters  map[counterKey]*InboundUserCounter
	unsampled map[uint][2]int64
	peak      int

	proxyDelta atomic.Int64
	chainDelta atomic.Int64
}

// NewTrafficTracker initializes an empty TrafficTracker.
func NewTrafficTracker() *TrafficTracker {
	return &TrafficTracker{
		counters: make(map[counterKey]*InboundUserCounter),
	}
}

// Counter 返回指定用户和入站的非链式流量计数器。
func (t *TrafficTracker) Counter(userID, inboundID uint) *InboundUserCounter {
	return t.CounterFor(userID, inboundID, false)
}

// CounterFor 返回指定用户和入站的计数器，已持有的指针在空闲回收后仍可写入。
func (t *TrafficTracker) CounterFor(userID, inboundID uint, isChain bool) *InboundUserCounter {
	return t.counterFor(counterKey{userID, inboundID, isChain}, false)
}

// --- 查找和登记会话必须在同一把锁内完成，避免刚取到的计数器被回收 ---
func (t *TrafficTracker) counterFor(key counterKey, session bool) *InboundUserCounter {
	t.mu.RLock()
	c := t.counters[key]
	if c != nil {
		defer t.mu.RUnlock()
	} else {
		t.mu.RUnlock()
		t.mu.Lock()
		defer t.mu.Unlock()
		c = t.counters[key]
		if c == nil {
			c = &InboundUserCounter{}
			t.counters[key] = c
		}
	}
	if session {
		c.sessions.Add(1)
	}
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
		t.peak = max(t.peak, len(t.counters))
	} else {
		t.mu.RLock()
		defer t.mu.RUnlock()
	}

	var merged map[userInboundKey]int
	for k, c := range t.counters {
		curUp := c.up.Load()
		up := max(curUp-c.billedUp, 0)
		if drain && up > 0 {
			c.billedUp = curUp
		}

		curDn := c.down.Load()
		dn := max(curDn-c.billedDn, 0)
		if drain && dn > 0 {
			c.billedDn = curDn
		}

		if up == 0 && dn == 0 {
			if drain && c.sessions.Load() == 0 {
				t.retireIdle(k, c)
			}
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
	// --- 删除键不会缩小 Go 映射。只在大幅回落时重建，避免频繁复制 ---
	if drain && t.peak >= 1024 && len(t.counters) <= t.peak/4 {
		remaining := make(map[counterKey]*InboundUserCounter, len(t.counters))
		maps.Copy(remaining, t.counters)
		t.counters = remaining
		t.peak = len(remaining)
	}
	return deltas, proxyBytes, chainBytes
}

// --- 只在正式计费快照持有写锁且本轮无增量时调用 ---
func (t *TrafficTracker) retireIdle(key counterKey, c *InboundUserCounter) {
	// 先发布回收标记，再检查写入。并发字节要么在这里被看到，要么由写方接回。
	c.retired.Store(&retiredCounter{tracker: t, key: key})
	if c.up.Load() != c.billedUp || c.down.Load() != c.billedDn {
		c.retired.Store(nil)
		return
	}
	// 遥测离线时采样可能慢于计费，仅按用户保留尚未采样的尾流。
	if key.UserID != 0 && (c.sampledUp != c.billedUp || c.sampledDn != c.billedDn) {
		if t.unsampled == nil {
			t.unsampled = make(map[uint][2]int64)
		}
		total := t.unsampled[key.UserID]
		t.unsampled[key.UserID] = [2]int64{total[0] + (c.billedUp - c.sampledUp), total[1] + (c.billedDn - c.sampledDn)}
		c.sampledUp, c.sampledDn = c.billedUp, c.billedDn
	}
	delete(t.counters, key)
}

// SampleUserSpeeds computes per-user live bytes/sec over elapsedSeconds without touching billing deltas.
func (t *TrafficTracker) SampleUserSpeeds(elapsedSeconds float64) map[uint][2]int64 {
	if elapsedSeconds <= 0 {
		elapsedSeconds = 1
	}

	// --- 读取计数和推进基线必须同序，避免并发采样用旧值覆盖新基线 ---
	t.mu.Lock()
	speeds := t.unsampled
	t.unsampled = nil
	if speeds == nil {
		speeds = make(map[uint][2]int64)
	}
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
