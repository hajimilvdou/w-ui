package client

import (
	"encoding/json"
	"errors"
	"fmt"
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

// SaveConfig atomically writes cfg to snapshot.json (temp + fsync + rename).
func (s *SnapshotStore) SaveConfig(cfg *protocol.ConfigSyncPayload) error {
	if cfg == nil {
		return errors.New("nil config snapshot")
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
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

// EnqueueTrafficBatch appends an un-ACKed TrafficReport to the bounded offline replay queue.
func (s *SnapshotStore) EnqueueTrafficBatch(batch protocol.TrafficReportPayload) error {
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
		_ = os.Rename(p, p+".corrupt")
		return nil, nil
	}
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
	return os.Rename(tmp, path)
}
