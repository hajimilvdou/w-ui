package core

import (
	"sync"
	"testing"

	"w-ui/pkg/protocol"
)

func TestTrafficSamplesKeepIndependentBilling(t *testing.T) {
	tracker := NewTrafficTracker()
	direct := tracker.Counter(1, 7)
	chain := tracker.CounterFor(1, 7, true)
	direct.AddUp(1)
	chain.AddUp(1)
	tracker.Counter(1, 8).AddDown(8)
	tracker.Counter(0, 9).AddDown(100)

	// --- 同一用户先汇总，再换算速率，避免逐入站取整丢字节 ---
	speeds := tracker.SampleUserSpeeds(2)
	if len(speeds) != 1 || speeds[1] != [2]int64{1, 4} {
		t.Fatalf("跨入站速率错误: %v", speeds)
	}
	if idle := tracker.SampleUserSpeeds(1); len(idle) != 0 {
		t.Fatalf("空闲时重复采样: %v", idle)
	}
	direct.AddDown(3)
	deltas, proxy, transit := tracker.SnapshotBillingDelta()
	if len(deltas) != 2 || proxy != 112 || transit != 1 {
		t.Fatalf("采样影响计费: %v, %d, %d", deltas, proxy, transit)
	}
	if got := tracker.SampleUserSpeeds(1)[1]; got != [2]int64{0, 3} {
		t.Fatalf("计费影响采样: %v", got)
	}
}

func TestTrafficConcurrentSamplesCountEachByteOnce(t *testing.T) {
	tracker := NewTrafficTracker()
	c := tracker.Counter(1, 1)
	var wg sync.WaitGroup
	totals := make([]int64, 4)
	for i := range totals {
		wg.Go(func() {
			for range 1000 {
				c.AddUp(1)
				totals[i] += tracker.SampleUserSpeeds(1)[1][0]
			}
		})
	}
	wg.Wait()
	sum := tracker.SampleUserSpeeds(1)[1][0]
	for _, total := range totals {
		sum += total
	}
	if sum != 4000 {
		t.Fatalf("累计采样 %d 字节，实际写入 4000 字节", sum)
	}
}

func TestTrafficSessionLifetime(t *testing.T) {
	tracker := NewTrafficTracker()
	e := NewPolicyEnforcer(tracker)
	e.UpsertUser(protocol.UserPolicy{UserID: 7, UUID: t.Name(), Enabled: true, MaxConnections: 2})
	open := func() *SessionHandle {
		t.Helper()
		h, err := e.AcquireSession(t.Name(), 8, "", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	a, b := open(), open()
	if _, err := e.AcquireSession(t.Name(), 9, "", false, nil); err != ErrMaxConnectionsExceed || len(tracker.counters) != 1 {
		t.Fatalf("连接被拒绝后计数器异常: %v, %d", err, len(tracker.counters))
	}
	a.RecordUp(5)
	a.Release()
	a.Close()
	if _, proxy, _ := tracker.SnapshotBillingDelta(); proxy != 5 {
		t.Fatalf("上行计费 %d", proxy)
	}
	tracker.SnapshotBillingDelta()
	if a.counter != b.counter || b.counter.sessions.Load() != 1 || len(tracker.counters) != 1 {
		t.Fatal("同入站仍有会话时计数器被回收")
	}
	e.RemoveUser(7)
	b.Release()
	tracker.PendingUserBytes()
	e.ShouldFlushQuotaEarly()
	if b.counter.sessions.Load() != 0 || len(tracker.counters) != 1 {
		t.Fatal("强制断开后预览不应回收计数器")
	}
	tracker.SnapshotBillingDelta()
	if len(tracker.counters) != 0 {
		t.Fatal("空闲计数器未回收")
	}

	// --- 旧会话在最后一次计费后才结束写入，采样还没运行 ---
	a.RecordDown(7)
	if got := tracker.SampleUserSpeeds(1)[7]; got != [2]int64{5, 7} {
		t.Fatalf("恢复采样后流量错误: %v", got)
	}
	d, proxy, _ := tracker.SnapshotBillingDelta()
	if len(d) != 1 || d[0].UserID != 7 || d[0].InboundID != 8 || d[0].DownBytes != 7 || proxy != 7 {
		t.Fatalf("关闭后写入计费错误: %v, %d", d, proxy)
	}
}

func TestTrafficReconnectAfterRetirement(t *testing.T) {
	tracker := NewTrafficTracker()
	old := tracker.CounterFor(1, 7, true)
	old.AddDown(10)
	tracker.CounterFor(0, 9, true).AddDown(100)
	if _, _, chain := tracker.SnapshotBillingDelta(); chain != 110 {
		t.Fatalf("节点链路总量 %d", chain)
	}
	tracker.SnapshotBillingDelta()
	current := tracker.CounterFor(1, 7, true)
	if current == old {
		t.Fatal("未重新分配计数器")
	}
	current.AddUp(4)
	old.AddDown(2)
	old.AddUp(3)
	tracker.Counter(1, 7).AddDown(1)
	d, proxy, chain := tracker.SnapshotBillingDelta()
	if len(d) != 1 || d[0].UpBytes != 7 || d[0].DownBytes != 3 || chain != 9 || proxy != 1 {
		t.Fatalf("重连后计费错误: %v, %d, %d", d, proxy, chain)
	}
	tracker.SnapshotBillingDelta()
	if got := tracker.SampleUserSpeeds(1); len(got) != 1 || got[1] != [2]int64{7, 13} {
		t.Fatalf("重连后速率错误: %v", got)
	}
	if len(tracker.SampleUserSpeeds(1)) != 0 {
		t.Fatal("重复采样")
	}
}

func TestTrafficShrinkAfterPeak(t *testing.T) {
	tracker := NewTrafficTracker()
	for i := uint(1); i <= 2048; i++ {
		tracker.Counter(1, i).AddUp(1)
	}
	tracker.SnapshotBillingDelta()
	active := tracker.Counter(1, 1)
	active.AddDown(4)
	tracker.SnapshotBillingDelta()
	if len(tracker.counters) != 1 || tracker.peak != 1 || len(tracker.unsampled) != 1 || tracker.Counter(1, 1) != active {
		t.Fatal("高峰后未按用户合并尾流或未保留活跃计数器")
	}
	if got := tracker.SampleUserSpeeds(2)[1]; got != [2]int64{1024, 2} || tracker.unsampled != nil {
		t.Fatalf("缩容后采样错误: %v", got)
	}
}

func TestTrafficConcurrentRetirement(t *testing.T) {
	tracker := NewTrafficTracker()
	old := tracker.Counter(1, 7)
	tracker.SnapshotBillingDelta()
	current := tracker.Counter(1, 7)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			c := old
			if i%3 == 1 {
				c = current
			}
			for range 5000 {
				if i%3 == 2 {
					c = tracker.Counter(1, 7)
				}
				c.AddUp(1)
				c.AddDown(2)
			}
		})
	}
	var billed, sampled [2]int64
	var node int64
	drain := func() {
		d, proxy, _ := tracker.SnapshotBillingDelta()
		node += proxy
		for _, delta := range d {
			billed[0] += delta.UpBytes
			billed[1] += delta.DownBytes
		}
		speed := tracker.SampleUserSpeeds(1)[1]
		sampled[0] += speed[0]
		sampled[1] += speed[1]
	}
	for range 1000 {
		drain()
	}
	wg.Wait()
	drain()
	drain()
	if billed != [2]int64{30000, 60000} || sampled != billed || node != 90000 || len(tracker.counters) != 0 {
		t.Fatalf("并发回收后计费 %v，采样 %v，节点 %d，剩余计数器 %d", billed, sampled, node, len(tracker.counters))
	}
}

func BenchmarkSampleUserSpeeds(b *testing.B) {
	tracker := NewTrafficTracker()
	for uid := uint(1); uid <= 10000; uid++ {
		tracker.Counter(uid, 1).AddUp(1)
	}
	active := tracker.Counter(1, 1)
	tracker.SampleUserSpeeds(1)
	b.ReportAllocs()
	for b.Loop() {
		active.AddUp(2)
		tracker.SampleUserSpeeds(2)
	}
}

// --- 模拟短连接高峰结束后，仅有一个活跃入站的长期采样成本 ---
func BenchmarkTrafficCounterCycle(b *testing.B) {
	t := NewTrafficTracker()
	e := NewPolicyEnforcer(t)
	e.UpsertUser(protocol.UserPolicy{UserID: 1, UUID: b.Name(), Enabled: true})
	for i := uint(1); i <= 50000; i++ {
		h, err := e.AcquireSession(b.Name(), i, "", false, nil)
		if err != nil {
			b.Fatal(err)
		}
		h.RecordDown(1)
		h.Release()
	}
	t.SampleUserSpeeds(1)
	t.SnapshotBillingDelta()
	t.SnapshotBillingDelta()
	idle := len(t.counters)
	c := t.Counter(1, 1)
	b.ReportAllocs()
	for b.Loop() {
		c.AddUp(1)
		t.SampleUserSpeeds(1)
	}
	b.ReportMetric(float64(idle), "idle-counters")
}

func BenchmarkSessionByteWrite(b *testing.B) {
	e := NewPolicyEnforcer(NewTrafficTracker())
	e.UpsertUser(protocol.UserPolicy{UserID: 1, UUID: b.Name(), Enabled: true})
	h, err := e.AcquireSession(b.Name(), 1, "", false, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer h.Release()
	b.ReportAllocs()
	for b.Loop() {
		h.RecordUp(1024)
	}
}
