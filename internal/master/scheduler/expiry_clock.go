package scheduler

import (
	"context"
	"log"
	"slices"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

const (
	expirySweepInterval = 5 * time.Minute
	renewalBatchSpacing = 5 * time.Second
)

type renewalDeadline struct {
	id uint
	at time.Time
}

type expiryWindow struct {
	db      *gorm.DB
	until   time.Time
	pending []renewalDeadline
}

// --- 巡检和定时续期读取相同的账号、套餐字段，排除已停用及永久账号 ---
func expiryUsers(tx *gorm.DB) *gorm.DB {
	return tx.Select("id", "plan_id", "expire_at").
		Preload("Plan", func(plan *gorm.DB) *gorm.DB {
			return plan.Select("id", "expire_action", "default_expire_days")
		}).
		Where("enabled = ? AND expire_at IS NOT NULL", true)
}

// --- 每轮仅保存五分钟内的到期时间和用户编号，共用一个计时器 ---
func (s *Scheduler) runExpiryClock(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	var window expiryWindow
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		now := time.Now().UTC()
		var earliest time.Time
		if !now.Before(window.until) {
			window = expiryWindow{until: now.Add(expirySweepInterval)}
			s.sweepExpiry(ctx, now, &window)
			slices.SortFunc(window.pending, func(a, b renewalDeadline) int { return a.at.Compare(b.at) })
		} else {
			var ids []uint
			for len(window.pending) > 0 && !window.pending[0].at.After(now) {
				ids = append(ids, window.pending[0].id)
				window.pending = window.pending[1:]
			}
			if len(ids) > 0 {
				s.renewScheduled(ctx, window.db, now, ids)
				// 相邻账号可能只相差几毫秒，合并后续到期批次，避免逐个广播完整配置。
				earliest = now.Add(renewalBatchSpacing)
			}
		}
		next := window.until
		if window.db != nil && len(window.pending) > 0 {
			candidate := window.pending[0].at
			if candidate.Before(earliest) {
				candidate = earliest
			}
			if candidate.Before(next) {
				next = candidate
			}
		}
		timer.Reset(time.Until(next))
	}
}

// --- 定时器只提供候选编号。管理员可能已经续期、停用或更换了套餐，写入前重新核对 ---
func (s *Scheduler) renewScheduled(ctx context.Context, db *gorm.DB, now time.Time, ids []uint) {
	if db == nil || s.store.DB() != db {
		return
	}
	changed := false
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for batch := range slices.Chunk(ids, userBatchSize) {
			var users []store.User
			if err := expiryUsers(tx).Where("id IN ?", batch).Find(&users).Error; err != nil {
				return err
			}
			renewals := make(renewalGroups)
			for i := range users {
				renewals.collect(&users[i], now)
			}
			applied, err := renewals.apply(tx, now, nil)
			if err != nil {
				return err
			}
			changed = changed || applied
		}
		return nil
	})
	if err != nil {
		log.Printf("[scheduler] 定时续期失败，下一轮巡检重试: %v", err)
		return
	}
	if changed && s.hub != nil && s.store.DB() == db {
		s.hub.BroadcastConfigSync(ctx)
	}
}
