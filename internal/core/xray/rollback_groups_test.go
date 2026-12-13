package xray

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"w-ui/pkg/protocol"
)

// --- 只测保存回滚副本和单条名单变化，不构建监听器或运行代理 ---
func BenchmarkOfflineRollbackGroups(b *testing.B) {
	ids := make([]uint, 8192)
	for i := range ids {
		ids[i] = uint(i + 1)
	}
	cfg := &protocol.ConfigSyncPayload{}
	for i := range 128 {
		cfg.Inbounds = append(cfg.Inbounds, protocol.InboundRuntimeSpec{Tag: strconv.Itoa(i), UserIDs: ids})
	}
	e := offlineQuotaEngine(cfg)
	b.Run("full", func(b *testing.B) {
		for b.Loop() {
			if !e.RememberAppliedConfig(cfg) {
				b.Fatal("未保存回滚配置")
			}
		}
	})
	b.Run("delta", func(b *testing.B) {
		for b.Loop() {
			e.UpdateRollbackUsers(func(next *protocol.ConfigSyncPayload) { next.Inbounds[0].UserIDs[0] ^= 1 })
		}
	})
}

func TestOfflineRollbackGroupsIsolation(t *testing.T) {
	ids := []uint{1, 2, 3, 4}
	cfg := &protocol.ConfigSyncPayload{}
	for i, list := range [][]uint{ids, ids[:2], ids, ids[:2], ids[1:3], nil, {}, ids} {
		cfg.Inbounds = append(cfg.Inbounds, protocol.InboundRuntimeSpec{Tag: strconv.Itoa(i), UserIDs: list})
	}
	e := offlineQuotaEngine(cfg)
	if !e.RememberAppliedConfig(cfg) {
		t.Fatal("无法保存回滚配置")
	}
	stored := e.lastCfg.Inbounds
	if &stored[0].UserIDs[0] != &stored[2].UserIDs[0] || &stored[1].UserIDs[0] != &stored[3].UserIDs[0] {
		t.Error("同组入站重复复制了只读名单")
	}
	ids[0] = 9
	if !slices.Equal(stored[0].UserIDs, []uint{1, 2, 3, 4}) || !slices.Equal(stored[1].UserIDs, []uint{1, 2}) ||
		!slices.Equal(stored[4].UserIDs, []uint{2, 3}) || stored[5].UserIDs != nil || stored[6].UserIDs == nil {
		t.Fatal("源配置修改、重叠切片或空名单改变了回滚内容")
	}
	snap := e.UpdateRollbackUsers(func(next *protocol.ConfigSyncPayload) {
		next.Inbounds[0].UserIDs[1] = 8
		next.Inbounds[1].UserIDs = slices.Delete(next.Inbounds[1].UserIDs, 0, 1)
		if next.Inbounds[2].UserIDs[1] != 2 || next.Inbounds[3].UserIDs[0] != 1 {
			t.Error("增量改写了其他入站")
		}
	})
	after := e.lastCfg.Inbounds
	if after[0].UserIDs[1] != 8 || after[2].UserIDs[1] != 2 || !slices.Equal(after[1].UserIDs, []uint{2}) || stored[0].UserIDs[1] != 2 {
		t.Fatal("回滚名单没有正确分离")
	}
	if &after[2].UserIDs[0] != &after[7].UserIDs[0] {
		t.Error("未修改的入站丢失了共享关系")
	}
	snap.Inbounds[2].UserIDs[0] = 7
	if snap.Inbounds[7].UserIDs[0] != 1 || after[2].UserIDs[0] != 1 {
		t.Error("返回的可写快照与其他入站或缓存共享数据")
	}
}

func TestOfflineRollbackGroupsRestart(t *testing.T) {
	cfg := membershipConfig("http", []uint{1, 2})
	for _, tag := range []string{"other", "third", "kept"} {
		spec := cfg.Inbounds[0]
		spec.Tag, spec.InboundID = tag, uint(len(cfg.Inbounds)+1)
		cfg.Inbounds = append(cfg.Inbounds, spec)
	}
	e := offlineQuotaEngine(cfg)
	e.recordInboundsLocked(cfg, nil)
	if hot, err := e.ApplyConfigHot(t.Context(), cfg); err != nil || !hot {
		t.Fatalf("无法更新缓存: %v", err)
	}
	var retained *protocol.ConfigSyncPayload
	e.UpdateRollbackUsers(func(next *protocol.ConfigSyncPayload) {
		retained = next
		for i := range 3 {
			ids := next.Inbounds[i].UserIDs
			if i == 2 {
				next.Inbounds[i].UserIDs = slices.Delete(ids, 0, 1)
			} else {
				next.Inbounds[i].UserIDs = slices.Delete(ids, 1, 2)
			}
		}
	})
	retained.Inbounds[0].UserIDs[0] = 99
	snapshot := e.ApplyQuotaAck(&protocol.TrafficAckPayload{OK: true}, true)
	snapshot.Inbounds[1].UserIDs[0] = 88
	if snapshot.Inbounds[0].UserIDs[0] != 1 {
		t.Fatal("额度快照共用了可写名单")
	}

	// --- 模拟切换失败，只检查回滚参数，不创建实例或监听器 ---
	failure := errors.New("测试切换失败")
	restored := false
	e.instance = nil
	err := e.restartLocked(t.Context(), cfg, e.egress, func(candidate *protocol.ConfigSyncPayload) error {
		if candidate == cfg {
			return failure
		}
		for i, want := range [][]uint{{1}, {1}, {2}, {1, 2}} {
			if !slices.Equal(candidate.Inbounds[i].UserIDs, want) {
				t.Fatalf("入站 %d 恢复了错误的权限", i)
			}
		}
		if &candidate.Inbounds[0].UserIDs[0] != &candidate.Inbounds[1].UserIDs[0] {
			t.Fatal("同组相同的撤权结果未复用")
		}
		restored = true
		return nil
	})
	if !errors.Is(err, failure) || !restored {
		t.Fatalf("未回滚至已生效名单: %v", err)
	}
}
