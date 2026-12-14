package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"w-ui/internal/core"
	"w-ui/internal/testutil"
	"w-ui/pkg/protocol"
)

// --- 仅用于生成完整的离线队列测试数据 ---
func (s *SnapshotStore) writePendingLocked(queue []protocol.TrafficReportPayload) error {
	b, err := json.Marshal(queue)
	if err != nil {
		return err
	}
	s.queue = trafficIndex{}
	return atomicWriteFile(filepath.Join(s.dataDir, pendingTrafficFileName), b)
}

func queueTestDir(t *testing.T) string {
	t.Helper()
	return testutil.TempDir(t)
}

// --- 一次写入满队列，避免用逐批重写的方式准备测试数据 ---
func fullTrafficQueue(t *testing.T, dir string) *SnapshotStore {
	t.Helper()
	s, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	queue := make([]protocol.TrafficReportPayload, maxPendingBatches)
	for i := range queue {
		queue[i] = protocol.TrafficReportPayload{
			NodeID: 7, XrayBootID: "older", Seq: int64(i + 1), BatchID: strconv.Itoa(i + 1), NICDeltaBytes: 1,
		}
	}
	if err := s.writePendingLocked(queue); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSnapshotDeferredTrafficCommit(t *testing.T) {
	dir := queueTestDir(t)
	s := fullTrafficQueue(t, dir)
	batch := protocol.TrafficReportPayload{
		NodeID: 7, XrayBootID: "older", Seq: maxPendingBatches + 1, BatchID: "last",
		StatDate: "2026-01-01", CapturedAtUnixMS: 1234, ProxyBytes: 18, ChainBytes: 2,
		UserDeltas: []protocol.UserTrafficDelta{{UserID: 2, InboundID: 3, UpBytes: 17, DownBytes: 3}},
	}
	if err := s.enqueueTrafficBatch(batch, queueDrained); err != nil {
		t.Fatal(err)
	}
	other := batch
	other.BatchID = "newer"
	other.Seq++
	if err := s.enqueueTrafficBatch(other, queueDrained); !errors.Is(err, errTrafficQueueFull) {
		t.Fatalf("不能覆盖已有的重试批次: %v", err)
	}
	retryPath := filepath.Join(dir, deferredTrafficFileName)
	saved, err := os.ReadFile(retryPath)
	if err != nil {
		t.Fatal(err)
	}
	// --- 提交失败必须同时保留队首和等待补入的批次 ---
	blocker := filepath.Join(dir, pendingTrafficFileName+".tmp")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTrafficBatch("1"); err == nil {
		t.Fatal("主队列未写入却返回成功")
	}
	if pending, err := s.PendingTrafficBatches(); err != nil || len(pending) != maxPendingBatches || pending[0].BatchID != "1" {
		t.Fatalf("写入失败导致队首丢失: %v", err)
	}
	if data, err := os.ReadFile(retryPath); err != nil || !bytes.Equal(data, saved) {
		t.Fatal("重试批次被修改")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTrafficBatch("1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(retryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("重试文件应在提交后清除")
	}
	pending, err := s.PendingTrafficBatches()
	if err != nil || len(pending) != maxPendingBatches || !reflect.DeepEqual(pending[len(pending)-1], batch) {
		t.Fatalf("补入批次内容变化: %v", err)
	}

	// --- 模拟主队列已落盘、旧文件尚未删除时中断，确认最后一批不能使它重新入队 ---
	if err := os.WriteFile(retryPath, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.AckTrafficBatch(batch.BatchID); err != nil {
		t.Fatal(err)
	}
	pending, err = reopened.PendingTrafficBatches()
	if err != nil || len(pending) != maxPendingBatches-1 || slices.ContainsFunc(pending, func(b protocol.TrafficReportPayload) bool { return b.BatchID == batch.BatchID }) {
		t.Fatalf("恢复时重复补入: %v", err)
	}
}

func TestSnapshotDeferredTrafficConflict(t *testing.T) {
	dir := queueTestDir(t)
	s, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	batch := protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "boot", Seq: 1, BatchID: "original", ProxyBytes: 9}
	for range 2 {
		if err := s.EnqueueTrafficBatch(batch); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.PendingTrafficBatches(); err != nil || len(got) != 1 {
		t.Fatalf("重复入队: %v", err)
	}
	batch.ProxyBytes++
	if err := s.EnqueueTrafficBatch(batch); err == nil {
		t.Fatal("同一标识的数据冲突被忽略")
	}
	conflict, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	retryPath := filepath.Join(dir, deferredTrafficFileName)
	for _, data := range [][]byte{conflict, []byte("{"), []byte("{}")} {
		if err := os.WriteFile(retryPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.AckTrafficBatch(batch.BatchID); err == nil {
			t.Fatal("异常重试数据未报告")
		}
		if got, err := os.ReadFile(retryPath); err != nil || !bytes.Equal(got, data) {
			t.Fatal("异常文件未保留")
		}
	}
	if err := os.Remove(retryPath); err != nil {
		t.Fatal(err)
	}
	if got, err := s.PendingTrafficBatches(); err != nil || len(got) != 1 || got[0].ProxyBytes != 9 {
		t.Fatal("原队列未保留")
	}
}

func TestSnapshotQuotaAckOfflineRecovery(t *testing.T) {
	dir := queueTestDir(t)
	store, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	u := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true, QuotaRule: &protocol.QuotaRule{Multiplier: 2}}
	cfg := &protocol.ConfigSyncPayload{Users: []protocol.UserPolicy{u}}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	restore := func(wantBlocked bool) *core.PolicyEnforcer {
		t.Helper()
		cfg, err = store.loadOfflineConfig()
		if err != nil {
			t.Fatal(err)
		}
		e := core.NewPolicyEnforcer(core.NewTrafficTracker())
		e.SyncUsers(cfg.Users, cfg.BlockedUsers)
		h, err := e.AcquireSession(u.UUID, 1, "", false, nil)
		if wantBlocked {
			if err != core.ErrUserBlocked {
				t.Fatalf("离线恢复丢失阻断: %v", err)
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			h.Release()
		}
		return e
	}
	e := restore(false)
	ack := &protocol.TrafficAckPayload{OK: true, QuotaRemaining: map[uint]int64{1: -1}, QuotaBilled: map[uint]int64{1: 24}}
	changed, disconnect := e.ApplyQuotaAck(ack, cfg)
	disconnect()
	if !changed || !e.IsBlockedUUID(u.UUID) {
		t.Fatal("负余额未生效")
	}
	// --- 临时文件位置不可写时，原快照必须仍可读取，重试再提交新状态 ---
	blocker := filepath.Join(dir, snapshotFileName+".tmp")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveConfig(cfg); err == nil {
		t.Fatal("未报告写入失败")
	}
	if old, err := store.LoadConfig(); err != nil || old.Users[0].QuotaRemainingBytes != 0 {
		t.Fatal("写入失败损坏原快照")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	e = restore(true)
	ack.QuotaRemaining[1] = 12
	changed, disconnect = e.ApplyQuotaAck(ack, cfg)
	disconnect()
	if !changed || e.IsBlockedUUID(u.UUID) {
		t.Fatal("恢复正余额后仍被阻断")
	}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	restore(false)
	if cfg.Users[0].QuotaBilledBytes != 24 || cfg.Users[0].QuotaRemainingBytes != 12 {
		t.Fatal("恢复后两种余额不一致")
	}
	// --- 离线启动即使读到正余额，也不能恢复过期账号。增量续期后再写入新的快照 ---
	updateExpiry := func(at time.Time) {
		t.Helper()
		policy := cfg.Users[0]
		policy.ExpiresAt = at
		applyUserDeltaToConfig(cfg, protocol.UserDeltaPayload{Action: protocol.UserDeltaUpsert, User: policy})
		if err := store.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
	}
	updateExpiry(time.Now().UTC().Add(-time.Hour))
	restore(true)
	updateExpiry(time.Now().UTC().Add(time.Hour))
	restore(false)
}

func TestSnapshotStoreRecoversCompleteBatchesBeforeTruncation(t *testing.T) {
	dir := queueTestDir(t)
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

func TestSnapshotTruncatedCheckpoint(t *testing.T) {
	store, queue := checkpointQueue(t)
	path := filepath.Join(store.dataDir, pendingTrafficFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// --- 旧版额外字段参与进度摘要。修复尾部时必须保留每条完整记录的原始字节 ---
	raw = bytes.Replace(raw, []byte(`[{`), []byte(`[{"legacy":true, `), 1)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.AckTrafficBatch(queue[0].BatchID); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, int64(len(raw)-1)); err != nil {
		t.Fatal(err)
	}
	restarted := openOfflineStore(t, store.dataDir)
	index, err := restarted.replayIndex()
	if err != nil || len(index) != len(queue)-1 || index[0].id != queue[1].BatchID {
		t.Fatalf("恢复后已确认的队首重新进入重放队列，剩余 %d 批: %v", len(index), err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("修复改写了完整的历史批次: %v", err)
	}
}

func TestSnapshotTruncatedRecoveryGuards(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	path := filepath.Join(dir, pendingTrafficFileName)
	raw := []byte(`[{"node_id":1,"xray_boot_id":"offline","batch_id":"first","seq":1},`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	check := func(want []byte) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("恢复中止时主文件被改写: %v", err)
		}
	}
	backup := fmt.Sprintf("%s.corrupt-%x", pendingTrafficFileName, sha256.Sum256(raw))
	restore := blockQueueWrites(t, dir, backup)
	if _, err := store.replayIndex(); err == nil {
		t.Fatal("备份失败后仍发布了索引")
	}
	check(raw)
	restore()

	// --- 扫描后另一个写入者已完成队列替换，不能按旧边界截掉新数据 ---
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	records, err := store.scanTrafficQueue(path)
	if err == nil || len(records) != 1 {
		t.Fatalf("缺少截断前的完整记录: %v", err)
	}
	next := append(bytes.Clone(raw), `{"node_id":1,"xray_boot_id":"offline","batch_id":"next","seq":2}]`...)
	if err := atomicWriteFile(path, next); err != nil {
		t.Fatal(err)
	}
	if err := store.recoverTruncatedQueueLocked(path, info, records); err == nil {
		t.Fatal("队列已被替换却未中止恢复")
	}
	check(next)
}

func BenchmarkTruncatedTrafficRecovery(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, pendingTrafficFileName)
	rows := make([]protocol.UserTrafficDelta, 2048)
	queue := make([]protocol.TrafficReportPayload, 48)
	for i := range queue {
		queue[i] = protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: strconv.Itoa(i + 1), Seq: int64(i + 1), UserDeltas: rows}
	}
	raw, err := json.Marshal(queue)
	if err != nil {
		b.Fatal(err)
	}
	raw = raw[:len(raw)-1]
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		if err := os.WriteFile(path, raw, 0600); err != nil {
			b.Fatal(err)
		}
		store, err := NewSnapshotStore(dir)
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if got, err := store.replayIndex(); err != nil || len(got) != len(queue) {
			b.Fatalf("恢复了 %d 批: %v", len(got), err)
		}
	}
}

func TestSnapshotStorePreservesIncompatibleQueue(t *testing.T) {
	dir := queueTestDir(t)
	st, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, pendingTrafficFileName)
	for _, data := range []string{
		`[{"seq":"unknown"}]`, "null", "[null]", `{"batches":[]}`,
		`[{"batch_id":"older","seq":1},`,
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

func TestSnapshotTrafficOrderReplay(t *testing.T) {
	first := protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "a", Seq: 3, BatchID: "first"}
	restart := protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "b", Seq: 1, BatchID: "restart"}
	for _, last := range []protocol.TrafficReportPayload{
		{NodeID: 7, XrayBootID: "b", Seq: 2, BatchID: "first", ProxyBytes: 10},
		{NodeID: 7, XrayBootID: "a", Seq: 3, BatchID: "equal"},
		{NodeID: 7, XrayBootID: "a", Seq: 2, BatchID: "older"},
	} {
		t.Run(last.BatchID, func(t *testing.T) {
			dir := queueTestDir(t)
			store := openOfflineStore(t, dir)
			if err := store.writePendingLocked([]protocol.TrafficReportPayload{first, restart, last}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, pendingTrafficFileName)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			store = openOfflineStore(t, dir)
			new(replayWindow).flushPendingTraffic(t.Context(), store, func(*protocol.Envelope) error {
				t.Fatal("发现冲突前已发送计费批次")
				return nil
			})
			if err := store.AckTrafficBatch(first.BatchID); err == nil {
				t.Fatal("冲突队列仍可确认")
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Fatal("冲突队列原件被修改")
			}
		})
	}
}

func TestSnapshotTrafficOrderEnqueue(t *testing.T) {
	dir := queueTestDir(t)
	store := openOfflineStore(t, dir)
	valid := []protocol.TrafficReportPayload{
		{NodeID: 7, XrayBootID: "a", Seq: 3, BatchID: "first"},
		{NodeID: 7, XrayBootID: "b", Seq: 1, BatchID: "restart"},
		{NodeID: 7, XrayBootID: "a", Seq: 5, BatchID: "gap"},
	}
	for _, batch := range valid {
		if err := store.EnqueueTrafficBatch(batch); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.EnqueueTrafficBatch(valid[0]); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueTrafficBatch(protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "a", Seq: 4, BatchID: "late"}); err == nil {
		t.Fatal("允许向队尾追加倒序批次")
	}
	checkRestartedQueue(t, dir, valid)
}

func TestSnapshotTrafficOrderCheckpoint(t *testing.T) {
	store, queue := checkpointQueue(t)
	if err := store.AckTrafficBatch(queue[0].BatchID); err != nil {
		t.Fatal(err)
	}
	store = checkRestartedQueue(t, store.dataDir, queue[1:])
	if err := store.EnqueueTrafficBatch(queue[0]); err != nil {
		t.Fatalf("已确认的原批次应可安全重试: %v", err)
	}
	conflict := queue[0]
	conflict.Seq = queue[len(queue)-1].Seq + 1
	if err := store.EnqueueTrafficBatch(conflict); err == nil {
		t.Fatal("允许复用进度文件已确认的批次标识")
	}
	checkRestartedQueue(t, store.dataDir, queue[1:])
}

func TestSnapshotTrafficOrderDeferred(t *testing.T) {
	dir := queueTestDir(t)
	store := fullTrafficQueue(t, dir)
	retry := protocol.TrafficReportPayload{NodeID: 7, XrayBootID: "older", Seq: maxPendingBatches + 2, BatchID: "retry"}
	if err := store.enqueueTrafficBatch(retry, queueDrained); err != nil {
		t.Fatal(err)
	}
	last := retry
	last.Seq--
	last.BatchID = "last"
	if err := store.enqueueTrafficBatch(last, queueShutdown); err == nil {
		t.Fatal("停机批次序号早于重试批次却写入成功")
	}
	if got, err := store.PendingTrafficBatches(); err != nil || len(got) != maxPendingBatches {
		t.Fatalf("冲突时不应提前合并重试批次: %v", err)
	}

	// --- 模拟重启时重试文件与主队列末批序号冲突 ---
	last.Seq--
	data, err := json.Marshal(last)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, deferredTrafficFileName)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store = openOfflineStore(t, dir)
	if _, err := store.replayIndex(); err == nil {
		t.Fatal("满队列重放前未检查重试文件")
	}
	if err := store.AckTrafficBatch("1"); err == nil {
		t.Fatal("冲突重试批次被并入主队列")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
		t.Fatal("冲突重试文件未保留")
	}
}

func TestSnapshotTrafficIndexFileChanges(t *testing.T) {
	store, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	batch := protocol.TrafficReportPayload{BatchID: "one", Seq: 1}
	if err := store.EnqueueTrafficBatch(batch); err != nil {
		t.Fatal(err)
	}
	original := store.queue.records[0]
	path := filepath.Join(store.dataDir, pendingTrafficFileName)
	changed := []byte(`[{"batch_id":"one","seq":2}]`)
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.replayPayload(original); err == nil {
		t.Fatal("旧索引不应重放同名新数据")
	}
	if err := store.EnqueueTrafficBatch(batch); err == nil {
		t.Fatal("同名不同数据不应判为重复入队")
	}
	// --- 模拟外部原地修改，长度相同且时间戳未变 ---
	modified := bytes.Replace(changed, []byte("2"), []byte("3"), 1)
	if err := os.WriteFile(path, modified, 0o600); err != nil {
		t.Fatal(err)
	}
	store.queue.info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.replayPayload(store.queue.records[0]); err == nil {
		t.Fatal("摘要不匹配时不能发送")
	}
	if err := store.AckTrafficBatch("one"); err == nil {
		t.Fatal("摘要不匹配时不能删除批次")
	}
	if err := store.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: "two", Seq: 4}); err == nil {
		t.Fatal("摘要不匹配时不能覆盖原文件")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, modified) {
		t.Fatalf("原文件未保留: %v", err)
	}
}

// --- 用同一份大队列验证确认进度与主文件的提交顺序 ---
func checkpointQueue(t *testing.T) (*SnapshotStore, []protocol.TrafficReportPayload) {
	t.Helper()
	store, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	queue := make([]protocol.TrafficReportPayload, 6)
	rows := make([]protocol.UserTrafficDelta, 512)
	for i := range queue {
		queue[i] = protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: strconv.Itoa(i + 1), Seq: int64(i + 1), UserDeltas: rows}
	}
	if err := store.writePendingLocked(queue); err != nil {
		t.Fatal(err)
	}
	return store, queue
}

func checkRestartedQueue(t *testing.T, dir string, want []protocol.TrafficReportPayload) *SnapshotStore {
	t.Helper()
	reopened, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.PendingTrafficBatches()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("重启后队列不符，得到 %d 批，预期 %d 批: %v", len(got), len(want), err)
	}
	return reopened
}

func TestSnapshotCheckpointDrain(t *testing.T) {
	store, queue := checkpointQueue(t)
	path := filepath.Join(store.dataDir, pendingTrafficFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, batch := range queue {
		if err := store.AckTrafficBatch(batch.BatchID); err != nil {
			t.Fatal(err)
		}
		store = checkRestartedQueue(t, store.dataDir, queue[i+1:])
		if i < len(queue)-1 {
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Fatalf("第 %d 批提前改写了主文件: %v", i+1, err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(store.dataDir, trafficAckFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("队列清空后应清除进度文件")
	}
}

func TestSnapshotCheckpointWriteFailure(t *testing.T) {
	store, queue := checkpointQueue(t)
	if err := store.AckTrafficBatch("1"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{trafficAckFileName, pendingTrafficFileName} {
		if err := os.Mkdir(filepath.Join(store.dataDir, name+".tmp"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.AckTrafficBatch("1"); err != nil {
		t.Fatalf("重复确认不应写盘: %v", err)
	}
	for _, id := range []string{"2", "4"} {
		if err := store.AckTrafficBatch(id); err == nil {
			t.Fatal("确认进度或主文件无法写入时不应返回成功")
		}
		checkRestartedQueue(t, store.dataDir, queue[1:])
	}
}

func TestSnapshotCheckpointStaleAndCorrupt(t *testing.T) {
	store, queue := checkpointQueue(t)
	if err := store.AckTrafficBatch("1"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.dataDir, trafficAckFileName)
	saved, err := os.ReadFile(path)
	if err != nil || len(saved) != trafficAckSize {
		t.Fatalf("缺少确认进度: %v", err)
	}
	changed := bytes.Clone(saved)
	changed[3]++
	for _, data := range [][]byte{saved[:3], changed, append(bytes.Clone(saved), 0)} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		checkRestartedQueue(t, store.dataDir, queue)
	}
	// --- 即使首批相同，主文件后半部分发生变化也不能复用旧进度 ---
	queue[5].ProxyBytes++
	if err := store.writePendingLocked(queue); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	checkRestartedQueue(t, store.dataDir, queue)
}

func TestSnapshotCheckpointCompaction(t *testing.T) {
	store, queue := checkpointQueue(t)
	if err := store.AckTrafficBatch("1"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.dataDir, trafficAckFileName)
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// --- 乱序确认只删除目标批次，同时合并已确认的前缀 ---
	if err := store.AckTrafficBatch("4"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("合并后进度未清理")
	}
	// --- 模拟主文件已替换但尚未清理旧进度时重启 ---
	if err := os.WriteFile(path, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	want := slices.Delete(slices.Clone(queue[1:]), 2, 3)
	store = checkRestartedQueue(t, store.dataDir, want)
	if err := store.AckTrafficBatch("2"); err != nil {
		t.Fatal(err)
	}
	next := protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: "7", Seq: 7}
	if err := store.EnqueueTrafficBatch(next); err != nil {
		t.Fatal(err)
	}
	checkRestartedQueue(t, store.dataDir, append(want[1:], next))
}

func TestSnapshotCheckpointResumeWithRetry(t *testing.T) {
	store, queue := checkpointQueue(t)
	if err := store.AckTrafficBatch("1"); err != nil {
		t.Fatal(err)
	}
	retry := protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: "last", Seq: 7}
	data, err := json.Marshal(retry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.dataDir, deferredTrafficFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.AckTrafficBatch("2"); err != nil {
		t.Fatal(err)
	}
	store = checkRestartedQueue(t, store.dataDir, append(queue[2:], retry))
	var sent []string
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{}, 1)
	replayBilling(ctx, store, ready, func(env *protocol.Envelope) error {
		sent = append(sent, env.ID)
		if err := store.ackTrafficBatch(env.ID, ready); err != nil {
			t.Fatal(err)
		}
		if env.ID == retry.BatchID {
			cancel()
		}
		return nil
	})
	if !slices.Equal(sent, []string{"3", "4", "5", "6", "last"}) {
		t.Fatalf("恢复时批次顺序错误: %v", sent)
	}
	checkRestartedQueue(t, store.dataDir, queue[:0])
}

// --- 用真实队列格式模拟重试文件落盘后各个可能的中断位置 ---
func TestSnapshotAppendRestart(t *testing.T) {
	first := protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: "first", Seq: 1}
	next := protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: "next", Seq: 2, ProxyBytes: 23}
	raw, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	base, err := json.Marshal([]protocol.TrafficReportPayload{first})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, suffix string }{
		{"staged", "]"}, {"comma", ","}, {"partial", "," + string(raw[:len(raw)/2])},
		{"missingEnd", "," + string(raw)}, {"complete", "," + string(raw) + "]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := queueTestDir(t)
			if err := os.WriteFile(filepath.Join(dir, pendingTrafficFileName), append(bytes.Clone(base[:len(base)-1]), tc.suffix...), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, deferredTrafficFileName), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			store, err := NewSnapshotStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			if busy, err := store.deferredPending(); err != nil || busy {
				t.Fatalf("离线恢复后重试位仍被占用: %v", err)
			}
			checkRestartedQueue(t, dir, []protocol.TrafficReportPayload{first, next})
		})
	}
}

func TestSnapshotAppendLargeQueue(t *testing.T) {
	store, err := NewSnapshotStore(queueTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	first := protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: "first", Seq: 1, UserDeltas: make([]protocol.UserTrafficDelta, 80000)}
	next := protocol.TrafficReportPayload{NodeID: 1, XrayBootID: "offline", BatchID: "next", Seq: 2, ProxyBytes: 33}
	if err := store.EnqueueTrafficBatch(first); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.dataDir, pendingTrafficFileName)
	before, err := os.ReadFile(path)
	if err != nil || len(before) < trafficAppendMinSize {
		t.Fatalf("主队列未达到追加阈值: %d, %v", len(before), err)
	}
	// --- 重试文件写入失败，必须保留未修改的主队列 ---
	blocker := filepath.Join(store.dataDir, deferredTrafficFileName+".tmp")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueTrafficBatch(next); err == nil {
		t.Fatal("重试文件不可写时不应追加")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(before, got) {
		t.Fatalf("主文件意外变化: %v", err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	// --- 禁止整文件重写，确认新批次可以独立追加并立即读取 ---
	if err := os.Mkdir(path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.EnqueueTrafficBatch(next); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(store.dataDir, deferredTrafficFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("追加成功后重试文件仍存在")
	}
	checkRestartedQueue(t, store.dataDir, []protocol.TrafficReportPayload{first, next})
	// --- 新批次过大时不双写，队首已确认时也必须先合并进度 ---
	large, err := encodeTraffic(&first)
	if err != nil {
		t.Fatal(err)
	}
	if store.queue.canAppend(store.queue.records, large) {
		t.Fatal("新批次大于原队列一半时不应双写")
	}
	if err := store.AckTrafficBatch(first.BatchID); err != nil {
		t.Fatal(err)
	}
	last := next
	last.Seq, last.BatchID = 3, "last"
	if err := store.EnqueueTrafficBatch(last); err == nil {
		t.Fatal("主文件合并被阻止时不能直接追加")
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueTrafficBatch(last); err != nil {
		t.Fatal(err)
	}
	checkRestartedQueue(t, store.dataDir, []protocol.TrafficReportPayload{next, last})
}

func TestSnapshotAppendRestoreTail(t *testing.T) {
	path := filepath.Join(queueTestDir(t), pendingTrafficFileName)
	base := []byte(`[{"batch_id":"old","seq":1}]`)
	if err := os.WriteFile(path, append(bytes.Clone(base[:len(base)-1]), `,{"batch_id":"partial"`...), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(restoreTrafficTail(f, int64(len(base))), f.Close()); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, base) {
		t.Fatalf("还原后队列与原件不一致: %v", err)
	}
}

func TestSnapshotSharedQuotaRules(t *testing.T) {
	st, err := NewSnapshotStore(queueTestDir(t))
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
	st, err := NewSnapshotStore(queueTestDir(t))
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
