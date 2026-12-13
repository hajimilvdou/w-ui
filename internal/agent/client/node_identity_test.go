package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"w-ui/pkg/protocol"
)

// --- 复用同一目录，模拟新进程拿到另一节点留下的文件 ---
func TestOfflineNodeIdentityMismatch(t *testing.T) {
	dir := queueTestDir(t)
	old := openOfflineStore(t, dir)
	cfg := &protocol.ConfigSyncPayload{NodeID: 7, Version: 1}
	if err := old.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	batch := protocol.TrafficReportPayload{NodeID: 7, BatchID: "unconfirmed", XrayBootID: "before", Seq: 1}
	if err := old.EnqueueTrafficBatch(batch); err != nil {
		t.Fatal(err)
	}
	active := openOfflineStore(t, dir)
	active.nodeID = 8
	if snap, err := active.loadOfflineConfig(); err == nil || snap != nil {
		t.Error("节点 8 读取了节点 7 的权限")
	}
	if queue, err := active.replayIndex(); err == nil || len(queue) != 0 {
		t.Error("节点 8 可以重放节点 7 的计费批次")
	}
	if err := active.SaveConfig(cfg); !errors.Is(err, errNodeMismatch) {
		t.Fatal("错发配置可以覆盖快照")
	}
	if err := active.EnqueueTrafficBatch(batch); !errors.Is(err, errNodeMismatch) {
		t.Fatal("错发批次进入了队列")
	}
	if err := active.AckTrafficBatch(batch.BatchID); !errors.Is(err, errNodeMismatch) {
		t.Fatal("跨节点确认了旧批次")
	}
	for _, id := range []uint{0, 7, 8} {
		raw, err := json.Marshal(protocol.ConfigSyncPayload{NodeID: id})
		if err != nil {
			t.Fatal(err)
		}
		var received protocol.ConfigSyncPayload
		if err := active.decodeNodeConfig(raw, &received); (id == 8) != (err == nil) {
			t.Fatalf("在线配置归属判断错误: %d %v", id, err)
		}
	}
}

func nodeIdentityFixture(t *testing.T) AuthCredentials {
	t.Helper()
	return AuthCredentials{NodeID: 7, NodeSecret: t.Name(), MasterWS: "wss://node.invalid/ws/agent"}
}

func TestOfflineNodeIdentityScope(t *testing.T) {
	dir := queueTestDir(t)
	initial := nodeIdentityFixture(t)
	open := func(c AuthCredentials, override string) *SnapshotStore {
		t.Helper()
		s, err := openOfflineStore(t, dir).forNode(&c, false, override)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	original := open(initial, "")
	cfg := protocol.ConfigSyncPayload{NodeID: initial.NodeID, Version: 11}
	if err := original.SaveConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	batch := protocol.TrafficReportPayload{NodeID: initial.NodeID, BatchID: "pending", XrayBootID: "old", Seq: 1}
	if err := original.EnqueueTrafficBatch(batch); err != nil {
		t.Fatal(err)
	}
	owner, err := os.ReadFile(filepath.Join(dir, stateOwnerFile))
	if err != nil || bytes.Contains(owner, []byte(initial.NodeSecret)) || bytes.Contains(owner, []byte(initial.MasterWS)) {
		t.Fatal("目录归属不应包含明文身份信息")
	}
	for _, kind := range []string{"node", "credentials", "master"} {
		other := initial
		var override string
		switch kind {
		case "node":
			other.NodeID++
		case "credentials":
			other.NodeSecret += "-changed"
		case "master":
			override = "wss://other.invalid/ws/agent"
		}
		next := open(other, override)
		if next.dataDir == dir {
			t.Fatalf("%s 未隔离目录", kind)
		}
		if _, err := next.loadOfflineConfig(); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s 继承了旧配置", kind)
		}
		if batches, err := next.replayIndex(); err != nil || len(batches) != 0 {
			t.Errorf("%s 继承了旧计费", kind)
		}
		if err := next.SaveConfig(&protocol.ConfigSyncPayload{NodeID: other.NodeID, Version: 12}); err != nil {
			t.Fatal(err)
		}
		if recovered, err := open(other, override).loadOfflineConfig(); err != nil || recovered.Version != 12 {
			t.Fatalf("%s 无法恢复独立目录", kind)
		}
	}
	back := open(initial, "")
	if got, err := back.loadOfflineConfig(); err != nil || got.Version != 11 {
		t.Fatal("切回原节点后丢失快照")
	}
	if batches, err := back.replayIndex(); err != nil || len(batches) != 1 || batches[0].id != batch.BatchID {
		t.Fatal("切回原节点后丢失计费批次")
	}
}

func TestOfflineNodeIdentityLegacy(t *testing.T) {
	for _, name := range []string{"previous", "registered", "changed", "retry", "embedded"} {
		t.Run(name, func(t *testing.T) {
			dir := queueTestDir(t)
			old := openOfflineStore(t, dir)
			c := nodeIdentityFixture(t)
			if err := old.SaveConfig(&protocol.ConfigSyncPayload{NodeID: c.NodeID, Version: 1}); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "registered":
				c.ScopedState = true
			case "changed":
				c.NodeID++
			case "retry":
				data, err := json.Marshal(protocol.TrafficReportPayload{NodeID: 8, Seq: 1, XrayBootID: "boot", BatchID: "retry"})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, deferredTrafficFileName), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			embedded := name == "embedded"
			got, err := old.forNode(&c, embedded, "")
			if err != nil {
				t.Fatal(err)
			}
			if (got.dataDir == dir) != (name == "previous" || embedded) {
				t.Fatal("旧数据目录归属不符")
			}
			if embedded {
				c.MasterWS = "ws://local.invalid:8888/ws/agent"
				again, err := old.forNode(&c, true, "")
				if err != nil || again.dataDir != dir {
					t.Fatal("内置节点变更端口后丢失离线数据")
				}
			}
			if name == "retry" {
				if _, err := os.Stat(filepath.Join(dir, deferredTrafficFileName)); err != nil {
					t.Fatal("其他节点的重试文件被清理")
				}
			}
		})
	}
}
