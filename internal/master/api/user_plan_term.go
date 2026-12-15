package api

import (
	"errors"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

var errTermPast = errors.New("计算出的到期时间必须晚于当前时间")

type userEditOptions struct {
	ExpectedDays *int
	Term         *planTermEdit
	Expected     renewalSnapshot
}

type planTermEdit struct {
	Days      int        `json:"days"`
	Start     *time.Time `json:"start_at"`
	Permanent bool       `json:"permanent"`
}

// --- 指定起算时间只改变到期日。普通续期保留剩余时间，已过期或永久从现在算 ---
func (term planTermEdit) expiry(current *time.Time, now time.Time) (*time.Time, error) {
	if term.Permanent {
		return nil, nil
	}
	base := now
	if term.Start != nil {
		base = *term.Start
	} else if current != nil && current.After(now) {
		base = *current
	}
	next, err := store.ExpiryAfterDays(base, term.Days)
	if err == nil && next != nil && !next.After(now) {
		return nil, errTermPast
	}
	return next, err
}

// --- 切换前存入原套餐的绝对期限，从历史中取回目标套餐。没有记录才使用默认天数 ---
// 调用方在同一事务内写回当前绑定。历史表有记录且到期为空，表示永久。
func switchPlanTerms(tx *gorm.DB, users []store.User, planID uint, now time.Time, expectedDays *int) error {
	var plan store.Plan
	if err := loadSelectedPlan(tx.Select("id", "default_expire_days"), planID, &plan); err != nil {
		return err
	}
	var previous []store.UserPlanTerm
	var ids []uint
	for _, u := range users {
		if u.PlanID == planID {
			continue
		}
		ids = append(ids, u.ID)
		if u.PlanID != 0 {
			previous = append(previous, store.UserPlanTerm{UserID: u.ID, PlanID: u.PlanID, ExpireAt: u.ExpireAt})
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if len(previous) > 0 {
		result := tx.CreateInBatches(&previous, 250)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != int64(len(previous)) {
			return errRenewalChanged
		}
	}
	var saved []store.UserPlanTerm
	const filter = "plan_id = ? AND user_id IN ?"
	if err := tx.Where(filter, planID, ids).Find(&saved).Error; err != nil {
		return err
	}
	restored := make(map[uint]*time.Time, len(saved))
	for _, row := range saved {
		restored[row.UserID] = row.ExpireAt
	}
	if len(saved) > 0 {
		result := tx.Where(filter, planID, ids).Delete(&store.UserPlanTerm{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != int64(len(saved)) {
			return errRenewalChanged
		}
	}
	for i := range users {
		u := &users[i]
		if u.PlanID == planID {
			continue
		}
		expiry, ok := restored[u.ID]
		if !ok {
			if expectedDays != nil && *expectedDays != plan.DefaultExpireDays {
				return errPlanExpiryChanged
			}
			var err error
			expiry, err = store.ExpiryAfterDays(now, plan.DefaultExpireDays)
			if err != nil {
				return err
			}
		}
		u.PlanID, u.ExpireAt = planID, expiry
	}
	return nil
}

// --- 同一用户的账户资料、套餐和有效期一次提交，旧客户端仍可直接指定到期时间 ---
func (opts userEditOptions) apply(tx *gorm.DB, u store.User, patch map[string]any, now time.Time) error {
	if err := opts.Expected.check(&u); err != nil {
		return err
	}
	if planID, ok := patch["plan_id"].(uint); ok {
		users := []store.User{u}
		if err := switchPlanTerms(tx, users, planID, now, opts.ExpectedDays); err != nil {
			return err
		}
		if _, explicit := patch["expire_at"]; !explicit && planID != u.PlanID {
			patch["expire_at"] = users[0].ExpireAt
		}
		u = users[0]
	}
	if opts.Term != nil {
		if opts.Expected[u.ID].PlanID == nil {
			return errRenewalChanged
		}
		next, err := opts.Term.expiry(u.ExpireAt, now)
		if err != nil {
			return err
		}
		patch["expire_at"], patch["enabled"] = next, true
	}
	return writeCurrentUser(tx, u, patch)
}
