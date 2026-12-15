package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

var errNodeBillingNumber = errors.New("节点计费数值无效，请填写 0 或可表示的正数")

// --- 仅在写入时检查原始数字，历史配置仍按原有规则读取 ---
type nodeBillingNumber float64

func (n *nodeBillingNumber) UnmarshalJSON(raw []byte) error {
	var value float64
	if json.Unmarshal(raw, &value) != nil || value < 0 || string(raw) == "null" {
		return errNodeBillingNumber
	}
	// float64 下溢会静默变成 0。只检查尾数，避免把 0e10 误判为非零。
	if value == 0 {
		if i := bytes.IndexAny(raw, "eE"); i >= 0 {
			raw = raw[:i]
		}
		if bytes.ContainsAny(raw, "123456789") {
			return errNodeBillingNumber
		}
	}
	*n = nodeBillingNumber(value)
	return nil
}

// --- 创建时省略模式默认双向，显式空值或未知口径不能悄悄改成双向 ---
func readNodeTrafficMode(raw json.RawMessage) (string, error) {
	if raw == nil {
		return "both", nil
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		if mode, valid := store.ParseNodeTrafficMode(value); valid {
			return mode, nil
		}
	}
	return "", errors.New("服务器流量模式请选择双向、仅上行、仅下行或取单向最大值")
}

// --- 创建和编辑接受相同的日期格式，空日期清除到期时间 ---
func parseNodeExpiry(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339, time.DateOnly} {
		if t, err := time.Parse(layout, raw); err == nil {
			return &t, nil
		}
	}
	return nil, errors.New("无效的到期日期格式")
}

// --- 兼容管理页的下划线和历史字段名，不接受客户端写入版本或测点序号 ---
var nodeColumns = func() map[string]string {
	columns := make(map[string]string)
	for _, column := range strings.Fields(`
		name group_name region_code sort_order public_host public_ipv4 public_ipv6 has_ipv4 has_ipv6
		nic_interface traffic_multiplier monthly_quota_bytes traffic_calc_mode traffic_offset_rx traffic_offset_tx
		quota_reset_day billing_currency billing_amount billing_cycle billing_expire_at billing_auto_renew
		tags_json remark monitor_only firewall_mode telemetry_sec report_sec ping_mode custom_targets_json brutal_config_json public_visible
	`) {
		columns[strings.ReplaceAll(column, "_", "")] = column
	}
	return columns
}()

func parseNodePatch(fields map[string]json.RawMessage) (map[string]any, error) {
	patch := make(map[string]any, len(fields))
	for key, raw := range fields {
		field := nodeColumns[strings.ToLower(strings.ReplaceAll(key, "_", ""))]
		if field == "" {
			continue
		}
		if _, duplicate := patch[field]; duplicate {
			return nil, fmt.Errorf("重复提交字段 %s", field)
		}
		invalid := fmt.Errorf("服务器字段 %s 的值无效", field)
		if string(raw) == "null" && field != "billing_expire_at" {
			return nil, invalid
		}
		switch field {
		case "firewall_mode":
			var mode string
			if json.Unmarshal(raw, &mode) != nil || (mode != "" && mode != "on" && mode != "off") {
				return nil, invalid
			}
			patch[field] = mode
		case "traffic_calc_mode":
			mode, err := readNodeTrafficMode(raw)
			if err != nil {
				return nil, err
			}
			patch[field] = mode
		case "billing_expire_at":
			var s string
			if json.Unmarshal(raw, &s) != nil {
				return nil, invalid
			}
			expiry, err := parseNodeExpiry(s)
			if err != nil {
				return nil, err
			}
			patch[field] = expiry
		case "quota_reset_day", "sort_order", "telemetry_sec", "report_sec":
			var v int
			if json.Unmarshal(raw, &v) != nil {
				return nil, invalid
			}
			if field == "quota_reset_day" {
				v = min(28, max(1, v))
			} else if field != "sort_order" && v < 0 {
				return nil, invalid
			}
			patch[field] = v
		case "monthly_quota_bytes", "traffic_offset_rx", "traffic_offset_tx":
			var v int64
			if json.Unmarshal(raw, &v) != nil || (field == "monthly_quota_bytes" && v < 0) {
				return nil, invalid
			}
			patch[field] = v
		case "traffic_multiplier", "billing_amount":
			var v nodeBillingNumber
			if json.Unmarshal(raw, &v) != nil {
				return nil, invalid
			}
			patch[field] = float64(v)
		case "has_ipv4", "has_ipv6", "billing_auto_renew", "monitor_only", "public_visible":
			var v bool
			if json.Unmarshal(raw, &v) != nil {
				return nil, invalid
			}
			patch[field] = v
		default:
			var v string
			if json.Unmarshal(raw, &v) != nil || (field == "name" && strings.TrimSpace(v) == "") {
				return nil, invalid
			}
			if field == "public_host" || field == "public_ipv4" || field == "public_ipv6" {
				v = strings.TrimSpace(v)
			}
			patch[field] = v
		}
	}
	return patch, nil
}

type nodeEditError struct{ error }
type nodeConflictError struct{ error }
type nodeChange struct {
	syncIDs []uint
	targets bool
}

func writeNodeEditError(w http.ResponseWriter, err error) {
	var invalid nodeEditError
	var conflict nodeConflictError
	switch {
	case errors.As(err, &conflict):
		writeErr(w, http.StatusConflict, conflict.Error())
	case errors.As(err, &invalid):
		writeErr(w, http.StatusBadRequest, invalid.Error())
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(w, http.StatusNotFound, "服务器不存在")
	case errors.Is(err, gorm.ErrDuplicatedKey), strings.Contains(err.Error(), "UNIQUE constraint"):
		writeErr(w, http.StatusBadRequest, "服务器名称已存在")
	default:
		writeErr(w, http.StatusInternalServerError, "保存服务器资料失败，请稍后重试")
	}
}

// --- 只比较影响下发的字段，资料与版本通过同一条更新语句提交 ---
func saveNodePatch(db *gorm.DB, id uint, patch map[string]any) (nodeChange, error) {
	var change nodeChange
	err := db.Transaction(func(tx *gorm.DB) error {
		var node store.Node
		// --- 旧库的非整数间隔不能扫描到 int。仅在比较时标记为无效，待提交新值时修复 ---
		if err := tx.Select(`id, name, traffic_multiplier, nic_interface, monitor_only, firewall_mode, ping_mode, public_host, public_ipv4, public_ipv6,
			CASE WHEN typeof(telemetry_sec) = 'integer' THEN telemetry_sec ELSE -1 END AS telemetry_sec,
			CASE WHEN typeof(report_sec) = 'integer' THEN report_sec ELSE -1 END AS report_sec,
			custom_targets_json, custom_target_next_id, brutal_config_json`).First(&node, id).Error; err != nil {
			return err
		}
		if raw, ok := patch["custom_targets_json"].(string); ok {
			encoded, next, err := hub.NormalizeNodeCustomTargets(node, raw)
			if err != nil {
				return nodeEditError{err}
			}
			change.targets = encoded != node.CustomTargetsJSON
			patch["custom_targets_json"], patch["custom_target_next_id"] = encoded, next
		}
		if raw, ok := patch["brutal_config_json"].(string); ok {
			submitted, hasSubmitted, err := decodeSubmittedBrutalConfig(json.RawMessage(raw))
			if err != nil {
				return err
			}
			cfg, encoded, err := prepareNodeBrutalConfig(tx, id, submitted, raw)
			if err != nil {
				return err
			}
			if hasSubmitted && !cfg.RateConfigured && encoded != node.BrutalConfigJSON {
				needsRate, err := nodeHasActiveSharedBrutal(tx, id, cfg)
				if err != nil {
					return err
				}
				if needsRate {
					return nodeEditError{fmt.Errorf("存在使用共享池 TCP Brutal 的节点或自定义端口，请先确认填写服务器目标带宽（%d ~ %d Mbps），或为端口设置独立限速", protocol.MinBrutalRateMbps, protocol.MaxBrutalRateMbps)}
				}
			}
			patch["brutal_config_json"] = encoded
		}
		syncLocal := change.targets
		for field, current := range map[string]any{
			"nic_interface": node.NICInterface, "monitor_only": node.MonitorOnly,
			"firewall_mode": node.FirewallMode,
			"telemetry_sec": node.TelemetrySec, "report_sec": node.ReportSec,
			"ping_mode": node.PingMode, "brutal_config_json": node.BrutalConfigJSON,
		} {
			if v, ok := patch[field]; ok && v != current {
				syncLocal = true
				break
			}
		}
		// --- 套餐按小写节点名匹配入站，节点倍率决定本地额度。纯监控模式不下发这两项 ---
		if !syncLocal && !node.MonitorOnly {
			name, hasName := patch["name"].(string)
			multiplier, hasMultiplier := patch["traffic_multiplier"].(float64)
			syncLocal = (hasName && strings.ToLower(name) != strings.ToLower(node.Name)) ||
				(hasMultiplier && multiplier != node.TrafficMultiplier)
		}
		ids, err := node.BumpAddressTransits(tx, patch, syncLocal)
		if err != nil {
			return err
		}
		if err := writeNodeFields(tx, &node, patch, syncLocal); err != nil {
			return err
		}
		if syncLocal {
			ids = append(ids, id)
		}
		change.syncIDs = ids
		return nil
	})
	return change, err
}

func writeNodeFields(tx *gorm.DB, node *store.Node, patch map[string]any, bumpVersion bool) error {
	if bumpVersion {
		patch["config_version"] = gorm.Expr("config_version + 1")
	}
	if len(patch) == 0 {
		return nil
	}
	return requireSingleWrite(tx.Model(node).Updates(patch))
}
