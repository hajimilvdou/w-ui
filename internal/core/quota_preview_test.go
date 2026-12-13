package core

import (
	"strconv"
	"sync"
	"testing"

	"w-ui/pkg/protocol"
)

func TestQuotaPreviewTransitions(t *testing.T) {
	tracker := NewTrafficTracker()
	e := NewPolicyEnforcer(tracker)
	u := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true}
	check := func(want int, flush bool) {
		t.Helper()
		if e.metered != want || e.ShouldFlushQuotaEarly() != flush {
			t.Fatalf("预判用户 %d，触发 %v，期望 %d、%v", e.metered, e.ShouldFlushQuotaEarly(), want, flush)
		}
	}
	tracker.Counter(1, 1).AddUp(25)
	tracker.CounterFor(1, 1, true).AddDown(25)
	tracker.CounterFor(1, 2, true).AddDown(50)
	tracker.Counter(1, 3).AddUp(999)
	tracker.CounterFor(0, 3, true).AddDown(999)
	e.UpsertUser(u)
	check(0, false)
	// --- 同入站必须合并后舍入，不同入站各自舍入。两组 50 字节各计 15 ---
	u.QuotaRule = &protocol.QuotaRule{Mode: "both", Multiplier: 0, Inbounds: map[uint]float64{1: 0.29, 2: 0.29}}
	u.QuotaBilledBytes = 31
	e.SyncUsers([]protocol.UserPolicy{u}, nil)
	check(1, false)
	e.UpdateQuotaBalances(nil, map[uint]int64{1: 30})
	check(1, true)
	e.UpdateQuotaBalances(nil, nil)
	check(0, false)
	e.BlockQuotaUser(u.UUID)
	check(1, true)
	e.RemoveUser(u.UserID)
	check(0, false)
	e.UpsertUser(u)
	e.UpsertUser(u)
	check(1, false)
	e.SyncUsers(nil, nil)
	check(0, false)
	if got := tracker.PendingUserBytes(); len(got) != 1 || got[1] != 1099 {
		t.Fatalf("预判改变了待上报流量: %v", got)
	}
	d, proxy, chain := tracker.SnapshotBillingDelta()
	if len(d) != 3 || proxy != 1024 || chain != 1074 {
		t.Fatalf("计费快照错误: %v, %d, %d", d, proxy, chain)
	}
	e.UpsertUser(u)
	e.BlockQuotaUser(u.UUID)
	check(1, false)
}

func TestQuotaPreviewIndependentRetirement(t *testing.T) {
	for _, chain := range []bool{false, true} {
		tracker := NewTrafficTracker()
		old := tracker.CounterFor(1, 3, chain)
		other := tracker.CounterFor(1, 3, !chain)
		old.AddUp(7)
		tracker.SnapshotBillingDelta()
		// 第一轮空闲的另一条链路会被回收，持有的引用仍可写入。
		other.AddDown(10)
		tracker.SnapshotBillingDelta()
		current := tracker.CounterFor(1, 3, chain)
		if old == current || tracker.CounterFor(1, 3, !chain) != other {
			t.Fatal("回收影响了同一入站的另一条链路")
		}
		old.AddUp(2)
		current.AddUp(3)
		other.AddDown(4)
		if pending := tracker.PendingUserBytes(); pending[1] != 9 {
			t.Fatal(pending)
		}
		d, proxy, transit := tracker.SnapshotBillingDelta()
		if chain {
			proxy, transit = transit, proxy
		}
		if len(d) != 1 || d[0].UpBytes != 5 || d[0].DownBytes != 4 || proxy != 5 || transit != 4 {
			t.Fatalf("回收后流量归属错误: %v %d %d", d, proxy, transit)
		}
		if got := tracker.SampleUserSpeeds(1)[1]; got != [2]int64{12, 14} {
			t.Fatalf("回收后采样错误: %v", got)
		}
	}
}

func TestQuotaPreviewConcurrent(t *testing.T) {
	tracker := NewTrafficTracker()
	e := NewPolicyEnforcer(tracker)
	u := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true, QuotaRemainingBytes: 1}
	e.UpsertUser(u)
	var wg sync.WaitGroup
	for _, chain := range []bool{false, true} {
		wg.Go(func() {
			for range 1000 {
				h, err := e.AcquireSession(u.UUID, 1, "", chain, nil)
				if err != nil {
					t.Error(err)
					return
				}
				h.RecordDown(1)
				h.Release()
			}
		})
	}
	wg.Go(func() {
		for range 500 {
			e.UpdateQuotaRemaining(nil)
			e.UpsertUser(u)
			e.ShouldFlushQuotaEarly()
		}
	})
	var billed, proxy, chain int64
	drain := func() {
		d, p, c := tracker.SnapshotBillingDelta()
		for _, row := range d {
			billed += row.DownBytes
		}
		proxy += p
		chain += c
	}
	for range 500 {
		e.ShouldFlushQuotaEarly()
		drain()
	}
	wg.Wait()
	drain()
	if billed != 2000 || proxy != 1000 || chain != 1000 || e.metered != 1 || e.ShouldFlushQuotaEarly() {
		t.Fatalf("并发预判后计费错误: %d %d %d", billed, proxy, chain)
	}
}

// --- 每个用户四个入站，其中一个入站同时有两种链路 ---
func BenchmarkQuotaPreview(b *testing.B) {
	for _, tc := range []struct {
		name  string
		every uint
		rule  *protocol.QuotaRule
	}{
		{"unlimited", 0, nil},
		{"one-percent", 100, nil},
		{"standard", 1, nil},
		{"decimal", 1, &protocol.QuotaRule{Mode: "both", Multiplier: 0.29}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			tracker := NewTrafficTracker()
			e := NewPolicyEnforcer(tracker)
			for uid := uint(1); uid <= 2500; uid++ {
				u := protocol.UserPolicy{UserID: uid, UUID: strconv.Itoa(int(uid)), Enabled: true}
				if tc.every != 0 && uid%tc.every == 0 {
					u.QuotaRemainingBytes = 1 << 20
					u.QuotaRule = tc.rule
				}
				e.UpsertUser(u)
				for in := uint(1); in <= 4; in++ {
					tracker.Counter(uid, in).AddDown(25)
				}
				tracker.CounterFor(uid, 1, true).AddDown(25)
			}
			b.ReportAllocs()
			for b.Loop() {
				if e.ShouldFlushQuotaEarly() {
					b.Fatal("不应达到额度")
				}
			}
		})
	}
}

func BenchmarkQuotaSnapshot(b *testing.B) {
	tracker := NewTrafficTracker()
	counters := make([]*InboundUserCounter, 0, 12500)
	for uid := uint(1); uid <= 10000; uid++ {
		counters = append(counters, tracker.Counter(uid, 1))
		if uid%4 == 0 {
			counters = append(counters, tracker.CounterFor(uid, 1, true))
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, c := range counters {
			c.AddDown(25)
		}
		d, proxy, chain := tracker.SnapshotBillingDelta()
		if len(d) != 10000 || proxy != 250000 || chain != 62500 {
			b.Fatal("快照不完整")
		}
	}
}
