package client

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"w-ui/pkg/protocol"
)

// --- 先保住已取出的批次，再推进计数器。停机重试复用同一份数据和序号 ---
type billingWriter struct {
	mu           sync.Mutex
	billingRetry *protocol.TrafficReportPayload
}

func (w *billingWriter) flush(store *SnapshotStore, mode queueMode, capture func() *protocol.TrafficReportPayload) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	save := func(batch *protocol.TrafficReportPayload) error {
		err := store.enqueueTrafficBatch(*batch, mode)
		if mode == queueShutdown {
			for retry := 1; err != nil && !errors.Is(err, errTrafficQueueFull) && retry <= 2; retry++ {
				time.Sleep(time.Duration(retry) * 50 * time.Millisecond)
				err = store.enqueueTrafficBatch(*batch, mode)
			}
		}
		if err != nil {
			w.billingRetry = batch
			return fmt.Errorf("保存计费批次 %s: %w", batch.BatchID, err)
		}
		w.billingRetry = nil
		return nil
	}
	if w.billingRetry != nil {
		if err := save(w.billingRetry); err != nil {
			return err
		}
	}
	if mode != queueShutdown {
		if busy, err := store.deferredPending(); err != nil || busy {
			return err
		}
	}
	if batch := capture(); batch != nil {
		return save(batch)
	}
	return nil
}

// --- 会话和定时计费已退出。关闭连接时仍可能产生流量，关闭失败也要尝试保存 ---
func finishBilling(stop func() error, flush func() error) error {
	stopErr := stop()
	return errors.Join(stopErr, flush())
}
