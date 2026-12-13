package core

import (
	"sync"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

// --- 仅用内存句柄和文档示例地址，不建立网络连接 ---
const (
	deviceA = "2001:db8::a"
	deviceB = "2001:db8::b"
	deviceC = "2001:db8::c"
)

func limitFixture(tb testing.TB, conns, ips int, action string) (*PolicyEnforcer, protocol.UserPolicy) {
	e := NewPolicyEnforcer(NewTrafficTracker())
	p := protocol.UserPolicy{UserID: 1, UUID: tb.Name(), Enabled: true, MaxConnections: conns, MaxOnlineIPs: ips, OverLimitAction: action}
	e.UpsertUser(p)
	return e, p
}

func TestConnectionLimitCombined(t *testing.T) {
	e, p := limitFixture(t, 3, 2, "kick_oldest")
	now := time.Unix(0, 0)
	e.nowFn = func() time.Time { return now }
	kicked := 0
	open := func(ip string) *SessionHandle {
		t.Helper()
		now = now.Add(time.Second)
		h, err := e.AcquireSession(p.UUID, 1, ip, false, func() { kicked++ })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Release)
		return h
	}
	// --- A 最早连入但最近又开了连接。移除 B 后已经有足够的连接和设备名额 ---
	a1, b, a2, c := open(deviceA), open(deviceB), open(deviceA), open(deviceC)
	if b.Err() == nil || a1.Err() != nil || a2.Err() != nil || c.Err() != nil || kicked != 1 {
		t.Fatalf("只应关闭 B 的会话，实际关闭 %d 条", kicked)
	}
	if _, _, perUser := e.ActiveSummary(); perUser[1] != [2]int{3, 2} {
		t.Fatalf("替换后统计错误: %v", perUser)
	}
	b.Release()
	a1.Release()
	a2.Release()
	now = now.Add(IPWindowDuration)
	if _, _, perUser := e.ActiveSummary(); perUser[1] != [2]int{1, 1} {
		t.Fatalf("窗口到期后统计错误: %v", perUser)
	}
}

func TestConnectionLimitTightening(t *testing.T) {
	for _, tc := range []struct {
		name       string
		conns, ips int
		incoming   string
		keep       int
	}{
		{"connections", 2, 0, deviceC, 1},
		{"known-device", 0, 1, deviceC, 1},
		{"both", 1, 1, deviceA, 0},
		{"new-device", 0, 1, "2001:db8::d", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, p := limitFixture(t, 0, 0, "kick_oldest")
			var existing []*SessionHandle
			for _, ip := range []string{deviceA, deviceB, deviceC} {
				h, err := e.AcquireSession(p.UUID, 1, ip, false, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(h.Release)
				existing = append(existing, h)
			}
			p.MaxConnections, p.MaxOnlineIPs = tc.conns, tc.ips
			e.UpsertUser(p)
			h, err := e.AcquireSession(p.UUID, 1, tc.incoming, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Release()
			for i, old := range existing {
				if (old.Err() == nil) != (i >= len(existing)-tc.keep) {
					t.Errorf("第 %d 条旧会话保留状态错误", i+1)
				}
			}
			if total, _, perUser := e.ActiveSummary(); total != tc.keep+1 || (tc.ips > 0 && perUser[1][1] != tc.ips) {
				t.Fatalf("收紧后统计错误: %v", perUser)
			}
		})
	}
}

func TestConnectionLimitWindowBoundary(t *testing.T) {
	e, p := limitFixture(t, 0, 1, "reject_new")
	now := time.Unix(0, 0)
	e.nowFn = func() time.Time { return now }
	h, err := e.AcquireSession(p.UUID, 1, deviceA, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.Release()
	now = now.Add(IPWindowDuration - time.Nanosecond)
	if _, err := e.AcquireSession(p.UUID, 1, deviceB, false, nil); err != ErrMaxOnlineIPsExceed {
		t.Fatalf("窗口到期前应拒绝: %v", err)
	}
	now = now.Add(time.Nanosecond)
	next, err := e.AcquireSession(p.UUID, 1, deviceB, false, nil)
	if err != nil {
		t.Fatalf("窗口已到期: %v", err)
	}
	next.Release()
}

func TestConnectionLimitDeviceForms(t *testing.T) {
	e, p := limitFixture(t, 0, 1, "reject_new")
	for _, addr := range []string{deviceA, "[" + deviceA + "]", "[2001:db8:0:0::a]:80"} {
		h, err := e.AcquireSession(p.UUID, 1, addr, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Release)
	}
	if _, _, perUser := e.ActiveSummary(); perUser[1] != [2]int{3, 1} {
		t.Fatalf("同一地址重复统计: %v", perUser)
	}
	p.OverLimitAction = "warn_only"
	p.MaxConnections = 1
	e.UpsertUser(p)
	h, err := e.AcquireSession(p.UUID, 1, deviceB, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	if _, _, perUser := e.ActiveSummary(); perUser[1] != [2]int{4, 2} {
		t.Fatalf("仅告警模式不应断开已有连接: %v", perUser)
	}
}

func TestConnectionLimitReentrantClose(t *testing.T) {
	e, p := limitFixture(t, 2, 1, "kick_oldest")
	// --- 第一条会话的断开回调立即重连 A，第二条旧会话的迟到释放不能影响新一代 ---
	var replacement *SessionHandle
	first, err := e.AcquireSession(p.UUID, 1, deviceA, false, func() {
		var err error
		replacement, err = e.AcquireSession(p.UUID, 1, deviceA, false, nil)
		if err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.AcquireSession(p.UUID, 1, deviceA, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.AcquireSession(p.UUID, 1, deviceB, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Err() == nil || second.Err() == nil || b.Err() == nil || replacement == nil {
		t.Fatal("重入时旧会话未正常关闭")
	}
	defer replacement.Release()
	second.Release()
	if st := replacement.state; len(st.devices) != 1 || st.devices[deviceA].active != 1 || st.connections != 1 {
		t.Fatalf("新会话引用计数错误: %v", st.devices)
	}
}

func TestConnectionLimitConcurrent(t *testing.T) {
	e, p := limitFixture(t, 7, 2, "kick_oldest")
	devices := []string{deviceA, deviceB, deviceC}
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 250 {
				h, err := e.AcquireSession(p.UUID, 1, devices[(worker+i)%len(devices)], false, nil)
				if err != nil {
					t.Error(err)
					return
				}
				h.RecordDown(1)
				if i%2 == 0 {
					h.Release()
					h.Close()
				}
				if i%10 == 0 {
					n, _, counts := e.ActiveSummary()
					if n > p.MaxConnections || counts[1][1] > p.MaxOnlineIPs {
						t.Errorf("并发超限: %v", counts)
						return
					}
				}
			}
		})
	}
	wg.Wait()
	st := e.usersByID[p.UserID]
	counts := make(map[string]int)
	var tail *SessionHandle
	n := 0
	for h := st.first; h != nil; h = h.next {
		n++
		if h.prev != tail || h.Err() != nil || n > p.MaxConnections {
			t.Fatal("会话顺序或关闭状态异常")
		}
		counts[h.clientIP]++
		tail = h
	}
	if n != st.connections || tail != st.last {
		t.Fatal("会话首尾与实际计数不符")
	}
	for ip, device := range st.devices {
		if counts[ip] != device.active {
			t.Fatalf("设备连接数错误: %v, %v", counts, st.devices)
		}
		delete(counts, ip)
	}
	if len(counts) > 0 {
		t.Fatal("存在未登记设备的会话")
	}
	e.RemoveUser(p.UserID)
	if st.first != nil || st.last != nil || st.connections != 0 {
		t.Fatal("移除用户后仍有会话")
	}
	if _, proxy, _ := e.tracker.SnapshotBillingDelta(); proxy != 2000 {
		t.Fatalf("流量计数错误: %d", proxy)
	}
}

func BenchmarkConnectionLimit(b *testing.B) {
	for _, tc := range []struct {
		name  string
		limit int
	}{{"release", 0}, {"replace-4096", 4096}} {
		b.Run(tc.name, func(b *testing.B) {
			e, p := limitFixture(b, tc.limit, 0, "kick_oldest")
			for range tc.limit {
				if _, err := e.AcquireSession(p.UUID, 1, deviceA, false, nil); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				h, err := e.AcquireSession(p.UUID, 1, deviceA, false, nil)
				if err != nil {
					b.Fatal(err)
				}
				if tc.limit == 0 {
					h.Release()
				}
			}
		})
	}
}
