package client

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"

	"w-ui/pkg/protocol"
)

const (
	snapshotFileName        = "snapshot.json"
	pendingTrafficFileName  = "pending_traffic.json"
	deferredTrafficFileName = pendingTrafficFileName + ".retry"
	maxPendingBatches       = 240 // ~2 hours of 30s batches protects cheap VPS disks
)

// SnapshotStore atomically persists the last known-good ConfigSyncPayload and un-ACKed
// TrafficReport batches so Agent continues serving proxies & enforcing limits even if
// Master is temporarily unreachable or blocked.
type SnapshotStore struct {
	mu      sync.Mutex
	dataDir string
}

// NewSnapshotStore initializes the local offline-survival storage directory.
func NewSnapshotStore(dataDir string) (*SnapshotStore, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create agent data dir: %w", err)
	}
	return &SnapshotStore{dataDir: dataDir}, nil
}

// --- 仅余额等字段变化时继续共用原规则，改套餐时替换指针 ---
func upsertSnapshotUser(snap *protocol.ConfigSyncPayload, user protocol.UserPolicy) {
	for i := range snap.Users {
		if snap.Users[i].UserID != user.UserID {
			continue
		}
		old, next := snap.Users[i].QuotaRule, user.QuotaRule
		if old != nil && next != nil && old.Mode == next.Mode &&
			old.Multiplier == next.Multiplier && maps.Equal(old.Inbounds, next.Inbounds) {
			user.QuotaRule = old
		}
		snap.Users[i] = user
		return
	}
	snap.Users = append(snap.Users, user)
}

// SaveConfig atomically writes cfg to snapshot.json (temp + fsync + rename).
func (s *SnapshotStore) SaveConfig(cfg *protocol.ConfigSyncPayload) error {
	if cfg == nil {
		return errors.New("nil config snapshot")
	}
	b, err := json.MarshalIndent(cfg.WithQuotaGroups(), "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return atomicWriteFile(filepath.Join(s.dataDir, snapshotFileName), b)
}

// LoadConfig reads the persisted ConfigSyncPayload on startup (returns os.ErrNotExist if first boot).
func (s *SnapshotStore) LoadConfig() (*protocol.ConfigSyncPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(s.dataDir, snapshotFileName))
	if err != nil {
		return nil, err
	}
	var cfg protocol.ConfigSyncPayload
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("decode snapshot.json: %w", err)
	}
	return &cfg, nil
}

var errTrafficQueueFull = errors.New("计费队列已满，等待主控确认")

func hasBatchIdentity(batch *protocol.TrafficReportPayload) bool {
	return batch.BatchID != "" && batch.Seq > 0
}

func hasReplayIdentity(batch *protocol.TrafficReportPayload) bool {
	return batch.NodeID != 0 && batch.XrayBootID != "" && hasBatchIdentity(batch)
}

// EnqueueTrafficBatch appends an un-ACKed TrafficReport to the bounded offline replay queue.
func (s *SnapshotStore) EnqueueTrafficBatch(batch protocol.TrafficReportPayload) error {
	return s.enqueueTrafficBatch(batch, false)
}

// --- 已从计数器取出的批次可使用唯一的磁盘重试位，普通入队仍遵守原容量上限 ---
func (s *SnapshotStore) enqueueTrafficBatch(batch protocol.TrafficReportPayload, allowDefer bool) error {
	if !hasBatchIdentity(&batch) {
		return errors.New("计费批次缺少标识或序号")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	queue, err := s.readPendingLocked()
	if err != nil {
		return err
	}
	if i := trafficBatchIndex(queue, batch.BatchID); i >= 0 {
		if !reflect.DeepEqual(queue[i], batch) {
			return errors.New("同一计费批次标识对应不同数据")
		}
		return nil
	}
	busy, err := s.deferredPendingLocked()
	if err != nil {
		return err
	}
	if busy {
		return errTrafficQueueFull
	}
	if len(queue) >= maxPendingBatches {
		if !allowDefer {
			return errTrafficQueueFull
		}
		if !hasReplayIdentity(&batch) {
			return errors.New("待恢复的计费批次标识不完整")
		}
		data, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		return atomicWriteFile(filepath.Join(s.dataDir, deferredTrafficFileName), data)
	}
	return s.writePendingLocked(append(queue, batch))
}

func trafficBatchIndex(queue []protocol.TrafficReportPayload, id string) int {
	for i := range queue {
		if queue[i].BatchID == id {
			return i
		}
	}
	return -1
}

// --- 重试位占用时只查文件状态，不反复解析整条满队列 ---
func (s *SnapshotStore) deferredPending() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deferredPendingLocked()
}

func (s *SnapshotStore) deferredPendingLocked() (bool, error) {
	_, err := os.Stat(filepath.Join(s.dataDir, deferredTrafficFileName))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// PendingTrafficBatches returns a copy of all un-ACKed TrafficReport batches in FIFO order.
func (s *SnapshotStore) PendingTrafficBatches() ([]protocol.TrafficReportPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue, err := s.readPendingLocked()
	if err != nil || len(queue) >= maxPendingBatches {
		return queue, err
	}
	return s.commitTrafficLocked(queue, -1)
}

// AckTrafficBatch removes batchID from the offline replay queue once Master confirms persistence.
func (s *SnapshotStore) AckTrafficBatch(batchID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	queue, err := s.readPendingLocked()
	if err != nil {
		return err
	}
	i := trafficBatchIndex(queue, batchID)
	if i < 0 {
		return nil
	}
	_, err = s.commitTrafficLocked(queue, i)
	return err
}

// --- 主队列已写入、重试文件尚未清理时崩溃。先核对两份数据，再处理本次回执 ---
func readDeferredTraffic(path string, queue []protocol.TrafficReportPayload) (*protocol.TrafficReportPayload, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var retry protocol.TrafficReportPayload
	if err := json.Unmarshal(data, &retry); err != nil || !hasReplayIdentity(&retry) {
		return nil, errors.New("待恢复的计费批次无效，已保留原文件")
	}
	if i := trafficBatchIndex(queue, retry.BatchID); i >= 0 {
		if !reflect.DeepEqual(queue[i], retry) {
			return nil, errors.New("计费重试批次与主队列冲突，已保留原文件")
		}
		return nil, os.Remove(path)
	}
	return &retry, nil
}

// --- 确认旧批次和补入重试批次共用一次原子替换。ackIndex 为 -1 表示只做恢复 ---
func (s *SnapshotStore) commitTrafficLocked(queue []protocol.TrafficReportPayload, ackIndex int) ([]protocol.TrafficReportPayload, error) {
	path := filepath.Join(s.dataDir, deferredTrafficFileName)
	retry, err := readDeferredTraffic(path, queue)
	if err != nil {
		return nil, err
	}
	if ackIndex >= 0 {
		queue = slices.Delete(queue, ackIndex, ackIndex+1)
	} else if retry == nil {
		return queue, nil
	}
	if retry != nil {
		queue = append(queue, *retry)
	}
	if err := s.writePendingLocked(queue); err != nil {
		return nil, err
	}
	if retry != nil {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	return queue, nil
}

func (s *SnapshotStore) readPendingLocked() ([]protocol.TrafficReportPayload, error) {
	p := filepath.Join(s.dataDir, pendingTrafficFileName)
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var queue []protocol.TrafficReportPayload
	if err := json.Unmarshal(b, &queue); err != nil {
		var syntaxErr *json.SyntaxError
		if !errors.As(err, &syntaxErr) {
			return nil, fmt.Errorf("计费队列格式不兼容: %w", err)
		}
		return s.recoverTruncatedQueueLocked(p, b)
	}
	if queue == nil {
		return nil, errors.New("计费队列必须是 JSON 数组")
	}
	for i := range queue {
		if !hasBatchIdentity(&queue[i]) {
			return nil, fmt.Errorf("计费队列第 %d 项缺少标识或序号", i+1)
		}
	}
	return queue, nil
}

// recoverTruncatedQueueLocked 只恢复截断前完整的批次，避免跳过损坏记录后推进主控计费水位。
func (s *SnapshotStore) recoverTruncatedQueueLocked(path string, data []byte) ([]protocol.TrafficReportPayload, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return nil, errors.New("计费队列缺少数组起始标记，已保留原文件")
	}
	queue := make([]protocol.TrafficReportPayload, 0)
	for {
		var batch protocol.TrafficReportPayload
		err := dec.Decode(&batch)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("计费队列中段损坏，已保留原文件: %w", err)
		}
		if !hasReplayIdentity(&batch) {
			return nil, errors.New("计费批次标识不完整，已保留原文件")
		}
		queue = append(queue, batch)
	}

	// --- 先备份再原子替换。同一份损坏数据重试时复用备份名 ---
	backup := fmt.Sprintf("%s.corrupt-%x", path, sha256.Sum256(data))
	if err := atomicWriteFile(backup, data); err != nil {
		return nil, fmt.Errorf("备份截断的计费队列: %w", err)
	}
	if err := s.writePendingLocked(queue); err != nil {
		return nil, fmt.Errorf("写回恢复的计费队列: %w", err)
	}
	log.Printf("[agent] 计费队列被截断，已恢复 %d 个完整批次，原件备份为 %s", len(queue), filepath.Base(backup))
	return queue, nil
}

func (s *SnapshotStore) writePendingLocked(queue []protocol.TrafficReportPayload) error {
	b, err := json.Marshal(queue)
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(s.dataDir, pendingTrafficFileName), b)
}

func atomicWriteFile(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
