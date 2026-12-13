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
	"runtime"
	"slices"
	"sync"
	"syscall"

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
	queue   trafficIndex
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
	return s.enqueueTrafficBatch(batch, queueRegular)
}

type queueMode uint8

const (
	queueRegular  queueMode = iota
	queueDrained            // 已提取的计数可以使用磁盘重试位
	queueShutdown           // 停机时允许主队列多收一批，为尾流量腾出重试位
)

// --- 写入中断后重试同一批次时，主队列和重试位都必须核对完整数据 ---
func checkTrafficRetry(stored, batch *protocol.TrafficReportPayload) error {
	if !reflect.DeepEqual(stored, batch) {
		return errors.New("同一计费批次标识对应不同数据")
	}
	return nil
}

func (s *SnapshotStore) enqueueTrafficBatch(batch protocol.TrafficReportPayload, mode queueMode) error {
	if !hasBatchIdentity(&batch) {
		return errors.New("计费批次缺少标识或序号")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	queue, err := s.pendingIndexLocked()
	if err != nil {
		return err
	}
	if i := trafficBatchIndex(queue, batch.BatchID); i >= 0 {
		var stored protocol.TrafficReportPayload
		if err := s.decodeTrafficLocked(queue[i], &stored); err != nil {
			return err
		}
		return checkTrafficRetry(&stored, &batch)
	}
	if len(queue) >= maxPendingBatches {
		if mode == queueRegular {
			return errTrafficQueueFull
		}
		if !hasReplayIdentity(&batch) {
			return errors.New("待恢复的计费批次标识不完整")
		}
		path := filepath.Join(s.dataDir, deferredTrafficFileName)
		retry, err := s.readDeferredTraffic(path, queue)
		if err != nil {
			return err
		}
		if retry != nil {
			if retry.BatchID == batch.BatchID {
				return checkTrafficRetry(retry, &batch)
			}
			if mode != queueShutdown || len(queue) > maxPendingBatches {
				return errTrafficQueueFull
			}
			// --- 先原子提交旧重试批次，再替换重试位。中断后由批次标识去重 ---
			add, err := encodeTraffic(retry)
			if err != nil {
				return err
			}
			if _, err := s.rewriteTrafficLocked(queue, -1, add); err != nil {
				return err
			}
		}
		data, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		return atomicWriteFile(path, data)
	}
	add, err := encodeTraffic(&batch)
	if err != nil {
		return err
	}
	if s.queue.canAppend(queue, add) {
		return s.appendTrafficLocked(queue, add)
	}
	_, err = s.rewriteTrafficLocked(queue, -1, add)
	return err
}

func trafficBatchIndex(queue []trafficRecord, id string) int {
	return slices.IndexFunc(queue, func(r trafficRecord) bool { return r.id == id })
}

// --- 追加中断时先补入上次已落盘的批次，离线期间也能继续采集 ---
func (s *SnapshotStore) deferredPending() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if busy, err := s.deferredPendingLocked(); err != nil || !busy {
		return busy, err
	}
	if _, err := s.pendingIndexLocked(); err != nil {
		return true, err
	}
	return s.deferredPendingLocked()
}

func (s *SnapshotStore) deferredPendingLocked() (bool, error) {
	_, err := os.Stat(filepath.Join(s.dataDir, deferredTrafficFileName))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// PendingTrafficBatches 返回独立的批次副本，按入队顺序排列。
func (s *SnapshotStore) PendingTrafficBatches() ([]protocol.TrafficReportPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue, err := s.pendingIndexLocked()
	if err != nil || queue == nil {
		return nil, err
	}
	batches := make([]protocol.TrafficReportPayload, len(queue))
	f, err := os.Open(filepath.Join(s.dataDir, pendingTrafficFileName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var buf []byte
	for i, r := range queue {
		buf, err = r.read(f, buf)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(buf, &batches[i]); err != nil {
			return nil, err
		}
	}
	return batches, nil
}

// --- 每次提交都会生成独立索引，重放期间可以安全地保留旧索引 ---
func (s *SnapshotStore) pendingIndexLocked() ([]trafficRecord, error) {
	queue, err := s.trafficIndexLocked()
	if err != nil || len(queue) >= maxPendingBatches {
		return queue, err
	}
	return s.commitTrafficLocked(queue, -1)
}

// AckTrafficBatch removes batchID from the offline replay queue once Master confirms persistence.
func (s *SnapshotStore) AckTrafficBatch(batchID string) error {
	return s.ackTrafficBatch(batchID, nil)
}

// --- 只有回执已落盘、队列实际前进后才通知发送方。重复回执和提交失败不释放位置 ---
func (s *SnapshotStore) ackTrafficBatch(batchID string, ready chan<- struct{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	queue, err := s.trafficIndexLocked()
	if err != nil {
		return err
	}
	i := trafficBatchIndex(queue, batchID)
	if i < 0 {
		return nil
	}
	if _, err := s.commitTrafficLocked(queue, i); err != nil {
		return err
	}
	notifyBilling(ready)
	return nil
}

func notifyBilling(ready chan<- struct{}) {
	select {
	case ready <- struct{}{}:
	default:
	}
}

// --- 主队列已写入、重试文件尚未清理时崩溃。先核对两份数据，再处理本次回执 ---
func (s *SnapshotStore) readDeferredTraffic(path string, queue []trafficRecord) (*protocol.TrafficReportPayload, error) {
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
		var stored protocol.TrafficReportPayload
		if err := s.decodeTrafficLocked(queue[i], &stored); err != nil {
			return nil, err
		}
		if err := checkTrafficRetry(&stored, &retry); err != nil {
			return nil, fmt.Errorf("计费重试批次与主队列冲突，已保留原文件: %w", err)
		}
		return nil, os.Remove(path)
	}
	return &retry, nil
}

// --- 确认旧批次和补入重试批次共用一次原子替换。ackIndex 为 -1 表示只做恢复 ---
func (s *SnapshotStore) commitTrafficLocked(queue []trafficRecord, ackIndex int) ([]trafficRecord, error) {
	path := filepath.Join(s.dataDir, deferredTrafficFileName)
	retry, err := s.readDeferredTraffic(path, queue)
	if err != nil || (ackIndex < 0 && retry == nil) {
		return queue, err
	}
	if ackIndex == 0 && retry == nil && len(queue) > 1 && s.queue.useCheckpoint() {
		return s.checkpointHeadLocked(queue)
	}
	add, err := encodeTraffic(retry)
	if err != nil {
		return nil, err
	}
	next, err := s.rewriteTrafficLocked(queue, ackIndex, add)
	if err == nil && retry != nil {
		err = os.Remove(path)
	}
	return next, err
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
	s.queue = trafficIndex{}
	return atomicWriteFile(filepath.Join(s.dataDir, pendingTrafficFileName), b)
}

func atomicWriteFile(path string, data []byte) error {
	return atomicWrite(path, func(f *os.File) error {
		_, err := f.Write(data)
		return err
	})
}

func atomicWrite(path string, write func(*os.File) error) error {
	f, err := os.OpenFile(path+".tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	// --- Windows 上旧临时文件仍可能被占用。只在共享冲突时另建同目录文件 ---
	const sharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION
	if runtime.GOOS == "windows" && errors.Is(err, sharingViolation) {
		f, err = os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	}
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := write(f); err != nil {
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
