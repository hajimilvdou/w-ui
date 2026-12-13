package xray

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"w-ui/pkg/protocol"
)

// --- 仅编译配置或挂接内存处理器，无需打开监听端口 ---
func membershipConfig(kind string, ids []uint) *protocol.ConfigSyncPayload {
	return &protocol.ConfigSyncPayload{
		Users: []protocol.UserPolicy{
			{UserID: 1, UUID: "first", Enabled: true},
			{UserID: 2, UUID: "second", Enabled: true},
			{UserID: 3, UUID: "disabled"},
			{UserID: 4, Enabled: true},
		},
		Inbounds: []protocol.InboundRuntimeSpec{{
			InboundID: 1, Tag: "entry", Protocol: kind, ListenPort: 15001,
			EntryIPMode: protocol.IPModeV4Only, UserIDs: ids,
		}},
	}
}

func TestOfflineInboundMembershipHot(t *testing.T) {
	for _, tc := range []struct {
		kind          string
		before, after []uint
		hot           bool
		calls         []string
	}{
		{"trojan", []uint{1, 2}, []uint{1, 1}, true, []string{"-entry"}},
		{"trojan", []uint{}, []uint{1, 1}, true, []string{"+entry"}},
		{"http", []uint{1, 2}, []uint{1, 1}, false, nil},
		{"socks5", []uint{1}, []uint{1, 1}, true, nil},
		{"anytls", []uint{1}, []uint{1, 1}, true, nil},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			cfg := membershipConfig(tc.kind, tc.before)
			e := offlineQuotaEngine(cfg)
			e.recordInboundsLocked(cfg, nil)
			m := new(offlineCompanionManager)
			if err := e.instance.AddFeature(m); err != nil {
				t.Fatal(err)
			}
			next := membershipConfig(tc.kind, tc.after)
			hot, err := e.ApplyConfigHot(t.Context(), next)
			if err != nil || hot != tc.hot || !slices.Equal(m.calls, tc.calls) {
				t.Fatalf("热更新 %t，变更 %v，错误 %v", hot, m.calls, err)
			}
			if !hot {
				if len(e.appliedInboundUsers["entry"]) != 2 || !slices.Equal(e.lastCfg.Inbounds[0].UserIDs, tc.before) {
					t.Fatal("等待完整加载时提前覆盖了原名单")
				}
				return
			}
			if !maps.Equal(e.appliedInboundUsers["entry"], map[string]struct{}{"first": {}}) {
				t.Fatal("未按唯一账号同步")
			}
			m.calls = nil
			if hot, err := e.ApplyConfigHot(t.Context(), next); err != nil || !hot || len(m.calls) != 0 {
				t.Fatalf("重复同步仍然触发了变更 %v: %v", m.calls, err)
			}
		})
	}
}

func TestOfflineInboundMembershipAnyTLSRollback(t *testing.T) {
	cfg := membershipConfig("anytls", []uint{1, 2})
	e := offlineQuotaEngine(cfg)
	e.recordInboundsLocked(cfg, nil)
	// --- 缺少填充配置时内存服务重建失败，实际账号和回滚快照都应保留 ---
	prev := maps.Clone(e.appliedInboundUsers["entry"])
	inb := &anytlsInbound{users: maps.Clone(prev)}
	e.anytlsMgr.inbounds["entry"] = inb
	next := membershipConfig("anytls", []uint{1, 1})
	if hot, err := e.ApplyConfigHot(t.Context(), next); err != nil || hot || !e.aclNeedsReload {
		t.Fatalf("重建失败后未转为完整加载: %v", err)
	}
	if !maps.Equal(inb.users, prev) || !maps.Equal(e.appliedInboundUsers["entry"], prev) ||
		!slices.Equal(e.lastCfg.Inbounds[0].UserIDs, cfg.Inbounds[0].UserIDs) {
		t.Fatal("重建失败后旧名单丢失")
	}
}

func TestOfflineInboundMembershipCompile(t *testing.T) {
	for _, tc := range []struct {
		name string
		ids  []uint
		want []string
	}{
		{"shared", []uint{2, 1, 3, 2, 99, 1, 4}, []string{"second", "first"}},
		{"legacy", nil, []string{"first", "second"}},
		{"empty", []uint{}, []string{"__wui_locked__"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := slices.Clone(tc.ids)
			cfg := membershipConfig("http", tc.ids)
			// --- 共享原始 ID 列表的两个入站不能共用可变的运行时集合 ---
			index := indexInboundUsers(cfg.Users)
			left, right := index.resolve(tc.ids), index.resolve(tc.ids)
			delete(left.uuids, "first")
			if _, ok := right.uuids["first"]; ok != slices.Contains(tc.want, "first") {
				t.Fatal("修改一个入站影响了另一份名单")
			}
			compiled, err := CompileConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var raw struct {
				Inbounds []struct {
					Settings struct{ Accounts []struct{ User string } }
				}
			}
			if err := json.Unmarshal(compiled.RawJSON, &raw); err != nil || len(raw.Inbounds) != 1 {
				t.Fatalf("编译输出异常: %v", err)
			}
			var got []string
			for _, account := range raw.Inbounds[0].Settings.Accounts {
				got = append(got, account.User)
			}
			if !slices.Equal(got, tc.want) || !slices.Equal(orig, tc.ids) {
				t.Fatalf("编译后的名单 %v，预期 %v，输入 %v", got, tc.want, tc.ids)
			}
		})
	}
}
