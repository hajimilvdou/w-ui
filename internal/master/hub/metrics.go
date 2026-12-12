package hub

import (
	"context"
	"log"
	"math"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

const (
	maxPendingMinutes = 60
	metricsRetryDelay = 10 * time.Second
)

// --- 每分钟只保存一条均值记录，未收到样本的分钟不补零 ---
type minuteMetricsBucket struct {
	minute       int64 // unix_sec / 60
	count        int
	cpuSum       float64
	memPctSum    float64
	swapPctSum   float64
	diskPctSum   float64
	load1Sum     float64
	netUpSum     int64
	netDownSum   int64
	diskReadSum  int64
	diskWriteSum int64
	tcpSum       int64
	udpSum       int64
	procSum      int64
}

func (b *minuteMetricsBucket) toRecord(nodeID uint) store.NodeMetricsHistory {
	c := float64(b.count)
	return store.NodeMetricsHistory{
		NodeID:       nodeID,
		SampledAt:    time.Unix(b.minute*60, 0).UTC(),
		CPUPct:       math.Round((b.cpuSum/c)*100) / 100,
		MemPct:       math.Round((b.memPctSum/c)*100) / 100,
		SwapPct:      math.Round((b.swapPctSum/c)*100) / 100,
		DiskPct:      math.Round((b.diskPctSum/c)*100) / 100,
		Load1:        math.Round((b.load1Sum/c)*100) / 100,
		NetUpBps:     b.netUpSum / int64(b.count),
		NetDownBps:   b.netDownSum / int64(b.count),
		DiskReadBps:  b.diskReadSum / int64(b.count),
		DiskWriteBps: b.diskWriteSum / int64(b.count),
		TCPConns:     int(b.tcpSum / int64(b.count)),
		UDPConns:     int(b.udpSum / int64(b.count)),
		Processes:    int(b.procSum / int64(b.count)),
	}
}

func usagePercent(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return float64(used) / float64(total) * 100
}

func (b *minuteMetricsBucket) add(tp protocol.TelemetryPushPayload) {
	b.count++
	b.cpuSum += tp.CPUPercent
	b.memPctSum += usagePercent(tp.MemUsed, tp.MemTotal)
	b.swapPctSum += usagePercent(tp.SwapUsed, tp.SwapTotal)
	b.diskPctSum += usagePercent(tp.DiskUsed, tp.DiskTotal)
	b.load1Sum += tp.Load1
	b.netUpSum += tp.NetUpBps
	b.netDownSum += tp.NetDownBps
	b.diskReadSum += tp.DiskReadBps
	b.diskWriteSum += tp.DiskWriteBps
	b.tcpSum += int64(tp.TCPConns)
	b.udpSum += int64(tp.UDPConns)
	b.procSum += int64(tp.Processes)
}

// --- 跟随节点生命周期，清空探针、删除节点或恢复数据库时一起释放 ---
type nodeMetricsBuffer struct {
	current minuteMetricsBucket
	pending []store.NodeMetricsHistory
	retryAt time.Time
	writing bool
}

// 调用方持有 h.mu。每个节点同一时刻最多提交一个批次。
func (b *nodeMetricsBuffer) collect(tp protocol.TelemetryPushPayload, now time.Time) []store.NodeMetricsHistory {
	minute := now.Unix() / 60
	if b.current.count != 0 && minute < b.current.minute {
		return nil
	}
	if minute != b.current.minute {
		if b.current.count > 0 {
			if len(b.pending) == maxPendingMinutes {
				b.pending = b.pending[1:]
			}
			b.pending = append(b.pending, b.current.toRecord(tp.NodeID))
		}
		b.current = minuteMetricsBucket{minute: minute}
	}
	b.current.add(tp)
	if b.writing || len(b.pending) == 0 || now.Before(b.retryAt) {
		return nil
	}
	rows := b.pending
	b.pending = nil
	b.writing = true
	return rows
}

// foldMetricsBucket 在锁外落库，写入失败时等待下一次上报触发补写。
func (h *Hub) foldMetricsBucket(ctx context.Context, tp protocol.TelemetryPushPayload, now time.Time) {
	if h.store == nil || tp.NodeID == 0 {
		return
	}
	h.mu.Lock()
	if h.metricsBuckets == nil {
		h.metricsBuckets = make(map[uint]*nodeMetricsBuffer)
	}
	b := h.metricsBuckets[tp.NodeID]
	if b == nil {
		b = &nodeMetricsBuffer{}
		h.metricsBuckets[tp.NodeID] = b
	}
	rows := b.collect(tp, now)
	h.mu.Unlock()
	if len(rows) == 0 {
		return
	}

	err := h.store.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.Create(&rows).Error
	})

	h.mu.Lock()
	b.writing = false
	if err != nil {
		// --- 回滚后丢弃 ORM 回填的主键，合并写入期间新增的分钟记录 ---
		for i := range rows {
			rows[i].ID = 0
		}
		rows = append(rows, b.pending...)
		b.pending = rows[max(0, len(rows)-maxPendingMinutes):]
		b.retryAt = now.Add(metricsRetryDelay)
	} else {
		b.retryAt = time.Time{}
	}
	h.mu.Unlock()
	if err != nil {
		log.Printf("[hub] 节点 %d 分钟统计写入失败，将在后续上报中重试: %v", tp.NodeID, err)
	}
}
