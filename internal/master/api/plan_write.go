package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

// --- 兼容下划线和历史字段名。保留原始整数，区分字段缺省与显式清空 ---
func readEditFields(r *http.Request) (map[string]json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := readJSON(r, &raw); err != nil || raw == nil {
		return nil, errors.New("提交数据格式错误")
	}
	values := make(map[string]json.RawMessage, len(raw))
	for name, value := range raw {
		key := strings.ToLower(strings.ReplaceAll(name, "_", ""))
		if _, ok := values[key]; ok {
			return nil, errors.New("字段重复，请检查提交内容")
		}
		values[key] = value
	}
	return values, nil
}

// --- 只解析明确允许的字段，分别保留零值与缺省语义 ---
func decodeEditFields(r *http.Request, targets map[string]any) ([]string, error) {
	values, err := readEditFields(r)
	if err != nil {
		return nil, err
	}
	fields := make([]string, 0, len(values))
	for name, dest := range targets {
		value, ok := values[strings.ToLower(name)]
		if !ok {
			continue
		}
		if string(value) == "null" || json.Unmarshal(value, dest) != nil {
			return nil, fmt.Errorf("字段 %s 格式错误", name)
		}
		fields = append(fields, name)
	}
	return fields, nil
}

// --- 创建和编辑使用相同的字段类型。直接解码整数，避免字节额度经过浮点数 ---
func readPlanFields(r *http.Request) (store.Plan, []string, error) {
	p := store.Plan{MonthlyResetEnabled: true}
	fields, err := decodeEditFields(r, map[string]any{
		"Name": &p.Name, "Description": &p.Description,
		"TrafficLimitBytes": &p.TrafficLimitBytes, "TrafficCalcMode": &p.TrafficCalcMode,
		"MonthlyResetEnabled": &p.MonthlyResetEnabled, "ResetMode": &p.ResetMode, "ResetDay": &p.ResetDay,
		"ExpireAction": &p.ExpireAction, "DefaultExpireDays": &p.DefaultExpireDays,
		"SpeedLimitKbps": &p.SpeedLimitKbps, "MaxConnections": &p.MaxConnections, "MaxOnlineIPs": &p.MaxOnlineIPs,
		"OverLimitAction": &p.OverLimitAction, "AutoThrottleRulesJSON": &p.AutoThrottleRulesJSON,
		"ForwardQuotaJSON": &p.ForwardQuotaJSON, "UsePlanNodeNames": &p.UsePlanNodeNames,
		"DefaultTemplateID": &p.DefaultTemplateID, "ClientTemplatesJSON": &p.ClientTemplatesJSON,
		"NodeTagsJSON": &p.NodeTagsJSON, "NodeOverridesJSON": &p.NodeOverridesJSON,
	})
	if err != nil {
		return p, nil, err
	}
	p.Name = strings.TrimSpace(p.Name)
	if slices.Contains(fields, "Name") && p.Name == "" {
		return p, nil, errors.New("套餐名称不能为空")
	}
	if p.TrafficLimitBytes < 0 || p.SpeedLimitKbps < 0 || p.MaxConnections < 0 || p.MaxOnlineIPs < 0 {
		return p, nil, errors.New("套餐额度、速率和连接限制不能为负数")
	}
	// --- 省略重置日时沿用原值或建表默认值，显式填写必须与实际调度范围一致 ---
	if slices.Contains(fields, "ResetDay") && (p.ResetDay < 1 || p.ResetDay > 31) {
		return p, nil, errors.New("每月重置日必须为 1 到 31 的整数")
	}
	if slices.Contains(fields, "ResetMode") && p.ResetMode != "fixed_day" && p.ResetMode != "bind_date" {
		return p, nil, errors.New("请选择按固定日或绑定日重置")
	}
	// --- 未提交的权限字段保持原样，显式清空必须传合法的空对象或空数组 ---
	if (slices.Contains(fields, "NodeOverridesJSON") && p.NodeOverridesJSON == "") ||
		(slices.Contains(fields, "NodeTagsJSON") && p.NodeTagsJSON == "") {
		return p, nil, errors.New("套餐节点权限不能为空字符串")
	}
	policy, err := p.NodePolicy()
	if err != nil {
		return p, nil, err
	}
	for _, item := range policy.Items {
		if item.Multiplier != nil && *item.Multiplier < 0 {
			return p, nil, errors.New("节点倍率不能为负数")
		}
	}
	if _, err := store.ExpiryAfterDays(time.Now(), p.DefaultExpireDays); err != nil {
		return p, nil, err
	}
	return p, fields, nil
}

var errPlanChanged = errors.New("套餐已被修改，请重新加载后再保存")

// --- 相邻写入可能共享时间戳，修复版本还要包含两个权限字段的原值 ---
func nodeRepairVersion(p *store.Plan) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%d:%d:%s%s", p.ID, p.UpdatedAt.UnixNano(), len(p.NodeTagsJSON), p.NodeTagsJSON, p.NodeOverridesJSON)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// --- 只写明确提交的列，保留零值。资料编辑和空套餐不触发节点全量同步 ---
func savePlanEdit(db *gorm.DB, id uint, p *store.Plan, fields []string, ifMatch string) (bool, error) {
	var sync bool
	err := db.Transaction(func(tx *gorm.DB) error {
		var existing store.Plan
		query := tx.Select("id")
		if ifMatch != "" {
			query = tx.Select("id", "updated_at", "node_tags_json", "node_overrides_json")
		}
		if err := query.First(&existing, id).Error; err != nil {
			return err
		}
		// --- 在同一事务内检查编辑快照，避免旧页面覆盖已修复的权限 ---
		if ifMatch != "" && ifMatch != "*" && ifMatch != fmt.Sprintf("%q", nodeRepairVersion(&existing)) {
			return errPlanChanged
		}
		if len(fields) == 0 {
			return nil
		}
		if err := validateTemplateRefs(tx, p.DefaultTemplateID, p.ClientTemplatesJSON); err != nil {
			return err
		}
		if err := requireSingleWrite(tx.Model(&existing).Select(fields).Updates(p)); err != nil {
			return err
		}
		affectsUsers := slices.ContainsFunc(fields, func(field string) bool {
			switch field {
			case "TrafficLimitBytes", "SpeedLimitKbps", "TrafficCalcMode", "MaxConnections", "MaxOnlineIPs", "OverLimitAction", "NodeTagsJSON", "NodeOverridesJSON":
				return true
			}
			return false
		})
		if !affectsUsers {
			return nil
		}
		var members []uint
		if err := tx.Model(&store.User{}).Where("plan_id = ?", id).Limit(1).Pluck("id", &members).Error; err != nil {
			return err
		}
		if len(members) == 0 {
			return nil
		}
		_, err := bumpStaticAuthVersions(tx)
		sync = err == nil
		return err
	})
	return sync && err == nil, err
}
