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

// parseClientTemplates 解析套餐客户端模板映射：无冲突的客户端保留在 valid 中，
// 同一客户端多个别名指向不同非零模板时仅将该客户端记入 conflicts，避免一处旧冲突拖累其他无冲突客户端。
func parseClientTemplates(raw string) (valid map[string]uint, conflicts map[string]bool, err error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil, nil
	}
	var rawMap map[string]uint
	if json.Unmarshal([]byte(raw), &rawMap) != nil {
		return nil, nil, errTemplateMapping
	}
	valid = make(map[string]uint, len(rawMap))
	for key, id := range rawMap {
		family, _, _ := canonicalClientTemplateKey(key)
		if family == "" || id == 0 {
			continue
		}
		if conflicts[family] {
			continue
		}
		if prev, exists := valid[family]; exists && prev != id {
			delete(valid, family)
			if conflicts == nil {
				conflicts = make(map[string]bool)
			}
			conflicts[family] = true
			continue
		}
		valid[family] = id
	}
	return valid, conflicts, nil
}

// normalizedClientTemplates 解析并归一化套餐客户端模板映射；写入侧遇到任意冲突别名直接报错。
func normalizedClientTemplates(raw string) (map[string]uint, error) {
	valid, conflicts, err := parseClientTemplates(raw)
	if err != nil {
		return nil, err
	}
	for family := range conflicts {
		return nil, templateValidationError{err: fmt.Errorf("客户端模板映射存在冲突别名 (%s)", family)}
	}
	return valid, nil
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

var fullSubscriptionFormats = []struct {
	family string
	format sub.ClientFormat
}{
	{"clash", sub.FormatClash},
	{"singbox", sub.FormatSingBox},
	{"surge", sub.FormatSurge},
}

// pickAutoFallbackFromList 从按 id 升序排列的模板列表中按规范化类别挑选自动回退模板（可排除指定 ID）。
func pickAutoFallbackFromList(all []store.SubTemplate, canonFamily string, excludeID uint) *store.SubTemplate {
	var first *store.SubTemplate
	for i := range all {
		if excludeID != 0 && all[i].ID == excludeID {
			continue
		}
		if first == nil {
			first = &all[i]
		}
		fam, _, _ := canonicalClientTemplateKey(all[i].ClientFamily)
		if fam != "" && fam == canonFamily {
			return &all[i]
		}
	}
	return first
}

func loadAllTemplatesOrdered(tx *gorm.DB, excludeID uint) ([]store.SubTemplate, error) {
	var all []store.SubTemplate
	q := tx.Select("ID", "ClientFamily", "GroupsSpecJSON", "CustomRulesJSON", "RuleSource", "CDNMirror").Order("id asc")
	if excludeID != 0 {
		q = q.Where("id <> ?", excludeID)
	}
	if err := q.Find(&all).Error; err != nil {
		return nil, err
	}
	return all, nil
}

// validatePlanEffectiveTemplates 在已知全量模板列表上校验套餐的显式映射、默认模板及默认 ID 为 0 时的自动回退兼容性。
func validatePlanEffectiveTemplates(all []store.SubTemplate, defaultID uint, raw string) error {
	clients, err := normalizedClientTemplates(raw)
	if err != nil {
		return err
	}
	byID := make(map[uint]store.SubTemplate, len(all))
	for _, tpl := range all {
		byID[tpl.ID] = tpl
	}
	if defaultID != 0 {
		if _, ok := byID[defaultID]; !ok {
			return errTemplateMissing
		}
	}
	for _, id := range clients {
		if id != 0 {
			if _, ok := byID[id]; !ok {
				return errTemplateMissing
			}
		}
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
	for _, target := range fullSubscriptionFormats {
		if clients[target.family] != 0 {
			continue
		}
		var effective *store.SubTemplate
		if defaultID != 0 {
			tpl := byID[defaultID]
			effective = &tpl
		} else {
			effective = pickAutoFallbackFromList(all, target.family, 0)
		}
		if effective != nil {
			if err := validateTemplateForFormat(*effective, target.format, target.family); err != nil {
				return err
			}
		}
	}
	return nil
}

// --- 校验套餐引用的模板是否存在，并对显式分配、默认模板及默认 ID 为 0 时的自动回退做全格式预检 ---
func validateTemplateRefs(tx *gorm.DB, defaultID uint, raw string) error {
	all, err := loadAllTemplatesOrdered(tx, 0)
	if err != nil {
		return err
	}
	return validatePlanEffectiveTemplates(all, defaultID, raw)
}

// selectAutoFallbackTemplate 统一“默认模板 ID 为 0（按客户端类型自动选择）”时的回退选模规则。
func selectAutoFallbackTemplate(tx *gorm.DB, canonFamily string, excludeID uint) (*store.SubTemplate, error) {
	all, err := loadAllTemplatesOrdered(tx, excludeID)
	if err != nil {
		return nil, err
	}
	return pickAutoFallbackFromList(all, canonFamily, 0), nil
}

// validateTemplateAllFormats 按三端完整格式校验通用（空 ClientFamily）模板。
func validateTemplateAllFormats(tpl store.SubTemplate) error {
	for _, target := range fullSubscriptionFormats {
		if err := validateTemplateForFormat(tpl, target.format, target.family); err != nil {
			return err
		}
	}
	return nil
}

// validateTemplateEditAgainstPlans 在修改模板后核对所有受影响套餐：
// 包括显式映射、默认模板，以及因本次编辑或修改 ClientFamily 而落到本模板或新接替模板的零默认套餐。
func validateTemplateEditAgainstPlans(tx *gorm.DB, tpl store.SubTemplate) error {
	var plans []store.Plan
	if err := tx.Model(&store.Plan{}).
		Select("id", "name", "default_template_id", "client_templates_json").
		Find(&plans).Error; err != nil {
		return err
	}
	beforeAll, err := loadAllTemplatesOrdered(tx, 0)
	if err != nil {
		return err
	}
	afterAll := make([]store.SubTemplate, len(beforeAll))
	copy(afterAll, beforeAll)
	for i := range afterAll {
		if afterAll[i].ID == tpl.ID {
			afterAll[i] = tpl
		}
	}
	beforeFB := make(map[string]*store.SubTemplate, len(fullSubscriptionFormats))
	afterFB := make(map[string]*store.SubTemplate, len(fullSubscriptionFormats))
	for _, target := range fullSubscriptionFormats {
		beforeFB[target.family] = pickAutoFallbackFromList(beforeAll, target.family, 0)
		afterFB[target.family] = pickAutoFallbackFromList(afterAll, target.family, 0)
	}

	type checkKey struct {
		tplID  uint
		format sub.ClientFormat
	}
	checked := make(map[checkKey]bool, 6)
	checkFormat := func(planName, family string, format sub.ClientFormat, candidate store.SubTemplate) error {
		k := checkKey{tplID: candidate.ID, format: format}
		if checked[k] {
			return nil
		}
		if err := validateTemplateForFormat(candidate, format, family); err != nil {
			return templateValidationError{err: fmt.Errorf("套餐「%s」的 %s 客户端将受此修改影响且不兼容: %v", planName, family, err)}
		}
		checked[k] = true
		return nil
	}
	for _, p := range plans {
		clients, conflicts, err := parseClientTemplates(p.ClientTemplatesJSON)
		if err != nil {
			clients = nil
			conflicts = nil
		}
		for family, id := range clients {
			if id != tpl.ID {
				continue
			}
			if _, format, ok := canonicalClientTemplateKey(family); ok {
				if err := checkFormat(p.Name, family, format, tpl); err != nil {
					return err
				}
			}
		}
		for _, target := range fullSubscriptionFormats {
			if clients[target.family] != 0 || conflicts[target.family] {
				continue
			}
			if p.DefaultTemplateID == tpl.ID {
				if err := checkFormat(p.Name, target.family, target.format, tpl); err != nil {
					return err
				}
				continue
			}
			if p.DefaultTemplateID == 0 {
				prev := beforeFB[target.family]
				next := afterFB[target.family]
				if next != nil && (next.ID == tpl.ID || (prev != nil && prev.ID == tpl.ID)) {
					if err := checkFormat(p.Name, target.family, target.format, *next); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func validatePreferredTemplate(tpl store.SubTemplate) error {
	if strings.TrimSpace(tpl.ClientFamily) != "" {
		family, format, ok := canonicalClientTemplateKey(tpl.ClientFamily)
		if !ok {
			format = templateValidationFormat(tpl.ClientFamily)
			if family == "" {
				family = string(format)
			}
		}
		return validateTemplateForFormat(tpl, format, family)
	}
	return validateTemplateAllFormats(tpl)
}

// validatePreferredTemplateRef 校验个人模板偏好：
// 声明了明确客户端类别的偏好仅按该格式校验；未声明类别（空 ClientFamily）时按三端通用校验。
func validatePreferredTemplateRef(tx *gorm.DB, id uint) error {
	if id == 0 {
		return nil
	}
	var tpl store.SubTemplate
	if err := tx.Select("id", "client_family", "groups_spec_json", "custom_rules_json", "cdn_mirror").First(&tpl, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errTemplateMissing
		}
		return err
	}
	return validatePreferredTemplate(tpl)
}

// --- 用户门户先离线校验模板可见性与兼容性，再以单语句原子核对会话与可见性，避免单连接池事务自锁 ---
func savePreferredTemplate(db *gorm.DB, userID uint, epoch int64, id uint) error {
	scope := func() *gorm.DB { return store.UserSessionScope(db, userID, epoch) }
	// --- 仅写入被拒时区分会话失效和权限撤回，正常路径直接做条件更新 ---
	checkAccess := func() error {
		var user store.User
		if err := scope().Select("portal_access").First(&user).Error; err != nil {
			return err
		}
		if user.PortalAccess&store.PortalTemplate == 0 {
			return errPortalDenied
		}
		return nil
	}
	if id != 0 {
		var tpl store.SubTemplate
		err := db.Select("id", "user_visible", "client_family", "groups_spec_json", "custom_rules_json", "cdn_mirror").
			First(&tpl, id).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var rejectErr error
		if errors.Is(err, gorm.ErrRecordNotFound) || !tpl.UserVisible {
			rejectErr = errTemplateMissing
		} else if verr := validatePreferredTemplate(tpl); verr != nil {
			rejectErr = verr
		}
		if rejectErr != nil {
			if err := checkAccess(); err != nil {
				return err
			}
			return rejectErr
		}
	}
	query := scope().Where("portal_access & ? != 0", store.PortalTemplate)
	visible := db.Model(&store.SubTemplate{}).Where("id = ? AND user_visible = ?", id, true)
	if id != 0 {
		query = query.Where("EXISTS (?)", visible.Select("id"))
	}
	result := query.Update("preferred_template_id", id)
	if result.Error != nil || result.RowsAffected != 0 {
		return requireSingleWrite(result)
	}
	// --- 零行也可能是数据库忽略了写入，不能一律判为会话失效 ---
	if err := checkAccess(); err != nil {
		return err
	}
	if id != 0 {
		var count int64
		if err := visible.Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			return errTemplateMissing
		}
	}
	return requireSingleWrite(result)
}

// --- 删除前复用单次模板快照校验显式与隐式（零默认自动选模）受影响套餐，不兼容时回滚整笔删除 ---
func detachPlanTemplates(tx *gorm.DB, id uint) error {
	allBefore, err := loadAllTemplatesOrdered(tx, 0)
	if err != nil {
		return err
	}
	allAfter := make([]store.SubTemplate, 0, len(allBefore))
	for _, row := range allBefore {
		if row.ID != id {
			allAfter = append(allAfter, row)
		}
	}
	beforeFB := make(map[string]*store.SubTemplate, len(fullSubscriptionFormats))
	afterFB := make(map[string]*store.SubTemplate, len(fullSubscriptionFormats))
	for _, target := range fullSubscriptionFormats {
		beforeFB[target.family] = pickAutoFallbackFromList(allBefore, target.family, 0)
		afterFB[target.family] = pickAutoFallbackFromList(allAfter, target.family, 0)
	}

	var plans []store.Plan
	if err := tx.Select("id", "name", "default_template_id", "client_templates_json").Find(&plans).Error; err != nil {
		return err
	}
	for _, plan := range plans {
		remDefault := plan.DefaultTemplateID
		patch := map[string]any{}
		if plan.DefaultTemplateID == id {
			remDefault = 0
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
		remClientsJSON := plan.ClientTemplatesJSON
		if len(clients) != before {
			encoded, err := json.Marshal(clients)
			if err != nil {
				return err
			}
			remClientsJSON = string(encoded)
			patch["client_templates_json"] = remClientsJSON
		}
		if len(patch) > 0 {
			if err := validatePlanEffectiveTemplates(allAfter, remDefault, remClientsJSON); err != nil {
				return templateValidationError{err: fmt.Errorf("无法删除：套餐「%s」移除此模板后剩余配置不兼容: %v", plan.Name, err)}
			}
			if err := requireSingleWrite(tx.Model(&plan).Updates(patch)); err != nil {
				return err
			}
			continue
		}
		// 即使套餐本身未显式写入该模板 ID，只要其 DefaultTemplateID 为 0 且自动选模原本依赖待删模板，也要校验新接替者。
		if plan.DefaultTemplateID == 0 {
			parsedClients, conflicts, _ := parseClientTemplates(plan.ClientTemplatesJSON)
			for _, target := range fullSubscriptionFormats {
				if parsedClients[target.family] != 0 || conflicts[target.family] {
					continue
				}
				if prev := beforeFB[target.family]; prev != nil && prev.ID == id {
					if next := afterFB[target.family]; next != nil {
						if err := validateTemplateForFormat(*next, target.format, target.family); err != nil {
							return templateValidationError{err: fmt.Errorf("无法删除：套餐「%s」的 %s 自动选模将转由不兼容模板接替: %v", plan.Name, target.family, err)}
						}
					}
				}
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
