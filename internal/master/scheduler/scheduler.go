package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// Scheduler executes periodic low-overhead maintenance jobs on Master:
//   - Monthly traffic reset (supporting both fixed_day and bind_date modes)
//   - Latency log & daily traffic retention pruning
//   - Scheduled auto-renewals and a five-minute expiry sweep
//   - Daily ManagedCertificate auto-renewal hook
type Scheduler struct {
	store            *store.Store
	hub              *hub.Hub
	onRenewCerts     func(context.Context)
	onSubIPCertRenew func(context.Context)
	enforcedMu       sync.Mutex
	enforcedDB       *gorm.DB
	enforcedExpire   map[uint]int64
}

func New(st *store.Store, h *hub.Hub) *Scheduler {
	return &Scheduler{
		store:          st,
		hub:            h,
		enforcedExpire: make(map[uint]int64),
	}
}

// SetCertRenewalHook registers an optional daily ManagedCertificate auto-renewal callback.
func (s *Scheduler) SetCertRenewalHook(fn func(context.Context)) {
	s.onRenewCerts = fn
}

// SetSubIPCertHook registers an optional hourly check for short-lived (~160h) public-IP subscription certificates.
func (s *Scheduler) SetSubIPCertHook(fn func(context.Context)) {
	s.onSubIPCertRenew = fn
}

// Run 独立处理账号到期和 UTC 零点重置，启动十秒后及每小时执行维护。
func (s *Scheduler) Run(ctx context.Context) {
	// --- 证书检查可能跨过到期时刻或零点，退出时等待两个计费任务结束 ---
	var workers sync.WaitGroup
	workers.Go(func() { s.runQuotaClock(ctx) })
	workers.Go(func() { s.runExpiryClock(ctx) })
	workers.Go(func() { s.runBackupClock(ctx) })
	defer workers.Wait()

	initTimer := time.NewTimer(10 * time.Second)
	defer initTimer.Stop()

	hourlyTicker := time.NewTicker(1 * time.Hour)
	defer hourlyTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
			s.runMaintenance(ctx, time.Now().UTC())
		case <-hourlyTicker.C:
			s.runMaintenance(ctx, time.Now().UTC())
		}
	}
}

// --- 只读设置缓存，错过整点时当天补做一次。失败留审计记录，避免磁盘满时反复写库 ---
func (s *Scheduler) runBackupClock(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var attempted string
	for {
		attempted = s.checkBackup(ctx, time.Now().UTC(), attempted)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Scheduler) checkBackup(ctx context.Context, now time.Time, attempted string) string {
	date := now.Format(time.DateOnly)
	if attempted == date {
		return attempted
	}
	p, err := s.store.BackupSchedule(ctx)
	if err != nil {
		log.Printf("[backup] 读取定时备份计划失败: %v", err)
		return attempted
	}
	if !p.Enabled || now.Hour() < p.Hour {
		return attempted
	}
	if err := s.store.RunScheduledBackup(ctx, now, p.Keep); err != nil {
		log.Printf("[backup] 定时备份失败: %v", err)
		s.store.RecordAudit(ctx, "scheduler", "system", "backup.scheduled", date, "请检查存储空间、权限与服务日志", "", "fail")
	}
	return date
}

// --- 与小时巡检共用事务内的日期标记，两个任务同时触发也只提交一次 ---
func (s *Scheduler) runQuotaClock(ctx context.Context) {
	untilMidnight := func() time.Duration {
		now := time.Now().UTC()
		return now.Truncate(24 * time.Hour).Add(24 * time.Hour).Sub(now)
	}
	timer := time.NewTimer(untilMidnight())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			err := s.resetMonthlyUserTraffic(ctx, time.Now().UTC())
			delay := untilMidnight()
			if err != nil {
				// --- 失败不会推进日期标记，五分钟后从日账重建，保留期间已入账的流量 ---
				delay = min(delay, 5*time.Minute)
			}
			timer.Reset(delay)
		}
	}
}

// RunOnce executes one full maintenance pass (exported for unit tests).
func (s *Scheduler) RunOnce(ctx context.Context, now time.Time) {
	s.EnforceExpiredUsers(ctx, now)
	s.runMaintenance(ctx, now)
}

func (s *Scheduler) runMaintenance(ctx context.Context, now time.Time) {
	run := s.store.RetentionAt(now)
	quotaErr := s.resetMonthlyUserTraffic(ctx, now)
	if err := s.pruneOldLogs(ctx, run, quotaErr == nil); err != nil && ctx.Err() == nil {
		log.Printf("[scheduler] 历史清理未完成: %v", err)
	}
	s.runDailyCertRenewal(ctx, now)
	if s.onSubIPCertRenew != nil {
		s.onSubIPCertRenew(ctx)
	}
}

func (s *Scheduler) runDailyCertRenewal(ctx context.Context, now time.Time) {
	if s.onRenewCerts == nil {
		return
	}
	today := now.Format("2006-01-02")
	if s.store.GetSetting(ctx, "scheduler_last_cert_renew_date", "") == today {
		return
	}
	_ = s.store.SetSetting(ctx, "scheduler_last_cert_renew_date", today)
	s.onRenewCerts(ctx)
}

// --- 统一限制预加载套餐数和每条更新语句的用户数量 ---
const userBatchSize = 500

func updateUserBatch(tx *gorm.DB, ids []uint, patch map[string]any) error {
	if len(ids) == 0 {
		return nil
	}
	result := tx.Model(&store.User{}).Where("id IN ?", ids).Updates(patch)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(ids)) {
		return fmt.Errorf("用户更新不完整: 实际 %d，预期 %d", result.RowsAffected, len(ids))
	}
	return nil
}

// --- 两次巡检共享续期判断。同一周期统一更新，避免再进入月度补算 ---
type renewalGroups map[int][]*store.User

func (groups renewalGroups) collect(u *store.User, now time.Time) bool {
	if u.Plan.ExpireAction != "auto_renew" || !u.ExpiredAt(now) {
		return false
	}
	days := u.Plan.DefaultExpireDays
	if days == 0 {
		days = 30
	}
	groups[days] = append(groups[days], u)
	return true
}

// --- 在当前批次内完成分组和写入，不跨批保留用户指针。只有到期巡检汇总拦截名单 ---
func (groups renewalGroups) apply(tx *gorm.DB, now time.Time, expired map[uint]int64) (bool, error) {
	renewed := false
	for days, users := range groups {
		next, err := store.ExpiryAfterDays(now, days)
		if err != nil {
			// 旧数据或日期越界只影响该组，不清零用量，修正后由下一次巡检重试。
			log.Printf("[scheduler] 跳过 %d 个到期账号的自动续期，套餐示例 ID %d，天数 %d: %v", len(users), users[0].PlanID, days, err)
			if expired != nil {
				for _, u := range users {
					expired[u.ID] = u.ExpireAt.UTC().Unix()
				}
			}
			continue
		}
		ids := make([]uint, len(users))
		for i, u := range users {
			ids[i] = u.ID
		}
		if err := store.ClearLineUsage(tx, ids); err != nil {
			return false, err
		}
		patch := store.QuotaResetStamp(now)
		patch["expire_at"] = next
		patch["traffic_used_bytes"] = 0
		if err := updateUserBatch(tx, ids, patch); err != nil {
			return false, fmt.Errorf("自动续期失败: %w", err)
		}
		renewed = true
	}
	return renewed, nil
}

// EnforceExpiredUsers 立即执行一次到期巡检。
func (s *Scheduler) EnforceExpiredUsers(ctx context.Context, now time.Time) {
	s.sweepExpiry(ctx, now, nil)
}

// --- 复用巡检结果，仅登记下一次巡检之前需要自动续期的账号 ---
func (s *Scheduler) sweepExpiry(ctx context.Context, now time.Time, window *expiryWindow) {
	now = now.UTC()
	expired := make(map[uint]int64)
	renewed := false

	// -------------------- 从写事务读取并更新到期状态 --------------------
	db := s.store.DB()
	if db == nil {
		log.Printf("[scheduler] 到期用户处理失败，当前数据库不可用")
		return
	}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var users []store.User
		// --- 旧库可含带时区的日期，SQLite 按文本排序。先按索引多取一天，
		// 再按实际时刻判断，避免漏掉本地日期已跨日的到期用户。 ---
		return expiryUsers(tx).Where("expire_at <= ?", now.AddDate(0, 0, 1)).
			FindInBatches(&users, userBatchSize, func(_ *gorm.DB, _ int) error {
				renewals := make(renewalGroups)
				var disable []uint
				for i := range users {
					u := &users[i]
					if !u.ExpiredAt(now) {
						if window != nil && u.Plan.ExpireAction == "auto_renew" && u.ExpireAt != nil && u.ExpireAt.Before(window.until) {
							window.pending = append(window.pending, renewalDeadline{u.ID, u.ExpireAt.UTC()})
						}
						continue
					}
					if renewals.collect(u, now) {
						continue
					}
					if u.Plan.ExpireAction == "" || u.Plan.ExpireAction == "disable" {
						disable = append(disable, u.ID)
					}
					expired[u.ID] = u.ExpireAt.UTC().Unix()
				}
				applied, err := renewals.apply(tx, now, expired)
				if err != nil {
					return err
				}
				renewed = renewed || applied
				return updateUserBatch(tx, disable, map[string]any{"enabled": false})
			}).Error
	})
	if err != nil {
		log.Printf("[scheduler] 到期用户处理失败: %v", err)
		return
	}

	// -------------------- 提交后从当前数据库构建 Agent 配置 --------------------
	if window != nil {
		window.db = db
	}
	if s.recordExpiryChanges(db, expired, renewed) && s.hub != nil {
		s.hub.BroadcastConfigSync(ctx)
	}
}

// 切库后相同用户 ID 和到期时间也需要重新同步，迟到的旧事务不能覆盖新库状态。
func (s *Scheduler) recordExpiryChanges(db *gorm.DB, expired map[uint]int64, renewed bool) bool {
	s.enforcedMu.Lock()
	defer s.enforcedMu.Unlock()
	if s.store.DB() != db {
		return false
	}
	changed := renewed
	for id, when := range expired {
		if previous, ok := s.enforcedExpire[id]; s.enforcedDB != db || !ok || previous != when {
			changed = true
			break
		}
	}
	s.enforcedDB, s.enforcedExpire = db, expired
	return changed
}

func (s *Scheduler) pruneOldLogs(ctx context.Context, run store.RetentionRun, allowUserTrafficPrune bool) error {
	var failures []error
	report := func(name string, n int64, err error) {
		if err != nil {
			failures = append(failures, fmt.Errorf("%s已清理 %d 条: %w", name, n, err))
		} else if n > 0 {
			log.Printf("[scheduler] %s已清理 %d 条", name, n)
		}
	}

	// --- 各类数据独立清理，旧配置损坏时跳过该项，避免按更短的默认值误删 ---
	for _, job := range []struct {
		key   string
		name  string
		prune func(context.Context, time.Duration) (int64, error)
	}{
		{store.SettingLatencyRetentionDays, "延迟记录", run.PruneOldLatencyLogs},
		{store.SettingMetricsRetentionDays, "分钟统计", run.PruneOldMetricsHistory},
	} {
		if !run.Current(s.store) {
			return errors.Join(failures...)
		}
		days, err := store.ParseRetentionDays(s.store.GetSetting(ctx, job.key, ""))
		if err != nil {
			report(job.name, 0, err)
			continue
		}
		n, err := job.prune(ctx, time.Duration(days)*24*time.Hour)
		report(job.name, n, err)
	}

	n, err := run.PruneOldAlertEvents(ctx, 30*24*time.Hour)
	report("告警记录", n, err)
	n, err = run.PruneOldAuditLogs(ctx, 90*24*time.Hour, 10000)
	report("审计日志", n, err)

	// --- 即便切换恰好发生在检查之后，清理仍然只使用旧句柄 ---
	if !run.Current(s.store) {
		return errors.Join(failures...)
	}
	days, err := store.ParseRetentionDays(s.store.GetSetting(ctx, store.SettingTrafficRetentionDays, ""))
	n = 0
	if err == nil {
		n, err = run.PruneOldTraffic(ctx, days, allowUserTrafficPrune)
	}
	report("每日流量", n, err)
	return errors.Join(failures...)
}

// --- 同一重置日共用一条更新语句，按外层用户 ID 独立汇总当期用量 ---
func rebuildMonthlyUsage(tx *gorm.DB, ids []uint, due time.Time, today string) error {
	from := due.Format(time.DateOnly)
	usage := tx.Model(&store.TrafficDaily{}).
		Select("COALESCE(SUM(billed_bytes), 0)").
		Where("user_id = users.id AND stat_date BETWEEN ? AND ?", from, today)
	patch := store.QuotaResetStamp(due)
	patch["traffic_used_bytes"] = gorm.Expr("(?)", usage)
	if err := updateUserBatch(tx, ids, patch); err != nil {
		return fmt.Errorf("重建月度用量: %w", err)
	}
	return store.RebuildLineUsage(tx, ids, from, today)
}

func (s *Scheduler) resetMonthlyUserTraffic(ctx context.Context, now time.Time) error {
	now = now.UTC()
	todayAt := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	today := todayAt.Format(time.DateOnly)
	if s.store.GetSetting(ctx, store.SettingLastTrafficResetDate, "") == today {
		return nil
	}

	marker := make(map[string]string, 1)
	changed := false
	err := s.store.UpdateWithSettings(ctx, marker, func(tx *gorm.DB) error {
		var row store.SystemSetting
		err := tx.First(&row, "key = ?", store.SettingLastTrafficResetDate).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		last, err := time.Parse(time.DateOnly, row.Value)
		if err != nil {
			// 老库缺少标记时从今日开始。
			last = todayAt.AddDate(0, 0, -1)
		}
		if !last.Before(todayAt) {
			return nil
		}

		// --- 按主键分批读取，限制套餐预加载与用量更新的参数数量 ---
		var users []store.User
		err = tx.Select("id", "plan_id", "expire_at", "created_at", "quota_reset_utc_date", "custom_reset_day").
			Preload("Plan", func(plan *gorm.DB) *gorm.DB {
				return plan.Select("id", "expire_action", "default_expire_days", "monthly_reset_enabled", "reset_day", "reset_mode")
			}).FindInBatches(&users, userBatchSize, func(_ *gorm.DB, _ int) error {
			renewals := make(renewalGroups)
			groups := make(map[time.Time][]uint)
			for i := range users {
				u := &users[i]
				if renewals.collect(u, now) {
					continue
				}
				day, enabled := u.TrafficResetDay()
				if !enabled {
					continue
				}
				due := store.TrafficResetDate(todayAt, day)
				if due.After(todayAt) {
					previousMonth := time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, time.UTC)
					due = store.TrafficResetDate(previousMonth, day)
				}
				cutoff := due.Format(time.DateOnly)
				if !due.After(last) || u.QuotaResetUTCDate >= cutoff ||
					u.CreatedAt.UTC().Format(time.DateOnly) > cutoff {
					continue
				}
				groups[due] = append(groups[due], u.ID)
			}
			applied, err := renewals.apply(tx, now, nil)
			if err != nil {
				return err
			}
			changed = changed || applied
			for due, ids := range groups {
				if err := rebuildMonthlyUsage(tx, ids, due, today); err != nil {
					return err
				}
				changed = true
			}
			return nil
		}).Error
		if err != nil {
			return err
		}
		marker[store.SettingLastTrafficResetDate] = today
		return nil
	})
	if err != nil {
		log.Printf("[scheduler] %s 配额重置失败: %v", today, err)
		return err
	}
	if s.hub != nil && changed {
		s.hub.BroadcastConfigSync(ctx)
	}
	return nil
}
