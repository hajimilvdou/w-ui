package core

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/pkg/protocol"
)

// --- 用虚拟时钟耗尽首个令牌桶，等待期间仅操作内存会话 ---
func TestSpeedLimitUpdate(t *testing.T) {
	for _, action := range []string{"unlimited", "faster", "unchanged", "disabled"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, u := limitFixture(t, 1, 1, "reject_new")
				u.SpeedLimitKbps = 1
				e.UpsertUser(u)
				h, err := e.AcquireSession(u.UUID, 1, deviceA, false, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer h.Release()
				done := make(chan error, 2)
				for _, wait := range []func(int) error{h.WaitUp, h.WaitDown} {
					go func() { done <- wait(2 * minBucketBurst) }()
				}
				check := func(count int) {
					t.Helper()
					synctest.Wait()
					if len(done) != count {
						t.Fatalf("已结束等待的方向数 %d，预期 %d", len(done), count)
					}
				}
				check(0)
				var want error
				switch action {
				case "unlimited":
					u.SpeedLimitKbps = 0
					e.UpsertUser(u)
				case "faster":
					// --- 只重新申请尚未完成的块，新桶正好能容纳一个块 ---
					u.SpeedLimitKbps = 1000
					e.SyncUsers([]protocol.UserPolicy{u}, nil)
				case "unchanged":
					e.UpsertUser(u)
					check(0)
					time.Sleep(minBucketBurst * time.Second / 125)
				case "disabled":
					u.Enabled, u.SpeedLimitKbps = false, 0
					disconnect := e.ApplyInboundUser(u, nil)
					synctest.Wait()
					disconnect()
					want = context.Canceled
				}
				check(2)
				for range 2 {
					if err := <-done; !errors.Is(err, want) {
						t.Fatalf("等待结果 %v，预期 %v", err, want)
					}
				}
			})
		})
	}
}
