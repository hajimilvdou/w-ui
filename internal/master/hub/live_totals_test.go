package hub

import (
	"testing"

	"w-ui/pkg/protocol"
)

func TestLiveUserTotalsAggregation(t *testing.T) {
	h := &Hub{
		liveStates: map[uint]*NodeLiveState{
			1: {
				Online: true,
				UserSpeeds: map[uint]protocol.UserLiveSpeed{
					10: {UserID: 10, UpBps: 100, DownBps: 200, ActiveConns: 2, OnlineIPs: 1},
					20: {UserID: 20, UpBps: 50, DownBps: 80, ActiveConns: 1, OnlineIPs: 1},
				},
			},
			2: {
				Online: true,
				UserSpeeds: map[uint]protocol.UserLiveSpeed{
					10: {UserID: 10, UpBps: 300, DownBps: 400, ActiveConns: 3, OnlineIPs: 2},
				},
			},
			3: {
				Online: false, // Offline node must be ignored.
				UserSpeeds: map[uint]protocol.UserLiveSpeed{
					10: {UserID: 10, UpBps: 9999, DownBps: 9999, ActiveConns: 99, OnlineIPs: 99},
					30: {UserID: 30, UpBps: 1000, DownBps: 1000, ActiveConns: 5, OnlineIPs: 2},
				},
			},
		},
	}

	got := h.LiveUserTotals()
	if len(got) != 2 {
		t.Fatalf("expected 2 online users, got %d (%+v)", len(got), got)
	}
	u10 := got[10]
	if u10.UserID != 10 || u10.UpBps != 400 || u10.DownBps != 600 || u10.ActiveConns != 5 || u10.OnlineIPs != 3 {
		t.Fatalf("unexpected aggregated user 10: %+v", u10)
	}
	u20 := got[20]
	if u20.UserID != 20 || u20.UpBps != 50 || u20.DownBps != 80 || u20.ActiveConns != 1 || u20.OnlineIPs != 1 {
		t.Fatalf("unexpected aggregated user 20: %+v", u20)
	}
	if _, exists := got[30]; exists {
		t.Fatalf("offline-only user 30 must not appear in LiveUserTotals")
	}

	// O01: Single-user LiveUserTotal must match batch LiveUserTotals across multi-node, offline, and unreported users.
	for _, uid := range []uint{10, 20, 30, 999} {
		single := h.LiveUserTotal(uid)
		expected, exists := got[uid]
		if !exists {
			expected = protocol.UserLiveSpeed{UserID: uid}
		}
		if single != expected {
			t.Fatalf("LiveUserTotal(%d) = %+v, want %+v", uid, single, expected)
		}
	}
}
