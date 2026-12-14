package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

var (
	errTemplateMissing = errors.New("所选模板已不存在，请刷新后重试")
	errTemplateBuiltin = errors.New("系统内置模板不可删除")
	errTemplateMapping = errors.New("客户端模板设置格式错误")
)

type templateValidationError struct{ err error }

func (e templateValidationError) Error() string { return e.err.Error() }

func writeTemplateError(w http.ResponseWriter, err error) {
	var validErr templateValidationError
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(w, http.StatusNotFound, "模板不存在")
	case errors.As(err, &validErr):
		writeErr(w, http.StatusBadRequest, validErr.Error())
	case errors.Is(err, errTemplateBuiltin), errors.Is(err, errTemplateMapping):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, gorm.ErrDuplicatedKey), strings.Contains(err.Error(), "UNIQUE constraint"):
		writeErr(w, http.StatusBadRequest, "模板名称已存在")
	default:
		writeErr(w, http.StatusInternalServerError, "模板操作失败，请稍后重试")
	}
}

// --- 只校验本次提交的引用，允许旧记录单独修改其他字段 ---
func validateTemplateRefs(tx *gorm.DB, defaultID uint, raw string) error {
	var clients map[string]uint
	if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &clients) != nil {
		return errTemplateMapping
	}
	ids := map[uint]struct{}{defaultID: {}}
	for _, id := range clients {
		ids[id] = struct{}{}
	}
	delete(ids, 0)
	if len(ids) == 0 {
		return nil
	}
	selected := make([]uint, 0, len(ids))
	for id := range ids {
		selected = append(selected, id)
	}
	var count int64
	if err := tx.Model(&store.SubTemplate{}).Where("id IN ?", selected).Count(&count).Error; err != nil {
		return err
	}
	if count != int64(len(selected)) {
		return errTemplateMissing
	}
	return nil
}

// --- 用户门户在一条更新语句中同时检查当前会话和模板可见性 ---
func savePreferredTemplate(db *gorm.DB, userID uint, epoch int64, id uint) error {
	scope := func() *gorm.DB { return store.UserSessionScope(db, userID, epoch) }
	query := scope()
	visible := db.Model(&store.SubTemplate{}).Where("id = ? AND user_visible = ?", id, true)
	if id != 0 {
		query = query.Where("EXISTS (?)", visible.Select("id"))
	}
	result := query.Update("preferred_template_id", id)
	if result.Error != nil || result.RowsAffected != 0 {
		return requireSingleWrite(result)
	}
	// --- 零行也可能是数据库忽略了写入，不能一律判为会话失效 ---
	var count int64
	if err := scope().Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return gorm.ErrRecordNotFound
	}
	if id != 0 {
		if err := visible.Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			return errTemplateMissing
		}
	}
	return requireSingleWrite(result)
}

// --- 删除只移除对应客户端的指定项，其他模板及订阅读取顺序保持不变 ---
func detachPlanTemplates(tx *gorm.DB, id uint) error {
	var plans []store.Plan
	if err := tx.Select("id", "default_template_id", "client_templates_json").
		Where("default_template_id = ? OR client_templates_json <> ?", id, "{}").Find(&plans).Error; err != nil {
		return err
	}
	for _, plan := range plans {
		patch := map[string]any{}
		if plan.DefaultTemplateID == id {
			patch["default_template_id"] = 0
		}
		var clients map[string]uint
		if strings.TrimSpace(plan.ClientTemplatesJSON) != "" && json.Unmarshal([]byte(plan.ClientTemplatesJSON), &clients) != nil {
			return fmt.Errorf("套餐 %d 的%w，请修复后重试", plan.ID, errTemplateMapping)
		}
		before := len(clients)
		for family, value := range clients {
			if value == id {
				delete(clients, family)
			}
		}
		if len(clients) != before {
			encoded, err := json.Marshal(clients)
			if err != nil {
				return err
			}
			patch["client_templates_json"] = string(encoded)
		}
		if len(patch) > 0 {
			if err := requireSingleWrite(tx.Model(&plan).Updates(patch)); err != nil {
				return err
			}
		}
	}
	return nil
}

func deleteSubscriptionTemplate(db *gorm.DB, id uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var tpl store.SubTemplate
		if err := tx.Select("id", "is_builtin").First(&tpl, id).Error; err != nil {
			return err
		}
		if tpl.IsBuiltin {
			return errTemplateBuiltin
		}
		if err := detachPlanTemplates(tx, id); err != nil {
			return err
		}
		// --- 包括已停用用户，防止重新启用后仍指向已删除的模板 ---
		// --- 独立构建统计和更新语句，避免 Count 的 FROM 子句进入 UPDATE ---
		users := tx.Model(&store.User{}).Where("preferred_template_id = ?", id).Session(&gorm.Session{})
		var expected int64
		if err := users.Count(&expected).Error; err != nil {
			return err
		}
		if expected > 0 {
			result := users.Update("preferred_template_id", 0)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != expected {
				return errors.New("用户模板偏好未全部清除")
			}
		}
		return requireSingleWrite(tx.Delete(&tpl))
	})
}
