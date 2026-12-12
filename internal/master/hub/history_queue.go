package hub

import (
	"context"
	"log"
	"slices"
	"time"

	"gorm.io/gorm"
)

// --- 按字段较多的分钟统计控制 SQL 参数数量，两种记录共用批量上限 ---
const historyBatchSize = 60

// --- 每个节点、每种记录只允许一个在途批次，状态由 h.mu 保护 ---
type historyQueue[T any] struct {
	pending []T
	limit   int
	dropped int
	retryAt time.Time
	writing bool
}

func (q *historyQueue[T]) trim() {
	if len(q.pending) > q.limit {
		q.dropped += len(q.pending) - q.limit
		// --- 避免截取尾部后长时间引用超大帧的底层数组 ---
		q.pending = slices.Clone(q.pending[len(q.pending)-q.limit:])
	}
}

// take 转移批次所有权。正常写入不截断大帧，只有等待补写的样本受限。
func (q *historyQueue[T]) take(now time.Time, incoming []T) []T {
	if len(q.pending) == 0 {
		q.pending = incoming
	} else {
		q.pending = append(q.pending, incoming...)
	}
	if len(q.pending) == 0 {
		q.pending = nil
		return nil
	}
	if q.writing || now.Before(q.retryAt) {
		q.trim()
		return nil
	}
	batch := q.pending
	q.pending = nil
	q.writing = true
	return batch
}

// write 在锁外提交整个批次。限制单条 SQL 的参数数量，回滚后由数据库重新分配主键。
func (q *historyQueue[T]) write(ctx context.Context, h *Hub, batch []T, now time.Time, nodeID uint, name string) {
	if len(batch) == 0 {
		return
	}
	err := h.store.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.Omit("id").CreateInBatches(&batch, historyBatchSize).Error
	})

	h.mu.Lock()
	q.writing = false
	if err != nil {
		// --- 写入期间收到的新帧排在失败批次之后，超限只保留最近的样本 ---
		q.pending = append(batch, q.pending...)
		q.trim()
		q.retryAt = now.Add(metricsRetryDelay)
	} else {
		q.retryAt = time.Time{}
	}
	// --- 按写入批次汇总超限数量，避免数据库故障时逐帧打印日志 ---
	dropped := q.dropped
	q.dropped = 0
	h.mu.Unlock()
	if dropped > 0 {
		log.Printf("[hub] 节点 %d %s待写队列已满，丢弃 %d 条最早记录", nodeID, name, dropped)
	}
	if err != nil {
		log.Printf("[hub] 节点 %d %s写入失败，将在后续上报中重试: %v", nodeID, name, err)
	}
}
