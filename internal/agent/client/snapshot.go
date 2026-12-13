package client

import (
	"bytes"
	"context"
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
	snapshotPendingName     = snapshotFileName + ".pending"
	pendingTrafficFileName  = "pending_traffic.json"
	deferredTrafficFileName = pendingTrafficFileName + ".retry"
	maxPendingBatches       = 240 // ~2 hours of 30s batches protects cheap VPS disks
)

// SnapshotStore atomically persists the last known-good ConfigSyncPayload and un-ACKed
// TrafficReport batches so Agent continues serving proxies & enforcing limits even if
// Master is temporarily unreachable or blocked.
type SnapshotStore struct {
	forceMonitorOnly bool       // 仅由本地启动参数决定，不缓存主控的动态模式
	nodeID           uint       // 启动时绑定，之后不可变
	configMu         sync.Mutex // 配置序列化和落盘不占用计费队列锁
	mu               sync.Mutex
	dataDir          string
	queue            trafficIndex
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

// --- 旧主控和旧快照可能附带转发规则，纯监控只保留采集配置和节点标识 ---
func applyNodeMode(cfg *protocol.ConfigSyncPayload, forceMonitorOnly bool) {
	if !forceMonitorOnly && !cfg.MonitorOnly {
		return
	}
	cfg.MonitorOnly = true
	cfg.Inbounds, cfg.ChainOutbounds, cfg.Users, cfg.BlockedUsers = nil, nil, nil, nil
	cfg.BrutalConfig = nil
}

// --- 返回模式是否已生效。附属服务出错时仍要保存生效的配置，并向主控报错 ---
func switchProxyServices(ctx context.Context, cfg *protocol.ConfigSyncPayload,
	applyCore func(context.Context, *protocol.ConfigSyncPayload) error,
	applyPorts func(context.Context, *protocol.NodeBrutalConfig) error,
) (bool, error) {
	if cfg.MonitorOnly {
		// --- 停用必须执行两项清理，即使其中一项报错也不能恢复旧授权 ---
		return true, errors.Join(applyPorts(ctx, nil), applyCore(ctx, cfg))
	}
	// --- 内核负责处理必要的端口移交，成功后才发布新转发和控制器策略 ---
	if err := applyCore(ctx, cfg); err != nil {
		return false, err
	}
	return true, applyPorts(ctx, cfg.BrutalConfig)
}

// --- 授权和停用状态优先落盘。两项独立执行，任一失败都要通知主控重试 ---
func commitAppliedConfig(cfg protocol.ConfigSyncPayload, save func(*protocol.ConfigSyncPayload) error, syncPorts func([]protocol.InboundRuntimeSpec) error) error {
	applyNodeMode(&cfg, false)
	err := save(&cfg)
	if err != nil {
		err = fmt.Errorf("保存完整代理快照: %w", err)
	}
	return errors.Join(err, syncPorts(cfg.Inbounds))
}

// --- 全量同步、授权增量和额度回执共用此入口。内核缓存的是下发值，离线只能恢复成功的监听 ---
func (s *SnapshotStore) saveRuntimeConfig(cfg *protocol.ConfigSyncPayload, activePorts func() map[string]protocol.CustomBrutalPort) error {
	if cfg == nil || cfg.MonitorOnly || s.forceMonitorOnly || cfg.BrutalConfig == nil || len(cfg.BrutalConfig.CustomPorts) == 0 {
		return s.SaveConfig(cfg)
	}
	active := activePorts()
	snapshot := *cfg
	rules := cfg.BrutalConfig.Clone()
	rules.Normalize()
	kept := rules.CustomPorts[:0]
	for i, cp := range rules.CustomPorts {
		// --- 先按原下标补齐旧编号，过滤前面的失败项后仍与运行记录一致 ---
		cp.ID = cp.EffectiveID(i)
		if cp.Enabled {
			running, ok := active[cp.ID]
			if !ok || !running.Enabled || !running.SameListener(cp) {
				continue
			}
			cp = running
		}
		kept = append(kept, cp)
	}
	rules.CustomPorts = kept
	snapshot.BrutalConfig = &rules
	return s.SaveConfig(&snapshot)
}

// SaveConfig 原子保存已生效的配置。写入失败时保留旧文件，但禁止离线启动沿用旧权限。
func (s *SnapshotStore) SaveConfig(cfg *protocol.ConfigSyncPayload) error {
	if cfg == nil {
		return errors.New("nil config snapshot")
	}
	if err := s.checkNode(cfg.NodeID); err != nil {
		return err
	}
	// --- 输入错误不能写入待同步标记，否则会连带废弃上次正常快照 ---
	snapshot := *cfg
	applyNodeMode(&snapshot, s.forceMonitorOnly)
	if err := snapshot.ValidateListenerPorts(); err != nil {
		return err
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	// --- 空标记不含用户数据。进程在编码、写盘或替换期间退出也能识别未完成更新 ---
	pending := filepath.Join(s.dataDir, snapshotPendingName)
	if err := s.markConfigPending(pending); err != nil {
		return fmt.Errorf("无法标记旧快照失效: %w", err)
	}
	b, err := json.Marshal(snapshot.WithQuotaGroups())
	if err != nil {
		return err
	}
	if err := atomicWriteFile(filepath.Join(s.dataDir, snapshotFileName), b); err != nil {
		return err
	}
	// --- 先确认新文件名已经持久化，再恢复离线启动资格 ---
	if err := s.syncConfigDir(); err != nil {
		return err
	}
	if err := os.Remove(pending); err != nil {
		return fmt.Errorf("清除快照待同步标记: %w", err)
	}
	return s.syncConfigDir()
}

func (s *SnapshotStore) markConfigPending(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		// --- 仅复用上次失败留下的空文件，不跟随链接或覆盖其他内容 ---
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() || info.Size() != 0 {
			return errors.New("快照待同步标记异常")
		}
	} else if err != nil {
		return err
	} else if err := f.Close(); err != nil {
		return err
	}
	return s.syncConfigDir()
}

func (s *SnapshotStore) syncConfigDir() error {
	if runtime.GOOS == "windows" {
		return nil // Windows 不支持普通目录句柄 Sync，文件本身已由 atomicWrite 同步。
	}
	dir, err := os.Open(s.dataDir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

var errConfigPending = errors.New("上次配置未完成保存，等待主控重新同步")

// loadOfflineConfig 只允许启动已完成提交的配置。标记不可读时同样等待主控下发。
func (s *SnapshotStore) loadOfflineConfig() (*protocol.ConfigSyncPayload, error) {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	if _, err := os.Lstat(filepath.Join(s.dataDir, snapshotPendingName)); err == nil {
		return nil, errConfigPending
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s.readConfigLocked()
}

// LoadConfig 读取最后一次完整写入的文件，供检查和恢复使用。离线启动使用 loadOfflineConfig。
func (s *SnapshotStore) LoadConfig() (*protocol.ConfigSyncPayload, error) {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	return s.readConfigLocked()
}

func (s *SnapshotStore) readConfigLocked() (*protocol.ConfigSyncPayload, error) {
	b, err := os.ReadFile(filepath.Join(s.dataDir, snapshotFileName))
	if err != nil {
		return nil, err
	}
	var cfg protocol.ConfigSyncPayload
	if err := s.decodeNodeConfig(b, &cfg); err != nil {
		return nil, fmt.Errorf("decode snapshot.json: %w", err)
	}
	return &cfg, nil
}

var errTrafficQueueFull = errors.New("计费队列已满，等待主控确认")
var errTrafficDeferred = errors.New("主队列写入失败，批次已保存到磁盘重试文件")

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
	if err := s.checkNode(batch.NodeID); err != nil {
		return err
	}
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
	if err == nil || mode == queueRegular || !add.record.replayable {
		return err
	}
	// --- 未满队列通过 pendingIndexLocked 后，旧重试批次已合并并清理。
	// 仍持有队列锁，只需单独写入已提取的这一批，避免重写整队失败后仅靠内存恢复。 ---
	if saveErr := atomicWriteFile(filepath.Join(s.dataDir, deferredTrafficFileName), add.data); saveErr != nil {
		return errors.Join(err, fmt.Errorf("写入计费重试文件: %w", saveErr))
	}
	if mode == queueShutdown {
		log.Printf("[agent] %v: %v", errTrafficDeferred, err)
		return nil
	}
	return fmt.Errorf("%w: %w", errTrafficDeferred, err)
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
	if err := s.checkNode(retry.NodeID); err != nil {
		return nil, err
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
		if err := s.checkNode(batch.NodeID); err != nil {
			return nil, err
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
