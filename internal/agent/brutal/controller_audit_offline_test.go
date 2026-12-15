package brutal

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

type fakeRawConn struct {
	fd uintptr
}

func (f fakeRawConn) Control(fn func(uintptr)) error { fn(f.fd); return nil }
func (f fakeRawConn) Read(func(uintptr) bool) error  { return nil }
func (f fakeRawConn) Write(func(uintptr) bool) error { return nil }

func TestAuditF06_F07_ActiveFirstPacketPortsConflictAndBudgetBase(t *testing.T) {
	ctrl := newControllerForTest()

	cfg := protocol.DefaultNodeBrutalConfig()
	cfg.DefaultEngine = protocol.BrutalEngineBrutal
	cfg.RateConfigured = false // Unconfigured shared pool!
	cfg.TotalRateMbps = 0
	ctrl.UpdateConfig(&cfg)

	// Single custom 5 Mbps Brutal port (F07): budget base MUST be 5.0 Mbps (31,250 B/s), NEVER default 200 Mbps!
	ctrl.RegisterPort("custom:c1", "custom", "Custom-5M", 20001, "127.0.0.1:30001", "brutal", "", 5, 0)
	ctrl.RegisterPort("inbound:shared", "inbound", "Shared-Unconf", 20002, "127.0.0.1:30002", "brutal", "", 0, 0)

	// 1. Brutal not loaded -> blocked.
	ports, budget, reason := ctrl.ActiveFirstPacketPorts(false)
	if len(ports) != 0 || budget != 0 || reason == "" {
		t.Fatalf("expected blocked when brutal unloaded, got ports=%v budget=%.1f reason=%q", ports, budget, reason)
	}

	// 2. Brutal loaded, shared pool unconfigured -> ONLY custom 5M port (20001) selected, budgetPoolMbps == 5.0!
	ports, budget, reason = ctrl.ActiveFirstPacketPorts(true)
	if reason != "" {
		t.Fatalf("unexpected blocked reason: %q", reason)
	}
	if len(ports) != 1 || ports[0] != 20001 {
		t.Fatalf("expected only custom 5M port [20001], got %v", ports)
	}
	if budget != 5.0 {
		t.Fatalf("F07: custom 5M port with unconfigured shared pool got budgetPool=%.1f Mbps, want 5.0", budget)
	}
	if fpCfg := defaultFirstPacketConfig(budget, false); fpCfg.BudgetBytesPerSec != 31250 {
		t.Fatalf("F07: 5 Mbps custom port budget = %d B/s, want 31250", fpCfg.BudgetBytesPerSec)
	}

	// 3. F06: Two keys sharing the same real TCP listenPort (443) where one conflicts blocks the whole port 443!
	cfg.RateConfigured = true
	cfg.TotalRateMbps = 50
	ctrl.UpdateConfig(&cfg)
	ctrl.RegisterPort("inbound:s443-a", "inbound", "S443-A", 443, "127.0.0.1:30443", "brutal", "", 0, 0)
	ctrl.RegisterPort("inbound:s443-b", "inbound", "S443-B", 443, "127.0.0.1:30444", "brutal", "", 0, 0)

	ports, budget, _ = ctrl.ActiveFirstPacketPorts(true)
	if len(ports) != 3 || ports[0] != 443 || ports[1] != 20001 || ports[2] != 20002 {
		t.Fatalf("expected [443 20001 20002], got %v", ports)
	}
	// Confirmed shared 50M + independent 5M = 55M budget ceiling!
	if budget != 55.0 {
		t.Fatalf("expected combined confirmed budget 55.0 Mbps, got %.1f", budget)
	}

	// Attach a live fallback connection on key s443-b (same real TCP port 443) -> MUST fire onPortsChanged
	// on 0 -> 1 edge AND exclude real port 443 across ALL keys!
	syncCh := make(chan struct{}, 8)
	ctrl.SetPortsChangedHook(func() { syncCh <- struct{}{} })
	ctrl.mu.Lock()
	ctrl.availCCCache.hasBrutal = false // Force fallback on this new connection
	ctrl.availCCCache.checkedAt = time.Now()
	ctrl.mu.Unlock()

	_, detach1 := ctrl.attachRawConn(fakeRawConn{fd: 11}, &net.TCPAddr{IP: net.ParseIP("198.51.100.5"), Port: 50000}, AttachOptions{
		PortKey: "inbound:s443-b", PortKind: "inbound", PortName: "S443-B", ListenPort: 443, Engine: "brutal",
	})
	select {
	case <-syncCh:
	case <-time.After(time.Second):
		t.Fatal("F06: timed out waiting for onPortsChanged callback on 0->1 conflict edge")
	}
	ports, _, _ = ctrl.ActiveFirstPacketPorts(true)
	for _, p := range ports {
		if p == 443 {
			t.Fatalf("F06: port 443 with live conflict conn on sibling key must be excluded, got %v", ports)
		}
	}

	// Second conflict conn on same port 443 (1 -> 2) must NOT spam callback!
	_, detach2 := ctrl.attachRawConn(fakeRawConn{fd: 12}, &net.TCPAddr{IP: net.ParseIP("198.51.100.6"), Port: 50001}, AttachOptions{
		PortKey: "inbound:s443-b", PortKind: "inbound", PortName: "S443-B", ListenPort: 443, Engine: "brutal",
	})
	time.Sleep(15 * time.Millisecond)
	if len(syncCh) != 0 {
		t.Fatalf("F06: expected coalesced 0->1 edge only, got extra callback on 1->2")
	}

	// Detach first (2 -> 1): no callback yet; detach second (1 -> 0): fires callback AND restores port 443!
	detach1()
	time.Sleep(15 * time.Millisecond)
	if len(syncCh) != 0 {
		t.Fatalf("F06: unexpected callback on 2->1 edge")
	}
	detach2()
	select {
	case <-syncCh:
	case <-time.After(time.Second):
		t.Fatal("F06: timed out waiting for onPortsChanged callback on 1->0 conflict exit edge")
	}
	ports, _, _ = ctrl.ActiveFirstPacketPorts(true)
	if len(ports) != 3 || ports[0] != 443 {
		t.Fatalf("F06: port 443 should be restored after last conflict conn exited, got %v", ports)
	}
}

func TestAuditF06_ModeCLoopbackFailsOpenImmediately(t *testing.T) {
	ctrl := newControllerForTest()
	cfg := protocol.DefaultNodeBrutalConfig()
	cfg.RateConfigured = true
	cfg.TotalRateMbps = 100
	ctrl.UpdateConfig(&cfg)
	ctrl.mu.Lock()
	ctrl.availCCCache.hasBrutal = true
	ctrl.availCCCache.checkedAt = time.Now()
	ctrl.mu.Unlock()

	applyCalled := false
	ctrl.applyParamsFn = func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error) {
		applyCalled = true
		return true, nil
	}
	id, detach := ctrl.attachRawConn(fakeRawConn{fd: 77}, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 41234}, AttachOptions{
		PortKey: "inbound:modec", PortKind: "inbound", PortName: "ModeC-Reality", ListenPort: 39443, Engine: "brutal",
	})
	defer detach()
	if applyCalled {
		t.Fatal("F06: Mode C loopback connection must fail open without applying Brutal parameters")
	}
	ctrl.mu.Lock()
	tc := ctrl.conns[id]
	ctrl.mu.Unlock()
	if tc == nil || !tc.isLoopback || tc.engineAct != "fallback" {
		t.Fatalf("F06: loopback conn should be tracked as fallback, got %+v", tc)
	}
	snap := ctrl.Snapshot()
	if len(snap.Ports) != 1 || snap.Ports[0].LoopbackConns != 1 || snap.Ports[0].BrutalConns != 0 {
		t.Fatalf("unexpected Mode C loopback snapshot: %+v", snap.Ports)
	}
}

func TestAuditF04_ClearingConfirmedRateKeepsOldCeilingAndReleasesOnExit(t *testing.T) {
	for _, strat := range []protocol.BrutalStrategy{protocol.BrutalStrategySmartAuto, protocol.BrutalStrategyGlobalPool} {
		t.Run(string(strat), func(t *testing.T) {
			ctrl := newControllerForTest()
			t0 := time.Now().Add(-5 * time.Second)
			simNow := t0
			ctrl.nowFn = func() time.Time { return simNow }
			ctrl.mu.Lock()
			ctrl.availCCCache.hasBrutal = true
			ctrl.availCCCache.checkedAt = time.Now()
			ctrl.mu.Unlock()

			// Start at confirmed 20 Mbps.
			cfg := protocol.DefaultNodeBrutalConfig()
			cfg.Strategy = strat
			cfg.AutoProtect = new(false)
			cfg.RateConfigured = true
			cfg.TotalRateMbps = 20
			cfg.CwndGain = 20
			ctrl.UpdateConfig(&cfg)

			var writesMbps []int
			ctrl.applyParamsFn = func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error) {
				writesMbps = append(writesMbps, int((rateBps*8+500_000)/1_000_000))
				return true, nil
			}
			id, detach := ctrl.attachRawConn(fakeRawConn{fd: 201}, &net.TCPAddr{IP: net.ParseIP("198.51.100.20"), Port: 51000}, AttachOptions{
				PortKey: "custom:p1", PortKind: "custom", PortName: "P1", ListenPort: 20001, Engine: "brutal",
			})
			writesMbps = nil // Only inspect writes AFTER clearing rate!

			ctrl.mu.Lock()
			tc := ctrl.conns[id]
			tc.createdAt = t0
			tc.hasPrev = true
			tc.prevSampleTime = t0
			tc.lastActiveAt = t0
			tc.prevBytesSent = 100_000
			tc.prevBytesAcked = 100_000
			ctrl.mu.Unlock()

			// Now clear confirmed rate (RateConfigured=false, TotalRateMbps=0)!
			cleared := cfg.Clone()
			cleared.RateConfigured = false
			cleared.TotalRateMbps = 0
			ctrl.UpdateConfig(&cleared)

			// New shared connection MUST fall back (never get 200 Mbps!).
			if eng, _ := resolveEffectiveEngine(true, false, false, 0); eng != "fallback" {
				t.Fatalf("expected fallback for new unconfigured shared conn, got %q", eng)
			}

			var sent, acked uint64 = 100_000, 100_000
			ctrl.readTCPInfoFn = func(fd int) (SocketMetrics, error) {
				sent += 100_000
				acked += 100_000
				return SocketMetrics{
					RTTMs: 5, MinRTTMs: 5, SndMSS: 1448,
					BytesSent: sent, BytesAcked: acked, NotsentBytes: 65536,
				}, nil
			}

			for round := 1; round <= 5; round++ {
				simNow = t0.Add(time.Duration(round) * 250 * time.Millisecond)
				ctrl.step()
			}
			for _, w := range writesMbps {
				if w > 20 {
					t.Fatalf("F04 (%s): existing Brutal conn was bumped above old 20 Mbps ceiling! writes=%v", strat, writesMbps)
				}
			}
			ctrl.mu.Lock()
			gotApplied := int((tc.appliedRateBps*8 + 500_000) / 1_000_000)
			ctrl.mu.Unlock()
			if gotApplied != 20 {
				t.Fatalf("F04 (%s): expected existing conn capped at 20 Mbps, got %d (writes=%v)", strat, gotApplied, writesMbps)
			}

			// After the last old shared Brutal connection exits, the drained ceiling MUST be released back to 0!
			detach()
			ctrl.mu.Lock()
			remLastConfirmed := ctrl.lastConfirmedPoolMbps
			remEff := ctrl.guard.effectivePoolMbps
			ctrl.mu.Unlock()
			if remLastConfirmed != 0 || remEff != 0 {
				t.Fatalf("F04 (%s): old confirmed pool not released after last conn exit: lastConfirmed=%.1f eff=%.1f", strat, remLastConfirmed, remEff)
			}
		})
	}
}

func TestAuditK06_GuardHitVsShrinkAndPoolSnapshot(t *testing.T) {
	now := time.Now()
	st := guardEvalState{effectivePoolMbps: 100, effectiveGain: 20, guardState: "aggressive"}
	for i := 0; i < 3; i++ {
		evaluateGuardAndGain(&st, 100, 20, true, true, 95.0, 35.0, 1.9, now.Add(time.Duration(i)*250*time.Millisecond))
	}
	if st.antiCollapseHitCount == 0 {
		t.Fatalf("expected antiCollapseHitCount > 0, got 0")
	}
	if st.antiCollapseCount != 0 {
		t.Fatalf("expected antiCollapseCount == 0 when effectivePoolMbps did not shrink (pool=%.1f), got %d", st.effectivePoolMbps, st.antiCollapseCount)
	}
}

func TestAuditK10_BatchPortSyncAndNoOpRegister(t *testing.T) {
	ctrl := newControllerForTest()

	calls := 0
	ctrl.SetPortsChangedHook(func() { calls++ })

	ctrl.RegisterPort("custom:p1", "custom", "P1", 20001, "127.0.0.1:8001", "brutal", "", 0, 0)
	ctrl.RegisterPort("custom:p1", "custom", "P1", 20001, "127.0.0.1:8001", "brutal", "", 0, 0)
	if calls != 1 {
		t.Fatalf("expected 1 callback for idempotent RegisterPort, got %d", calls)
	}

	calls = 0
	ctrl.WithDeferredPortsSync(func() {
		for i := 0; i < 50; i++ {
			ctrl.RegisterPort("custom:batch-"+string(rune('a'+i%26))+string(rune('0'+i/26)), "custom", "B", 21000+i, "127.0.0.1:8001", "brutal", "", 0, 0)
		}
	})
	if calls != 1 {
		t.Fatalf("expected 1 coalesced callback for 50 ports, got %d", calls)
	}
}

// TestAuditB04_ConcurrentConfigUpdateDuringStep uses newControllerForTest (F14 deterministic, no background goroutine).
func TestAuditB04_ConcurrentConfigUpdateDuringStep(t *testing.T) {
	runScenario := func(t *testing.T, strategy protocol.BrutalStrategy, autoProtect bool, perClientChange bool, newVal int, when string) {
		t.Helper()
		ctrl := newControllerForTest()

		cfg := protocol.DefaultNodeBrutalConfig()
		cfg.Strategy = strategy
		cfg.AutoProtect = new(autoProtect)
		cfg.RateConfigured = true
		cfg.TotalRateMbps = 100
		if perClientChange {
			cfg.PerClientMaxMbps = 100
		}
		cfg.CwndGain = 20
		ctrl.UpdateConfig(&cfg)

		t0 := time.Now().Add(-5 * time.Second)
		simNow := t0
		ctrl.nowFn = func() time.Time { return simNow }

		tc := &trackedConn{
			id:      1,
			rawConn: fakeRawConn{fd: 101},
			opts: AttachOptions{
				PortKey: "inbound:t", PortKind: "inbound", PortName: "T", ListenPort: 39443,
			},
			createdAt:      t0,
			clientKey:      "198.51.100.10",
			engineAct:      "brutal",
			strategy:       strategy,
			groupID:        computeGroupID(strategy, "198.51.100.10", "inbound:t", false),
			appliedRateBps: mbpsToBytesPerSec(100),
			appliedGain:    20,
			appliedGen:     ctrl.policyGen,
			hasPrev:        true,
			prevSampleTime: t0,
			lastActiveAt:   t0,
			prevBytesSent:  100_000,
			prevBytesAcked: 100_000,
		}
		ctrl.mu.Lock()
		ctrl.conns[1] = tc
		ctrl.mu.Unlock()

		var appliedMbps []int
		var sentBytes uint64 = 100_000
		var ackedBytes uint64 = 100_000
		changed := false

		triggerUpdate := func() {
			if changed {
				return
			}
			changed = true
			next := cfg.Clone()
			if perClientChange {
				next.PerClientMaxMbps = newVal
			} else {
				next.TotalRateMbps = newVal
			}
			ctrl.UpdateConfig(&next)
		}

		ctrl.readTCPInfoFn = func(fd int) (SocketMetrics, error) {
			if when == "during_sample" {
				triggerUpdate()
			}
			sentBytes += 100_000
			ackedBytes += 100_000
			notSent := uint32(0)
			if strategy == protocol.BrutalStrategySmartAuto {
				notSent = 65536
			}
			return SocketMetrics{
				RTTMs:        5,
				MinRTTMs:     5,
				BytesSent:    sentBytes,
				BytesAcked:   ackedBytes,
				SndMSS:       1448,
				NotsentBytes: notSent,
			}, nil
		}
		ctrl.applyParamsFn = func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error) {
			appliedMbps = append(appliedMbps, int((rateBps*8+500_000)/1_000_000))
			if when == "during_apply" {
				triggerUpdate()
			}
			return true, nil
		}

		if when == "before_sample" {
			triggerUpdate()
		} else if when == "during_apply" {
			first := cfg.Clone()
			first.PerClientMaxMbps = 98
			ctrl.UpdateConfig(&first)
		}

		for round := 1; round <= 5; round++ {
			simNow = t0.Add(time.Duration(round) * 250 * time.Millisecond)
			ctrl.step()
		}

		ctrl.mu.Lock()
		gotRate := int((tc.appliedRateBps*8 + 500_000) / 1_000_000)
		gotGen := tc.appliedGen
		wantGen := ctrl.policyGen
		ctrl.mu.Unlock()

		if gotRate != newVal {
			t.Fatalf("%s (%s %d): final applied rate = %d Mbps, want %d (writes=%v, gen=%d/%d)",
				when, strategy, newVal, gotRate, newVal, appliedMbps, gotGen, wantGen)
		}
		if gotGen != wantGen {
			t.Fatalf("%s: appliedGen=%d != policyGen=%d", when, gotGen, wantGen)
		}
	}

	t.Run("smart_auto_100_to_96_before_sample", func(t *testing.T) {
		runScenario(t, protocol.BrutalStrategySmartAuto, true, true, 96, "before_sample")
	})
	t.Run("smart_auto_100_to_96_during_sample", func(t *testing.T) {
		runScenario(t, protocol.BrutalStrategySmartAuto, true, true, 96, "during_sample")
	})
	t.Run("global_pool_100_to_96_before_sample", func(t *testing.T) {
		runScenario(t, protocol.BrutalStrategyGlobalPool, false, false, 96, "before_sample")
	})
	t.Run("global_pool_100_to_96_during_sample", func(t *testing.T) {
		runScenario(t, protocol.BrutalStrategyGlobalPool, false, false, 96, "during_sample")
	})
	t.Run("global_pool_100_to_99_during_sample", func(t *testing.T) {
		runScenario(t, protocol.BrutalStrategyGlobalPool, false, false, 99, "during_sample")
	})
	t.Run("smart_auto_100_to_96_during_apply", func(t *testing.T) {
		runScenario(t, protocol.BrutalStrategySmartAuto, true, true, 96, "during_apply")
	})
}

func TestAuditB05_AndB07_ProtectionPersistenceGuardRetryAndLoopbackExclusion(t *testing.T) {
	ctrl := newControllerForTest()

	cfg := protocol.DefaultNodeBrutalConfig()
	cfg.FirstPacketRedundancy = new(true)
	cfg.RateConfigured = true
	cfg.TotalRateMbps = 100
	cfg.AutoProtect = new(true)
	ctrl.UpdateConfig(&cfg)

	t0 := time.Now().Add(-5 * time.Second)
	simNow := t0
	ctrl.nowFn = func() time.Time { return simNow }

	pub := &trackedConn{
		id: 1, rawConn: fakeRawConn{fd: 101},
		opts:      AttachOptions{PortKey: "inbound:pub", ListenPort: 39443},
		createdAt: t0, clientKey: "198.51.100.1", engineAct: "brutal", strategy: protocol.BrutalStrategySmartAuto,
		groupID: 101, appliedRateBps: mbpsToBytesPerSec(100), appliedGain: 20, appliedGen: ctrl.policyGen,
		hasPrev: true, prevSampleTime: t0, lastActiveAt: t0, prevBytesSent: 1_000_000, prevBytesAcked: 1_000_000,
	}
	loop := &trackedConn{
		id: 2, rawConn: fakeRawConn{fd: 102},
		opts:      AttachOptions{PortKey: "inbound:loop", ListenPort: 39444},
		createdAt: t0, clientKey: "127.0.0.1", engineAct: "brutal", strategy: protocol.BrutalStrategySmartAuto,
		isLoopback: true, groupID: 102, appliedRateBps: mbpsToBytesPerSec(100), appliedGain: 20, appliedGen: ctrl.policyGen,
		hasPrev: true, prevSampleTime: t0, lastActiveAt: t0, prevBytesSent: 500_000, prevBytesAcked: 500_000,
	}
	ctrl.mu.Lock()
	ctrl.conns[1] = pub
	ctrl.conns[2] = loop
	ctrl.mu.Unlock()

	var guardCalls int
	failNextProtGuard := true
	ctrl.SetGuardChangeHook(func() error {
		_, prot := ctrl.GuardBudgetState()
		guardCalls++
		if prot && failNextProtGuard {
			failNextProtGuard = false
			return errors.New("injected bpf write failure on entering protection")
		}
		return nil
	})

	tick := 0
	var pubSent uint64 = 1_000_000
	var pubAcked uint64 = 1_000_000
	var pubRetrans uint32 = 0

	ctrl.readTCPInfoFn = func(fd int) (SocketMetrics, error) {
		if fd == 102 {
			return SocketMetrics{
				RTTMs: 0.1, MinRTTMs: 0.1, SndMSS: 1448,
				BytesSent: loop.prevBytesSent + 15_000_000, BytesAcked: loop.prevBytesAcked + 15_000_000,
				NotsentBytes: 65536,
			}, nil
		}
		switch tick {
		case 1, 2:
			pubSent += 1_350_000
			pubAcked += 937_500
			pubRetrans += 326
			return SocketMetrics{
				RTTMs: 95, MinRTTMs: 50, SndMSS: 1448,
				BytesSent: pubSent, BytesAcked: pubAcked, TotalRetrans: pubRetrans,
				NotsentBytes: 65536,
			}, nil
		default:
			return SocketMetrics{
				RTTMs: 50, MinRTTMs: 50, SndMSS: 1448,
				BytesSent: pubSent, BytesAcked: pubAcked, TotalRetrans: pubRetrans,
			}, nil
		}
	}
	ctrl.applyParamsFn = func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error) {
		if fd == 102 {
			t.Fatal("B07: loopback connection must NOT be scheduled into shared S13 pool")
		}
		return true, nil
	}

	tick = 1
	simNow = t0.Add(250 * time.Millisecond)
	ctrl.step()
	tick = 2
	simNow = t0.Add(500 * time.Millisecond)
	ctrl.step()

	pool, prot := ctrl.GuardBudgetState()
	if !prot || pool >= 100 {
		t.Fatalf("expected protecting state with shrunk pool after 2 bad ticks, got pool=%.1f prot=%v", pool, prot)
	}
	if guardCalls < 1 {
		t.Fatalf("expected guard hook invocation, got %d", guardCalls)
	}
	callsAfterFail := guardCalls

	tick = 3
	simNow = t0.Add(520 * time.Millisecond)
	ctrl.step()
	_, protAfterEmpty := ctrl.GuardBudgetState()
	if !protAfterEmpty {
		t.Fatal("B05: brief empty/sub-50ms tick prematurely exited protection mode!")
	}
	if guardCalls <= callsAfterFail {
		t.Fatalf("B05: failed guard hook was not retried on subsequent tick (calls=%d)", guardCalls)
	}
}

func TestAuditM03_WithForcedFinalSyncSingleCallback(t *testing.T) {
	ctrl := newControllerForTest()

	calls := 0
	ctrl.SetPortsChangedHook(func() { calls++ })

	ctrl.WithForcedFinalSync(func() {
		ctrl.WithDeferredPortsSync(func() {
			for i := 0; i < 100; i++ {
				ctrl.RegisterPort("inbound:m-"+strings.Repeat("x", i%5)+string(rune('a'+i%26))+string(rune('0'+i/26)), "inbound", "P", 30000+i, "127.0.0.1:80", "brutal", "", 0, 0)
			}
		})
		ctrl.WithForcedFinalSync(func() {
			cfg := ctrl.Config()
			cfg.TotalRateMbps = 150
			ctrl.UpdateConfig(&cfg)
		})
	})
	if calls != 1 {
		t.Fatalf("M03: expected exactly 1 coalesced callback for reload + policy update, got %d", calls)
	}

	calls = 0
	ctrl.WithForcedFinalSync(func() {
		cfg := ctrl.Config()
		cfg.TotalRateMbps = 180
		ctrl.UpdateConfig(&cfg)
	})
	if calls != 1 {
		t.Fatalf("M03: expected 1 callback for policy-only change, got %d", calls)
	}
}

func TestAuditB09_F14_StopAndBeginTaskAtomicFence(t *testing.T) {
	mgr := NewManager(t.TempDir())
	var wg sync.WaitGroup
	started := make(chan struct{}, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := mgr.beginTask("brutal", "install", "standard", "race"); err == nil {
				started <- struct{}{}
				time.Sleep(10 * time.Millisecond)
				mgr.finishTask(nil, "ok")
				mgr.taskWG.Done()
			}
		}()
	}
	time.Sleep(2 * time.Millisecond)
	mgr.Stop()
	wg.Wait()
	if err := mgr.beginTask("brutal", "install", "standard", "after-stop"); err == nil {
		mgr.taskWG.Done()
		t.Fatal("beginTask succeeded after Stop()")
	}
	if mgr.StopTimedOut() {
		t.Fatal("Stop() should wait cleanly for accepted tasks without timing out")
	}
}

func TestAuditC05_F10_TaskIDUniquenessAndBrutalInstallScriptOrdering(t *testing.T) {
	mgr := NewManager(t.TempDir())

	if err := mgr.beginTask("brutal", "install", "standard", "t1"); err != nil {
		t.Fatalf("beginTask 1 failed: %v", err)
	}
	id1 := mgr.TaskStatus().TaskID
	mgr.finishTask(nil, "ok")
	mgr.taskWG.Done()

	if err := mgr.beginTask("brutal", "install", "standard", "t2"); err != nil {
		t.Fatalf("beginTask 2 failed: %v", err)
	}
	id2 := mgr.TaskStatus().TaskID
	mgr.finishTask(nil, "ok")
	mgr.taskWG.Done()

	if id1 == id2 {
		t.Fatalf("rapid tasks in same millisecond must have unique TaskIDs, got %q == %q", id1, id2)
	}
	mgr.Stop()
	if err := mgr.beginTask("brutal", "install", "standard", "t3"); err == nil {
		t.Fatal("expected beginTask to fail after Manager.Stop()")
	}

	// F10/R07: Verify buildBrutalInstallScript syntax AND safety invariants:
	// 1. Backup failure must abort (not ignored via `|| true`).
	// 2. Host qdisc & /etc/modules-load.d mutations are DEFERRED out of buildBrutalInstallScript into
	//    buildBrutalPostVerifyScript so busy/v1/failed installs NEVER mutate host qdisc!
	// 3. Direct install fallback records explicit notice marker and rebuilds ALL PREV_DKMS_KERNELS.
	script := buildBrutalInstallScript("/tmp/src", "/tmp/work", "", defaultBrutalHostPaths())
	if !strings.Contains(script, `if ! cp -a "$DEST" "$BACKUP_SRC"; then`) {
		t.Fatal("F10: backup failure must abort same-version DKMS replacement")
	}
	if strings.Contains(script, "sysctl -w net.core.default_qdisc=fq") || strings.Contains(script, "tc qdisc replace") {
		t.Fatal("R07: buildBrutalInstallScript must NOT mutate host qdisc before v2 ABI verification")
	}
	if !strings.Contains(script, "direct_fallback") || !strings.Contains(script, "PREV_DKMS_KERNELS") || !strings.Contains(script, "TARGET_KERNELS") {
		t.Fatal("R07: script must record direct_fallback notice and rebuild/restore ALL PREV_DKMS_KERNELS")
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sh -n failed on buildBrutalInstallScript: %v\n%s", err, string(out))
	}
	postScript := buildBrutalPostVerifyScript(modulesLoadPath, "/etc/modules")
	if !strings.Contains(postScript, "sysctl -w net.core.default_qdisc=fq") {
		t.Fatal("R07: buildBrutalPostVerifyScript must configure fq qdisc after verification")
	}
	postCmd := exec.Command("sh", "-n")
	postCmd.Stdin = strings.NewReader(postScript)
	if out, err := postCmd.CombinedOutput(); err != nil {
		t.Fatalf("sh -n failed on buildBrutalPostVerifyScript: %v\n%s", err, string(out))
	}
}

// --- 只模拟内核已提供 Brutal 的连接，不依赖宿主机配置 ---
func controllerWithBrutal() *Controller {
	c := newControllerForTest()
	c.availCCCache.hasBrutal = true
	c.availCCCache.checkedAt = time.Now()
	return c
}

func TestRound4_R02_PortRateUnifiedAcrossAttachHotUpdateWhitelistAndStatus(t *testing.T) {
	ctrl := controllerWithBrutal()
	cfg := protocol.DefaultNodeBrutalConfig()
	cfg.RateConfigured = true
	cfg.TotalRateMbps = 100
	ctrl.UpdateConfig(&cfg)

	var applied []uint64
	ctrl.applyParamsFn = func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error) {
		applied = append(applied, rateBps)
		return true, nil
	}
	ctrl.readTCPInfoFn = func(fd int) (SocketMetrics, error) {
		return SocketMetrics{RTTMs: 30, MinRTTMs: 30, SndMSS: 1448, BytesSent: 1_000_000, BytesAcked: 1_000_000, NotsentBytes: 65536}, nil
	}

	// Case A: Direct attach & registration with legacy invalid rate=3 -> MUST fail open to fallback (NEVER 100 Mbps, NEVER 3 Mbps!).
	ctrl.RegisterPort("inbound:legacy3", "inbound", "Legacy3", 41003, "127.0.0.1:10003", "brutal", "", 3, 0)
	_, detachA := ctrl.attachRawConn(fakeRawConn{fd: 301}, &net.TCPAddr{IP: net.ParseIP("198.51.100.3"), Port: 50000}, AttachOptions{
		PortKey: "inbound:legacy3", PortKind: "inbound", PortName: "Legacy3",
		ListenPort: 41003, Engine: "brutal", RateMbps: 3,
	})
	defer detachA()
	if len(applied) != 0 {
		t.Fatalf("R02: legacy rate=3 must not write Brutal params (neither 3 nor 100 Mbps), got %v", applied)
	}
	if ports, budget, _ := ctrl.ActiveFirstPacketPorts(true); len(ports) != 0 || budget != 0 {
		t.Fatalf("R02: legacy rate=3 must be excluded from first-packet whitelist/budget, got ports=%v budget=%.1f", ports, budget)
	}
	snap := ctrl.Snapshot()
	if len(snap.Ports) != 1 || snap.Ports[0].EngineActive != "fallback" || !strings.Contains(snap.Ports[0].LastError, "3 Mbps") {
		t.Fatalf("R02: status must report fallback with 3 Mbps warning, got %+v", snap.Ports)
	}

	// Case B: Port starts at valid 5 Mbps, then hot-updated to invalid 3 Mbps -> existing conn degrades to fallback,
	// new conn ALSO gets fallback, and step() writes NEITHER 3 Mbps NOR 100 Mbps!
	ctrl.RegisterPort("inbound:hot5", "inbound", "Hot5", 41005, "127.0.0.1:10005", "brutal", "", 5, 0)
	_, detachB1 := ctrl.attachRawConn(fakeRawConn{fd: 302}, &net.TCPAddr{IP: net.ParseIP("198.51.100.5"), Port: 50000}, AttachOptions{
		PortKey: "inbound:hot5", PortKind: "inbound", PortName: "Hot5",
		ListenPort: 41005, Engine: "brutal", RateMbps: 5,
	})
	defer detachB1()
	if len(applied) != 1 || applied[0] != mbpsToBytesPerSec(5) {
		t.Fatalf("expected initial 5 Mbps write, got %v", applied)
	}
	applied = nil
	ctrl.UpdatePortPolicy("inbound:hot5", "brutal", "", 3, 0)
	ctrl.step()
	_, detachB2 := ctrl.attachRawConn(fakeRawConn{fd: 303}, &net.TCPAddr{IP: net.ParseIP("198.51.100.6"), Port: 50000}, AttachOptions{
		PortKey: "inbound:hot5", PortKind: "inbound", PortName: "Hot5",
		ListenPort: 41005, Engine: "brutal", RateMbps: 3,
	})
	defer detachB2()
	if len(applied) != 0 {
		t.Fatalf("R02: after 5->3 hot-update, neither existing nor new conn may write 3 or 100 Mbps, got %v", applied)
	}
	if ports, _, _ := ctrl.ActiveFirstPacketPorts(true); len(ports) != 0 {
		t.Fatalf("R02: port hot-updated to invalid 3 must be dropped from first-packet whitelist, got %v", ports)
	}
}

func TestRound4_R03_SameGroupRateInheritanceAcrossFourTimelines(t *testing.T) {
	runTimeline := func(t *testing.T, name string, startMbps, nextMbps int, wantFirstNewMaxMbps, wantFinalMbps float64) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			ctrl := controllerWithBrutal()
			t0 := time.Now().Add(-5 * time.Second)
			simNow := t0
			ctrl.nowFn = func() time.Time { return simNow }

			cfg := protocol.DefaultNodeBrutalConfig()
			cfg.RateConfigured = true
			cfg.TotalRateMbps = startMbps
			cfg.AutoProtect = new(false)
			ctrl.UpdateConfig(&cfg)

			var writes []float64
			ctrl.applyParamsFn = func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error) {
				writes = append(writes, (float64(rateBps)*8.0)/1e6)
				return true, nil
			}
			var bytesSent uint64 = 1_000_000
			ctrl.readTCPInfoFn = func(fd int) (SocketMetrics, error) {
				bytesSent += 500_000
				return SocketMetrics{
					RTTMs: 30, MinRTTMs: 30, SndMSS: 1448,
					BytesSent: bytesSent, BytesAcked: bytesSent, NotsentBytes: 65536,
				}, nil
			}

			opts := AttachOptions{PortKey: "inbound:r03", ListenPort: 42001, Engine: "brutal"}
			_, detachOld := ctrl.attachRawConn(fakeRawConn{fd: 401}, &net.TCPAddr{IP: net.ParseIP("198.51.100.10"), Port: 50000}, opts)

			// Change shared pool ceiling BEFORE step() runs!
			cfg2 := cfg
			cfg2.TotalRateMbps = nextMbps
			ctrl.UpdateConfig(&cfg2)

			// Same-client same-group new connection arrives BEFORE step(), then old connection exits!
			_, detachNew := ctrl.attachRawConn(fakeRawConn{fd: 402}, &net.TCPAddr{IP: net.ParseIP("198.51.100.10"), Port: 50000}, opts)
			defer detachNew()
			if len(writes) < 2 {
				t.Fatalf("expected 2 initial attach writes, got %v", writes)
			}
			firstNew := writes[1]
			if firstNew > wantFirstNewMaxMbps+0.1 {
				t.Fatalf("R03: new same-group conn initial write %.1f Mbps exceeded new ceiling %.1f Mbps (writes=%v)", firstNew, wantFirstNewMaxMbps, writes)
			}
			detachOld()

			for i := 1; i <= 5; i++ {
				simNow = t0.Add(time.Duration(i*250) * time.Millisecond)
				ctrl.step()
			}
			last := writes[len(writes)-1]
			if math.Abs(last-wantFinalMbps) > 0.5 {
				t.Fatalf("R03: expected converged write %.1f Mbps after 5 ticks, got %.1f Mbps (writes=%v)", wantFinalMbps, last, writes)
			}
		})
	}

	runTimeline(t, "small_decrease_100_to_96_old_exits", 100, 96, 96, 96)
	runTimeline(t, "small_increase_100_to_104_old_exits", 100, 104, 100, 104)
	runTimeline(t, "new_ceiling_below_inherited_100_to_50", 100, 50, 50, 50)
	runTimeline(t, "large_decrease_100_to_20_old_exits", 100, 20, 20, 20)
}

func TestRound4_R08_R09_R05_DuplicatePortParityMixedStrategyAndExternalSkyline(t *testing.T) {
	// R08: Two registration keys sharing the SAME listenPort 50001 (5 Mbps) must yield IDENTICAL 5 Mbps budget in both functions!
	ctrl := controllerWithBrutal()
	cfg := protocol.DefaultNodeBrutalConfig()
	cfg.RateConfigured = false
	ctrl.UpdateConfig(&cfg)
	ctrl.RegisterPort("inbound:dup-a", "inbound", "A", 50001, "127.0.0.1:1001", "brutal", "", 5, 0)
	ctrl.RegisterPort("custom:dup-b", "custom", "B", 50001, "127.0.0.1:1002", "brutal", "", 5, 0)
	ports, syncBudget, _ := ctrl.ActiveFirstPacketPorts(true)
	guardBudget, _ := ctrl.GuardBudgetState()
	if len(ports) != 1 || ports[0] != 50001 || syncBudget != 5 || guardBudget != 5 {
		t.Fatalf("R08: duplicate listenPort budget mismatch: ports=%v syncBudget=%.1f guardBudget=%.1f", ports, syncBudget, guardBudget)
	}

	// R09 (mixed strategy): 100 Mbps shared pool with BOTH smart_auto AND global_pool active must share 100 Mbps (NOT 200 Mbps)!
	ctrlMix := controllerWithBrutal()
	t0 := time.Now().Add(-5 * time.Second)
	simNow := t0
	ctrlMix.nowFn = func() time.Time { return simNow }
	cfgMix := protocol.DefaultNodeBrutalConfig()
	cfgMix.RateConfigured = true
	cfgMix.TotalRateMbps = 100
	cfgMix.AutoProtect = new(false)
	ctrlMix.UpdateConfig(&cfgMix)

	latestByGroup := make(map[uint64]float64)
	ctrlMix.applyParamsFn = func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error) {
		latestByGroup[groupID] = (float64(rateBps) * 8.0) / 1e6
		return true, nil
	}
	var seq uint64 = 1_000_000
	ctrlMix.readTCPInfoFn = func(fd int) (SocketMetrics, error) {
		seq += 500_000
		return SocketMetrics{RTTMs: 30, MinRTTMs: 30, SndMSS: 1448, BytesSent: seq, BytesAcked: seq, NotsentBytes: 65536}, nil
	}
	_, d1 := ctrlMix.attachRawConn(fakeRawConn{fd: 501}, &net.TCPAddr{IP: net.ParseIP("198.51.100.1"), Port: 50000}, AttachOptions{PortKey: "inbound:sa", ListenPort: 50011, Strategy: "smart_auto"})
	defer d1()
	_, d2 := ctrlMix.attachRawConn(fakeRawConn{fd: 502}, &net.TCPAddr{IP: net.ParseIP("198.51.100.2"), Port: 50000}, AttachOptions{PortKey: "inbound:gp", ListenPort: 50012, Strategy: "global_pool"})
	defer d2()
	simNow = t0.Add(300 * time.Millisecond)
	ctrlMix.step()
	sumMix := 0.0
	for _, r := range latestByGroup {
		sumMix += r
	}
	if sumMix > 115.0 {
		t.Fatalf("R09: mixed smart_auto + global_pool double-booked shared 100 Mbps pool: sum=%.1f groups=%v", sumMix, latestByGroup)
	}

	// R09 (20 groups on 5 Mbps floor overbook telemetry): Snapshot must flag GroupFloorOverbooked=true!
	ctrlFloor := controllerWithBrutal()
	simNow2 := t0
	ctrlFloor.nowFn = func() time.Time { return simNow2 }
	cfgFloor := protocol.DefaultNodeBrutalConfig()
	cfgFloor.RateConfigured = true
	cfgFloor.TotalRateMbps = 5
	cfgFloor.AutoProtect = new(false)
	ctrlFloor.UpdateConfig(&cfgFloor)
	ctrlFloor.applyParamsFn = func(fd int, rateBps uint64, cwndGain uint32, groupID uint64) (bool, error) { return true, nil }
	ctrlFloor.readTCPInfoFn = func(fd int) (SocketMetrics, error) {
		return SocketMetrics{RTTMs: 30, MinRTTMs: 30, SndMSS: 1448, BytesSent: 1_000_000, BytesAcked: 1_000_000, NotsentBytes: 65536}, nil
	}
	for i := 0; i < 20; i++ {
		_, det := ctrlFloor.attachRawConn(fakeRawConn{fd: uintptr(600 + i)}, &net.TCPAddr{IP: net.IPv4(198, 51, 100, byte(10+i)), Port: 50000}, AttachOptions{PortKey: "inbound:f", ListenPort: 50020})
		defer det()
	}
	simNow2 = t0.Add(300 * time.Millisecond)
	ctrlFloor.step()
	snapFloor := ctrlFloor.Snapshot()
	if !snapFloor.GroupFloorOverbooked || snapFloor.GroupFloorSumMbps <= 5.5 {
		t.Fatalf("R09: expected GroupFloorOverbooked=true & GroupFloorSumMbps>5.5 for 20 groups on 5 Mbps, got %+v", snapFloor)
	}

	// R05: External skyline_cc detected on host pauses built-in first-packet without touching external module!
	mgr := &Manager{controller: controllerWithBrutal()}
	k := newFakeKernel()
	be := newFakeBackend(k, 9050)
	mgr.firstPkt = newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
	mgr.detectExternalSkylineFn = func() bool { return true }
	cfgSky := protocol.DefaultNodeBrutalConfig()
	cfgSky.RateConfigured = true
	cfgSky.TotalRateMbps = 100
	cfgSky.FirstPacketRedundancy = new(true)
	mgr.controller.UpdateConfig(&cfgSky)
	mgr.controller.RegisterPort("inbound:sky", "inbound", "Sky", 50030, "127.0.0.1:80", "brutal", "", 0, 0)
	mgr.syncFirstPacket()
	st := mgr.firstPkt.Stats()
	if st.Active || !strings.Contains(st.LastError, "skyline_cc") {
		t.Fatalf("R05: external skyline_cc must pause built-in first-packet with clear message, got %+v", st)
	}
}

func TestRound4_R01_And_R07_HermeticMultiKernelInstallRollbackAndManifestUninstall(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available on PATH")
	}

	// Helper to build a hermetic fake environment (fake usr/src, lib/modules, bin stubs) inside t.TempDir().
	writeStub := func(t *testing.T, dir, name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	toPosix := func(p string) string {
		s := filepath.ToSlash(p)
		if len(s) >= 2 && s[1] == ':' {
			drive := strings.ToLower(string(s[0]))
			return "/" + drive + s[2:]
		}
		return s
	}

	t.Run("R07-dual-kernel-upgrade-and-rollback-preserves-backup", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "bin")
		srcDir := filepath.Join(root, "src")
		workDir := filepath.Join(root, "work")
		usrSrc := filepath.Join(root, "usr_src")
		libMod := filepath.Join(root, "lib_modules")
		bakDir := filepath.Join(root, "backups")
		dkmsDB := filepath.Join(root, "dkms.db")
		for _, d := range []string{binDir, srcDir, workDir, usrSrc, libMod, bakDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// Fake source tree with version 2.0.2
		_ = os.WriteFile(filepath.Join(srcDir, "brutal.h"), []byte("#define BRUTAL_VERSION_MAJOR 2\n#define BRUTAL_VERSION_MINOR 0\n#define BRUTAL_VERSION_PATCH 2\n"), 0o644)
		_ = os.WriteFile(filepath.Join(srcDir, "brutal.c"), []byte("new-src"), 0o644)
		// Existing same-version DKMS source + two registered kernels (6.1.0-a running + 6.1.0-b second kernel)
		prevDest := filepath.Join(usrSrc, "tcp-brutal-2.0.2")
		_ = os.MkdirAll(prevDest, 0o755)
		_ = os.WriteFile(filepath.Join(prevDest, "brutal.c"), []byte("old-src"), 0o644)
		_ = os.WriteFile(dkmsDB, []byte("tcp-brutal/2.0.2, 6.1.0-a, x86_64: installed\ntcp-brutal/2.0.2, 6.1.0-b, x86_64: installed\ntcp-brutal/3.0.0, 6.1.0-a, x86_64: installed\n"), 0o644)

		writeStub(t, binDir, "uname", `if [ "$1" = "-r" ]; then echo "6.1.0-a"; else echo "x86_64"; fi`)
		writeStub(t, binDir, "nproc", `echo 2`)
		writeStub(t, binDir, "make", `if [ "$1" = "clean" ]; then rm -f brutal.ko; else echo "BUILT_KO_V2" > brutal.ko; fi`)
		writeStub(t, binDir, "lsmod", `exit 0`)
		writeStub(t, binDir, "modprobe", `exit 0`)
		writeStub(t, binDir, "depmod", `exit 0`)
		writeStub(t, binDir, "dkms", fmt.Sprintf(`
DB=%s
LIBMOD=%s
cmd="$1"; shift
case "$cmd" in
  status) cat "$DB" 2>/dev/null || true ;;
  remove)
    ver=""
    kv=""
    while [ $# -gt 0 ]; do
      case "$1" in
        -v) ver="$2"; shift 2 ;;
        -k) kv="$2"; shift 2 ;;
        tcp-brutal/*) ver="${1#tcp-brutal/}"; shift ;;
        *) shift ;;
      esac
    done
    if [ -n "$kv" ]; then
      grep -v "tcp-brutal/${ver}, ${kv}," "$DB" > "${DB}.tmp" || true
    else
      grep -v "tcp-brutal/${ver}," "$DB" > "${DB}.tmp" || true
    fi
    mv "${DB}.tmp" "$DB"
    ;;
  add) exit 0 ;;
  build)
    kv=""
    while [ $# -gt 0 ]; do
      case "$1" in -k) kv="$2"; shift 2 ;; *) shift ;; esac
    done
    if [ "$FAIL_BUILD_KERNEL" = "$kv" ]; then exit 1; fi
    if [ "$FAIL_ROLLBACK_KERNEL" = "$kv" ] && [ -f "%s/tcp-brutal-2.0.2/brutal.c" ] && grep -q "old-src" "%s/tcp-brutal-2.0.2/brutal.c"; then exit 1; fi
    exit 0
    ;;
  install)
    kv=""
    ver="2.0.2"
    while [ $# -gt 0 ]; do
      case "$1" in -k) kv="$2"; shift 2 ;; -v) ver="$2"; shift 2 ;; *) shift ;; esac
    done
    mkdir -p "${LIBMOD}/${kv}/extra"
    echo "BUILT_KO_V2" > "${LIBMOD}/${kv}/extra/brutal.ko"
    echo "tcp-brutal/${ver}, ${kv}, x86_64: installed" >> "$DB"
    ;;
esac
`, shellSingleQuote(toPosix(dkmsDB)), shellSingleQuote(toPosix(libMod)), toPosix(usrSrc), toPosix(usrSrc)))

		paths := brutalHostPaths{
			usrSrcDir:         toPosix(usrSrc),
			libModulesDir:     toPosix(libMod),
			brutalctlPath:     toPosix(filepath.Join(root, "brutalctl")),
			modulesLoadPath:   toPosix(filepath.Join(root, "brutal.conf")),
			etcModulesPath:    toPosix(filepath.Join(root, "etc_modules")),
			profileMetaPath:   toPosix(filepath.Join(root, "brutal_profile.json")),
			rollbackBackupDir: toPosix(bakDir),
			memInfoPath:       toPosix(filepath.Join(root, "meminfo")),
		}
		if err := os.WriteFile(filepath.Join(root, "meminfo"), []byte("MemTotal: 2048000 kB\nSwapTotal: 0 kB\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		script := "PATH=" + shellSingleQuote(toPosix(binDir)) + ":$PATH\n" + buildBrutalInstallScript(toPosix(srcDir), toPosix(workDir), "", paths)

		// 1. Success path: BOTH 6.1.0-a and 6.1.0-b MUST be rebuilt and recorded in owned_kernels!
		cmd := exec.Command(shPath, "-s")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("R07 dual-kernel upgrade failed: %v\n%s", err, string(out))
		}
		gotKernels := splitNonEmptyLines(readTextFile(filepath.Join(workDir, "owned_kernels")))
		if len(gotKernels) != 2 || !sliceContains(gotKernels, "6.1.0-a") || !sliceContains(gotKernels, "6.1.0-b") {
			t.Fatalf("R07: dual-kernel upgrade did not rebuild BOTH kernels: %v", gotKernels)
		}
		// Verify third-party 3.0.0 DKMS entry was untouched!
		if !strings.Contains(readTextFile(dkmsDB), "tcp-brutal/3.0.0") {
			t.Fatalf("R07: upgrade removed unrelated tcp-brutal/3.0.0 entry: %s", readTextFile(dkmsDB))
		}

		// 2. Rollback failure on kernel 6.1.0-b MUST preserve backup in rollbackBackupDir and name failed kernel!
		_ = os.WriteFile(filepath.Join(prevDest, "brutal.c"), []byte("old-src"), 0o644)
		cmdFail := exec.Command(shPath, "-s")
		cmdFail.Stdin = strings.NewReader(script)
		cmdFail.Env = append(os.Environ(), "FAIL_BUILD_KERNEL=6.1.0-b", "FAIL_ROLLBACK_KERNEL=6.1.0-b")
		outFail, errFail := cmdFail.CombinedOutput()
		if errFail == nil {
			t.Fatalf("R07: expected upgrade to fail when 6.1.0-b fails build & rollback")
		}
		if !strings.Contains(string(outFail), "6.1.0-b") || !fileExists(filepath.Join(bakDir, "tcp-brutal-2.0.2-rollback-backup", "brutal.c")) {
			t.Fatalf("R07: rollback failure must preserve backup and report failed kernel 6.1.0-b; output:\n%s", string(outFail))
		}
	})

	t.Run("R01-manifest-uninstall-preserves-thirdparty-prefix-and-replaced-module", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "bin")
		usrSrc := filepath.Join(root, "usr_src")
		libMod := filepath.Join(root, "lib_modules")
		dkmsDB := filepath.Join(root, "dkms.db")
		for _, d := range []string{binDir, usrSrc, libMod} {
			_ = os.MkdirAll(d, 0o755)
		}

		ownedSrc := filepath.Join(usrSrc, "tcp-brutal-2.0.2")
		thirdPartyVer := filepath.Join(usrSrc, "tcp-brutal-3.0.0")
		customPrefixDir := filepath.Join(usrSrc, "tcp-brutal-lab")
		for _, d := range []string{ownedSrc, thirdPartyVer, customPrefixDir} {
			_ = os.MkdirAll(d, 0o755)
			_ = os.WriteFile(filepath.Join(d, "keep.txt"), []byte(filepath.Base(d)), 0o644)
		}
		ownedModDir := filepath.Join(libMod, "6.1.0-a", "extra")
		_ = os.MkdirAll(ownedModDir, 0o755)
		ownedModPath := filepath.Join(ownedModDir, "brutal.ko")
		_ = os.WriteFile(ownedModPath, []byte("WUI_OWNED_MODULE_BYTES"), 0o644)
		thirdPartyModDir := filepath.Join(libMod, "6.1.0-other", "extra")
		_ = os.MkdirAll(thirdPartyModDir, 0o755)
		thirdPartyMod := filepath.Join(thirdPartyModDir, "brutal.ko")
		_ = os.WriteFile(thirdPartyMod, []byte("THIRD_PARTY_MODULE"), 0o644)
		_ = os.WriteFile(dkmsDB, []byte("tcp-brutal/2.0.2, 6.1.0-a, x86_64: installed\ntcp-brutal/3.0.0, 6.1.0-a, x86_64: installed\n"), 0o644)

		writeStub(t, binDir, "modprobe", `exit 0`)
		writeStub(t, binDir, "depmod", `exit 0`)
		writeStub(t, binDir, "dkms", fmt.Sprintf(`
DB=%s
MODULE=%s
cmd="$1"; shift
case "$cmd" in
  status) cat "$DB" 2>/dev/null || true ;;
  remove)
    ver=""
    kv=""
    while [ $# -gt 0 ]; do
      case "$1" in -v) ver="$2"; shift 2 ;; -k) kv="$2"; shift 2 ;; *) shift ;; esac
    done
    if [ -n "$kv" ]; then
      grep -v "tcp-brutal/${ver}, ${kv}," "$DB" > "${DB}.tmp" || true
    else
      grep -v "tcp-brutal/${ver}," "$DB" > "${DB}.tmp" || true
    fi
    mv "${DB}.tmp" "$DB"
    echo "RESTORED_ORIGINAL" > "$MODULE"
    ;;
esac
`, shellSingleQuote(toPosix(dkmsDB)), shellSingleQuote(toPosix(ownedModPath))))

		paths := brutalHostPaths{
			usrSrcDir:       toPosix(usrSrc),
			libModulesDir:   toPosix(libMod),
			brutalctlPath:   toPosix(filepath.Join(root, "brutalctl")),
			modulesLoadPath: toPosix(filepath.Join(root, "brutal.conf")),
			etcModulesPath:  toPosix(filepath.Join(root, "etc_modules")),
			profileMetaPath: toPosix(filepath.Join(root, "brutal_profile.json")),
		}
		// --- 使用节点实际写入的清单格式，检查缺字段和被替换的文件 ---
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte("WUI_OWNED_MODULE_BYTES")))
		meta := profileMeta{
			ManagedBy: "w-ui", InstalledVer: "2.0.2", InstallMethod: "dkms",
			OwnedSourceDir: toPosix(ownedSrc), OwnedKernels: []string{"6.1.0-a"},
			OwnedModules: map[string]string{toPosix(ownedModPath): digest},
		}
		uninstall := func() ([]byte, error) {
			data, err := json.MarshalIndent(meta, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(root, "brutal_profile.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(shPath, "-s")
			cmd.Stdin = strings.NewReader("PATH=" + shellSingleQuote(toPosix(binDir)) + ":$PATH\n" + buildBrutalUninstallScript(paths))
			return cmd.CombinedOutput()
		}
		if _, err := uninstall(); err == nil {
			t.Fatal("归属字段缺失时不应执行卸载")
		}
		meta.PreExisting = boolPtr(false)
		meta.OwnedModules[toPosix(ownedModPath)] = strings.Repeat("0", 64)
		if _, err := uninstall(); err == nil {
			t.Fatal("摘要不匹配时不应执行卸载")
		}
		if !fileExists(ownedModPath) || !dirExists(ownedSrc) {
			t.Fatal("R01: replaced module check must not delete files when aborted")
		}

		// 4. Valid owned manifest removes ONLY 2.0.2 while preserving 3.0.0, tcp-brutal-lab, and 6.1.0-other/brutal.ko!
		meta.OwnedModules[toPosix(ownedModPath)] = digest
		if out, err := uninstall(); err != nil {
			t.Fatalf("R01: valid manifest uninstall failed: %v\n%s", err, string(out))
		}
		if dirExists(ownedSrc) || strings.TrimSpace(readTextFile(ownedModPath)) != "RESTORED_ORIGINAL" {
			t.Fatal("R01: 应清理自管源码并保留 DKMS 在同一路径恢复的原模块")
		}
		if !dirExists(thirdPartyVer) || !dirExists(customPrefixDir) || !fileExists(thirdPartyMod) {
			t.Fatal("R01 P0 VIOLATION: third-party version, /usr/src/tcp-brutal-lab, or other-kernel brutal.ko was deleted!")
		}
		dbAfter := readTextFile(dkmsDB)
		if strings.Contains(dbAfter, "tcp-brutal/2.0.2") || !strings.Contains(dbAfter, "tcp-brutal/3.0.0") {
			t.Fatalf("R01: unexpected DKMS state after manifest uninstall: %s", dbAfter)
		}
	})
}

// --- 切换失败本身要触发恢复，不能等带宽变化；关闭后取消待执行的重试 ---
func TestRound4_PortSyncRetryAndDisable(t *testing.T) {
	c := controllerWithBrutal()
	cfg := protocol.DefaultNodeBrutalConfig()
	cfg.FirstPacketRedundancy = new(true)
	c.UpdateConfig(&cfg)
	c.RegisterPort("a", "inbound", "a", 1111, "", "brutal", "", 5, 0)
	fk := newFakeKernel()
	be := newFakeBackend(fk, 9010)
	mgr := &Manager{controller: c, firstPkt: newFirstPacketAcceleratorWithBackend(t.TempDir(), be), detectExternalSkylineFn: func() bool { return false }}
	defer mgr.firstPkt.Close()
	mgr.syncFirstPacket()
	fk.failDelPort[1111] = errors.New("busy")
	c.UnregisterPort("a")
	c.RegisterPort("b", "inbound", "b", 2222, "", "brutal", "", 5, 0)
	mgr.syncFirstPacket()
	mgr.firstPktSyncMu.Lock()
	scheduled := mgr.firstPktRetryTmr != nil
	delete(fk.failDelPort, 1111)
	mgr.firstPktSyncMu.Unlock()
	if !scheduled {
		t.Fatal("未触发端口同步重试")
	}
	deadline := time.Now().Add(5 * time.Second)
	for mgr.firstPkt.NeedsFullResync() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if st := mgr.firstPkt.Stats(); st.Degraded || st.ActivePortCount != 1 || !st.Active {
		t.Fatalf("白名单未恢复 %+v", st)
	}
	c.UnregisterPort("b")
	c.RegisterPort("c", "inbound", "c", 3333, "", "brutal", "", 5, 0)
	fk.failPutPort[3333] = errors.New("full")
	mgr.syncFirstPacket()
	cfg.FirstPacketRedundancy = new(false)
	c.UpdateConfig(&cfg)
	mgr.syncFirstPacket()
	mgr.firstPktSyncMu.Lock()
	defer mgr.firstPktSyncMu.Unlock()
	if mgr.firstPktRetryTmr != nil || mgr.firstPkt.Stats().Active {
		t.Fatal("关闭后仍有重试或挂载")
	}
}

// --- 使用假套接字读取参数写入结果，不创建监听或网络连接 ---
func policyFixture() *Controller {
	c := controllerWithBrutal()
	cfg := protocol.DefaultNodeBrutalConfig()
	cfg.Enabled = true
	cfg.RateConfigured = true
	cfg.TotalRateMbps = 100
	cfg.FirstPacketRedundancy = new(true)
	c.UpdateConfig(&cfg)
	c.readTCPInfoFn = func(int) (SocketMetrics, error) { return SocketMetrics{NotsentBytes: 65536, SndMSS: 1448}, nil }
	c.applyParamsFn = func(int, uint64, uint32, uint64) (bool, error) { return true, nil }
	return c
}

func TestPolicyChangeDuringAttach(t *testing.T) {
	for _, duringWrite := range []bool{false, true} {
		c := policyFixture()
		const key = "custom:live"
		c.RegisterPort(key, "custom", "live", 31001, "", "brutal", "", 100, 0)
		down := func() { c.UpdatePortPolicy(key, "brutal", "", 5, 0) }
		if !duringWrite {
			down()
		}
		var writes []uint64
		c.applyParamsFn = func(_ int, rate uint64, _ uint32, _ uint64) (bool, error) {
			writes = append(writes, rate)
			if duringWrite && len(writes) == 1 {
				down()
			}
			return true, nil
		}
		id, detach := c.attachRawConn(fakeRawConn{fd: 301}, nil, AttachOptions{PortKey: key, ListenPort: 31001, RateMbps: 100})
		for range 4 {
			c.step()
		}
		_, base, _ := c.ActiveFirstPacketPorts(true)
		f := c.conns[id]
		if len(writes) == 0 || writes[len(writes)-1] != mbpsToBytesPerSec(5) || (!duringWrite && writes[0] != mbpsToBytesPerSec(5)) ||
			f.opts.RateMbps != 5 || f.appliedGen != c.policyGen || base != 5 || c.Snapshot().Ports[0].TargetRateMbps != 5 {
			t.Fatalf("接入时降速失败 duringWrite=%t writes=%v budget=%v", duringWrite, writes, base)
		}
		detach()
	}
}

func TestConfigRollbackRestoresConfirmedRateAndGuard(t *testing.T) {
	c := policyFixture()
	cfg := c.Config()
	cfg.TotalRateMbps = 20
	c.UpdateConfig(&cfg)
	_, detach := c.attachRawConn(fakeRawConn{fd: 301}, nil, AttachOptions{PortKey: "shared", ListenPort: 31001})
	defer detach()
	reject := func(next protocol.NodeBrutalConfig) {
		t.Helper()
		denied := errors.New("核心拒绝配置")
		ok, err := c.WithStagedConfig(&next, func() (bool, error) {
			if c.Config().TotalRateMbps != next.TotalRateMbps {
				t.Fatal("候选策略未在启动前应用")
			}
			c.step()
			return false, denied
		})
		if ok || !errors.Is(err, denied) {
			t.Fatal("应报告核心拒绝")
		}
	}
	cleared := cfg.Clone()
	cleared.RateConfigured = false
	cleared.TotalRateMbps = 0
	c.UpdateConfig(&cleared)
	cfg.TotalRateMbps = 100
	reject(cfg)
	for range 4 {
		c.step()
	}
	if c.Config().RateConfigured || c.lastConfirmedPoolMbps != 20 || c.Snapshot().Ports[0].TargetRateMbps != 20 {
		t.Fatal("失败版本覆盖已确认值")
	}
	c.UpdateConfig(&cfg)
	for range 2 {
		evaluateGuardAndGain(&c.guard, 100, 20, true, true, 10, 60, 2.5, time.Now())
	}
	cfg.TotalRateMbps = 50
	reject(cfg)
	c.step()
	if rate, prot := c.GuardBudgetState(); rate != 68 || !prot {
		t.Fatalf("保护状态未恢复 %g %v", rate, prot)
	}
	cfg.TotalRateMbps = 100
	cfg.AutoProtect = new(false)
	c.UpdateConfig(&cfg)
	c.step()
	if rate, prot := c.GuardBudgetState(); rate != 100 || prot {
		t.Fatalf("显式关闭保护失效 %g %v", rate, prot)
	}
}

func TestBudgetNotificationUsesCurrentPolicy(t *testing.T) {
	c := policyFixture()
	c.RegisterPort("s", "custom", "s", 31001, "", "brutal", "", 100, 0)
	be := newFakeBackend(newFakeKernel(), 1201)
	m := &Manager{controller: c, firstPkt: newFirstPacketAcceleratorWithBackend(t.TempDir(), be), detectExternalSkylineFn: func() bool { return false }}
	defer m.firstPkt.Close()
	c.SetPortsChangedHook(m.syncFirstPacket)
	c.SetGuardChangeHook(m.syncFirstPacketBudget)
	m.syncFirstPacket()
	c.mu.Lock()
	fn, pool, prot := c.prepareGuardNotifyLocked()
	c.mu.Unlock()
	if fn == nil {
		t.Fatal("未准备预算通知")
	}
	c.UpdatePortPolicy("s", "brutal", "", 5, 0)
	c.dispatchGuardNotify(fn, pool, prot)
	if got := be.lastConfig.BudgetBytesPerSec; got != 31250 {
		t.Fatalf("旧通知覆盖了新配置 %d", got)
	}
}

func TestFirstPacketSnapshotDuringProbe(t *testing.T) {
	c := policyFixture()
	c.RegisterPort("s", "custom", "s", 31001, "", "brutal", "", 0, 0)
	be := newFakeBackend(newFakeKernel(), 1202)
	m := &Manager{controller: c, firstPkt: newFirstPacketAcceleratorWithBackend(t.TempDir(), be)}
	defer m.firstPkt.Close()

	// --- 探测时暂存另一档共享带宽，待同步写完再由核心拒绝 ---
	next := c.Config()
	next.TotalRateMbps = 5
	staged, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	m.detectExternalSkylineFn = func() bool {
		go func() {
			defer close(done)
			c.WithStagedConfig(&next, func() (bool, error) {
				close(staged)
				<-release
				return false, errors.New("核心拒绝配置")
			})
		}()
		<-staged
		return false
	}
	m.syncFirstPacket()
	close(release)
	<-done
	if got := be.lastConfig.BudgetBytesPerSec; got != 625000 {
		t.Fatalf("完整同步读到了待确认的配置，副本预算 %d，期望 625000", got)
	}
}

func TestFirstPacketCapacityAndOffCost(t *testing.T) {
	c := policyFixture()
	cfg := c.Config()
	cfg.TotalRateMbps = 5
	c.UpdateConfig(&cfg)
	for i := 0; i <= firstPktPortsMapMaxEntries; i++ {
		rate := 0
		if i == firstPktPortsMapMaxEntries {
			rate = 1000
		}
		c.RegisterPort(fmt.Sprintf("p%d", i), "custom", "p", 20000+i, "", "brutal", "", rate, 0)
	}
	ports, budget, _ := c.ActiveFirstPacketPorts(true)
	if len(ports) != firstPktPortsMapMaxEntries || ports[len(ports)-1] != 20000+firstPktPortsMapMaxEntries-1 {
		t.Fatal("超出容量的端口仍在名单中")
	}
	guardBudget, _ := c.GuardBudgetState()
	if budget != 5 || guardBudget != 5 {
		t.Fatalf("超出容量的端口贡献了预算 %g %g", budget, guardBudget)
	}
	cfg.FirstPacketRedundancy = new(false)
	c.UpdateConfig(&cfg)
	c.SetGuardChangeHook(func() error { t.Fatal("关闭时仍发出预算通知"); return nil })
	if n := testing.AllocsPerRun(20, c.step); n != 0 {
		t.Fatalf("关闭双发后每轮空闲调度仍分配 %g 次", n)
	}
}

func TestSharedPolicyLimitsAndStableGain(t *testing.T) {
	c := policyFixture()
	cfg := c.Config()
	cfg.PerClientMaxMbps = 10
	c.UpdateConfig(&cfg)
	add := func(port int, strategy string, gain int) (*trackedConn, func()) {
		id, detach := c.attachRawConn(fakeRawConn{fd: uintptr(port)}, nil, AttachOptions{ClientKey: "same", PortKey: fmt.Sprint(port), ListenPort: port, Strategy: strategy, CwndGain: gain})
		return c.conns[id], detach
	}
	global, stop := add(31001, "global_pool", 0)
	check := func() {
		t.Helper()
		if global.appliedRateBps != mbpsToBytesPerSec(10) {
			t.Fatalf("全局组突破单人上限 %d", global.appliedRateBps)
		}
	}
	check()
	c.step()
	check()
	_, quit := add(31002, "smart_auto", 35)
	c.step()
	check()
	quit()
	c.step()
	check()
	stop()
	smart, quit := add(31003, "smart_auto", 35)
	defer quit()
	_, quit2 := add(31004, "smart_auto", 15)
	defer quit2()
	for range 128 {
		c.step()
		if smart.appliedGain != 15 {
			t.Fatalf("同组增益漂移 %d", smart.appliedGain)
		}
	}
}
