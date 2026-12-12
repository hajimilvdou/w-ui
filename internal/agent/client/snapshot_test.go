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
