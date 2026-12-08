package core

import (
	"testing"

	"w-ui/pkg/protocol"
)

func TestA02PolicyEnforcerBlockQuotaUserPreservesEnabledAndUnblocks(t *testing.T) {
	tracker := NewTrafficTracker()
	enforcer := NewPolicyEnforcer(tracker)

	activeUser := protocol.UserPolicy{
		UserID:              1,
		Username:            "alice",
		UUID:                "11111111-1111-4111-8111-111111111111",
		Enabled:             true,
		QuotaRemainingBytes: 1024,
	}
	disabledUser := protocol.UserPolicy{
		UserID:   2,
		Username: "bob",
		UUID:     "22222222-2222-4222-8222-222222222222",
		Enabled:  false,
	}
	enforcer.SyncUsers([]protocol.UserPolicy{activeUser, disabledUser}, []string{disabledUser.UUID})

	kicked := false
	sh, err := enforcer.AcquireSession(activeUser.UUID, 10, "10.0.0.1:1234", false, func() {
		kicked = true
	})
	if err != nil {
		t.Fatalf("expected active user admitted initially, got %v", err)
	}

	// Quota-only block MUST disconnect active session immediately and reject new sessions,
	// while keeping st.policy.Enabled == true so TrafficAck alone can unblock later.
	enforcer.BlockQuotaUser(activeUser.UUID)
	if !kicked {
		t.Fatal("A02 failed: BlockQuotaUser did not kick active session")
	}
	if !enforcer.IsBlockedUUID(activeUser.UUID) {
		t.Fatal("A02 failed: active user UUID not in blockedUUIDs after BlockQuotaUser")
	}
	if _, err := enforcer.AcquireSession(activeUser.UUID, 10, "10.0.0.1:1235", false, nil); err != ErrUserBlocked {
		t.Fatalf("A02 failed: expected ErrUserBlocked while quota-blocked, got %v", err)
	}
	_ = sh

	// Clearing blockedUUIDs (simulating TrafficAck after quota reset) MUST immediately restore activeUser
	// WITHOUT requiring UpsertUser/SyncUsers, while keeping disabledUser blocked!
	enforcer.SetBlockedUUIDs(nil)
	enforcer.UpdateQuotaRemaining(map[uint]int64{activeUser.UserID: 2048})
	sh2, err := enforcer.AcquireSession(activeUser.UUID, 10, "10.0.0.1:1236", false, nil)
	if err != nil {
		t.Fatalf("A02 failed: quota-only blocked user MUST recover via SetBlockedUUIDs(nil), got %v", err)
	}
	sh2.Release()

	if _, err := enforcer.AcquireSession(disabledUser.UUID, 10, "10.0.0.2:1237", false, nil); err != ErrUserBlocked {
		t.Fatalf("disabled user MUST stay rejected even when blockedUUIDs is empty, got %v", err)
	}
}
