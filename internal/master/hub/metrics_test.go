package hub

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func metricsTestHub(t *testing.T) (*Hub, store.Node) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SetSetting(t.Context(), store.SettingProbeEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	node := store.Node{Name: "metrics", PublicVisible: true, CreatedAt: time.Now().UTC().Add(-48 * time.Hour)}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	return NewHub(st), node
}

func TestMetricsSteadyStateRate(t *testing.T) {
	h, node := metricsTestHub(t)
	start := time.Now().UTC().Truncate(time.Minute).Add(-time.Hour)
	const minutes = 30
	writes := 0
	if err := h.store.DB().Callback().Create().Before("gorm:create").Register("test:metrics_rate", func(tx *gorm.DB) {
		if tx.Statement.Table == "node_metrics_histories" {
			writes++
		}
	}); err != nil {
		t.Fatal(err)
	}
	for sec := 0; sec <= minutes*60; sec += 2 {
		h.recordProbeHistory(t.Context(), protocol.TelemetryPushPayload{
			NodeID: node.ID, MemUsed: 1, MemTotal: 4,
		}, start.Add(time.Duration(sec)*time.Second))
	}
	var count int64
	err := h.store.ReadDB().Model(&store.NodeMetricsHistory{}).Where("mem_pct = ?", 25).Count(&count).Error
	if err != nil || count != minutes || writes != minutes {
		t.Fatalf("正常上报应每分钟写一次，实际写入 %d 次，正确记录 %d 条，错误 %v", writes, count, err)
	}
}

func TestMetricsRetryPreservesMinuteAverages(t *testing.T) {
	h, node := metricsTestHub(t)
	start := time.Now().UTC().Truncate(time.Minute).Add(-3 * time.Minute)
	attempts := 0
	if err := h.store.DB().Callback().Create().Before("gorm:create").Register("test:metrics_write", func(tx *gorm.DB) {
		if tx.Statement.Table == "node_metrics_histories" {
			attempts++
			if attempts == 1 {
				tx.AddError(errors.New("模拟统计库暂时不可写"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	send := func(sec int, cpu float64) {
		h.recordProbeHistory(t.Context(), protocol.TelemetryPushPayload{
			NodeID: node.ID, CPUPercent: cpu, NetUpBps: int64(cpu) * 10,
		}, start.Add(time.Duration(sec)*time.Second))
	}
	send(0, 10)
	send(30, 20)
	send(60, 40)
	send(62, 50)
	if attempts != 1 {
		t.Fatalf("短时间内不应重复尝试写入，实际 %d 次", attempts)
	}
	send(75, 60)
	send(120, 70)
	var rows []store.NodeMetricsHistory
	if err := h.store.ReadDB().Order("sampled_at").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || attempts != 3 {
		t.Fatalf("写入 %d 次，恢复后应有 2 条分钟记录，实际 %d 条", attempts, len(rows))
	}
	for i, cpu := range []float64{15, 50} {
		if !rows[i].SampledAt.Equal(start.Add(time.Duration(i)*time.Minute)) || rows[i].CPUPct != cpu || rows[i].NetUpBps != int64(cpu)*10 {
			t.Fatalf("第 %d 分钟时间或均值错误: %+v", i, rows[i])
		}
	}
}

func TestMetricsBacklogBoundAndRecovery(t *testing.T) {
	h, node := metricsTestHub(t)
	start := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Hour)
	failed := true
	writes := 0
	// --- 在 SQL 执行后注入错误，覆盖事务回滚及主键回填的场景 ---
	if err := h.store.DB().Callback().Create().After("gorm:create").Register("test:metrics_rollback", func(tx *gorm.DB) {
		if tx.Statement.Table == "node_metrics_histories" {
			writes++
			if failed {
				tx.AddError(errors.New("模拟提交前故障"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	send := func(minute int) {
		t.Helper()
		h.recordProbeHistory(t.Context(), protocol.TelemetryPushPayload{
			NodeID: node.ID, NetDownBps: int64(minute),
		}, start.Add(time.Duration(minute)*time.Minute))
	}
	const recovery = 75
	for i := range recovery {
		send(i)
	}
	if got := len(h.metricsBuckets[node.ID].minutes.pending); got != maxPendingMinutes {
		t.Fatalf("待写队列有 %d 条，预期 %d", got, maxPendingMinutes)
	}
	failed = false
	writes = 0
	send(recovery)
	var rows []store.NodeMetricsHistory
	if err := h.store.ReadDB().Order("sampled_at").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if writes != 1 || len(rows) != maxPendingMinutes {
		t.Fatalf("恢复后写入 %d 批，共 %d 条", writes, len(rows))
	}
	for i, row := range rows {
		if row.NetDownBps != int64(recovery-maxPendingMinutes+i) {
			t.Fatalf("恢复后第 %d 行的速率错误: %d", i, row.NetDownBps)
		}
	}
	failed = true
	send(recovery + 1)
	if _, err := h.PurgeProbeHistory(t.Context()); err != nil {
		t.Fatal(err)
	}
	failed = false
	send(recovery + 2)
	send(recovery + 3)
	if err := h.store.ReadDB().Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].NetDownBps != recovery+2 {
		t.Fatalf("清理后写回了旧数据: 行数 %d, %v", len(rows), err)
	}
}

func TestHistoryReadFailureStatus(t *testing.T) {
	h, node := metricsTestHub(t)
	if err := h.store.DB().Exec("DROP TABLE node_metrics_histories").Error; err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uint]int{node.ID: http.StatusServiceUnavailable, node.ID + 10: http.StatusNotFound} {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/probe/history?node_id=%d", id), nil)
		rec := httptest.NewRecorder()
		h.HandleProbeHistory(rec, req)
		if rec.Code != want {
			t.Errorf("节点 %d 返回 %d，预期 %d", id, rec.Code, want)
		}
	}
}

func TestHistoryCacheSurvivesReadFailure(t *testing.T) {
	h, node := metricsTestHub(t)
	now := time.Now().UTC().Truncate(time.Minute)
	row := store.NodeMetricsHistory{NodeID: node.ID, SampledAt: now.Add(-5 * time.Minute)}
	if err := h.store.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	nodes := []store.Node{node}
	first := h.getCached24hSLAMap(t.Context(), nodes, now)[node.ID]
	if first <= 0 {
		t.Fatal("初次查询未得到在线率")
	}
	if err := h.store.DB().Exec("ALTER TABLE node_metrics_histories RENAME TO paused_history").Error; err != nil {
		t.Fatal(err)
	}
	later := now.Add(2 * time.Minute)
	if got := h.getCached24hSLAMap(t.Context(), nodes, later)[node.ID]; got != first {
		t.Errorf("短暂错误覆盖了有效缓存: %v -> %v", first, got)
	}
	if got := h.getCached24hSLAMap(t.Context(), nodes, now.Add(6*time.Minute)); len(got) != 0 {
		t.Error("长期失败不应继续显示过期在线率")
	}
	if err := h.store.DB().Exec("ALTER TABLE paused_history RENAME TO node_metrics_histories").Error; err != nil {
		t.Fatal(err)
	}
	if got := h.getCached24hSLAMap(t.Context(), nodes, later)[node.ID]; got == 0 || got == first {
		t.Errorf("查询恢复后未及时刷新缓存: %v", got)
	}
}

func TestHistorySLAWindowsAndCacheAgree(t *testing.T) {
	h, node := metricsTestHub(t)
	now := time.Now().UTC().Truncate(time.Minute)
	for _, age := range []time.Duration{time.Minute, 2 * time.Minute, 25 * time.Hour, 8 * 24 * time.Hour, -time.Hour} {
		row := store.NodeMetricsHistory{NodeID: node.ID, SampledAt: now.Add(-age)}
		if err := h.store.DB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	node.CreatedAt = now.Add(-48 * time.Hour)
	sla, err := readNodeSLA(h.store.ReadDB(), node, now, false)
	if err != nil {
		t.Fatal(err)
	}
	if sla.Samples24h != 2 || sla.Samples7d != 3 || sla.Uptime24hPct != 0.14 || sla.Uptime7dPct != 0.1 {
		t.Fatalf("在线率窗口有误: %+v", sla)
	}
	nodes := []store.Node{node}
	cache := h.getCached24hSLAMap(t.Context(), nodes, now)
	if cache[node.ID] != sla.Uptime24hPct {
		t.Fatal("概览和详情的在线率不一致")
	}
	delete(cache, node.ID)
	if h.getCached24hSLAMap(t.Context(), nodes, now)[node.ID] != sla.Uptime24hPct {
		t.Fatal("调用方修改了共享缓存")
	}
}

func TestHistoryRestoreEvictsCachedUptimeBeforeResume(t *testing.T) {
	h, node := metricsTestHub(t)
	now := time.Now().UTC()
	nodes := []store.Node{node}
	if err := h.store.DB().Create(&store.NodeMetricsHistory{
		NodeID: node.ID, SampledAt: now.Add(-time.Minute),
	}).Error; err != nil {
		t.Fatal(err)
	}
	// --- 切换期间最后一次读取仍可能看到旧库，恢复上报前必须淘汰它 ---
	resume := h.PauseAgentsForRestore()
	prior := h.getCached24hSLAMap(t.Context(), nodes, now)
	err := h.store.DB().Where("node_id = ?", node.ID).Delete(&store.NodeMetricsHistory{}).Error
	resume()
	if err != nil || prior[node.ID] == 0 {
		t.Fatalf("旧库样本初始化失败: %v", err)
	}
	if got := h.getCached24hSLAMap(t.Context(), nodes, now.Add(time.Second)); got[node.ID] != 0 {
		t.Errorf("切库后同名节点仍沿用旧在线率 %v", got[node.ID])
	}
}
