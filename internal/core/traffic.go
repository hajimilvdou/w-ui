package core

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"
)

type counterKey struct {
	UserID    uint
	InboundID uint
}

// --- 按计费的最小单位建立索引，普通和链式流量分别计入节点总量 ---
type counterPair struct {
	proxy, chain *InboundUserCounter
}

func (p counterPair) get(isChain bool) *InboundUserCounter {
	if isChain {
		return p.chain
	}
	return p.proxy
}

func (p *counterPair) set(isChain bool, c *InboundUserCounter) {
	if isChain {
		p.chain = c
	} else {
		p.proxy = c
	}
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
	isChain bool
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
	pair := t.counters[r.key]
	if current := pair.get(r.isChain); current != nil {
		current.up.Add(c.up.Swap(c.billedUp) - c.billedUp)
		current.down.Add(c.down.Swap(c.billedDn) - c.billedDn)
		return
	}
	pair.set(r.isChain, c)
	t.counters[r.key] = pair
	c.retired.Store(nil)
}

// TrafficTracker 汇总用户和入站流量，分别维护计费和实时速率基线。
type TrafficTracker struct {
	mu            sync.RWMutex
	counters      map[counterKey]counterPair
	unsampled     map[uint][2]int64
	peak          int
	lastBatchSize int

	proxyDelta atomic.Int64
	chainDelta atomic.Int64
}

// NewTrafficTracker initializes an empty TrafficTracker.
func NewTrafficTracker() *TrafficTracker {
	return &TrafficTracker{
		counters: make(map[counterKey]counterPair),
	}
}

// Counter 返回指定用户和入站的非链式流量计数器。
func (t *TrafficTracker) Counter(userID, inboundID uint) *InboundUserCounter {
	return t.CounterFor(userID, inboundID, false)
}

// CounterFor 返回指定用户和入站的计数器，已持有的指针在空闲回收后仍可写入。
func (t *TrafficTracker) CounterFor(userID, inboundID uint, isChain bool) *InboundUserCounter {
	return t.counterFor(counterKey{userID, inboundID}, isChain, false)
}

// --- 查找和登记会话必须在同一把锁内完成，避免刚取到的计数器被回收 ---
func (t *TrafficTracker) counterFor(key counterKey, isChain, session bool) *InboundUserCounter {
	t.mu.RLock()
	c := t.counters[key].get(isChain)
	if c != nil {
		defer t.mu.RUnlock()
	} else {
		t.mu.RUnlock()
		t.mu.Lock()
		defer t.mu.Unlock()
		pair := t.counters[key]
		c = pair.get(isChain)
		if c == nil {
			c = &InboundUserCounter{}
			pair.set(isChain, c)
			t.counters[key] = pair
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

// --- 计费基线受跟踪器锁保护，未上报的字节只读一次 ---
func (c *InboundUserCounter) pending() (up, down int64) {
	if c == nil {
		return 0, 0
	}
	return max(c.up.Load()-c.billedUp, 0), max(c.down.Load()-c.billedDn, 0)
}

// --- 只有本轮没有新增流量且会话已全部释放的计数器才能回收 ---
func (t *TrafficTracker) drain(key counterKey, isChain bool, c *InboundUserCounter) (*InboundUserCounter, int64, int64) {
	if c == nil {
		return nil, 0, 0
	}
	up, down := c.pending()
	if up == 0 && down == 0 {
		if c.sessions.Load() == 0 && t.retireIdle(key, isChain, c) {
			return nil, 0, 0
		}
	} else {
		c.billedUp += up
		c.billedDn += down
	}
	return c, up, down
}

// SnapshotBillingDelta 按用户和入站合并字节，独立统计节点的普通与链式流量。
func (t *TrafficTracker) SnapshotBillingDelta() (deltas []TrafficDelta, proxyBytes int64, chainBytes int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	proxyBytes = t.proxyDelta.Swap(0)
	chainBytes = t.chainDelta.Swap(0)
	t.peak = max(t.peak, len(t.counters))
	for key, pair := range t.counters {
		proxy, up, down := t.drain(key, false, pair.proxy)
		chain, cu, cd := t.drain(key, true, pair.chain)
		if proxy == nil && chain == nil {
			delete(t.counters, key)
		} else if proxy != pair.proxy || chain != pair.chain {
			t.counters[key] = counterPair{proxy, chain}
		}
		proxyBytes += up + down
		chainBytes += cu + cd
		up, down = up+cu, down+cd
		if key.UserID == 0 || (up == 0 && down == 0) {
			continue
		}
		// --- 小批次按需增长，连续大批次按上轮规模估算，避免按全部空闲入站预留 ---
		if len(deltas) == 256 && t.lastBatchSize > cap(deltas) {
			deltas = slices.Grow(deltas, min(len(t.counters), t.lastBatchSize)-len(deltas))
		}
		deltas = append(deltas, TrafficDelta{UserID: key.UserID, InboundID: key.InboundID, UpBytes: up, DownBytes: down})
	}
	t.lastBatchSize = len(deltas)
	// --- 删除键不会缩小 Go 映射。只在大幅回落时重建，避免频繁复制 ---
	if t.peak >= 1024 && len(t.counters) <= t.peak/4 {
		remaining := make(map[counterKey]counterPair, len(t.counters))
		maps.Copy(remaining, t.counters)
		t.counters = remaining
		t.peak = len(remaining)
	}
	return deltas, proxyBytes, chainBytes
}

// --- 预览不推进基线。迭代期间持有读锁，调用方只读策略和累计字节 ---
func (t *TrafficTracker) pendingDeltas(yield func(TrafficDelta) bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for key, pair := range t.counters {
		if key.UserID == 0 {
			continue
		}
		up, down := pair.proxy.pending()
		cu, cd := pair.chain.pending()
		up, down = up+cu, down+cd
		if (up != 0 || down != 0) && !yield(TrafficDelta{UserID: key.UserID, InboundID: key.InboundID, UpBytes: up, DownBytes: down}) {
			return
		}
	}
}

// --- 只在正式计费快照持有写锁且本轮无增量时调用 ---
func (t *TrafficTracker) retireIdle(key counterKey, isChain bool, c *InboundUserCounter) bool {
	// 先发布回收标记，再检查写入。并发字节要么在这里被看到，要么由写方接回。
	c.retired.Store(&retiredCounter{tracker: t, key: key, isChain: isChain})
	if c.up.Load() != c.billedUp || c.down.Load() != c.billedDn {
		c.retired.Store(nil)
		return false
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
	return true
}

func (c *InboundUserCounter) sample(uid uint, speeds map[uint][2]int64) {
	up, dn := c.up.Load(), c.down.Load()
	du, dd := up-c.sampledUp, dn-c.sampledDn
	if du == 0 && dd == 0 {
		return
	}
	c.sampledUp, c.sampledDn = up, dn
	total := speeds[uid]
	speeds[uid] = [2]int64{total[0] + du, total[1] + dd}
}

// SampleUserSpeeds 汇总各用户实时速率，不推进计费基线。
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
	for k, pair := range t.counters {
		if k.UserID == 0 {
			continue
		}
		if proxy := pair.proxy; proxy != nil {
			proxy.sample(k.UserID, speeds)
		}
		if chain := pair.chain; chain != nil {
			chain.sample(k.UserID, speeds)
		}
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
	out := make(map[uint]int64)
	for d := range t.pendingDeltas {
		out[d.UserID] += d.UpBytes + d.DownBytes
	}
	return out
}
