package client

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestX06PerTargetProbeIsolationPartialEditAndCancelReset(t *testing.T) {
	startCounterListener := func() (string, *atomic.Int32, func()) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var count atomic.Int32
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				count.Add(1)
				_ = c.Close()
			}
		}()
		return ln.Addr().String(), &count, func() { _ = ln.Close() }
	}

	addrA, hitsA, closeA := startCounterListener()
	defer closeA()
	addrB, hitsB, closeB := startCounterListener()
	defer closeB()
	addrA2, hitsA2, closeA2 := startCounterListener()
	defer closeA2()

	r, err := NewRunner(RunnerConfig{DataDir: t.TempDir(), MonitorOnly: true})
	if err != nil {
		t.Fatal(err)
	}

	tA := protocol.ProbeTargetSpec{TargetID: 1, Name: "Fast", HostPort: addrA, ProbeType: "tcping", IntervalSec: 1}
	tB := protocol.ProbeTargetSpec{TargetID: 2, Name: "Slow", HostPort: addrB, ProbeType: "tcping", IntervalSec: 60}

	r.applyTargets([]protocol.ProbeTargetSpec{tA, tB})

	waitTargetIdle := func(sched *carrierSchedule) {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			r.mu.RLock()
			busy := sched.inFlight
			r.mu.RUnlock()
			if !busy {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for target schedule idle")
	}

	ctx := context.Background()
	r.refreshCarriers(ctx)
	r.mu.RLock()
	schedA := r.carrierSchedules[tA]
	schedB := r.carrierSchedules[tB]
	r.mu.RUnlock()
	waitTargetIdle(schedA)
	waitTargetIdle(schedB)

	if hitsA.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("expected 1 hit each initially, got A=%d B=%d", hitsA.Load(), hitsB.Load())
	}

	// 1. While Slow target tB is inFlight, Fast target tA can STILL run independently,
	//    and tB is NOT double-scheduled!
	r.mu.Lock()
	schedB.inFlight = true
	schedB.next = time.Time{} // even if due, inFlight must prevent duplicate launch
	schedA.next = time.Time{} // make tA due now
	r.mu.Unlock()

	r.refreshCarriers(ctx)
	waitTargetIdle(schedA)
	if hitsA.Load() != 2 {
		t.Fatalf("X06 failed: fast target was blocked while slow target was inFlight (hitsA=%d)", hitsA.Load())
	}
	if hitsB.Load() != 1 {
		t.Fatalf("X06 failed: inFlight slow target was launched a second time (hitsB=%d)", hitsB.Load())
	}
	r.mu.Lock()
	schedB.inFlight = false
	schedB.next = time.Now().Add(time.Minute)
	r.mu.Unlock()

	// 2. Editing ONLY tA preserves tB's pending sample in lastCarriers AND preserves schedB pointer!
	tAEdited := protocol.ProbeTargetSpec{TargetID: 1, Name: "Fast", HostPort: addrA2, ProbeType: "tcping", IntervalSec: 1}
	if !r.applyTargets([]protocol.ProbeTargetSpec{tAEdited, tB}) {
		t.Fatal("expected applyTargets=true on edited target")
	}
	r.mu.RLock()
	keptSchedB := r.carrierSchedules[tB]
	var hasSampleA, hasSampleB bool
	for _, s := range r.lastCarriers {
		if s.TargetID == tA.TargetID {
			hasSampleA = true
		}
		if s.TargetID == tB.TargetID {
			hasSampleB = true
		}
	}
	r.mu.RUnlock()
	if keptSchedB != schedB {
		t.Fatal("X06 failed: unchanged target schedule pointer was not preserved")
	}
	if !hasSampleB || hasSampleA {
		t.Fatalf("X06 failed: expected unchanged tB sample preserved and edited tA sample cleared, got A=%v B=%v", hasSampleA, hasSampleB)
	}

	// Next refresh probes ONLY the edited tAEdited target, leaving tB untouched.
	r.refreshCarriers(ctx)
	r.mu.RLock()
	schedA2 := r.carrierSchedules[tAEdited]
	r.mu.RUnlock()
	waitTargetIdle(schedA2)
	if hitsA2.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("expected only edited target probed (A2=1, B=1), got A2=%d B=%d", hitsA2.Load(), hitsB.Load())
	}

	// 3. Canceled session context resets schedule.next so a new session immediately re-probes.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	r.mu.Lock()
	schedA2.inFlight = true
	schedA2.next = time.Now().Add(time.Hour)
	r.mu.Unlock()
	r.collectCarrierSample(canceledCtx, tAEdited, schedA2)
	r.mu.RLock()
	nextAfterCancel := schedA2.next
	inFlightAfterCancel := schedA2.inFlight
	r.mu.RUnlock()
	if inFlightAfterCancel || !nextAfterCancel.IsZero() {
		t.Fatalf("X06 failed: canceled probe must clear inFlight and reset next to zero, got inFlight=%v next=%v", inFlightAfterCancel, nextAfterCancel)
	}
}
