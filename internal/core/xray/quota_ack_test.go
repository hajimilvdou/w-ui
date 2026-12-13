package xray

import (
	"slices"
	"strconv"
	"testing"

	xcore "github.com/xtls/xray-core/core"

	"w-ui/internal/core"
	"w-ui/pkg/protocol"
)

// --- 空实例只用于持有回滚快照，不启动内核和监听器 ---
func offlineQuotaEngine(cfg *protocol.ConfigSyncPayload) *Engine {
	e := NewEngine()
	e.instance = &xcore.Instance{}
	e.lastCfg = cloneProxyConfig(cfg)
	e.enforcer.SyncUsers(cfg.Users, cfg.BlockedUsers)
	return e
}

func TestOfflineQuotaAckConsistency(t *testing.T) {
	for _, tc := range []struct {
		name    string
		blocked []string
		rem     int64
	}{
		{"negative-only", nil, -1},
		{"list-only", []string{"active", "active", ""}, 0},
		{"conflict", []string{"active"}, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &protocol.ConfigSyncPayload{Users: []protocol.UserPolicy{
				{UserID: 1, UUID: "active", Enabled: true, QuotaRule: &protocol.QuotaRule{Multiplier: 2}},
				{UserID: 2, UUID: "disabled"},
			}}
			e := offlineQuotaEngine(cfg)
			var closed int
			h, err := e.enforcer.AcquireSession("active", 1, "", false, func() {
				closed++
				if !e.mu.TryLock() {
					t.Fatal("断开回调仍持有引擎锁")
				}
				e.mu.Unlock()
				if !e.IsUserBlocked("active") || !e.ShouldFlushQuotaEarly() {
					t.Fatal("断开回调看到尚未同步的阻断名单或余额")
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			h.RecordDown(1)
			ack := &protocol.TrafficAckPayload{OK: true, BlockedClients: tc.blocked, QuotaRemaining: map[uint]int64{1: tc.rem}, QuotaBilled: map[uint]int64{1: 200}}
			snap := e.ApplyQuotaAck(ack, false)
			if snap == nil || !slices.Equal(snap.BlockedUsers, []string{"active", "disabled"}) || snap.Users[0].QuotaRemainingBytes != -1 || snap.Users[0].QuotaBilledBytes != 0 || !snap.Users[0].Enabled {
				t.Fatal("离线快照未保留完整阻断状态")
			}
			if h.Err() == nil || closed != 1 || !e.IsUserBlocked("active") || !e.ShouldFlushQuotaEarly() {
				t.Fatal("运行时阻断或最后一笔流量的上报状态不一致")
			}
			restarted := offlineQuotaEngine(snap)
			if _, err := restarted.enforcer.AcquireSession("active", 1, "", false, nil); err != core.ErrUserBlocked {
				t.Fatal("离线恢复后阻断丢失")
			}
			if e.ApplyQuotaAck(ack, false) != nil || closed != 1 {
				t.Fatal("重复回执不应触发重复写盘或重复关闭")
			}
			if retry := e.ApplyQuotaAck(ack, true); retry == nil || !slices.Equal(retry.BlockedUsers, snap.BlockedUsers) {
				t.Fatal("写盘失败后未返回相同状态")
			}

			next := e.ApplyQuotaAck(&protocol.TrafficAckPayload{OK: true, QuotaRemaining: map[uint]int64{1: 10}, QuotaBilled: map[uint]int64{1: 20}}, false)
			if next == nil || !slices.Equal(next.BlockedUsers, []string{"disabled"}) || next.Users[0].QuotaBilledBytes != 20 || e.IsUserBlocked("active") || e.ShouldFlushQuotaEarly() {
				t.Fatal("新回执未恢复余额或误清除长期停用状态")
			}
			if _, err := e.enforcer.AcquireSession("disabled", 1, "", false, nil); err != core.ErrUserBlocked {
				t.Fatal("额度重置误启用已禁用用户")
			}
			if snap.Users[0].QuotaRemainingBytes != -1 {
				t.Fatal("后续回执改写了先前的快照")
			}
		})
	}
}

func TestOfflineQuotaAckNegativeSnapshot(t *testing.T) {
	u := protocol.UserPolicy{UserID: 1, UUID: "active", Enabled: true, QuotaRemainingBytes: -1, QuotaBilledBytes: 25}
	e := offlineQuotaEngine(&protocol.ConfigSyncPayload{Users: []protocol.UserPolicy{u}})
	if _, err := e.enforcer.AcquireSession(u.UUID, 1, "", false, nil); err != core.ErrUserBlocked {
		t.Fatal("旧快照只记录了负余额，恢复后应继续阻断")
	}
	e.lastCfg.BlockedUsers = []string{u.UUID}
	ack := &protocol.TrafficAckPayload{OK: true, BlockedClients: []string{u.UUID}}
	if repaired := e.ApplyQuotaAck(ack, false); repaired == nil || repaired.Users[0].QuotaBilledBytes != 0 || e.ApplyQuotaAck(ack, false) != nil {
		t.Fatal("旧快照的冲突余额应只修正一次")
	}
}

func TestOfflineQuotaAckSteady(t *testing.T) {
	cfg := &protocol.ConfigSyncPayload{
		BlockedUsers: []string{"other", "absent"},
		Users:        []protocol.UserPolicy{{UserID: 1, UUID: "active", Enabled: true, QuotaRemainingBytes: 100}},
	}
	e := offlineQuotaEngine(cfg)
	ack := &protocol.TrafficAckPayload{OK: true, BlockedClients: []string{"absent", "other", "other"}, QuotaRemaining: map[uint]int64{1: 20}}
	if e.ApplyQuotaAck(ack, false) != nil || e.lastCfg.Users[0].QuotaRemainingBytes != 20 {
		t.Fatal("正余额更新应保留在内存，名单顺序或重复项不应触发写盘")
	}
	if forced := e.ApplyQuotaAck(ack, true); forced == nil || forced.Users[0].QuotaRemainingBytes != 20 {
		t.Fatal("重试未带上最新正余额")
	}
	ack.BlockedClients = []string{"absent", "replacement"}
	if next := e.ApplyQuotaAck(ack, false); next == nil || !slices.Equal(next.BlockedUsers, ack.BlockedClients) {
		t.Fatal("相同数量的名单替换未触发写盘")
	}
	if e.IsUserBlocked("other") || !e.IsUserBlocked("replacement") {
		t.Fatal("旧名单残留")
	}
}

func BenchmarkOfflineQuotaAck(b *testing.B) {
	cfg := &protocol.ConfigSyncPayload{}
	ack := &protocol.TrafficAckPayload{OK: true, QuotaRemaining: make(map[uint]int64)}
	for uid := uint(1); uid <= 10000; uid++ {
		u := protocol.UserPolicy{UserID: uid, UUID: strconv.Itoa(int(uid)), Enabled: true}
		cfg.Users = append(cfg.Users, u)
		if uid%2 == 0 {
			ack.BlockedClients = append(ack.BlockedClients, u.UUID)
			ack.QuotaRemaining[uid] = -1
		} else {
			ack.QuotaRemaining[uid] = 100
		}
	}
	e := offlineQuotaEngine(cfg)
	e.ApplyQuotaAck(ack, false)
	b.ReportAllocs()
	for b.Loop() {
		if e.ApplyQuotaAck(ack, false) != nil {
			b.Fatal("重复写盘")
		}
	}
}
