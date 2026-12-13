package client

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"w-ui/pkg/protocol"
)

func TestSnapshotStoreRecoversCompleteBatchesBeforeTruncation(t *testing.T) {
	dir := t.TempDir()
	st, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, pendingTrafficFileName)
	batch := protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "boot", BatchID: "first", Seq: 1, ProxyBytes: 42}
	data, err := json.Marshal([]protocol.TrafficReportPayload{batch})
	if err != nil {
		t.Fatal(err)
	}
	truncated := append(data[:len(data)-1], `,{"batch_id":"partial","seq":2`...)
	if err := os.WriteFile(path, truncated, 0o600); err != nil {
		t.Fatal(err)
	}

	// --- 修复写入失败时，不能提前移走原文件 ---
	blocker := path + ".tmp"
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PendingTrafficBatches(); err == nil {
		t.Error("修复无法写盘时应返回错误")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, truncated) {
		t.Fatalf("原始队列未保留: %v", err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: "next", Seq: 3}); err != nil {
		t.Fatal(err)
	}
	queue, err := st.PendingTrafficBatches()
	if err != nil || len(queue) != 2 || queue[0].BatchID != "first" || queue[0].ProxyBytes != 42 || queue[1].BatchID != "next" {
		t.Fatalf("恢复后队列顺序或流量错误: %+v, %v", queue, err)
	}
	backups, err := filepath.Glob(path + ".corrupt*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("重试应只保留一份损坏文件: %v, %v", backups, err)
	}
	if got, err := os.ReadFile(backups[0]); err != nil || !bytes.Equal(got, truncated) {
		t.Fatalf("备份与损坏原件不一致: %v", err)
	}
}

func TestSnapshotStorePreservesIncompatibleQueue(t *testing.T) {
	dir := t.TempDir()
	st, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, pendingTrafficFileName)
	for _, data := range []string{
		`[{"seq":"unknown"}]`, "null", "[null]", `{"batches":[]}`,
		`[{"node_id":1,"xray_boot_id":"boot","batch_id":"a","seq":1},!,{}]`,
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := st.AckTrafficBatch("missing"); err == nil {
			t.Errorf("不能将不兼容的队列视为空队列: %s", data)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != data {
			t.Fatalf("不兼容的队列被修改: %v", err)
		}
	}
}

func TestSnapshotSharedQuotaRules(t *testing.T) {
	st, err := NewSnapshotStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rule := &protocol.QuotaRule{Multiplier: 2, Inbounds: map[uint]float64{1: 0}}
	cfg := &protocol.ConfigSyncPayload{Users: []protocol.UserPolicy{
		{UserID: 1, QuotaRule: rule, QuotaBilledBytes: 5},
		{UserID: 2, QuotaRule: rule, QuotaBilledBytes: 7},
		{UserID: 3, QuotaRule: rule, QuotaBilledBytes: 9},
	}}
	roundTrip := func() {
		t.Helper()
		if err := st.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		cfg, err = st.LoadConfig()
		if err != nil || len(cfg.Users) != 3 || cfg.Users[0].QuotaRule == nil || cfg.Users[0].QuotaRule != cfg.Users[2].QuotaRule {
			t.Fatalf("读取共享规则失败 %v", err)
		}
	}
	roundTrip()
	upsertSnapshotUser(cfg, protocol.UserPolicy{UserID: 2, QuotaRule: rule, QuotaBilledBytes: 8})
	if cfg.Users[0].QuotaRule != cfg.Users[1].QuotaRule || cfg.Users[1].QuotaBilledBytes != 8 {
		t.Fatal("单独更新余额后未保留同一套餐的分组")
	}
	// --- 中间的用户切换套餐、更新余额，其余两人仍然共享 ---
	upsertSnapshotUser(cfg, protocol.UserPolicy{UserID: 2, QuotaRule: &protocol.QuotaRule{Multiplier: 3}, QuotaBilledBytes: 12})
	roundTrip()
	if cfg.Users[1].QuotaRule == nil || cfg.Users[1].QuotaRule.Multiplier != 3 || cfg.Users[0].QuotaRule.Multiplier != 2 ||
		cfg.Users[0].QuotaBilledBytes != 5 || cfg.Users[1].QuotaBilledBytes != 12 || cfg.Users[2].QuotaBilledBytes != 9 {
		t.Fatal("更换套餐影响了其他用户的规则或余额")
	}
}

func TestSnapshotStoreConfigAndTrafficReplay(t *testing.T) {
	st, err := NewSnapshotStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	cfg := &protocol.ConfigSyncPayload{
		Version:      42,
		NodeID:       3,
		BlockedUsers: []string{"uuid-banned"},
		Users: []protocol.UserPolicy{
			{UserID: 1, Username: "alice", UUID: "uuid-alice", SpeedLimitKbps: 50000, Enabled: true},
		},
	}
	if err := st.SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	loaded, err := st.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if loaded.Version != 42 || len(loaded.Users) != 1 || loaded.Users[0].UUID != "uuid-alice" {
		t.Fatalf("unexpected loaded snapshot: %+v", loaded)
	}

	// Enqueue 2 offline traffic batches while Master is unreachable, then ACK first.
	if err := st.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: "b-1", Seq: 1, ProxyBytes: 100}); err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: "b-2", Seq: 2, ProxyBytes: 200}); err != nil {
		t.Fatal(err)
	}
	if err := st.AckTrafficBatch("b-1"); err != nil {
		t.Fatal(err)
	}

	rem, err := st.PendingTrafficBatches()
	if err != nil {
		t.Fatal(err)
	}
	if len(rem) != 1 || rem[0].BatchID != "b-2" {
		t.Fatalf("expected only b-2 remaining, got %+v", rem)
	}
}
