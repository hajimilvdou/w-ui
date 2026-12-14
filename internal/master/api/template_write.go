package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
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

// explicitClientTemplateFormat 解析套餐 client_templates 显式指定的客户端格式（不识别或纯节点格式返回 false）。
func explicitClientTemplateFormat(clientKey string) (sub.ClientFormat, bool) {
	switch strings.ToLower(strings.TrimSpace(clientKey)) {
	case "clash", "mihomo", "stash", "yaml":
		return sub.FormatClash, true
	case "singbox", "sing-box", "sfa", "sfi", "sfm", "sft", "json":
		return sub.FormatSingBox, true
	case "surge", "surge5", "conf":
		return sub.FormatSurge, true
	default:
		return "", false
	}
}

// --- 只校验本次提交的引用，允许旧记录单独修改其他字段；并对显式跨客户端分配按目标格式预检 ---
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
	var tpls []store.SubTemplate
	if err := tx.Model(&store.SubTemplate{}).
		Select("id", "groups_spec_json", "custom_rules_json", "cdn_mirror").
		Where("id IN ?", selected).Find(&tpls).Error; err != nil {
		return err
	}
	if len(tpls) != len(selected) {
		return errTemplateMissing
	}
	byID := make(map[uint]store.SubTemplate, len(tpls))
	for _, tpl := range tpls {
		byID[tpl.ID] = tpl
	}
	for clientKey, id := range clients {
		if id == 0 {
			continue
		}
		format, ok := explicitClientTemplateFormat(clientKey)
		if !ok {
			continue
		}
		tpl := byID[id]
		if err := sub.ValidateCDNMirror(tpl.CDNMirror); err != nil {
			return templateValidationError{err: fmt.Errorf("所选模板不兼容 %s 客户端: %v", clientKey, err)}
		}
		if _, err := decodeTemplateContent([]byte(tpl.GroupsSpecJSON), []byte(tpl.CustomRulesJSON), format); err != nil {
			return templateValidationError{err: fmt.Errorf("所选模板不兼容 %s 客户端: %v", clientKey, err)}
		}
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
