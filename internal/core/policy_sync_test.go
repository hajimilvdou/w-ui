package core

import (
	"maps"
	"testing"

	"w-ui/pkg/protocol"
)

func TestPolicySyncUUIDTransfer(t *testing.T) {
	user := func(id uint, key string) protocol.UserPolicy {
		return protocol.UserPolicy{UserID: id, UUID: key, Enabled: true}
	}
	for _, tc := range []struct {
		name string
		next []protocol.UserPolicy
	}{
		{"swap", []protocol.UserPolicy{user(1, "b"), user(2, "a")}},
		{"reverse", []protocol.UserPolicy{user(2, "a"), user(1, "b")}},
		{"replace", []protocol.UserPolicy{user(3, "a")}},
		{"rotate", []protocol.UserPolicy{user(3, "a"), user(1, "b"), user(2, "c")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := NewTrafficTracker()
			e := NewPolicyEnforcer(tracker)
			stable := user(4, "stable")
			e.SyncUsers([]protocol.UserPolicy{user(1, "a"), user(2, "b"), stable}, nil)
			open := func(key string) *SessionHandle {
				t.Helper()
				h, err := e.AcquireSession(key, 8, "", false, nil)
				if err != nil {
					t.Fatalf("无法建立内存会话 %s: %v", key, err)
				}
				t.Cleanup(h.Release)
				return h
			}
			a, b, kept := open("a"), open("b"), open(stable.UUID)
			a.RecordUp(5)
			next := append(tc.next, stable)
			e.SyncUsers(next, nil)
			if a.Err() == nil || b.Err() == nil || kept.Err() != nil {
				t.Fatal("只应关闭被移除或更换标识的会话")
			}
			// --- 旧连接的尾流仍归原用户，新会话按本轮配置计费 ---
			b.RecordDown(7)
			want := map[uint]int64{1: 5, 2: 7}
			for _, u := range tc.next {
				h := open(u.UUID)
				if h.userID != u.UserID {
					t.Fatalf("用户归属错误: %d, 期望 %d", h.userID, u.UserID)
				}
				h.RecordUp(int64(u.UserID))
				want[u.UserID] += int64(u.UserID)
			}
			if got := tracker.PendingUserBytes(); !maps.Equal(got, want) {
				t.Fatalf("计费 %v, 期望 %v", got, want)
			}
			e.SyncUsers(next, nil)
			if conns, _, _ := e.ActiveSummary(); conns != len(next) || len(e.userIDByUUID) != len(next) {
				t.Fatalf("重复同步后会话数 %d，映射数 %d", conns, len(e.userIDByUUID))
			}
		})
	}
}

func TestPolicySyncIncrementalHandoff(t *testing.T) {
	for _, remove := range []bool{true, false} {
		e := NewPolicyEnforcer(NewTrafficTracker())
		old := protocol.UserPolicy{UserID: 1, UUID: "shared", Enabled: true}
		next := protocol.UserPolicy{UserID: 2, UUID: old.UUID, Enabled: true}
		e.UpsertUser(old)
		e.UpsertUser(next)
		if remove {
			e.RemoveUser(old.UserID)
		} else {
			old.UUID = "changed"
			e.UpsertUser(old)
		}
		h, err := e.AcquireSession(next.UUID, 1, "", false, nil)
		if err != nil {
			t.Fatalf("清理旧用户后新归属丢失 (remove=%v): %v", remove, err)
		}
		h.Release()
		if h.userID != next.UserID {
			t.Fatalf("用户归属错误: %d", h.userID)
		}
	}
}
