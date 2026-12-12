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

func pruneExpired(ctx context.Context, db *gorm.DB, model any, field string, retention time.Duration) (int64, error) {
	if retention <= 0 {
		return 0, errors.New("历史记录保留时长必须大于零")
	}
	return pruneBefore(ctx, db, model, field, time.Now().UTC().Add(-retention))
}

// PruneOldLatencyLogs 清理过期的节点延迟记录。
func (s *Store) PruneOldLatencyLogs(ctx context.Context, retention time.Duration) (int64, error) {
	return pruneExpired(ctx, s.DB(), &NodeLatencyLog{}, "sampled_at", retention)
}

// PruneOldMetricsHistory 清理过期的分钟统计。
func (s *Store) PruneOldMetricsHistory(ctx context.Context, retention time.Duration) (int64, error) {
	return pruneExpired(ctx, s.DB(), &NodeMetricsHistory{}, "sampled_at", retention)
}

// PruneOldAlertEvents 清理过期的告警记录。
func (s *Store) PruneOldAlertEvents(ctx context.Context, retention time.Duration) (int64, error) {
	return pruneExpired(ctx, s.DB(), &AlertEvent{}, "created_at", retention)
}

// PruneOldAuditLogs 先清理过期审计，再按主键保留最新的 maxRows 条记录。
func (s *Store) PruneOldAuditLogs(ctx context.Context, retention time.Duration, maxRows int) (int64, error) {
	db := s.DB()
	deleted, err := pruneExpired(ctx, db, &AuditLog{}, "created_at", retention)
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
	db := s.DB()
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
