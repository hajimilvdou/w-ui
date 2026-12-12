package hub

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 在实际执行 INSERT 后模拟故障，覆盖事务回滚和自增主键回填 ---
func interceptLatencyWrites(t *testing.T, h *Hub, fail func(attempt int) bool) *int {
	t.Helper()
	attempts := 0
	err := h.store.DB().Callback().Create().After("gorm:create").Register("test:latency_failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "node_latency_logs" {
			attempts++
			if fail(attempts) {
				tx.AddError(errors.New("模拟延迟记录提交失败"))
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return &attempts
}

func readLatency(t *testing.T, h *Hub) []store.NodeLatencyLog {
	t.Helper()
	var logs []store.NodeLatencyLog
	if err := h.store.ReadDB().Order("id").Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	return logs
}

func TestCarrierRetryAfterFailedCommit(t *testing.T) {
	h, node := metricsTestHub(t)
	attempts := interceptLatencyWrites(t, h, func(n int) bool { return n == 1 })
	first := protocol.TelemetryPushPayload{NodeID: node.ID, Carriers: []protocol.CarrierSample{
		{TargetID: 1, RTTMs: 17, LossRate: 0.25}, {TargetID: 0, RTTMs: 99},
	}}
	start := time.Now().UTC()
	h.recordTelemetry(t.Context(), nil, first)
	if logs := readLatency(t, h); len(logs) != 0 || *attempts != 1 {
		t.Errorf("失败的事务写入了 %d 条延迟记录，尝试 %d 次", len(logs), *attempts)
	}

	// --- 退避期间仍接收新样本，后续空帧也能触发补写 ---
	next := protocol.TelemetryPushPayload{NodeID: node.ID, Carriers: []protocol.CarrierSample{{TargetID: 2, RTTMs: -1, LossRate: 1}}}
	nextAt := time.Now().UTC().Add(time.Second)
	h.recordProbeHistory(t.Context(), next, nextAt)
	if *attempts != 1 {
		t.Errorf("退避期间仍然写库，实际尝试 %d 次", *attempts)
	}
	empty := protocol.TelemetryPushPayload{NodeID: node.ID}
	h.recordProbeHistory(t.Context(), empty, nextAt.Add(metricsRetryDelay))
	h.recordProbeHistory(t.Context(), empty, nextAt.Add(2*metricsRetryDelay))
	logs := readLatency(t, h)
	if len(logs) != 2 || *attempts != 2 {
		t.Fatalf("恢复后应恰好有 2 条记录和 2 次尝试，实际 %d 条，%d 次", len(logs), *attempts)
	}
	if logs[0].SampledAt.Before(start) || !logs[0].SampledAt.Before(nextAt) || logs[0].TargetID != 1 || logs[0].RTTMs != 17 || logs[0].LossRate != 0.25 ||
		!logs[1].SampledAt.Equal(nextAt) || logs[1].TargetID != 2 || logs[1].RTTMs != -1 || logs[1].LossRate != 1 {
		t.Fatalf("补写改变了原始采样时间或数值: %+v", logs)
	}
}

func TestCarrierRetryBatchRollbackAndLimit(t *testing.T) {
	h, node := metricsTestHub(t)
	start := time.Now().UTC().Truncate(time.Minute)
	attempts := interceptLatencyWrites(t, h, func(n int) bool { return n == 2 })
	frame := protocol.TelemetryPushPayload{NodeID: node.ID, Carriers: make([]protocol.CarrierSample, maxPendingLatency+10)}
	for i := range frame.Carriers {
		frame.Carriers[i] = protocol.CarrierSample{TargetID: uint(i + 1), RTTMs: float64(i)}
	}
	h.recordProbeHistory(t.Context(), frame, start)
	if got := len(readLatency(t, h)); got != 0 || *attempts != 2 {
		t.Fatalf("第二批失败后应全部回滚，实际尝试 %d 次，保留 %d 条", *attempts, got)
	}
	// --- 让其他写入占用回滚后释放的主键，重试不能复用旧主键 ---
	filler := store.NodeLatencyLog{NodeID: node.ID, TargetID: 1, SampledAt: start}
	if err := h.store.DB().Create(&filler).Error; err != nil {
		t.Fatal(err)
	}
	next := protocol.TelemetryPushPayload{NodeID: node.ID, Carriers: []protocol.CarrierSample{{TargetID: 9999}}}
	h.recordProbeHistory(t.Context(), next, start.Add(time.Second))
	q := &h.metricsBuckets[node.ID].latency
	if len(q.pending) != maxPendingLatency || q.pending[0].TargetID != 12 || q.dropped != 1 {
		t.Fatalf("积压时未保留最近 %d 个样本，实际 %d 条", maxPendingLatency, len(q.pending))
	}
	h.recordProbeHistory(t.Context(), protocol.TelemetryPushPayload{NodeID: node.ID}, start.Add(metricsRetryDelay))
	logs := readLatency(t, h)
	if len(logs) != maxPendingLatency+1 || logs[len(logs)-1].TargetID != 9999 || len(q.pending) != 0 || q.dropped != 0 {
		t.Fatalf("补写后有 %d 条记录，仍积压 %d 条", len(logs), len(q.pending))
	}
	for i, row := range logs[1:maxPendingLatency] {
		if row.TargetID != uint(i+12) || row.RTTMs != float64(i+11) || !row.SampledAt.Equal(start) {
			t.Fatalf("第 %d 条补写记录顺序或内容错误: %+v", i, row)
		}
	}
	h.recordProbeHistory(t.Context(), frame, start.Add(2*metricsRetryDelay))
	if got := len(readLatency(t, h)); got != len(logs)+len(frame.Carriers) {
		t.Fatalf("数据库正常时不应截断大帧，新增 %d 条", got-len(logs))
	}
}

func TestCarrierRetryPrunesOnlyRemovedTargets(t *testing.T) {
	h, node := metricsTestHub(t)
	var targets []store.ProbeTarget
	if err := h.store.DB().Where("enabled = ?", true).Limit(2).Find(&targets).Error; err != nil || len(targets) != 2 {
		t.Fatalf("读取测点失败: %v", err)
	}
	interceptLatencyWrites(t, h, func(n int) bool { return n == 1 })
	frame := protocol.TelemetryPushPayload{NodeID: node.ID, Carriers: []protocol.CarrierSample{
		{TargetID: targets[0].ID, RTTMs: 13}, {TargetID: targets[1].ID, RTTMs: 37},
	}}
	h.recordTelemetry(t.Context(), nil, frame)
	if err := h.UpdateProbeTargets(t.Context(), func(tx *gorm.DB) error {
		return tx.Delete(&targets[0]).Error
	}); err != nil {
		t.Fatal(err)
	}
	h.recordProbeHistory(t.Context(), protocol.TelemetryPushPayload{NodeID: node.ID}, time.Now().Add(metricsRetryDelay))
	logs := readLatency(t, h)
	if len(logs) != 1 || logs[0].TargetID != targets[1].ID || logs[0].RTTMs != 37 {
		t.Fatalf("清理后只应补写仍启用的测点: %+v", logs)
	}
}

func TestCarrierRetryIsolatedFromMinuteStatistics(t *testing.T) {
	h, node := metricsTestHub(t)
	start := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	interceptLatencyWrites(t, h, func(n int) bool { return n == 1 })
	tp := protocol.TelemetryPushPayload{NodeID: node.ID, CPUPercent: 32}
	h.recordProbeHistory(t.Context(), tp, start)
	tp.Carriers = []protocol.CarrierSample{{TargetID: 1, RTTMs: 7}}
	h.recordProbeHistory(t.Context(), tp, start.Add(time.Minute))
	var rows []store.NodeMetricsHistory
	if err := h.store.ReadDB().Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].CPUPct != 32 {
		t.Fatalf("延迟写入失败影响了分钟统计: %v, %+v", err, rows)
	}
	tp.Carriers = nil
	h.recordProbeHistory(t.Context(), tp, start.Add(time.Minute+metricsRetryDelay))
	if logs := readLatency(t, h); len(logs) != 1 || logs[0].RTTMs != 7 {
		t.Fatalf("分钟统计成功后仍应重试延迟记录: %+v", logs)
	}
}

func TestCarrierRetryInFlightArrivalAndPurge(t *testing.T) {
	h, node := metricsTestHub(t)
	start := time.Now().UTC().Truncate(time.Minute)
	send := func(id uint, offset time.Duration) {
		tp := protocol.TelemetryPushPayload{NodeID: node.ID}
		if id > 0 {
			tp.Carriers = []protocol.CarrierSample{{TargetID: id}}
		}
		h.recordProbeHistory(t.Context(), tp, start.Add(offset))
	}
	attempts := interceptLatencyWrites(t, h, func(n int) bool {
		if n == 1 {
			// --- 第一批还在事务里时插入下一帧，不能抢写或覆盖原批次 ---
			send(2, time.Second)
		}
		return n == 1 || n == 3
	})
	send(1, 0)
	send(0, metricsRetryDelay)
	logs := readLatency(t, h)
	if *attempts != 2 || len(logs) != 2 || logs[0].TargetID != 1 || logs[1].TargetID != 2 {
		t.Fatalf("补写次序不正确，写入 %d 次，记录 %+v", *attempts, logs)
	}
	send(3, 2*metricsRetryDelay)
	if _, err := h.PurgeProbeHistory(t.Context()); err != nil {
		t.Fatal(err)
	}
	send(4, 3*metricsRetryDelay)
	logs = readLatency(t, h)
	if len(logs) != 1 || logs[0].TargetID != 4 {
		t.Fatalf("清空后不能补写旧数据: %+v", logs)
	}
}
