package client

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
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

func TestOfflineSnapshotMonitorOnly(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	cfg := protocol.ConfigSyncPayload{
		Version: 7, NodeID: 3, TelemetrySec: 5,
		Inbounds:       []protocol.InboundRuntimeSpec{{InboundID: 1}},
		ChainOutbounds: []protocol.ChainOutboundSpec{{OutboundTag: "prior"}},
		Users:          []protocol.UserPolicy{{UserID: 1, UUID: "member", Enabled: true}},
		BlockedUsers:   []string{"other"},
	}
	if err := store.SaveConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	cfg.MonitorOnly = true
	cfg.Version++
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
	if len(got.Users)+len(got.BlockedUsers)+len(got.ChainOutbounds)+len(got.Inbounds) != 0 || len(cfg.Users) != 1 {
		t.Fatal("纯监控快照残留代理配置或改写了输入")
	}
	saveErr := errors.New("模拟写入失败")
	err = commitAppliedConfig(cfg, func(*protocol.ConfigSyncPayload) error { return saveErr }, syncPorts)
	if !errors.Is(err, saveErr) || !errors.Is(err, portErr) {
		t.Fatalf("遗漏部分错误: %v", err)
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
