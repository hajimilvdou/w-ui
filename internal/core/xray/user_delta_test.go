package xray

import (
	"context"
	"errors"
	"slices"
	"testing"

	xcore "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/proxy"

	"w-ui/pkg/protocol"
)

type failingRemoval struct {
	proxy.UserManager
	err error
}

func (m failingRemoval) RemoveUser(context.Context, string) error {
	return m.err
}

func TestDeltaCompanionError(t *testing.T) {
	failure := errors.New("companion failed")
	managers := []proxy.UserManager{failingRemoval{}, failingRemoval{err: failure}}
	err := applyManagerChange(t.Context(), managers, protocol.InboundRuntimeSpec{}, protocol.UserPolicy{UUID: "test-user"})
	if !errors.Is(err, failure) {
		t.Fatalf("遗漏附属处理器错误: %v", err)
	}
}

func TestDeltaPolicyOnlyAndRepeatedRemoval(t *testing.T) {
	e := NewEngine()
	e.instance = &xcore.Instance{}
	e.inbMeta["a"] = protocol.InboundRuntimeSpec{Tag: "a", Protocol: "vless", InboundID: 1}
	user := protocol.UserPolicy{UserID: 1, UUID: "test-user", Enabled: true, SpeedLimitKbps: 512}
	e.appliedInboundUsers["a"] = map[string]struct{}{user.UUID: {}}
	e.BlockQuotaUser(user.UUID)
	if err := e.AddUser(nil, user); err != nil || e.IsUserBlocked(user.UUID) {
		t.Fatalf("仅更新策略不应重建账号: %v", err)
	}
	if err := e.RemoveUserByUUID(nil, 2, "absent"); err != nil || e.aclNeedsReload {
		t.Fatalf("重复移除不应触发重载: %v", err)
	}
}

func TestDeltaIdentityConflict(t *testing.T) {
	// --- 只使用内存中的策略和会话。任何需要接触入站的更新都应在此之前返回 ---
	e := NewEngine()
	user := protocol.UserPolicy{UserID: 1, UUID: "current", Enabled: true}
	if err := e.AddUser(nil, user); err != nil {
		t.Fatal(err)
	}
	h, err := e.enforcer.AcquireSession(user.UUID, 1, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	for _, delta := range []protocol.UserDeltaPayload{
		{Action: protocol.UserDeltaUpsert, User: protocol.UserPolicy{UserID: 2, UUID: user.UUID, Enabled: true}},
		{Action: protocol.UserDeltaUpsert, User: protocol.UserPolicy{UserID: 1, UUID: "old"}},
		{Action: protocol.UserDeltaRemove, User: protocol.UserPolicy{UserID: 1, UUID: "old"}},
		{Action: protocol.UserDeltaRemove, User: protocol.UserPolicy{UserID: 2, UUID: user.UUID}, InboundTags: []string{"a"}},
		{Action: protocol.UserDeltaBlock, User: protocol.UserPolicy{UserID: 1, UUID: "old"}},
		{Action: protocol.UserDeltaBlock, QuotaOnly: true, User: protocol.UserPolicy{UserID: 2, UUID: user.UUID}},
		{Action: protocol.UserDeltaUpsert, User: protocol.UserPolicy{UserID: 1}},
	} {
		if err := e.ApplyUserDelta(delta); err == nil {
			t.Fatalf("未拒绝冲突的 %s 消息", delta.Action)
		}
		if h.Err() != nil || e.IsUserBlocked(user.UUID) || e.aclNeedsReload {
			t.Fatalf("冲突的 %s 消息改变了运行状态", delta.Action)
		}
	}
	if err := e.ApplyUserDelta(protocol.UserDeltaPayload{Action: protocol.UserDeltaBlock, QuotaOnly: true, User: user}); err != nil || h.Err() == nil || !e.IsUserBlocked(user.UUID) {
		t.Fatalf("匹配的额度阻断没有生效: %v", err)
	}
	if err := e.AddUser(nil, user); err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveUser(nil, user.UserID); err != nil {
		t.Fatal(err)
	}
	if leftover, err := e.enforcer.AcquireSession(user.UUID, 1, "", false, nil); err == nil {
		leftover.Release()
		t.Fatal("按 ID 移除失败")
	}
}

func TestDeltaLegacyListsStayIndependent(t *testing.T) {
	e := NewEngine()
	e.instance = &xcore.Instance{}
	e.lastCfg = &protocol.ConfigSyncPayload{
		Users:    []protocol.UserPolicy{{UserID: 1, Enabled: true}, {UserID: 2}},
		Inbounds: []protocol.InboundRuntimeSpec{{}, {}, {UserIDs: []uint{}}},
	}
	snap := e.UpdateRollbackUsers(func(cfg *protocol.ConfigSyncPayload) {
		cfg.Inbounds[0].UserIDs[0] = 3
	})
	if !slices.Equal(snap.Inbounds[1].UserIDs, []uint{1}) || snap.Inbounds[2].UserIDs == nil || len(snap.Inbounds[2].UserIDs) != 0 {
		t.Fatalf("旧版列表影响了其他入站: %+v", snap.Inbounds)
	}
}

func TestFailedDeltaKeepsAppliedMembership(t *testing.T) {
	user := protocol.UserPolicy{UserID: 9, UUID: "test-user", Enabled: true}
	for _, kind := range []string{"missing", "vless", "anytls"} {
		for _, remove := range []bool{false, true} {
			action := "add"
			if remove {
				action = "remove"
			}
			t.Run(kind+"/"+action, func(t *testing.T) {
				// --- 空实例没有处理器，不启动引擎或监听端口 ---
				e := NewEngine()
				e.instance = &xcore.Instance{}
				e.lastCfg = &protocol.ConfigSyncPayload{Version: 5}
				if kind != "missing" {
					e.inbMeta["a"] = protocol.InboundRuntimeSpec{InboundID: 1, Tag: "a", Protocol: kind}
				}
				members := map[string]struct{}{}
				if remove {
					members[user.UUID] = struct{}{}
				}
				e.appliedInboundUsers["a"] = members
				var err error
				if remove {
					err = e.RemoveUserByUUID([]string{"a"}, user.UserID, user.UUID)
				} else {
					err = e.AddUser([]string{"a"}, user)
				}
				if err == nil || !e.aclNeedsReload {
					t.Errorf("缺失入站或处理器应报告失败并要求完整加载: %v", err)
				}
				if _, ok := e.appliedInboundUsers["a"][user.UUID]; ok != remove {
					t.Fatal("失败时改写了已生效的用户集合")
				}
				if hot, err := e.ApplyConfigHot(t.Context(), e.lastCfg); hot || err != nil {
					t.Fatalf("下一次完整配置应走重新加载: %v, %v", hot, err)
				}
			})
		}
	}
}

func TestAnyTLSDeltaRebuildFailureRollsBack(t *testing.T) {
	e := NewEngine()
	e.instance = &xcore.Instance{}
	e.inbMeta["a"] = protocol.InboundRuntimeSpec{Tag: "a", Protocol: "anytls"}
	// --- 空配置使构建失败，仅检查内存状态 ---
	inb := &anytlsInbound{users: map[string]struct{}{}}
	e.anytlsMgr.inbounds["a"] = inb
	user := protocol.UserPolicy{UserID: 9, UUID: "test-user", Enabled: true}
	if err := e.AddUser([]string{"a"}, user); err == nil {
		t.Error("未上报重建错误")
	}
	if len(inb.users) != 0 || len(e.appliedInboundUsers["a"]) != 0 {
		t.Fatal("重建失败后用户集合未回滚")
	}
}
