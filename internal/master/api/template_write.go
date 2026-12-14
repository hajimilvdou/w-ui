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

// canonicalClientTemplateKey 统一套餐 client_templates_json 的客户端键名与目标校验格式，
// 使保存预检与订阅读取使用同一套规范，消除 mihomo/sfa/surge5 等别名分歧。
func canonicalClientTemplateKey(clientKey string) (family string, format sub.ClientFormat, hasGroupFormat bool) {
	switch strings.ToLower(strings.TrimSpace(clientKey)) {
	case "clash", "mihomo", "stash", "yaml":
		return "clash", sub.FormatClash, true
	case "singbox", "sing-box", "sfa", "sfi", "sfm", "sft", "json":
		return "singbox", sub.FormatSingBox, true
	case "surge", "surge5", "conf":
		return "surge", sub.FormatSurge, true
	case "loon":
		return "loon", "", false
	case "qx", "quantumultx":
		return "quantumultx", "", false
	default:
		return strings.ToLower(strings.TrimSpace(clientKey)), "", false
	}
}

// normalizedClientTemplates 解析并归一化套餐客户端模板映射；不同别名指向冲突的非零模板 ID 时报错。
func normalizedClientTemplates(raw string) (map[string]uint, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var rawMap map[string]uint
	if json.Unmarshal([]byte(raw), &rawMap) != nil {
		return nil, errTemplateMapping
	}
	out := make(map[string]uint, len(rawMap))
	for key, id := range rawMap {
		family, _, _ := canonicalClientTemplateKey(key)
		if family == "" || id == 0 {
			continue
		}
		if prev, exists := out[family]; exists && prev != id {
			return nil, templateValidationError{err: fmt.Errorf("客户端模板映射存在冲突别名 (%s)", family)}
		}
		out[family] = id
	}
	return out, nil
}

// validateTemplateForFormat 检查单份模板在指定客户端格式下的镜像、策略组和自定义规则兼容性。
func validateTemplateForFormat(tpl store.SubTemplate, format sub.ClientFormat, label string) error {
	if err := sub.ValidateCDNMirror(tpl.CDNMirror); err != nil {
		return templateValidationError{err: fmt.Errorf("所选模板不兼容 %s 客户端: %v", label, err)}
	}
	if _, err := decodeTemplateContent([]byte(tpl.GroupsSpecJSON), []byte(tpl.CustomRulesJSON), format); err != nil {
		return templateValidationError{err: fmt.Errorf("所选模板不兼容 %s 客户端: %v", label, err)}
	}
	return nil
}

// --- 只校验本次提交的引用，允许旧记录单独修改其他字段；并对显式分配及默认模板覆盖的格式做预检 ---
func validateTemplateRefs(tx *gorm.DB, defaultID uint, raw string) error {
	clients, err := normalizedClientTemplates(raw)
	if err != nil {
		return err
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
	for family, id := range clients {
		if id == 0 {
			continue
		}
		_, format, ok := canonicalClientTemplateKey(family)
		if !ok {
			continue
		}
		if err := validateTemplateForFormat(byID[id], format, family); err != nil {
			return err
		}
	}
	// 默认模板会承接所有未被 client_templates 显式覆盖的完整订阅格式（clash / singbox / surge），保存前同步预检。
	if defaultID != 0 {
		defTpl := byID[defaultID]
		for _, target := range []struct {
			family string
			format sub.ClientFormat
		}{
			{"clash", sub.FormatClash},
			{"singbox", sub.FormatSingBox},
			{"surge", sub.FormatSurge},
		} {
			if clients[target.family] != 0 {
				continue
			}
			if err := validateTemplateForFormat(defTpl, target.format, target.family); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateTemplateEditAgainstPlans 在修改模板后核对所有已引用它的套餐，防止原本兼容的显式跨格式或默认分配在下次拉取时 503。
func validateTemplateEditAgainstPlans(tx *gorm.DB, tpl store.SubTemplate) error {
	var plans []store.Plan
	if err := tx.Model(&store.Plan{}).
		Select("id", "name", "default_template_id", "client_templates_json").
		Find(&plans).Error; err != nil {
		return err
	}
	checked := make(map[sub.ClientFormat]bool, 3)
	checkFormat := func(planName, family string, format sub.ClientFormat) error {
		if checked[format] {
			return nil
		}
		if err := validateTemplateForFormat(tpl, format, family); err != nil {
			return templateValidationError{err: fmt.Errorf("套餐「%s」已将此模板用于 %s 客户端，修改后不兼容: %v", planName, family, err)}
		}
		checked[format] = true
		return nil
	}
	for _, p := range plans {
		clients, err := normalizedClientTemplates(p.ClientTemplatesJSON)
		if err != nil {
			continue
		}
		for family, id := range clients {
			if id != tpl.ID {
				continue
			}
			if _, format, ok := canonicalClientTemplateKey(family); ok {
				if err := checkFormat(p.Name, family, format); err != nil {
					return err
				}
			}
		}
		if p.DefaultTemplateID == tpl.ID {
			for _, target := range []struct {
				family string
				format sub.ClientFormat
			}{
				{"clash", sub.FormatClash},
				{"singbox", sub.FormatSingBox},
				{"surge", sub.FormatSurge},
			} {
				if clients[target.family] != 0 {
					continue
				}
				if err := checkFormat(p.Name, target.family, target.format); err != nil {
					return err
				}
			}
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
