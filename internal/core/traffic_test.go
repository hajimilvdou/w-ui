package core

import (
	"sync"
	"testing"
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
