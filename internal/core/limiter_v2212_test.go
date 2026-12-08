package core

import (
	"testing"

	"w-ui/pkg/protocol"
)

func TestZ03UpdateQuotaRemainingDynamicBlockUnblockAndResetZero(t *testing.T) {
	tracker := NewTrafficTracker()
	enf := NewPolicyEnforcer(tracker)

	enf.SyncUsers([]protocol.UserPolicy{
		{
			UserID:              10,
			Username:            "alice-z03",
			UUID:                "uuid-z03-alice",
			Enabled:             true,
			QuotaRemainingBytes: 1000,
		},
		{
			UserID:   20,
			Username: "disabled-z03",
			UUID:     "uuid-z03-disabled",
			Enabled:  false,
		},
	}, nil)

	// 1. Active session on enabled user is kicked when TrafficAck reports negative remaining quota.
	kicked := false
	sh, err := enf.AcquireSession("uuid-z03-alice", 1, "198.51.100.10:4001", false, func() { kicked = true })
	if err != nil {
		t.Fatalf("initial AcquireSession failed: %v", err)
	}
	sh.RecordDown(500)
	if enf.ShouldFlushQuotaEarly() {
		t.Fatal("500 bytes < 1000 threshold should not trigger early flush")
	}

	enf.SetBlockedUUIDs([]string{"uuid-z03-alice"})
	enf.UpdateQuotaRemaining(map[uint]int64{10: -1})
	if !kicked {
		t.Fatal("Z03: expected active session kicked on negative quota_remaining")
	}
	sh.Release()

	if _, err := enf.AcquireSession("uuid-z03-alice", 1, "198.51.100.10:4002", false, nil); err != ErrUserBlocked {
		t.Fatalf("Z03: expected ErrUserBlocked while over quota, got %v", err)
	}

	// 2. Subsequent authoritative TrafficAck clears blocklist and resets quota (e.g. switched to unlimited -> omitted from map).
	//    User MUST recover without waiting for a separate ConfigSync/UserDelta, AND stale early-flush threshold MUST clear to 0!
	enf.SetBlockedUUIDs(nil)
	enf.UpdateQuotaRemaining(nil)

	sh2, err := enf.AcquireSession("uuid-z03-alice", 1, "198.51.100.10:4003", false, nil)
	if err != nil {
		t.Fatalf("Z03 failed: enabled user could not recover via authoritative TrafficAck clear: %v", err)
	}
	sh2.RecordDown(2000)
	if enf.ShouldFlushQuotaEarly() {
		t.Fatal("Z03 failed: omitted user in empty QuotaRemaining map kept stale early-flush threshold instead of resetting to 0")
	}
	sh2.Release()

	// 3. Re-applying a positive threshold works again, and removing it via another user's map entry also resets to 0.
	enf.UpdateQuotaRemaining(map[uint]int64{10: 1500})
	if !enf.ShouldFlushQuotaEarly() {
		t.Fatal("expected ShouldFlushQuotaEarly=true when pending(2500) >= threshold(1500)")
	}
	enf.UpdateQuotaRemaining(map[uint]int64{999: 100})
	if enf.ShouldFlushQuotaEarly() {
		t.Fatal("Z03 failed: user omitted from non-empty QuotaRemaining map kept stale early-flush threshold")
	}

	// 4. Formally disabled user MUST NOT be re-enabled by clearing blockedUUIDs and QuotaRemaining!
	if _, err := enf.AcquireSession("uuid-z03-disabled", 1, "198.51.100.20:5001", false, nil); err != ErrUserBlocked {
		t.Fatalf("Z03 failed: formally disabled user must remain blocked even after empty TrafficAck, got %v", err)
	}
}
