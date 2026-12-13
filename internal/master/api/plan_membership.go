package api

import (
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

var errPlanMissing = errors.New("所选套餐不存在")

func writePlanError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errPlanMissing), errors.Is(err, store.ErrInvalidExpiry):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(w, http.StatusNotFound, "未找到匹配的用户")
	case errors.Is(err, gorm.ErrDuplicatedKey), strings.Contains(err.Error(), "UNIQUE constraint"):
		writeErr(w, http.StatusBadRequest, "名称或编号已存在")
	default:
		log.Printf("[api] 保存套餐或用户关联失败: %v", err)
		writeErr(w, http.StatusInternalServerError, "保存失败，请稍后重试")
	}
}

// --- 套餐不存在与数据库故障分别处理，禁止默认关联到其他套餐 ---
func loadSelectedPlan(db *gorm.DB, id uint, plan *store.Plan) error {
	if id == 0 {
		return errPlanMissing
	}
	err := db.First(plan, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errPlanMissing
	}
	return err
}

func requirePlan(db *gorm.DB, id uint) error {
	return loadSelectedPlan(db.Select("id"), id, &store.Plan{})
}

// 耗时的开户准备在锁外完成，写入前重新读取套餐，确保默认有效期与提交时一致。
func createPlanUsers(db *gorm.DB, id uint, days int, permanent bool, create func(*gorm.DB, store.Plan, *time.Time) error) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var plan store.Plan
		if err := loadSelectedPlan(tx, id, &plan); err != nil {
			return err
		}
		expiry, err := initialUserExpiry(plan.DefaultExpireDays, days, permanent)
		if err != nil {
			return err
		}
		return create(tx, plan, expiry)
	})
}

// --- 单人编辑兼容两种字段名，统一转成数据库列名后再写入 ---
func validatePlanChange(tx *gorm.DB, patch map[string]any) error {
	var id uint
	for key, raw := range patch {
		if !strings.EqualFold(strings.ReplaceAll(key, "_", ""), "planid") {
			continue
		}
		value, ok := raw.(float64)
		if !ok || value <= 0 || value > 1<<53-1 || float64(uint(value)) != value || id != 0 {
			return errPlanMissing
		}
		id = uint(value)
		delete(patch, key)
	}
	if id == 0 {
		return nil
	}
	patch["plan_id"] = id
	return requirePlan(tx, id)
}

// --- 调用方持有写事务。只改套餐归属，保留用量、到期时间和启用状态 ---
func switchUserPlans(tx *gorm.DB, ids []uint, planID uint) (int, error) {
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if err := requirePlan(tx, planID); err != nil {
		return 0, err
	}
	for batch := range slices.Chunk(ids, 500) {
		result := tx.Model(&store.User{}).Where("id IN ?", batch).Update("plan_id", planID)
		if result.Error != nil {
			return 0, result.Error
		}
		if result.RowsAffected != int64(len(batch)) {
			return 0, gorm.ErrRecordNotFound
		}
	}
	return len(ids), nil
}
