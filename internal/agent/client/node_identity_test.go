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

func TestOfflineNodeIdentityDamagedOwner(t *testing.T) {
	dir := queueTestDir(t)
	c := nodeIdentityFixture(t)
	id, err := c.stateID(false)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stateOwnerFile)
	for _, bad := range []string{"", id[:16], "x" + id[1:], id + "\n"} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := openOfflineStore(t, dir).forNode(&c, false, ""); err == nil || got != nil {
			t.Error("损坏的归属标记被当成了其他节点")
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != bad {
			t.Fatal("异常归属标记被覆盖")
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("归属不明时创建了新目录")
	}
}

func TestOfflineNodeIdentityLegacyReadFailure(t *testing.T) {
	for _, name := range []string{snapshotFileName, pendingTrafficFileName, deferredTrafficFileName} {
		t.Run(name, func(t *testing.T) {
			dir := queueTestDir(t)
			c := nodeIdentityFixture(t)
			path := filepath.Join(dir, name)
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			store := openOfflineStore(t, dir)
			if got, err := store.forNode(&c, false, ""); err == nil || got != nil {
				t.Fatal("旧数据不可读时仍然绑定目录")
			}
			if _, err := os.Lstat(filepath.Join(dir, stateOwnerFile)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("核对失败时不应写入归属标记")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if got, err := store.forNode(&c, false, ""); err != nil || got.dataDir != dir {
				t.Fatalf("读取恢复后未能绑定原目录: %v", err)
			}
		})
	}
}

func TestOfflineNodeIdentityClaim(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	c := nodeIdentityFixture(t)
	path := filepath.Join(dir, stateOwnerFile)
	first, err := c.stateID(false)
	if err != nil {
		t.Fatal(err)
	}
	c.NodeID++
	second, err := c.stateID(false)
	if err != nil {
		t.Fatal(err)
	}
	// --- 同一目录只能发布一个完整标记，失败的一方不能覆盖或删除它 ---
	result := make(chan error, 1)
	go func() {
		result <- store.claimState(path, first)
	}()
	secondErr := store.claimState(path, second)
	firstErr := <-result
	winner := first
	if errors.Is(firstErr, os.ErrExist) && secondErr == nil {
		winner = second
	} else if firstErr != nil || !errors.Is(secondErr, os.ErrExist) {
		t.Fatalf("并发绑定结果异常: %v, %v", firstErr, secondErr)
	}
	if got, err := readStateOwner(path); err != nil || string(got) != winner {
		t.Fatal("原归属标记被替换")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("绑定后残留临时文件")
	}
}

func TestOfflineNodeIdentityOverrideRetry(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	c := nodeIdentityFixture(t)
	if err := store.SaveConfig(&protocol.ConfigSyncPayload{NodeID: c.NodeID, Version: 1}); err != nil {
		t.Fatal(err)
	}
	// --- 更换主控时首次绑定失败，同一份凭据重试仍不能认领旧快照 ---
	path := filepath.Join(dir, stateOwnerFile)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	override := c.MasterWS + "/next"
	if _, err := store.forNode(&c, false, override); err == nil {
		t.Fatal("异常标记未中止绑定")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	next, err := store.forNode(&c, false, override)
	if err != nil || next.dataDir == dir || c.MasterWS != override {
		t.Fatalf("更换主控后没有独立保存节点数据: %v", err)
	}
	if err := next.SaveConfig(&protocol.ConfigSyncPayload{NodeID: c.NodeID, Version: 2}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.forNode(&c, false, override)
	if err != nil || reopened.dataDir != next.dataDir {
		t.Fatalf("根目录标记损坏影响了已隔离节点: %v", err)
	}
	if cfg, err := reopened.loadOfflineConfig(); err != nil || cfg.Version != 2 {
		t.Fatal("独立目录中的配置未恢复")
	}
}

func TestOfflineNodeIdentityLegacyTruncation(t *testing.T) {
	dir := queueTestDir(t)
	c := nodeIdentityFixture(t)
	store := openOfflineStore(t, dir)
	batch := protocol.TrafficReportPayload{NodeID: c.NodeID, Seq: 1, XrayBootID: "boot", BatchID: "pending"}
	raw, err := json.Marshal([]protocol.TrafficReportPayload{batch})
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] = ','
	path := filepath.Join(dir, pendingTrafficFileName)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	bound, err := store.forNode(&c, false, "")
	if err != nil || bound.dataDir != dir {
		t.Fatalf("已确认归属的截断队列未保留在原目录: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, got) {
		t.Fatal("绑定期间不应提前修复截断队列")
	}
	if records, err := bound.replayIndex(); err != nil || len(records) != 1 || records[0].id != batch.BatchID {
		t.Fatalf("绑定后无法恢复完整的计费批次: %v", err)
	}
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
