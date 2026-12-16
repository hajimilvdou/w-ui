package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
	return decodeEditValues(values, targets)
}

// --- 允许在事务外读取请求体，在事务内将字段合并到最新的记录副本 ---
func decodeEditValues(values map[string]json.RawMessage, targets map[string]any) ([]string, error) {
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
		"EnforceRules": &p.EnforceRules, "ForwardQuotaJSON": &p.ForwardQuotaJSON, "UsePlanNodeNames": &p.UsePlanNodeNames,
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
	// --- 套餐按用户上下行扣量，独有双倍模式，不能套用服务器的单向最大值 ---
	if slices.Contains(fields, "TrafficCalcMode") {
		p.TrafficCalcMode = strings.ToLower(strings.TrimSpace(p.TrafficCalcMode))
		switch p.TrafficCalcMode {
		case "both", "up_only", "down_only", "double_2x":
		default:
			return p, nil, errors.New("套餐流量模式请选择双向、双向双倍、仅上行或仅下行")
		}
	}
	// --- 调度器与节点按策略名精确匹配，省略字段时保留旧值 ---
	if slices.Contains(fields, "ExpireAction") {
		p.ExpireAction = strings.ToLower(strings.TrimSpace(p.ExpireAction))
		switch p.ExpireAction {
		case "disable", "throttle", "auto_renew":
		default:
			return p, nil, errors.New("到期处理请选择停用、保留启用状态或自动续期")
		}
	}
	if slices.Contains(fields, "OverLimitAction") {
		p.OverLimitAction = strings.ToLower(strings.TrimSpace(p.OverLimitAction))
		switch p.OverLimitAction {
		case "reject_new", "kick_oldest", "warn_only":
		default:
			return p, nil, errors.New("连接数或在线 IP 超限时请选择拒绝新连接、断开旧连接或允许超限")
		}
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
	// --- 沿用套餐授权校验，额外从原文检查新提交的数字，保留未识别字段 ---
	if p.NodeOverridesJSON != "" {
		var overrides struct {
			Items map[string]struct {
				Multiplier *nodeBillingNumber `json:"multiplier"`
				SpeedMbps  *nodeBillingNumber `json:"speed_mbps"`
				MaxConns   int64              `json:"max_conns"`
				QuotaGB    *nodeBillingNumber `json:"quota_gb"`
			} `json:"items"`
		}
		if json.Unmarshal([]byte(p.NodeOverridesJSON), &overrides) != nil {
			return p, nil, errors.New("节点倍率、限速和额度请填写 0 或可表示的正数")
		}
		for _, item := range overrides.Items {
			if item.MaxConns < 0 || item.MaxConns >= 1<<53 {
				return p, nil, errors.New("节点连接数请填写有效的非负整数")
			}
		}
	}
	if _, err := store.ExpiryAfterDays(time.Now(), p.DefaultExpireDays); err != nil {
		return p, nil, err
	}
	return p, fields, nil
}

// --- 只校验提交的扩展配置，不重新编码，保留未识别的扩展字段 ---
func validatePlanExtras(p store.Plan, fields []string) error {
	validNumber := func(raw any, min float64, integer bool) bool {
		n, ok := raw.(float64)
		return ok && n >= min && (!integer || (math.Trunc(n) == n && n < 1<<53))
	}
	if slices.Contains(fields, "AutoThrottleRulesJSON") {
		var rules []map[string]any
		if json.Unmarshal([]byte(p.AutoThrottleRulesJSON), &rules) != nil || rules == nil {
			return errors.New("自动限速规则必须是数组")
		}
		for i, rule := range rules {
			if !validNumber(rule["threshold_mbps"], 1, false) || !validNumber(rule["limit_mbps"], 1, false) ||
				!validNumber(rule["duration_sec"], 5, true) || !validNumber(rule["penalty_min"], 1, true) {
				return fmt.Errorf("第 %d 条自动限速规则的速率或时长无效", i+1)
			}
		}
	}
	if slices.Contains(fields, "ForwardQuotaJSON") {
		var quota map[string]any
		if json.Unmarshal([]byte(p.ForwardQuotaJSON), &quota) != nil || quota == nil {
			return errors.New("转发额度必须是对象")
		}
		if value, exists := quota["enabled"]; exists {
			if _, ok := value.(bool); !ok {
				return errors.New("转发额度开关必须是布尔值")
			}
		}
		for _, key := range []string{"max_rules", "max_entry_ports", "max_conns", "speed_limit_mbps"} {
			if value, exists := quota[key]; exists && !validNumber(value, 0, key != "speed_limit_mbps") {
				return fmt.Errorf("转发额度字段 %s 无效", key)
			}
		}
		if value, exists := quota["allowed_chain_ids"]; exists {
			ids, ok := value.([]any)
			if !ok || slices.ContainsFunc(ids, func(id any) bool { return !validNumber(id, 1, true) }) {
				return errors.New("转发链编号必须是正整数列表")
			}
		}
	}
	return nil
}

var errPlanChanged = errors.New("套餐已被修改，请重新加载后再保存")

// --- 普通编辑与修复共用版本校验。相邻写入可能共享时间戳，还要比较节点配置原值 ---
func planNodeVersion(p *store.Plan) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%d:%t:%t", p.ID, p.UpdatedAt.UnixNano(), p.UsePlanNodeNames, p.EnforceRules)
	for _, raw := range []string{p.NodeTagsJSON, p.NodeOverridesJSON, p.AutoThrottleRulesJSON, p.ForwardQuotaJSON} {
		fmt.Fprintf(h, ":%d:%s", len(raw), raw)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// --- 预览和保存按相同顺序合并规则，未改动的字段取事务内的真实值 ---
func mergePlanRules(current *store.Plan, patch *store.Plan, fields []string) bool {
	changed := false
	for _, field := range fields {
		switch field {
		case "EnforceRules":
			current.EnforceRules = patch.EnforceRules
		case "NodeTagsJSON":
			current.NodeTagsJSON = patch.NodeTagsJSON
		case "NodeOverridesJSON":
			current.NodeOverridesJSON = patch.NodeOverridesJSON
		case "AutoThrottleRulesJSON":
			current.AutoThrottleRulesJSON = patch.AutoThrottleRulesJSON
		case "ForwardQuotaJSON":
			current.ForwardQuotaJSON = patch.ForwardQuotaJSON
		case "UsePlanNodeNames":
			current.UsePlanNodeNames = patch.UsePlanNodeNames
			continue
		default:
			continue
		}
		changed = true
	}
	return changed
}

// --- 只写明确提交的列，保留零值。资料编辑和空套餐不触发节点全量同步 ---
func savePlanEdit(db *gorm.DB, id uint, p *store.Plan, fields []string, ifMatch string) (bool, error) {
	var sync bool
	err := db.Transaction(func(tx *gorm.DB) error {
		var existing store.Plan
		if err := tx.First(&existing, id).Error; err != nil {
			return err
		}
		// --- 在同一事务内检查编辑快照，避免旧页面覆盖已更新的权限 ---
		if ifMatch != "" && ifMatch != "*" && ifMatch != fmt.Sprintf("%q", planNodeVersion(&existing)) {
			return errPlanChanged
		}
		if len(fields) == 0 {
			return nil
		}
		if slices.Contains(fields, "DefaultTemplateID") || slices.Contains(fields, "ClientTemplatesJSON") {
			effDefault := existing.DefaultTemplateID
			if slices.Contains(fields, "DefaultTemplateID") {
				effDefault = p.DefaultTemplateID
			}
			effClients := existing.ClientTemplatesJSON
			if slices.Contains(fields, "ClientTemplatesJSON") {
				effClients = p.ClientTemplatesJSON
			}
			if err := validateTemplateRefs(tx, effDefault, effClients); err != nil {
				return err
			}
		}
		if existing.EnforceRules && slices.Contains(fields, "EnforceRules") && !p.EnforceRules {
			return fmt.Errorf("%w：已启用的套餐请直接调整具体规则", errPlanRules)
		}
		if mergePlanRules(&existing, p, fields) {
			if existing.EnforceRules {
				if err := validateExecution(tx, &existing); err != nil {
					return err
				}
			} else {
				// --- 尚未启用的旧套餐可以逐项修复，只校验本次提交的字段 ---
				if err := validatePlanExtras(*p, fields); err != nil {
					return fmt.Errorf("%w：%v", errPlanRules, err)
				}
				if _, err := p.NodePolicy(); err != nil {
					return fmt.Errorf("%w：%v", errPlanRules, err)
				}
			}
		}
		if err := requireSingleWrite(tx.Model(&existing).Select(fields).Updates(p)); err != nil {
			return err
		}
		affectsUsers := slices.ContainsFunc(fields, func(field string) bool {
			switch field {
			case "EnforceRules", "AutoThrottleRulesJSON", "ForwardQuotaJSON":
				return existing.EnforceRules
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

var errPlanRules = errors.New("套餐规则无效")

// --- 按事务内的最终值校验，避免只提交启用开关时跳过已保存的规则 ---
func validateExecution(tx *gorm.DB, p *store.Plan) error {
	if err := validatePlanExtras(*p, []string{"AutoThrottleRulesJSON", "ForwardQuotaJSON"}); err != nil {
		return fmt.Errorf("%w：%v", errPlanRules, err)
	}
	acl, err := p.NodePolicy()
	if err != nil {
		return fmt.Errorf("%w：%v", errPlanRules, err)
	}
	const maxMbps = (1<<53 - 1) / 1000.0
	for key, item := range acl.Items {
		if strings.HasPrefix(key, "inb:") && (item.SpeedMbps < 0 || item.SpeedMbps > maxMbps || item.MaxConns < 0 || item.QuotaGB < 0 || item.QuotaGB*(1<<30) >= 1<<63) {
			return fmt.Errorf("%w：线路 %s 的速度、连接数或流量超出范围", errPlanRules, key)
		}
	}
	for i, rule := range acl.Rules.Throttle {
		if rule.LimitMbps >= rule.ThresholdMbps || rule.ThresholdMbps > maxMbps || rule.DurationSec > int(math.MaxInt64/int64(time.Second)) || rule.PenaltyMin > int(math.MaxInt64/int64(time.Minute)) {
			return fmt.Errorf("%w：第 %d 条降速目标应小于触发速度，速率和时间应在有效范围内", errPlanRules, i+1)
		}
	}
	quota := acl.Rules.Forward
	if !quota.Enabled || quota.MaxRules == 0 {
		return nil
	}
	if len(quota.ChainIDs) > quota.MaxRules || quota.SpeedMbps > maxMbps {
		return fmt.Errorf("%w：所选链数超过上限或转发速度超出范围", errPlanRules)
	}
	rows, err := store.ChainEntries(tx)
	if err != nil {
		return err
	}
	acl.Rules.BindChains(rows)
	for _, id := range quota.ChainIDs {
		if !acl.Rules.AllowsChain(id) {
			return fmt.Errorf("%w：转发链 #%d 不可用，请检查启用状态、入口数和同入口的服务端转发授权", errPlanRules, id)
		}
	}
	return nil
}
