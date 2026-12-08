package client

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestW01EmbeddedRunnerRejectsSelfUpdateBeforeDownload(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	payload, _ := json.Marshal(map[string]string{
		"download_url": srv.URL + "/w-ui-agent",
		"sha256":       strings.Repeat("a", 64),
	})

	// 1. Embedded standalone Runner rejects self_update immediately before touching HTTP or disk.
	emb, err := NewRunner(RunnerConfig{
		DataDir:    t.TempDir(),
		NodeID:     1,
		NodeSecret: "pre-provisioned",
		Embedded:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	res := emb.execCommand(context.Background(), protocol.CmdExecPayload{
		CmdID:   "cmd-emb-1",
		Action:  "self_update",
		Payload: payload,
	})
	if res.OK || !strings.Contains(res.Error, "内嵌 Agent 随 Master 一起升级") {
		t.Fatalf("expected embedded self_update rejection, got %+v", res)
	}
	if hits.Load() != 0 {
		t.Fatalf("embedded self_update must NOT hit download server, got %d hits", hits.Load())
	}

	// 2. Non-embedded Runner with pre-provisioned credentials still enters self_update download path.
	ind, err := NewRunner(RunnerConfig{
		DataDir:    t.TempDir(),
		NodeID:     2,
		NodeSecret: "pre-provisioned",
		Embedded:   false,
	})
	if err != nil {
		t.Fatal(err)
	}
	res2 := ind.execCommand(context.Background(), protocol.CmdExecPayload{
		CmdID:   "cmd-ind-1",
		Action:  "self_update",
		Payload: payload,
	})
	if res2.OK {
		t.Fatalf("expected HTTP 500 failure on mock download, got OK")
	}
	if hits.Load() != 1 {
		t.Fatalf("independent agent should reach download server once, got %d hits", hits.Load())
	}
}

func TestW08CarrierProbePerTargetIntervalAndRevisionDrop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Create two local TCP listeners counting probes for fast (1s) vs slow (60s) targets.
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

	fastAddr, fastHits, closeFast := startCounterListener()
	defer closeFast()
	slowAddr, slowHits, closeSlow := startCounterListener()
	defer closeSlow()

	r, err := NewRunner(RunnerConfig{DataDir: t.TempDir(), MonitorOnly: true})
	if err != nil {
		t.Fatal(err)
	}

	waitProbeIdle := func(targets ...*carrierSchedule) {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			busy := false
			r.mu.RLock()
			for _, sched := range r.carrierSchedules {
				if sched.inFlight {
					busy = true
					break
				}
			}
			for _, sched := range targets {
				if sched != nil && sched.inFlight {
					busy = true
					break
				}
			}
			r.mu.RUnlock()
			if !busy {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for carrier probe goroutine to finish")
	}

	tFast := protocol.ProbeTargetSpec{TargetID: 1, Name: "Fast", HostPort: fastAddr, ProbeType: "tcping", IntervalSec: 1}
	tSlow := protocol.ProbeTargetSpec{TargetID: 2, Name: "Slow", HostPort: slowAddr, ProbeType: "tcping", IntervalSec: 60}

	if !r.applyTargets([]protocol.ProbeTargetSpec{tFast, tSlow}) {
		t.Fatal("expected initial applyTargets=true")
	}

	// 1. Initial probe runs both targets.
	r.refreshCarriers(ctx)
	waitProbeIdle()
	if fastHits.Load() != 1 || slowHits.Load() != 1 {
		t.Fatalf("expected 1 hit each initially, got fast=%d slow=%d", fastHits.Load(), slowHits.Load())
	}

	// 2. Immediate call does not re-probe either target.
	r.refreshCarriers(ctx)
	waitProbeIdle()
	if fastHits.Load() != 1 || slowHits.Load() != 1 {
		t.Fatalf("expected no immediate re-probe, got fast=%d slow=%d", fastHits.Load(), slowHits.Load())
	}

	// 3. After fast target's 1s interval elapses, ONLY fast target is probed; slow stays at 1!
	time.Sleep(1100 * time.Millisecond)
	r.refreshCarriers(ctx)
	waitProbeIdle()
	if fastHits.Load() != 2 || slowHits.Load() != 1 {
		t.Fatalf("expected fast=2 slow=1 after 1.1s, got fast=%d slow=%d", fastHits.Load(), slowHits.Load())
	}
	r.mu.RLock()
	carrierCount := len(r.lastCarriers)
	r.mu.RUnlock()
	if carrierCount != 2 {
		t.Fatalf("expected latest samples for both targets retained (len=2), got %d", carrierCount)
	}

	// 4. Changing targets while a probe is in-flight must discard stale schedule results.
	r.mu.Lock()
	fastSched := r.carrierSchedules[tFast]
	fastSched.next = time.Time{} // make tFast due immediately
	r.mu.Unlock()
	r.refreshCarriers(ctx)
	// Immediately switch target list to empty (probe disabled) -> drops schedule & clears lastCarriers.
	r.applyTargets(nil)
	waitProbeIdle(fastSched)

	r.mu.RLock()
	afterClear := len(r.lastCarriers)
	r.mu.RUnlock()
	if afterClear != 0 {
		t.Fatalf("stale in-flight probe must not repopulate lastCarriers after target removal, got %d", afterClear)
	}

	// 5. With probe disabled (empty targets), refreshCarriers does nothing.
	prevFast := fastHits.Load()
	r.refreshCarriers(ctx)
	waitProbeIdle()
	if fastHits.Load() != prevFast {
		t.Fatalf("disabled probe should not schedule further probes")
	}
}
