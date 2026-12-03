package core

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestEnforcerIPWindowAndMaxConns(t *testing.T) {
	tracker := NewTrafficTracker()
	enf := NewPolicyEnforcer(tracker)

	now := time.Date(2026, 11, 26, 6, 0, 0, 0, time.UTC)
	enf.nowFn = func() time.Time { return now }

	enf.SyncUsers([]protocol.UserPolicy{
		{
			UserID:         1,
			Username:       "alice",
			UUID:           "uuid-alice",
			MaxConnections: 3,
			MaxOnlineIPs:   2,
			Enabled:        true,
		},
	}, nil)

	// Device IP #1 opens 2 connections -> OK.
	c1a, c1b := net.Pipe()
	defer c1b.Close()
	m1, err := enf.WrapConn(c1a, "uuid-alice", 10, "1.1.1.1:50001", false)
	if err != nil {
		t.Fatalf("conn 1 failed: %v", err)
	}
	defer m1.Close()

	c2a, c2b := net.Pipe()
	defer c2b.Close()
	m2, err := enf.WrapConn(c2a, "uuid-alice", 10, "1.1.1.1:50002", false)
	if err != nil {
		t.Fatalf("conn 2 on same IP failed: %v", err)
	}
	defer m2.Close()

	// Device IP #2 opens 1 connection -> OK (total 3 conns, 2 IPs).
	c3a, c3b := net.Pipe()
	defer c3b.Close()
	m3, err := enf.WrapConn(c3a, "uuid-alice", 10, "2.2.2.2:50003", false)
	if err != nil {
		t.Fatalf("conn 3 on 2nd IP failed: %v", err)
	}
	defer m3.Close()

	// 4th connection exceeds MaxConnections (3) -> rejected without dropping m1/m2/m3.
	c4a, c4b := net.Pipe()
	defer c4a.Close()
	defer c4b.Close()
	if _, err := enf.WrapConn(c4a, "uuid-alice", 10, "1.1.1.1:50004", false); !errors.Is(err, ErrMaxConnectionsExceed) {
		t.Fatalf("expected ErrMaxConnectionsExceed, got %v", err)
	}

	// Close m3 (IP #2) -> still inside 60s window! So Device IP #3 MUST be rejected.
	_ = m3.Close()
	c5a, c5b := net.Pipe()
	defer c5a.Close()
	defer c5b.Close()
	if _, err := enf.WrapConn(c5a, "uuid-alice", 10, "3.3.3.3:50005", false); !errors.Is(err, ErrMaxOnlineIPsExceed) {
		t.Fatalf("expected ErrMaxOnlineIPsExceed inside 60s window, got %v", err)
	}

	// Advance clock by 61s -> IP #2 expires out of 60s sliding window, while IP #1 stays active!
	// Now Device IP #3 MUST succeed without kicking Device IP #1.
	now = now.Add(61 * time.Second)
	c6a, c6b := net.Pipe()
	defer c6b.Close()
	m6, err := enf.WrapConn(c6a, "uuid-alice", 10, "3.3.3.3:50006", false)
	if err != nil {
		t.Fatalf("expected IP #3 allowed after 60s expiry of IP #2, got: %v", err)
	}
	defer m6.Close()

	totalConns, onlineUsers, _ := enf.ActiveSummary()
	if totalConns != 3 || onlineUsers != 1 {
		t.Fatalf("expected 3 active conns & 1 online user, got conns=%d users=%d", totalConns, onlineUsers)
	}
}

func TestEnforcerBlocklistImmediatelyDisconnectsAndRateLimits(t *testing.T) {
	tracker := NewTrafficTracker()
	enf := NewPolicyEnforcer(tracker)

	// Configure 1600 Kbps = 200 KB/s (burst = 50 KB). Writing 100 KB should take ~250ms smoothly.
	enf.SyncUsers([]protocol.UserPolicy{
		{
			UserID:         2,
			Username:       "bob",
			UUID:           "uuid-bob",
			SpeedLimitKbps: 1600,
			Enabled:        true,
		},
	}, nil)

	serverEnd, clientEnd := net.Pipe()
	mc, err := enf.WrapConn(serverEnd, "uuid-bob", 20, "9.9.9.9:1234", true)
	if err != nil {
		t.Fatalf("WrapConn failed: %v", err)
	}

	// Drain clientEnd in background so net.Pipe writes do not block.
	drained := make(chan int, 1)
	go func() {
		n, _ := io.Copy(io.Discard, clientEnd)
		drained <- int(n)
	}()

	payload := bytes.Repeat([]byte("w"), 100*1024) // 100 KiB
	start := time.Now()
	if _, err := mc.Write(payload); err != nil {
		t.Fatalf("metered write failed: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < 150*time.Millisecond {
		t.Fatalf("expected smooth token-bucket pacing >= 150ms for 100KiB at 200KB/s, got %v", elapsed)
	}

	// Verify atomic billing counters and live speed sampler are strictly decoupled.
	speeds := tracker.SampleUserSpeeds(1.0)
	if speeds[2][1] != 100*1024 {
		t.Fatalf("expected downlink speed sample 102400 B/s, got %v", speeds[2])
	}
	deltas, proxyBytes, chainBytes := tracker.SnapshotBillingDelta()
	if len(deltas) != 1 || deltas[0].DownBytes != 100*1024 || proxyBytes != 0 || chainBytes != 100*1024 {
		t.Fatalf("unexpected billing snapshot: deltas=%+v proxy=%d chain=%d", deltas, proxyBytes, chainBytes)
	}

	// Authoritative blocked_clients fallback MUST immediately close bob's active MeteredConn!
	enf.SetBlockedUUIDs([]string{"uuid-bob"})
	select {
	case n := <-drained:
		if n != 100*1024 {
			t.Fatalf("expected 102400 drained bytes before disconnect, got %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected blocked user connection to be closed immediately")
	}

	// Subsequent connection attempt must be rejected with ErrUserBlocked.
	c2a, c2b := net.Pipe()
	defer c2a.Close()
	defer c2b.Close()
	if _, err := enf.WrapConn(c2a, "uuid-bob", 20, "9.9.9.9:1235", false); !errors.Is(err, ErrUserBlocked) {
		t.Fatalf("expected ErrUserBlocked, got %v", err)
	}
}

func TestOverLimitActionsAndEarlyQuotaThreshold(t *testing.T) {
	tracker := NewTrafficTracker()
	enf := NewPolicyEnforcer(tracker)

	// 1. kick_oldest evicts oldest connection and oldest IP seamlessly without leaking ipLastSeen.
	enf.SyncUsers([]protocol.UserPolicy{
		{
			UserID:              10,
			Username:            "roam",
			UUID:                "uuid-roam",
			MaxConnections:      1,
			MaxOnlineIPs:        1,
			OverLimitAction:     "kick_oldest",
			QuotaRemainingBytes: 1000,
			Enabled:             true,
		},
	}, nil)

	kicked1 := false
	sh1, err := enf.AcquireSession("uuid-roam", 1, "1.1.1.1:1001", false, func() { kicked1 = true })
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	sh2, err := enf.AcquireSession("uuid-roam", 1, "2.2.2.2:1002", false, func() {})
	if err != nil {
		t.Fatalf("acquire 2 under kick_oldest: %v", err)
	}
	if !kicked1 {
		t.Fatal("expected first IP session to be kicked under kick_oldest")
	}
	_, _, perUser := enf.ActiveSummary()
	if perUser[10][0] != 1 || perUser[10][1] != 1 {
		t.Fatalf("expected active_conns=1 online_ips=1 after kick_oldest, got %v", perUser[10])
	}

	// Recording 1200 bytes >= QuotaRemainingBytes(1000) triggers ShouldFlushQuotaEarly.
	if enf.ShouldFlushQuotaEarly() {
		t.Fatal("should not flush early before bytes transferred")
	}
	sh2.RecordDown(1200)
	if !enf.ShouldFlushQuotaEarly() {
		t.Fatal("expected ShouldFlushQuotaEarly=true once unbilled bytes >= threshold")
	}
	sh2.Release()
	_ = sh1

	// UpdateQuotaRemaining(-1) immediately blocks user and disconnects remaining sessions.
	kicked3 := false
	_, err = enf.AcquireSession("uuid-roam", 1, "2.2.2.2:1003", false, func() { kicked3 = true })
	if err != nil {
		t.Fatalf("acquire 3: %v", err)
	}
	enf.UpdateQuotaRemaining(map[uint]int64{10: -1})
	if !kicked3 {
		t.Fatal("expected UpdateQuotaRemaining(-1) to kick active session immediately")
	}
}
