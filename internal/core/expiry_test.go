package core

import (
	"bytes"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/pkg/protocol"
)

// --- 仅使用虚拟时钟和内存会话。模拟节点离线，期间没有主控推送或流量回执 ---
func TestOfflineSessionExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, p := limitFixture(t, 0, 0, "reject_new")
		p.ExpiresAt = time.Now().UTC().Add(time.Hour)
		e.UpsertUser(p)
		closed := 0
		for range 2 {
			h, err := e.AcquireSession(p.UUID, 1, "", false, func() {
				// 回调允许重入，不能持有策略锁或用户锁。
				e.ActiveSummary()
				closed++
			})
			if err != nil {
				t.Fatal(err)
			}
			defer h.Release()
		}
		time.Sleep(time.Hour - time.Nanosecond)
		synctest.Wait()
		if closed != 0 || e.IsBlockedUUID(p.UUID) {
			t.Fatal("尚未到期就断开了连接")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if n, _, _ := e.ActiveSummary(); n != 0 || closed != 2 || !e.IsBlockedUUID(p.UUID) {
			t.Fatalf("到期后仍有 %d 条会话，断开回调执行 %d 次", n, closed)
		}
		_, finish := e.ApplyQuotaAck(&protocol.TrafficAckPayload{OK: true}, nil)
		finish()
		if _, err := e.AcquireSession(p.UUID, 1, "", false, nil); err != ErrUserBlocked {
			t.Fatal("空额度阻断名单不应重新放行过期用户")
		}
	})
}

func TestOfflineExpiryReschedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, p := limitFixture(t, 0, 0, "reject_new")
		h, err := e.AcquireSession(p.UUID, 1, "", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Release()
		p.ExpiresAt = time.Now().Add(time.Minute)
		e.SyncUsers([]protocol.UserPolicy{p}, nil)
		p.ExpiresAt = p.ExpiresAt.Add(time.Minute)
		e.ApplyInboundUser(p, nil)()
		time.Sleep(time.Minute)
		synctest.Wait()
		if h.Err() != nil {
			t.Fatal("续期后旧到期时刻误断开会话")
		}
		p.ExpiresAt = time.Time{}
		e.UpsertUser(p)
		time.Sleep(time.Hour)
		synctest.Wait()
		if h.Err() != nil || e.IsBlockedUUID(p.UUID) {
			t.Fatal("转为永久后仍被旧到期时间拦截")
		}
		p.ExpiresAt = time.Now()
		e.SyncUsers([]protocol.UserPolicy{p}, nil)
		if h.Err() == nil {
			t.Fatal("同步已到期策略时应立即断开")
		}
		p.ExpiresAt = time.Now().Add(time.Hour)
		e.UpsertUser(p)
		next, err := e.AcquireSession(p.UUID, 1, "", false, nil)
		if err != nil {
			t.Fatalf("有效续期未恢复接入 %v", err)
		}
		next.Release()
		if e.usersByID[p.UserID].expiryTimer != nil {
			t.Fatal("最后一条会话退出后应释放计时器")
		}
	})
}

// --- 全量更新释放外层锁后才能断开旧会话，新账号可能已在此期间接入 ---
func TestOfflineExpiryIdentityChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, p := limitFixture(t, 0, 0, "reject_new")
		p.ExpiresAt = time.Now().Add(time.Hour)
		e.UpsertUser(p)
		open := func() *SessionHandle {
			t.Helper()
			h, err := e.AcquireSession(p.UUID, 1, "", false, nil)
			if err != nil {
				t.Fatal(err)
			}
			return h
		}
		old := open()
		defer old.Release()
		p.UUID += "-new"
		p.ExpiresAt = time.Now().Add(2 * time.Hour)
		disconnect := e.syncUsers([]protocol.UserPolicy{p}, nil, nil)
		current := open()
		defer current.Release()
		disconnect()
		time.Sleep(time.Hour)
		synctest.Wait()
		if old.Err() == nil || current.Err() != nil {
			t.Fatal("旧账号撤权影响了新会话")
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if current.Err() == nil {
			t.Fatal("旧会话退出时取消了新账号的到期检查")
		}
	})
}

func TestOfflineExpiredSnapshot(t *testing.T) {
	e, p := limitFixture(t, 0, 0, "reject_new")
	cfg := protocol.ConfigSyncPayload{Users: []protocol.UserPolicy{p}}
	legacy, err := json.Marshal(cfg.WithQuotaGroups())
	if err != nil || bytes.Contains(legacy, []byte("expires_at")) {
		t.Fatalf("永久用户应省略到期字段 %v", err)
	}
	before := cfg.ProxyConfigHash()
	cfg.Users[0].ExpiresAt = time.Now().UTC().Add(-time.Second)
	if cfg.ProxyConfigHash() == before {
		t.Fatal("仅修改到期时间也应更新配置摘要")
	}
	snapshot, err := json.Marshal(cfg.WithQuotaGroups())
	if err != nil {
		t.Fatal(err)
	}
	var restored protocol.ConfigSyncPayload
	if err := json.Unmarshal(snapshot, &restored); err != nil {
		t.Fatal(err)
	}
	e.SyncUsers(restored.Users, nil)
	if _, err := e.AcquireSession(p.UUID, 1, "", false, nil); err != ErrUserBlocked {
		t.Fatal("重启后快照中的过期用户仍可接入")
	}
}
