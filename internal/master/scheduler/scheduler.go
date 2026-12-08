package scheduler

import (
	"context"
	"errors"
	"log"
	"strconv"
	"sync"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// Scheduler executes periodic low-overhead maintenance jobs on Master:
//   - Monthly traffic reset (supporting both fixed_day and bind_date modes)
//   - Latency log & daily traffic retention pruning
//   - 5-minute expired-user enforcement & auto-renew sync to Agents
//   - Daily ManagedCertificate auto-renewal hook
type Scheduler struct {
	store            *store.Store
	hub              *hub.Hub
	onRenewCerts     func(context.Context)
	onSubIPCertRenew func(context.Context)
	enforcedMu       sync.Mutex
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

// Run runs an initial pass after 10s, enforces expiries every 5m, and executes hourly maintenance until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	initTimer := time.NewTimer(10 * time.Second)
	defer initTimer.Stop()

	hourlyTicker := time.NewTicker(1 * time.Hour)
	defer hourlyTicker.Stop()

	expiryTicker := time.NewTicker(5 * time.Minute)
	defer expiryTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
			s.RunOnce(ctx, time.Now().UTC())
		case <-expiryTicker.C:
			s.EnforceExpiredUsers(ctx, time.Now().UTC())
		case <-hourlyTicker.C:
			s.RunOnce(ctx, time.Now().UTC())
		}
	}
}

// RunOnce executes one full maintenance pass (exported for unit tests).
func (s *Scheduler) RunOnce(ctx context.Context, now time.Time) {
	s.EnforceExpiredUsers(ctx, now)
	s.resetMonthlyUserTraffic(ctx, now)
	s.pruneOldLogs(ctx, now)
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

// EnforceExpiredUsers immediately kicks newly expired users (or rolls over auto_renew plans) every 5 minutes.
func (s *Scheduler) EnforceExpiredUsers(ctx context.Context, now time.Time) {
	var users []store.User
	if err := s.store.ReadDB().WithContext(ctx).Preload("Plan").Where("enabled = ? AND expire_at IS NOT NULL AND expire_at <= ?", true, now).Find(&users).Error; err != nil {
		return
	}
	activeExpired := make(map[uint]struct{}, len(users))
	anyRenewed := false
	for i := range users {
		u := &users[i]
		if u.ExpireAt == nil || !now.After(*u.ExpireAt) {
			continue
		}
		if u.Plan.ExpireAction == "auto_renew" {
			days := u.Plan.DefaultExpireDays
			if days <= 0 {
				days = 30
			}
			nextExp := now.AddDate(0, 0, days)
			if err := s.store.DB().WithContext(ctx).Model(&store.User{}).Where("id = ?", u.ID).Updates(map[string]any{
				"expire_at":            &nextExp,
				"traffic_used_bytes":   0,
				"quota_reset_utc_date": now.UTC().Format(time.DateOnly),
			}).Error; err == nil {
				anyRenewed = true
			}
			continue
		}

		activeExpired[u.ID] = struct{}{}
		if u.Plan.ExpireAction == "" || u.Plan.ExpireAction == "disable" {
			_ = s.store.DB().WithContext(ctx).Model(&store.User{}).Where("id = ?", u.ID).Update("enabled", false).Error
		}

		expUnix := u.ExpireAt.UTC().Unix()
		s.enforcedMu.Lock()
		already := s.enforcedExpire[u.ID] == expUnix
		if !already {
			s.enforcedExpire[u.ID] = expUnix
		}
		s.enforcedMu.Unlock()

		if !already && s.hub != nil {
			s.hub.PushUserDelta(ctx, protocol.UserDeltaBlock, protocol.UserPolicy{
				UserID:   u.ID,
				Username: u.Username,
				UUID:     u.UUID,
				Enabled:  false,
			}, nil)
		}
	}
	// Prune stale entries for users that were renewed, disabled, or deleted.
	s.enforcedMu.Lock()
	for uid := range s.enforcedExpire {
		if _, ok := activeExpired[uid]; !ok {
			delete(s.enforcedExpire, uid)
		}
	}
	s.enforcedMu.Unlock()

	if anyRenewed && s.hub != nil {
		s.hub.BroadcastConfigSync(ctx)
	}
}

func (s *Scheduler) pruneOldLogs(ctx context.Context, now time.Time) {
	latDays, _ := strconv.Atoi(s.store.GetSetting(ctx, store.SettingLatencyRetentionDays, "7"))
	if latDays <= 0 {
		latDays = 7
	}
	if n, err := s.store.PruneOldLatencyLogs(ctx, time.Duration(latDays)*24*time.Hour); err == nil && n > 0 {
		log.Printf("[scheduler] pruned %d old latency logs (>%dd)", n, latDays)
	}

	metricsDays, _ := strconv.Atoi(s.store.GetSetting(ctx, store.SettingMetricsRetentionDays, "7"))
	if metricsDays <= 0 {
		metricsDays = 7
	}
	if n, err := s.store.PruneOldMetricsHistory(ctx, time.Duration(metricsDays)*24*time.Hour); err == nil && n > 0 {
		log.Printf("[scheduler] pruned %d old metrics history points (>%dd)", n, metricsDays)
	}

	if n, err := s.store.PruneOldAlertEvents(ctx, 30*24*time.Hour); err == nil && n > 0 {
		log.Printf("[scheduler] pruned %d old alert events (>30d)", n)
	}

	if n, err := s.store.PruneOldAuditLogs(ctx, 90*24*time.Hour, 10000); err == nil && n > 0 {
		log.Printf("[scheduler] pruned %d old audit logs (>90d or >10000 rows)", n)
	}

	trafficDays, _ := strconv.Atoi(s.store.GetSetting(ctx, store.SettingTrafficRetentionDays, "90"))
	if trafficDays <= 0 {
		trafficDays = 90
	}
	cutoffDate := now.AddDate(0, 0, -trafficDays).Format("2006-01-02")
	_ = s.store.DB().WithContext(ctx).Where("stat_date < ?", cutoffDate).Delete(&store.TrafficDaily{}).Error
	_ = s.store.DB().WithContext(ctx).Where("stat_date < ?", cutoffDate).Delete(&store.NodeTrafficDaily{}).Error
}

func (s *Scheduler) resetMonthlyUserTraffic(ctx context.Context, now time.Time) {
	now = now.UTC()
	todayAt := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	today := todayAt.Format(time.DateOnly)
	if s.store.GetSetting(ctx, store.SettingLastTrafficResetDate, "") == today {
		return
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

		var users []store.User
		if err := tx.Preload("Plan").Find(&users).Error; err != nil {
			return err
		}
		for i := range users {
			u := &users[i]
			if u.ExpireAt != nil && now.After(*u.ExpireAt) && u.Plan.ExpireAction == "auto_renew" {
				days := u.Plan.DefaultExpireDays
				if days <= 0 {
					days = 30
				}
				if err := tx.Model(u).Updates(map[string]any{
					"expire_at": now.AddDate(0, 0, days), "traffic_used_bytes": 0,
					"quota_reset_utc_date": today,
				}).Error; err != nil {
					return err
				}
				changed = true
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
			var used int64
			if err := tx.Model(&store.TrafficDaily{}).
				Where("user_id = ? AND stat_date >= ? AND stat_date <= ?", u.ID, cutoff, today).
				Select("COALESCE(SUM(billed_bytes), 0)").Scan(&used).Error; err != nil {
				return err
			}
			if err := tx.Model(u).Updates(map[string]any{
				"traffic_used_bytes":   used,
				"quota_reset_utc_date": cutoff,
			}).Error; err != nil {
				return err
			}
			changed = true
		}
		marker[store.SettingLastTrafficResetDate] = today
		return nil
	})
	if err != nil {
		log.Printf("[scheduler] %s 配额重置失败: %v", today, err)
		return
	}
	if s.hub != nil && changed {
		s.hub.BroadcastConfigSync(ctx)
	}
}
