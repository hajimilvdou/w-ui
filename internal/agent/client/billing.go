package client

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"w-ui/pkg/protocol"
)

// --- 常规计费在断线时继续运行，提前上报只在控制连接可用时检查 ---
type billingSchedule struct {
	billingSec    atomic.Int64
	billingOnline atomic.Bool
	monitorOnly   atomic.Bool
}

func (s *billingSchedule) runBillingSchedule(ctx context.Context, quotaDue func() bool, flush func() error) {
	const checkInterval = 2 * time.Second
	// --- 断线时也要重试落盘。持续失败逐步延长间隔，恢复后立即清除重试状态 ---
	var retryAt time.Time
	var backoff time.Duration
	attempt := func() {
		if err := flush(); err != nil {
			backoff = min(30*time.Second, max(checkInterval, 2*backoff))
			retryAt = time.Now().Add(backoff)
			return
		}
		retryAt = time.Time{}
		backoff = 0
	}
	lastReport := time.Now()
	timer := time.NewTimer(checkInterval)
	defer timer.Stop()
	attempt()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		// --- 依据上次常规上报计算期限，缩短周期后无需等待旧定时器到期 ---
		sec := s.billingSec.Load()
		if sec < 10 || sec > math.MaxInt64/int64(time.Second) {
			sec = 30
		}
		now := time.Now()
		interval := time.Duration(sec) * time.Second
		remaining := interval - now.Sub(lastReport)
		if remaining <= 0 {
			lastReport = now
			remaining = interval
			attempt()
		} else if !retryAt.IsZero() {
			if !now.Before(retryAt) {
				attempt()
			}
		} else if s.billingOnline.Load() && !s.monitorOnly.Load() && quotaDue() {
			attempt()
		}
		// --- 常规上报与额度检查共用一个时钟，避免同时结算，提前上报不推迟常规周期 ---
		delay := time.Until(now.Add(min(checkInterval, remaining)))
		if !retryAt.IsZero() {
			delay = min(delay, time.Until(retryAt))
		}
		timer.Reset(delay)
	}
}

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
		// --- 已落盘的重试文件由队列独占恢复，避免回执到达后又从内存重复入队 ---
		if errors.Is(err, errTrafficDeferred) {
			w.billingRetry = nil
			return err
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
