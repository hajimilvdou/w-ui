package xray

import (
	"context"
	"errors"
	"testing"

	"w-ui/internal/core"
	"w-ui/pkg/protocol"
)

// --- 只放入旧的回滚数据，无内核实例、无网络或监听器 ---
func TestOfflineConfigSwitchStopDiscardsRollback(t *testing.T) {
	e := NewEngine()
	e.lastCfg = &protocol.ConfigSyncPayload{Version: 7}
	e.inbMeta["old"] = protocol.InboundRuntimeSpec{Tag: "old", InboundID: 1}
	e.companionTags["old"] = []string{"extra"}
	e.appliedInboundUsers["old"] = map[string]struct{}{"old": {}}
	e.aclNeedsReload = true
	e.enforcer.UpsertUser(protocol.UserPolicy{UserID: 1, UUID: "old", Enabled: true})
	h, err := e.enforcer.AcquireSession("old", 1, "", false, func() { assertInboundCallbackUnlocked(t, e) })
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	h.RecordUp(11)
	h.RecordDown(23)
	if err := e.Stop(); err != nil {
		t.Fatal(err)
	}
	_, billed, total, _ := e.SnapshotFullBilling()
	if len(billed) != 1 || total != 34 || billed[0].UpBytes != 11 || billed[0].DownBytes != 23 {
		t.Fatal("清理策略时丢失了尚未结算的流量")
	}
	delta := protocol.UserDeltaPayload{Action: protocol.UserDeltaBlock, QuotaOnly: true, User: protocol.UserPolicy{UserID: 1, UUID: "old"}}
	if _, err := e.ApplyUserDeltaWithSnapshot(delta, func(*protocol.ConfigSyncPayload) { t.Error("停止后不应写入快照") }); err == nil || e.IsUserBlocked("old") {
		t.Fatal("实例已停止，增量仍改写了运行策略")
	}
	if e.lastCfg != nil || len(e.inbMeta) != 0 || len(e.companionTags) != 0 || len(e.appliedInboundUsers) != 0 || e.aclNeedsReload {
		t.Fatal("切到纯监控后仍持有旧代理的回滚配置或认证名单")
	}
	if h.Err() == nil || e.RememberAppliedConfig(&protocol.ConfigSyncPayload{}) {
		t.Fatal("停止后仍有旧会话或允许复用配置摘要")
	}
	if _, err := e.enforcer.AcquireSession("old", 1, "", false, nil); err != core.ErrUserBlocked {
		t.Fatal("停止后仍允许旧用户接入")
	}
	if err := e.ApplyEgressCapabilities(t.Context(), EgressCapabilities{HasIPv4: true}); err != nil || e.instance != nil || e.egress.HasIPv6 {
		t.Fatal("未运行时只应更新出口能力")
	}
	attempts := 0
	err = e.restartLocked(t.Context(), &protocol.ConfigSyncPayload{Version: 8}, e.egress, func(*protocol.ConfigSyncPayload) error {
		attempts++
		return errors.New("模拟启动失败")
	})
	if err == nil || attempts != 1 {
		t.Fatal("新配置启动失败后尝试恢复已停用的代理")
	}
}

func TestOfflineConfigSwitchHandoffAfterValidation(t *testing.T) {
	e := NewEngine()
	old := &protocol.ConfigSyncPayload{Version: 1}
	e.lastCfg = old
	next := &protocol.ConfigSyncPayload{Version: 2, Inbounds: []protocol.InboundRuntimeSpec{
		{Protocol: "invalid", Tag: "next", ListenPort: 15001, EntryIPMode: protocol.IPModeV4Only},
	}}
	// --- 移交回调只记录调用，绝不执行真实重启 ---
	stop := errors.New("测试在重启前结束")
	calls := 0
	handoff := func(_ context.Context, inbounds []protocol.InboundRuntimeSpec, _ func() error) error {
		calls++
		if len(inbounds) != 1 || inbounds[0].ListenPort != 15001 {
			t.Fatal("未传入本次入站")
		}
		return stop
	}
	if err := e.ReloadWithPortHandoff(t.Context(), next, handoff); err == nil || calls != 0 || e.lastCfg != old {
		t.Fatalf("预检失败不应暂停旧端口: %v", err)
	}
	next.Inbounds[0].Protocol = "anytls"
	if err := e.ReloadWithPortHandoff(t.Context(), next, handoff); !errors.Is(err, stop) || calls != 1 || e.lastCfg != old {
		t.Fatalf("内核未按预期执行移交回调: %v", err)
	}
}

func TestOfflineConfigSwitchRollback(t *testing.T) {
	bindErr, rollbackErr := errors.New("模拟启动失败"), errors.New("模拟回滚失败")
	for _, second := range []error{nil, rollbackErr} {
		e := NewEngine()
		prev := &protocol.ConfigSyncPayload{Version: 1}
		next := &protocol.ConfigSyncPayload{Version: 2}
		e.lastCfg = prev
		old, v4 := e.egress, EgressCapabilities{HasIPv4: true}
		attempts := 0
		err := e.restartLocked(t.Context(), next, v4, func(candidate *protocol.ConfigSyncPayload) error {
			attempts++
			if attempts == 1 {
				if candidate != next || e.egress != v4 {
					t.Fatal("未使用新配置和新出口")
				}
				return bindErr
			}
			if candidate != prev || e.egress != old {
				t.Fatal("回滚使用了错误的配置或出口")
			}
			return second
		})
		if attempts != 2 || !errors.Is(err, bindErr) || errors.Is(err, rollbackErr) != (second != nil) || e.egress != old {
			t.Fatalf("回滚结果不符: %v", err)
		}
		if err := e.restartLocked(t.Context(), next, v4, func(*protocol.ConfigSyncPayload) error { return nil }); err != nil || e.egress != v4 {
			t.Fatal("重试成功后未保存新出口")
		}
	}
}

// --- 用停止回调和模拟启动控制取消时机，不创建内核或监听器 ---
func TestOfflineConfigSwitchShutdown(t *testing.T) {
	for _, phase := range []string{"移交期间", "停止期间", "启动失败时"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e := NewEngine()
			before := e.egress
			prev := &protocol.ConfigSyncPayload{Version: 1}
			next := &protocol.ConfigSyncPayload{Version: 2}
			e.lastCfg = prev
			stops, starts := 0, 0
			e.runCancel = func() {
				stops++
				if phase == "停止期间" {
					cancel()
				}
			}
			if phase == "移交期间" {
				cancel()
			}
			bindErr := errors.New("模拟建连失败")
			err := e.restartLocked(ctx, next, EgressCapabilities{HasIPv4: true}, func(cfg *protocol.ConfigSyncPayload) error {
				starts++
				if cfg != next || phase != "启动失败时" {
					t.Fatal("停机后仍然尝试启动或回滚")
				}
				cancel()
				return bindErr
			})
			if !errors.Is(err, context.Canceled) || e.egress != before ||
				errors.Is(err, bindErr) != (phase == "启动失败时") {
				t.Fatalf("取消结果或出口能力不符: %v", err)
			}
			if phase == "移交期间" {
				if stops != 0 || e.lastCfg != prev || e.runCancel == nil {
					t.Fatal("取消移交时不应销毁旧实例")
				}
			} else if stops != 1 || e.lastCfg != nil || e.runCancel != nil || starts > 1 {
				t.Fatal("停止过程中仍保留旧配置或重复启动")
			}
		})
	}
}

func TestOfflineConfigSwitchStartCleanup(t *testing.T) {
	// --- 无效落地配置在解析阶段失败，绝不会进入监听步骤 ---
	cfg := &protocol.ConfigSyncPayload{ChainOutbounds: []protocol.ChainOutboundSpec{{Protocol: "anytls"}}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	e := NewEngine()
	if err := e.Start(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("停机后仍解析启动配置: %v", err)
	}
	b := newLandingBridge(t.Context(), t.Name())
	defer b.Close()
	e.trojanMgr.bridges = []*landingBridge{b}
	if err := e.Start(t.Context(), cfg); !errors.Is(err, errLandingSettings) {
		t.Fatalf("启动错误丢失: %v", err)
	}
	if b.ctx.Err() == nil || e.runCancel != nil || e.instance != nil || e.lastCfg != nil {
		t.Fatal("启动失败后未回收桥接或取消句柄")
	}
	// --- 重复调用 Start 也应先完成预检，失败不能覆盖旧实例 ---
	running := offlineQuotaEngine(&protocol.ConfigSyncPayload{Version: 1})
	original := running.instance
	if err := running.Start(t.Context(), cfg); !errors.Is(err, errLandingSettings) || running.instance != original || running.lastCfg.Version != 1 {
		t.Fatalf("重复启动未保护旧实例: %v", err)
	}
}

func TestOfflineConfigSwitchCanceledEgress(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, e := range []*Engine{NewEngine(), offlineQuotaEngine(&protocol.ConfigSyncPayload{})} {
		before := e.egress
		if err := e.ApplyEgressCapabilities(ctx, EgressCapabilities{HasIPv4: true}); !errors.Is(err, context.Canceled) || e.egress != before {
			t.Fatalf("已取消的出口探测改写了节点能力: %v", err)
		}
	}
}

func TestOfflineConfigSwitchRoutes(t *testing.T) {
	cfg := &protocol.ConfigSyncPayload{
		Inbounds: []protocol.InboundRuntimeSpec{
			{Tag: "direct", ExitIPMode: protocol.IPModeV4Only},
			{Tag: "chain", ExitIPMode: protocol.IPModeDualPreferV6},
		},
		ChainOutbounds: []protocol.ChainOutboundSpec{{TransitInboundTag: "chain"}},
	}
	e := offlineQuotaEngine(cfg)
	instance := e.instance
	old, v4 := e.egress, EgressCapabilities{HasIPv4: true}
	if egressRoutesChanged(cfg, old, v4) {
		t.Fatal("固定出口和链式入站无需切换")
	}
	if err := e.ApplyEgressCapabilities(t.Context(), v4); err != nil || e.instance != instance || e.egress != v4 {
		t.Fatal("没有路由变化时不应重启")
	}
	e.lastCfg.ChainOutbounds = nil
	if !egressRoutesChanged(e.lastCfg, v4, old) {
		t.Fatal("直连出口变化未识别")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := e.ApplyEgressCapabilities(ctx, old); !errors.Is(err, context.Canceled) || e.instance != instance || e.egress != v4 {
		t.Fatal("已取消的切换影响现有实例")
	}
	e.aclNeedsReload = true
	if err := e.ApplyEgressCapabilities(t.Context(), old); err == nil || e.egress != v4 || e.instance != instance {
		t.Fatal("授权同步未完成时不应重用旧配置")
	}
}

func TestOfflineConfigSwitchPartialRevocation(t *testing.T) {
	u := protocol.UserPolicy{UserID: 1, UUID: "member", Enabled: true}
	spec := protocol.InboundRuntimeSpec{Tag: "a", InboundID: 1, Protocol: "vless", UserIDs: []uint{1}}
	cfg := &protocol.ConfigSyncPayload{Users: []protocol.UserPolicy{u}, Inbounds: []protocol.InboundRuntimeSpec{spec}}
	e := offlineQuotaEngine(cfg)
	e.inbMeta[spec.Tag] = spec
	e.appliedInboundUsers[spec.Tag] = map[string]struct{}{u.UUID: {}}
	e.enforcer.ApplyInboundConfig(cfg)()
	handle, err := e.enforcer.AcquireSession(u.UUID, spec.InboundID, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Release()
	// --- 空实例没有入站管理器，模拟会话已撤权但入站账号删除失败 ---
	delta := protocol.UserDeltaPayload{Action: protocol.UserDeltaRemove, InboundTags: []string{spec.Tag}, User: u}
	snap, err := e.ApplyUserDeltaWithSnapshot(delta, func(next *protocol.ConfigSyncPayload) {
		next.Inbounds[0].UserIDs = []uint{}
	})
	if err == nil || !e.aclNeedsReload || handle.Err() == nil {
		t.Fatal("撤权应立即断开会话，并通知主控重试入站同步")
	}
	assertRevoked := func(cfg *protocol.ConfigSyncPayload) {
		t.Helper()
		if cfg == nil || cfg.Inbounds[0].UserIDs == nil || len(cfg.Inbounds[0].UserIDs) != 0 {
			t.Fatal("部分失败后仍可从快照恢复已撤销的入站权限")
		}
	}
	assertRevoked(snap)
	assertRevoked(e.lastCfg)
	// --- 补发前的授权失败不能写入快照，额度回执也不能带回旧名单 ---
	delta.Action = protocol.UserDeltaUpsert
	if retry, err := e.ApplyUserDeltaWithSnapshot(delta, func(*protocol.ConfigSyncPayload) {
		t.Error("未生效的授权不应写入回滚配置")
	}); err == nil || retry != nil {
		t.Fatal("入站待重载时意外授权")
	}
	assertRevoked(e.ApplyQuotaAck(&protocol.TrafficAckPayload{OK: true}, true))
}

func TestOfflineConfigSwitchAtomicDelta(t *testing.T) {
	u := protocol.UserPolicy{UserID: 1, UUID: "member", Enabled: true, QuotaRemainingBytes: 100}
	spec := protocol.InboundRuntimeSpec{Tag: "a", InboundID: 1, Protocol: "http", UserIDs: []uint{1}}
	cfg := &protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{spec}, Users: []protocol.UserPolicy{u}}
	e := offlineQuotaEngine(cfg)
	e.inbMeta[spec.Tag] = spec
	e.enforcer.ApplyInboundConfig(cfg)()
	e.ApplyQuotaAck(&protocol.TrafficAckPayload{OK: true, QuotaRemaining: map[uint]int64{1: 20}}, false)
	callback := false
	h, err := e.enforcer.AcquireSession(u.UUID, 1, "", false, func() {
		callback = true
		assertInboundCallbackUnlocked(t, e)
		if len(e.lastCfg.Inbounds[0].UserIDs) != 0 || e.lastCfg.Users[0].QuotaRemainingBytes != 20 {
			t.Error("回调重入时仍能取得旧名单或旧余额")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	delta := protocol.UserDeltaPayload{Action: protocol.UserDeltaRemove, InboundTags: []string{"a"}, User: u}
	snap, err := e.ApplyUserDeltaWithSnapshot(delta, func(next *protocol.ConfigSyncPayload) {
		if e.mu.TryLock() {
			e.mu.Unlock()
			t.Error("运行策略和回滚快照之间释放了引擎锁")
		}
		next.Inbounds[0].UserIDs = []uint{}
	})
	if err != nil || !callback || snap == nil || snap.Inbounds[0].UserIDs == nil || len(snap.Inbounds[0].UserIDs) != 0 {
		t.Fatalf("增量撤权未同步: %v", err)
	}
	snap.Users[0].QuotaRemainingBytes = 90
	delta.User.UUID = "conflict"
	if _, err := e.ApplyUserDeltaWithSnapshot(delta, func(*protocol.ConfigSyncPayload) { t.Error("失败增量写入回滚配置") }); err == nil || e.lastCfg.Users[0].QuotaRemainingBytes != 20 {
		t.Fatal("失败增量或返回副本改写生效配置")
	}
}
