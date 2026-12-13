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
	"sync"

	"w-ui/pkg/protocol"
)

const (
	snapshotFileName       = "snapshot.json"
	pendingTrafficFileName = "pending_traffic.json"
	maxPendingBatches      = 240 // ~2 hours of 30s batches protects cheap VPS disks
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

// EnqueueTrafficBatch appends an un-ACKed TrafficReport to the bounded offline replay queue.
func (s *SnapshotStore) EnqueueTrafficBatch(batch protocol.TrafficReportPayload) error {
	if !hasBatchIdentity(&batch) {
		return errors.New("计费批次缺少标识或序号")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	queue, err := s.readPendingLocked()
	if err != nil {
		return err
	}
	if len(queue) >= maxPendingBatches {
		return errTrafficQueueFull
	}
	return s.writePendingLocked(append(queue, batch))
}

// PendingTrafficBatches returns a copy of all un-ACKed TrafficReport batches in FIFO order.
func (s *SnapshotStore) PendingTrafficBatches() ([]protocol.TrafficReportPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readPendingLocked()
}

// AckTrafficBatch removes batchID from the offline replay queue once Master confirms persistence.
func (s *SnapshotStore) AckTrafficBatch(batchID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	queue, err := s.readPendingLocked()
	if err != nil {
		return err
	}
	filtered := queue[:0]
	for _, b := range queue {
		if b.BatchID != batchID {
			filtered = append(filtered, b)
		}
	}
	if len(filtered) == len(queue) {
		return nil
	}
	return s.writePendingLocked(filtered)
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
		if batch.NodeID == 0 || batch.XrayBootID == "" || !hasBatchIdentity(&batch) {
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
