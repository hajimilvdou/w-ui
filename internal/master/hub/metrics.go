package hub

import (
	"context"
	"math"
	"time"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

const (
	maxPendingMinutes = 60
	maxPendingLatency = 512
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
	minutes historyQueue[store.NodeMetricsHistory]
	latency historyQueue[store.NodeLatencyLog]
}

// 调用方持有 h.mu。只合并当前分钟及之后的样本。
func (b *nodeMetricsBuffer) collect(tp protocol.TelemetryPushPayload, now time.Time) {
	minute := now.Unix() / 60
	if b.current.count != 0 && minute < b.current.minute {
		return
	}
	if minute != b.current.minute {
		if b.current.count > 0 {
			b.minutes.pending = append(b.minutes.pending, b.current.toRecord(tp.NodeID))
			b.minutes.trim()
		}
		b.current = minuteMetricsBucket{minute: minute}
	}
	b.current.add(tp)
}

// recordProbeHistory 保留样本接收时间，两个队列独立提交和退避。
func (h *Hub) recordProbeHistory(ctx context.Context, tp protocol.TelemetryPushPayload, now time.Time) {
	if h.store == nil || tp.NodeID == 0 {
		return
	}
	samples := make([]store.NodeLatencyLog, 0, len(tp.Carriers))
	for _, c := range tp.Carriers {
		if c.TargetID != 0 {
			samples = append(samples, store.NodeLatencyLog{
				NodeID: tp.NodeID, TargetID: c.TargetID, RTTMs: c.RTTMs, LossRate: c.LossRate, SampledAt: now,
			})
		}
	}

	h.mu.Lock()
	if h.metricsBuckets == nil {
		h.metricsBuckets = make(map[uint]*nodeMetricsBuffer)
	}
	b := h.metricsBuckets[tp.NodeID]
	if b == nil {
		b = &nodeMetricsBuffer{}
		b.minutes.limit = maxPendingMinutes
		b.latency.limit = maxPendingLatency
		h.metricsBuckets[tp.NodeID] = b
	}
	b.collect(tp, now)
	minutes := b.minutes.take(now, nil)
	latency := b.latency.take(now, samples)
	h.mu.Unlock()

	b.minutes.write(ctx, h, minutes, now, tp.NodeID, "分钟统计")
	b.latency.write(ctx, h, latency, now, tp.NodeID, "延迟记录")
}
