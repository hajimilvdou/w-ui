package scheduler

import (
	"context"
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
	s.pruneOldLogs(ctx, now)
	s.EnforceExpiredUsers(ctx, now)
	s.resetMonthlyUserTraffic(ctx, now)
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
				"expire_at":          &nextExp,
				"traffic_used_bytes": 0,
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
	// Only trigger resets once per day, tracked via a lightweight SystemSetting marker.
	today := now.Format("2006-01-02")
	if s.store.GetSetting(ctx, "scheduler_last_reset_date", "") == today {
		return
	}

	var users []store.User
	if err := s.store.ReadDB().WithContext(ctx).Preload("Plan").Find(&users).Error; err != nil {
		return
	}

	lastDayOfMonth := time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	dayToday := now.Day()

	type renewItem struct {
		id      uint
		nextExp time.Time
	}
	var toRenew []renewItem
	var toResetIDs []uint

	for i := range users {
		u := &users[i]
		// Handle auto_renew expiry action if plan configures automatic renewal.
		if u.ExpireAt != nil && now.After(*u.ExpireAt) && u.Plan.ExpireAction == "auto_renew" {
			days := u.Plan.DefaultExpireDays
			if days <= 0 {
				days = 30
			}
			toRenew = append(toRenew, renewItem{id: u.ID, nextExp: now.AddDate(0, 0, days)})
			continue
		}
		if !u.Plan.MonthlyResetEnabled && u.CustomResetDay <= 0 {
			continue
		}
		resetDay := u.CustomResetDay
		if resetDay <= 0 {
			if u.Plan.ResetMode == "bind_date" {
				resetDay = u.CreatedAt.UTC().Day()
			} else {
				resetDay = u.Plan.ResetDay
			}
		}
		if resetDay <= 0 {
			resetDay = 1
		}
		effectiveDay := resetDay
		if effectiveDay > lastDayOfMonth {
			effectiveDay = lastDayOfMonth
		}
		if dayToday == effectiveDay && u.TrafficUsedBytes > 0 {
			toResetIDs = append(toResetIDs, u.ID)
		}
	}

	anyReset := false
	if len(toRenew) > 0 || len(toResetIDs) > 0 {
		if err := s.store.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			for _, item := range toRenew {
				exp := item.nextExp
				if err := tx.Model(&store.User{}).Where("id = ?", item.id).Updates(map[string]any{
					"expire_at":          &exp,
					"traffic_used_bytes": 0,
				}).Error; err != nil {
					return err
				}
			}
			if len(toResetIDs) > 0 {
				if err := tx.Model(&store.User{}).Where("id IN ?", toResetIDs).Update("traffic_used_bytes", 0).Error; err != nil {
					return err
				}
			}
			return nil
		}); err == nil {
			anyReset = true
		}
	}

	_ = s.store.SetSetting(ctx, "scheduler_last_reset_date", today)
	if anyReset && s.hub != nil {
		s.hub.BroadcastConfigSync(ctx)
	}
}
