package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestRetentionBatchesYieldAndResume(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	const expired = 2501
	rows := make([]NodeLatencyLog, expired+1)
	for i := range rows {
		rows[i] = NodeLatencyLog{NodeID: 1, TargetID: 1, SampledAt: now.Add(-48 * time.Hour)}
	}
	rows[0].SampledAt = now
	if err := st.DB().CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var query string
	var args []any
	// --- 模拟第一批提交后任务退出，下次清理应能接着处理 ---
	if err := st.DB().Callback().Delete().After("gorm:delete").Register("test:cancel_pruning", func(tx *gorm.DB) {
		if tx.Statement.Table == "node_latency_logs" {
			query = tx.Statement.SQL.String()
			args = append([]any(nil), tx.Statement.Vars...)
			cancel()
		}
	}); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneOldLatencyLogs(ctx, 24*time.Hour)
	if !errors.Is(err, context.Canceled) || n != pruneBatchSize {
		t.Fatalf("取消后应仅提交一批，实际清理 %d 条，错误 %v", n, err)
	}
	var plan []struct{ Detail string }
	if err := st.DB().Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	indexed := false
	for _, step := range plan {
		if strings.Contains(step.Detail, "idx_latency_sampled_at") {
			indexed = true
		}
	}
	if !indexed {
		t.Fatalf("过期清理未走采样时间索引: %+v", plan)
	}
	next, err := st.PruneOldLatencyLogs(t.Context(), 24*time.Hour)
	if err != nil || next+n != expired {
		t.Fatalf("恢复后清理 %d 条，累计 %d 条，错误 %v", next, next+n, err)
	}
	var kept []NodeLatencyLog
	if err := st.ReadDB().Find(&kept).Error; err != nil || len(kept) != 1 || kept[0].ID != rows[0].ID {
		t.Fatalf("保留规则应依据时间，与主键顺序无关: 剩余 %d 条，%v", len(kept), err)
	}
}

func TestRetentionInvalidDurations(t *testing.T) {
	st := openTestStore(t)
	for _, d := range []time.Duration{0, -time.Hour} {
		if n, err := st.PruneOldMetricsHistory(t.Context(), d); n != 0 || err == nil {
			t.Errorf("未拒绝无效时长 %v", d)
		}
	}
	if _, err := ParseRetentionDays("106751"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"0", "1.5", "-30", "106752", "9999999999999999999999999999999"} {
		if _, err := ParseRetentionDays(raw); err == nil {
			t.Errorf("未拒绝无效天数 %s", raw)
		}
	}
}

func TestRetentionAuditCapFailure(t *testing.T) {
	st := openTestStore(t)
	rows := []AuditLog{{}, {}, {}, {}}
	if err := st.DB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Exec("CREATE TRIGGER reject_audit BEFORE DELETE ON audit_logs BEGIN SELECT RAISE(ABORT, 'test'); END").Error; err != nil {
		t.Fatal(err)
	}
	if n, err := st.PruneOldAuditLogs(t.Context(), time.Hour, 2); err == nil || n != 0 {
		t.Errorf("超过行数上限时删除失败被忽略: %d, %v", n, err)
	}
	if err := st.DB().Exec("DROP TRIGGER reject_audit").Error; err != nil {
		t.Fatal(err)
	}
	if n, err := st.PruneOldAuditLogs(t.Context(), time.Hour, 2); err != nil || n != 2 {
		t.Fatalf("恢复后应删除最早两条记录: %d, %v", n, err)
	}
	var kept []AuditLog
	if err := st.ReadDB().Order("id").Find(&kept).Error; err != nil || len(kept) != 2 || kept[0].ID != rows[2].ID || kept[1].ID != rows[3].ID {
		t.Fatalf("未保留最新记录: %v", err)
	}
}
