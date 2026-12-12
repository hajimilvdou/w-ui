package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	pruneBatchSize   = 500
	maxRetentionDays = math.MaxInt64 / int64(24*time.Hour)
)

// RetentionRun 固定本轮使用的数据库和 UTC 基准时间，不占用连接或阻塞热恢复。
type RetentionRun struct {
	db  *gorm.DB
	now time.Time
}

// RetentionAt 必须在配额重算前调用。切库后旧连接池关闭，后续批次不会转向新库。
func (s *Store) RetentionAt(now time.Time) RetentionRun {
	return RetentionRun{db: s.DB(), now: now.UTC()}
}

// Current 判断清理任务是否仍对应活动库，包括恢复失败后重新打开原库的情况。
func (r RetentionRun) Current(s *Store) bool {
	return r.db != nil && r.db == s.DB()
}

// ParseRetentionDays 在换算时间前检查范围，防止溢出后把清理边界推到未来。
func ParseRetentionDays(raw string) (int, error) {
	days, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || days <= 0 || int64(days) > maxRetentionDays {
		return 0, fmt.Errorf("保留天数必须是 1 到 %d 之间的整数", maxRetentionDays)
	}
	return days, nil
}

// --- 每批只执行一条带索引的删除语句，批次之间释放 SQLite 写连接 ---
func pruneBefore(ctx context.Context, db *gorm.DB, model any, field string, cutoff any) (int64, error) {
	if db == nil {
		return 0, errors.New("清理历史记录时数据库不可用")
	}
	db = db.WithContext(ctx)
	column := clause.Column{Name: field}
	var deleted int64
	for {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		ids := db.Model(model).Select("id").Where(clause.Lt{Column: column, Value: cutoff}).
			Order(clause.OrderByColumn{Column: column}).Limit(pruneBatchSize)
		result := db.Where("id IN (?)", ids).Delete(model)
		if result.Error != nil {
			return deleted, result.Error
		}
		deleted += result.RowsAffected
		if result.RowsAffected < pruneBatchSize {
			return deleted, nil
		}
	}
}

func (r RetentionRun) pruneExpired(ctx context.Context, model any, field string, retention time.Duration) (int64, error) {
	if retention <= 0 {
		return 0, errors.New("历史记录保留时长必须大于零")
	}
	return pruneBefore(ctx, r.db, model, field, r.now.Add(-retention))
}

// PruneOldLatencyLogs 清理过期的节点延迟记录。
func (s *Store) PruneOldLatencyLogs(ctx context.Context, retention time.Duration) (int64, error) {
	return s.RetentionAt(time.Now()).PruneOldLatencyLogs(ctx, retention)
}

// PruneOldLatencyLogs 使用本轮的采样时间边界。
func (r RetentionRun) PruneOldLatencyLogs(ctx context.Context, retention time.Duration) (int64, error) {
	return r.pruneExpired(ctx, &NodeLatencyLog{}, "sampled_at", retention)
}

// PruneOldMetricsHistory 清理过期的分钟统计。
func (s *Store) PruneOldMetricsHistory(ctx context.Context, retention time.Duration) (int64, error) {
	return s.RetentionAt(time.Now()).PruneOldMetricsHistory(ctx, retention)
}

// PruneOldMetricsHistory 与延迟记录共用同一基准时间。
func (r RetentionRun) PruneOldMetricsHistory(ctx context.Context, retention time.Duration) (int64, error) {
	return r.pruneExpired(ctx, &NodeMetricsHistory{}, "sampled_at", retention)
}

// PruneOldAlertEvents 清理过期的告警记录。
func (s *Store) PruneOldAlertEvents(ctx context.Context, retention time.Duration) (int64, error) {
	return s.RetentionAt(time.Now()).PruneOldAlertEvents(ctx, retention)
}

// PruneOldAlertEvents 按本轮时间清理过期告警。
func (r RetentionRun) PruneOldAlertEvents(ctx context.Context, retention time.Duration) (int64, error) {
	return r.pruneExpired(ctx, &AlertEvent{}, "created_at", retention)
}

// PruneOldAuditLogs 先清理过期审计，再按主键保留最新的 maxRows 条记录。
func (s *Store) PruneOldAuditLogs(ctx context.Context, retention time.Duration, maxRows int) (int64, error) {
	return s.RetentionAt(time.Now()).PruneOldAuditLogs(ctx, retention, maxRows)
}

// PruneOldAuditLogs 过期清理和行数裁剪始终操作同一库。
func (r RetentionRun) PruneOldAuditLogs(ctx context.Context, retention time.Duration, maxRows int) (int64, error) {
	db := r.db
	deleted, err := r.pruneExpired(ctx, &AuditLog{}, "created_at", retention)
	if err != nil || maxRows <= 0 {
		return deleted, err
	}
	// --- 只定位一次保留边界，清理期间新写入的审计留到下一轮处理 ---
	var firstKept uint
	result := db.WithContext(ctx).Model(&AuditLog{}).Select("id").Order("id DESC").Offset(maxRows - 1).Limit(1).Scan(&firstKept)
	if result.Error != nil || result.RowsAffected == 0 {
		return deleted, result.Error
	}
	excess, err := pruneBefore(ctx, db, &AuditLog{}, "id", firstKept)
	return deleted + excess, err
}

// PruneOldTraffic 清理 UTC 保留日期之前的日账。配额重算失败时保留用户账本。
func (s *Store) PruneOldTraffic(ctx context.Context, cutoff time.Time, allowUserTraffic bool) (int64, error) {
	return pruneTrafficBefore(ctx, s.DB(), cutoff, allowUserTraffic)
}

// PruneOldTraffic 仅清理本次配额重算对应库的 UTC 日账。
func (r RetentionRun) PruneOldTraffic(ctx context.Context, days int, allowUserTraffic bool) (int64, error) {
	if days <= 0 || int64(days) > maxRetentionDays {
		return 0, errors.New("流量保留天数无效")
	}
	return pruneTrafficBefore(ctx, r.db, r.now.AddDate(0, 0, -days), allowUserTraffic)
}

func pruneTrafficBefore(ctx context.Context, db *gorm.DB, cutoff time.Time, allowUserTraffic bool) (int64, error) {
	date := cutoff.UTC().Format(time.DateOnly)
	var users int64
	var userErr error
	if allowUserTraffic {
		users, userErr = pruneBefore(ctx, db, &TrafficDaily{}, "stat_date", date)
		if userErr != nil {
			userErr = fmt.Errorf("用户日账: %w", userErr)
		}
	}
	nodes, nodeErr := pruneBefore(ctx, db, &NodeTrafficDaily{}, "stat_date", date)
	if nodeErr != nil {
		nodeErr = fmt.Errorf("节点日账: %w", nodeErr)
	}
	return users + nodes, errors.Join(userErr, nodeErr)
}
