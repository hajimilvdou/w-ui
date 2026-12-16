package api

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

var errPlanMissing = errors.New("所选套餐不存在")
var errPlanExpiryChanged = errors.New("套餐默认有效期已变化，本次操作未执行，请核对后重新提交")

func writePlanError(w http.ResponseWriter, err error) {
	var validErr templateValidationError
	switch {
	case errors.Is(err, errWizardPlanInUse), errors.Is(err, errPlanExpiryChanged), errors.Is(err, errRenewalChanged):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.As(err, &validErr):
		writeErr(w, http.StatusBadRequest, validErr.Error())
	case errors.Is(err, errPlanRules), errors.Is(err, errPlanMissing), errors.Is(err, store.ErrInvalidExpiry), errors.Is(err, errTermPast),
		errors.Is(err, errTemplateMissing), errors.Is(err, errTemplateMapping):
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
func createPlanUsers(db *gorm.DB, id uint, days int, permanent bool, create func(*gorm.DB, store.Plan, *time.Time) error) ([]uint, error) {
	return saveUserChange(db, func(tx *gorm.DB) error {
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
