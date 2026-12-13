package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"w-ui/pkg/protocol"
)

func openOfflineStore(t *testing.T, dir string) *SnapshotStore {
	t.Helper()
	store, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestOfflineSnapshotSharedLists(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	ids := []uint{1, 2, 3}
	cfg := protocol.ConfigSyncPayload{NodeID: 3}
	for i, list := range [][]uint{ids, ids[:2], ids, nil, {}} {
		cfg.Inbounds = append(cfg.Inbounds, protocol.InboundRuntimeSpec{InboundID: uint(i + 1), UserIDs: list})
	}
	want := cfg.ProxyConfigHash()
	if err := store.SaveConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	restored, err := openOfflineStore(t, dir).loadOfflineConfig()
	if err != nil || want == "" || restored.ProxyConfigHash() != want {
		t.Fatalf("恢复后代理摘要不一致: %v", err)
	}
	// --- 旧版读者不认识分组，复用名单也必须逐条保存 ---
	data, err := os.ReadFile(filepath.Join(dir, snapshotFileName))
	if err != nil {
		t.Fatal(err)
	}
	type legacy protocol.ConfigSyncPayload
	var raw legacy
	if err := json.Unmarshal(data, &raw); err != nil || len(raw.Inbounds) != len(cfg.Inbounds) {
		t.Fatalf("无法按旧格式读取: %v", err)
	}
	for i, spec := range raw.Inbounds {
		original := cfg.Inbounds[i].UserIDs
		if !slices.Equal(original, spec.UserIDs) || (original == nil) != (spec.UserIDs == nil) {
			t.Fatalf("入站 %d 的授权名单未完整保存", i)
		}
	}
	// --- 让错误发生在写临时文件时，确认旧快照没有被覆盖，且不能带旧权限启动 ---
	cfg.ChainOutbounds = []protocol.ChainOutboundSpec{{SettingsJSON: json.RawMessage("{")}}
	if err := store.SaveConfig(&cfg); err == nil {
		t.Fatal("损坏的出站配置写入成功")
	}
	path := filepath.Join(dir, snapshotFileName)
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("编码失败后遗留临时文件")
	}
	if prior, err := os.ReadFile(path); err != nil || !bytes.Equal(data, prior) {
		t.Fatal("编码失败覆盖了已提交快照")
	}
	if _, err := store.loadOfflineConfig(); !errors.Is(err, errConfigPending) {
		t.Fatal("编码失败后仍允许使用旧权限启动")
	}
}

// --- 重新打开数据目录模拟进程重启，绝不启动真实代理 ---
func TestOfflineSnapshotRevocationFailure(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	cfg := &protocol.ConfigSyncPayload{
		Version: 1, NodeID: 3,
		Inbounds: []protocol.InboundRuntimeSpec{{InboundID: 1, UserIDs: []uint{1}}},
		Users:    []protocol.UserPolicy{{UserID: 1, UUID: "member", Enabled: true}},
	}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, snapshotFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.Version++
	cfg.Inbounds[0].UserIDs = []uint{}
	if err := store.SaveConfig(cfg); err == nil {
		t.Fatal("未报告撤权写盘失败")
	}
	if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(before, raw) {
		t.Fatal("原始快照被损坏")
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	restarted := openOfflineStore(t, dir)
	if stale, err := restarted.loadOfflineConfig(); err != errConfigPending || stale != nil {
		t.Fatal("撤权写盘失败后离线重启仍会恢复旧名单")
	}
	if err := restarted.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	fresh, err := openOfflineStore(t, dir).loadOfflineConfig()
	if err != nil || fresh.Version != 2 || len(fresh.Inbounds) != 1 || fresh.Inbounds[0].UserIDs == nil || len(fresh.Inbounds[0].UserIDs) != 0 {
		t.Fatalf("重试后未保留明确的空授权列表: %v", err)
	}
}

func TestOfflineSnapshotPartialRevocation(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	u := protocol.UserPolicy{UserID: 1, UUID: "member", Enabled: true}
	cfg := &protocol.ConfigSyncPayload{NodeID: 3, Users: []protocol.UserPolicy{u}, Inbounds: []protocol.InboundRuntimeSpec{
		{Tag: "a", InboundID: 1, UserIDs: []uint{1}},
		{Tag: "b", InboundID: 2, UserIDs: []uint{1}},
	}}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("入站清理失败")
	if err := commitDeltaSnapshot(nil, failure, func(*protocol.ConfigSyncPayload) error {
		t.Fatal("未生效的增量不应写盘")
		return nil
	}); !errors.Is(err, failure) {
		t.Fatal("遗漏增量错误")
	}
	check := func(delta protocol.UserDeltaPayload, applyErr error, enabled, a, b bool) {
		t.Helper()
		applyUserDeltaToConfig(cfg, delta)
		if err := commitDeltaSnapshot(cfg, applyErr, store.SaveConfig); err != applyErr {
			t.Fatalf("写盘后增量结果错误 %v", err)
		}
		got, err := openOfflineStore(t, dir).loadOfflineConfig()
		blocked := !enabled || delta.QuotaOnly
		if err != nil || len(got.Users) != 1 || got.Users[0].Enabled != enabled || len(got.Inbounds) != 2 ||
			slices.Contains(got.BlockedUsers, u.UUID) != blocked || (got.Users[0].QuotaRemainingBytes < 0) != delta.QuotaOnly {
			t.Fatalf("重启后用户状态错误 %v", err)
		}
		for i, allow := range []bool{a, b} {
			if ids := got.Inbounds[i].UserIDs; ids == nil || slices.Contains(ids, u.UserID) != allow {
				t.Fatalf("重启后入站 %d 的授权错误 %v", i, ids)
			}
		}
	}
	check(protocol.UserDeltaPayload{Action: protocol.UserDeltaRemove, User: u, InboundTags: []string{"a"}}, failure, true, false, true)
	check(protocol.UserDeltaPayload{Action: protocol.UserDeltaUpsert, User: u}, nil, true, true, true)
	check(protocol.UserDeltaPayload{Action: protocol.UserDeltaBlock, User: u, InboundTags: []string{"b"}}, failure, true, true, false)
	check(protocol.UserDeltaPayload{Action: protocol.UserDeltaBlock, User: u, QuotaOnly: true}, nil, true, true, false)
	check(protocol.UserDeltaPayload{Action: protocol.UserDeltaUpsert, User: u, InboundTags: []string{"b"}}, nil, true, false, true)
	check(protocol.UserDeltaPayload{Action: protocol.UserDeltaBlock, User: u}, failure, false, false, false)
	diskErr := errors.New("写盘失败")
	err := commitDeltaSnapshot(cfg, failure, func(*protocol.ConfigSyncPayload) error { return diskErr })
	if !errors.Is(err, failure) || !errors.Is(err, diskErr) {
		t.Fatal("入站与写盘同时失败时遗漏错误")
	}
}

func TestOfflineSnapshotMonitorOnly(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	cfg := protocol.ConfigSyncPayload{
		Version: 7, NodeID: 3, TelemetrySec: 5,
		Inbounds:       []protocol.InboundRuntimeSpec{{InboundID: 1}},
		ChainOutbounds: []protocol.ChainOutboundSpec{{OutboundTag: "prior"}},
		Users:          []protocol.UserPolicy{{UserID: 1, UUID: "member", Enabled: true}},
		BlockedUsers:   []string{"other"},
		BrutalConfig: &protocol.NodeBrutalConfig{CustomPorts: []protocol.CustomBrutalPort{
			{ID: "legacy", Enabled: true, ListenPort: 9090, TargetAddr: "service.invalid:8080"},
		}},
	}
	if err := store.SaveConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if full, err := store.loadOfflineConfig(); err != nil || full.BrutalConfig == nil || len(full.BrutalConfig.CustomPorts) != 1 {
		t.Fatalf("普通节点丢失自定义端口: %v", err)
	}
	cfg.MonitorOnly = true
	cfg.Version++
	// --- 模拟旧主控或旧快照携带转发规则，全程只解码，不创建监听器 ---
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, snapshotFileName)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if legacy, err := store.loadOfflineConfig(); err != nil || !legacy.MonitorOnly || legacy.BrutalConfig != nil || len(legacy.Users) != 0 {
		t.Errorf("旧快照恢复时未过滤代理配置: %v", err)
	}
	var live protocol.ConfigSyncPayload
	if err := store.decodeNodeConfig(data, &live); err != nil || !live.MonitorOnly || live.BrutalConfig != nil || len(live.Users) != 0 {
		t.Errorf("在线同步时未过滤代理配置: %v", err)
	}
	portErr := errors.New("模拟清理失败")
	syncPorts := func(inbounds []protocol.InboundRuntimeSpec) error {
		if len(inbounds) != 0 {
			t.Error("纯监控不应保留端口规则")
		}
		return portErr
	}
	if err := commitAppliedConfig(cfg, store.SaveConfig, syncPorts); !errors.Is(err, portErr) {
		t.Fatalf("未上报端口错误: %v", err)
	}
	got, err := openOfflineStore(t, dir).loadOfflineConfig()
	if err != nil || !got.MonitorOnly || got.Version != 8 || got.NodeID != 3 || got.TelemetrySec != 5 {
		t.Fatalf("附属服务错误导致停用未落盘: %v", err)
	}
	if len(got.Users)+len(got.BlockedUsers)+len(got.ChainOutbounds)+len(got.Inbounds) != 0 || got.BrutalConfig != nil || len(cfg.Users) != 1 || cfg.BrutalConfig == nil {
		t.Fatal("纯监控快照残留代理配置或改写了输入")
	}
	if raw, err := os.ReadFile(path); err != nil || bytes.Contains(raw, []byte("service.invalid")) {
		t.Fatalf("快照文件还保留转发目标: %v", err)
	}
	saveErr := errors.New("模拟写入失败")
	err = commitAppliedConfig(cfg, func(*protocol.ConfigSyncPayload) error { return saveErr }, syncPorts)
	if !errors.Is(err, saveErr) || !errors.Is(err, portErr) {
		t.Fatalf("遗漏部分错误: %v", err)
	}
}

func TestOfflineSnapshotCustomTCP(t *testing.T) {
	store := openOfflineStore(t, queueTestDir(t))
	cfg := protocol.ConfigSyncPayload{
		Version:  1,
		Inbounds: []protocol.InboundRuntimeSpec{{Tag: "public", Protocol: "hysteria2", ListenPort: 15001}},
		BrutalConfig: &protocol.NodeBrutalConfig{CustomPorts: []protocol.CustomBrutalPort{
			{Enabled: true, ListenPort: 15001, TargetAddr: "service.invalid:443"},
		}},
	}
	if err := store.SaveConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Version++
	cfg.Inbounds[0].Protocol = "http"
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var live protocol.ConfigSyncPayload
	if err := store.decodeNodeConfig(data, &live); !errors.Is(err, protocol.ErrCustomTCPConflict) {
		t.Fatalf("在线未拒绝 TCP 冲突: %v", err)
	}
	if err := store.SaveConfig(&cfg); !errors.Is(err, protocol.ErrCustomTCPConflict) {
		t.Fatalf("冲突配置未被拦截: %v", err)
	}
	if saved, err := store.loadOfflineConfig(); err != nil || saved.Version != 1 {
		t.Fatalf("冲突导致原快照失效: %v", err)
	}

	// --- 旧版本可能保存过循环规则，既不能覆盖正常快照，也不能离线启动 ---
	cfg.Inbounds = nil
	cfg.BrutalConfig.CustomPorts[0].TargetAddr = "[::1]:15001"
	if err := store.SaveConfig(&cfg); !errors.Is(err, protocol.ErrCustomTCPConflict) {
		t.Fatalf("未阻止写入循环规则: %v", err)
	}
	if saved, err := store.loadOfflineConfig(); err != nil || saved.Version != 1 {
		t.Fatalf("循环规则破坏正常快照: %v", err)
	}
	legacy, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.dataDir, snapshotFileName), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	if saved, err := store.loadOfflineConfig(); saved != nil || !errors.Is(err, protocol.ErrCustomTCPConflict) {
		t.Fatalf("离线恢复未拒绝循环规则: %v", err)
	}
}

func TestOfflineSnapshotPartialPorts(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	cfg := protocol.ConfigSyncPayload{
		Version: 3, NodeID: 2,
		BlockedUsers: []string{"revoked"},
		BrutalConfig: &protocol.NodeBrutalConfig{CustomPorts: []protocol.CustomBrutalPort{
			{ID: "failed", Enabled: true, ListenPort: 15001, TargetAddr: "failed.invalid:443"},
			{Enabled: true, ListenPort: 15002, TargetAddr: "active.invalid:443"},
			{ID: "disabled", ListenPort: 15003, TargetAddr: "unused.invalid:443"},
		}},
	}
	// --- 模拟同一批里一条成功、一条持续占用、一条停用，无需真实监听 ---
	active := make(map[string]protocol.CustomBrutalPort)
	apply := func(_ context.Context, rules *protocol.NodeBrutalConfig) error {
		cp := rules.CustomPorts[1]
		cp.ID = cp.EffectiveID(1)
		active[cp.ID] = cp
		return syscall.EADDRINUSE
	}
	core := func(context.Context, *protocol.ConfigSyncPayload) error { return nil }
	ok, err := switchProxyServices(t.Context(), &cfg, core, apply)
	if !ok || !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("部分失败未报告: %v", err)
	}
	save := func(next *protocol.ConfigSyncPayload) error {
		return store.saveRuntimeConfig(next, func() map[string]protocol.CustomBrutalPort { return active })
	}
	if err := commitAppliedConfig(cfg, save, func([]protocol.InboundRuntimeSpec) error { return nil }); err != nil {
		t.Fatal(err)
	}
	check := func(blocked int) {
		t.Helper()
		got, err := openOfflineStore(t, dir).loadOfflineConfig()
		if err != nil || got.Version != 3 || len(got.BlockedUsers) != blocked || got.BrutalConfig == nil {
			t.Fatalf("已生效的授权未落盘: %v", err)
		}
		ports := got.BrutalConfig.CustomPorts
		if len(ports) != 2 || ports[0].ID != cfg.BrutalConfig.CustomPorts[1].EffectiveID(1) || !ports[0].Enabled || ports[1].Enabled {
			t.Error("离线快照包含未启动的转发或改变了旧规则编号")
		}
		if raw, err := os.ReadFile(filepath.Join(dir, snapshotFileName)); err != nil || bytes.Contains(raw, []byte("failed.invalid")) {
			t.Errorf("未生效的目标被保存: %v", err)
		}
	}
	check(1)
	// --- 用户增量和额度回执使用内核缓存的完整配置，不能重新带回失败的端口 ---
	cfg.BlockedUsers = append(cfg.BlockedUsers, "quota")
	if err := save(&cfg); err != nil {
		t.Fatal(err)
	}
	check(2)
	if len(cfg.BrutalConfig.CustomPorts) != 3 || cfg.BrutalConfig.CustomPorts[1].ID != "" {
		t.Fatal("快照裁剪改写了原始配置")
	}
	// --- 同编号、不同目标的旧监听不能为本次失败的规则背书 ---
	stale := cfg.BrutalConfig.CustomPorts[0]
	stale.TargetAddr = "old.invalid:443"
	active["failed"] = stale
	if err := save(&cfg); err != nil {
		t.Fatal(err)
	}
	check(2)
	// --- 下一次完整同步成功后，离线快照才允许恢复这条规则 ---
	active["failed"] = cfg.BrutalConfig.CustomPorts[0]
	if err := save(&cfg); err != nil {
		t.Fatal(err)
	}
	if got, err := store.loadOfflineConfig(); err != nil || len(got.BrutalConfig.CustomPorts) != 3 || !got.BrutalConfig.CustomPorts[0].Enabled {
		t.Fatalf("重试成功后未保存恢复的转发: %v", err)
	}
}

func TestOfflineSnapshotProxySwitch(t *testing.T) {
	coreErr := errors.New("模拟内核失败")
	portErr := errors.New("模拟端口失败")
	for _, tc := range []struct {
		name        string
		toMonitor   bool
		core, ports error
		applied     bool
		order       string
	}{
		{"停用清理失败", true, coreErr, portErr, true, "PC"},
		{"启动或重载失败", false, coreErr, nil, false, "C"},
		{"启动或重载成功", false, nil, nil, true, "CP"},
		{"内核成功但端口失败", false, nil, portErr, true, "CP"},
		{"端口占用不重放整批", false, nil, syscall.EADDRINUSE, true, "CP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := protocol.ConfigSyncPayload{MonitorOnly: tc.toMonitor, BrutalConfig: &protocol.NodeBrutalConfig{}}
			applyNodeMode(&cfg, false)
			var order string
			core := func(context.Context, *protocol.ConfigSyncPayload) error {
				order += "C"
				return tc.core
			}
			ports := func(_ context.Context, rules *protocol.NodeBrutalConfig) error {
				order += "P"
				if (rules == nil) != tc.toMonitor {
					t.Error("端口配置与目标模式不一致")
				}
				return tc.ports
			}
			applied, err := switchProxyServices(t.Context(), &cfg, core, ports)
			if applied != tc.applied || order != tc.order || errors.Is(err, coreErr) != (tc.core != nil) ||
				errors.Is(err, portErr) != (tc.ports == portErr) || errors.Is(err, syscall.EADDRINUSE) != (tc.ports == syscall.EADDRINUSE) {
				t.Fatalf("模式提交=%v 调用顺序=%s 错误=%v", applied, order, err)
			}
		})
	}
}

func TestOfflineSnapshotLocalMonitorOnly(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	cfg := protocol.ConfigSyncPayload{
		Version: 8, NodeID: 3, TelemetrySec: 5, NICInterface: "test-nic",
		BrutalConfig: &protocol.NodeBrutalConfig{Enabled: true},
		Inbounds:     []protocol.InboundRuntimeSpec{{InboundID: 1}},
	}
	if err := store.SaveConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	store.forceMonitorOnly = true
	snap, err := store.loadOfflineConfig()
	if err != nil || !snap.MonitorOnly || snap.BrutalConfig != nil || len(snap.Inbounds) != 0 || snap.NICInterface != cfg.NICInterface {
		t.Fatalf("本地纯监控未覆盖旧快照或丢失采集设置: %v", err)
	}
	if err := store.SaveConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.MonitorOnly || cfg.BrutalConfig == nil || len(cfg.Inbounds) != 1 {
		t.Fatal("保存快照改写了调用方配置")
	}
	// --- 关闭本地强制模式后，离线仍遵循上次保存的模式，新同步可恢复普通配置 ---
	next := openOfflineStore(t, dir)
	if saved, err := next.loadOfflineConfig(); err != nil || !saved.MonitorOnly || saved.TelemetrySec != cfg.TelemetrySec {
		t.Fatalf("本地纯监控未落盘: %v", err)
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var live protocol.ConfigSyncPayload
	if err := next.decodeNodeConfig(data, &live); err != nil || live.MonitorOnly || live.BrutalConfig == nil || len(live.Inbounds) != 1 {
		t.Fatalf("未恢复普通节点配置: %v", err)
	}
}

func TestOfflineSnapshotPortHop(t *testing.T) {
	t.Run("范围无效", func(t *testing.T) {
		checkSnapshotPortHop(t, "23000-22000", protocol.ErrPortHopRange)
	})
	t.Run("端点重叠", func(t *testing.T) {
		checkSnapshotPortHop(t, "21000-23000", protocol.ErrPortHopConflict)
	})
}

func checkSnapshotPortHop(t *testing.T, invalid string, want error) {
	t.Helper()
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	cfg := protocol.ConfigSyncPayload{
		Version: 1, NodeID: 3,
		Inbounds: []protocol.InboundRuntimeSpec{
			{Tag: "first", Protocol: "hysteria2", ListenPort: 8443, PortHopRange: "20000-21000"},
			{Tag: "second", Protocol: "hysteria", ListenPort: 8444, PortHopRange: "22000-23000"},
		},
	}
	if err := store.SaveConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, snapshotFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Version++
	cfg.Inbounds[1].PortHopRange = invalid
	bad, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// --- 在线入口必须在修改运行状态前拒绝整份配置，直接存盘也不能使旧快照失效 ---
	var live protocol.ConfigSyncPayload
	if err := store.decodeNodeConfig(bad, &live); !errors.Is(err, want) || !strings.Contains(err.Error(), "second") {
		t.Errorf("未定位错误入站: %v", err)
	}
	if err := store.SaveConfig(&cfg); !errors.Is(err, want) {
		t.Error("错误范围覆盖了快照")
	}
	if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, before) {
		t.Errorf("正常快照被改写: %v", err)
	}
	if snap, err := store.loadOfflineConfig(); err != nil || snap.Version != 1 {
		t.Errorf("正常快照无法恢复: %v", err)
	}
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if snap, err := store.loadOfflineConfig(); !errors.Is(err, want) || snap != nil {
		t.Error("旧版错误快照仍能用于离线启动")
	}
	store.forceMonitorOnly = true
	if snap, err := store.loadOfflineConfig(); err != nil || !snap.MonitorOnly || len(snap.Inbounds) != 0 {
		t.Fatalf("已排除的代理规则影响了纯监控: %v", err)
	}
}

func TestOfflineSnapshotInterruptedSave(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	cfg := &protocol.ConfigSyncPayload{Version: 1, NodeID: 3}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, snapshotPendingName)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if stale, err := openOfflineStore(t, dir).loadOfflineConfig(); !errors.Is(err, errConfigPending) || stale != nil {
		t.Fatal("未识别中断的写入")
	}
	cfg.Inbounds = []protocol.InboundRuntimeSpec{{SettingsJSON: []byte("{")}}
	if err := store.SaveConfig(cfg); err == nil {
		t.Fatal("编码失败未返回错误")
	}
	if _, err := store.loadOfflineConfig(); !errors.Is(err, errConfigPending) {
		t.Fatal("编码失败丢失未提交标记")
	}
	if err := os.WriteFile(path, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Inbounds = nil
	if err := store.SaveConfig(cfg); err == nil {
		t.Fatal("误将无关文件当作空标记")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "other" {
		t.Fatal("改写了非空标记文件")
	}
}
