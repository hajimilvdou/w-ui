package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

type brutalBatchRequest struct {
	Config           *protocol.NodeBrutalConfig          `json:"config"`
	InboundOverrides map[uint]protocol.InboundBrutalSpec `json:"inbound_overrides,omitempty"`
	ToggleAllTCP     *bool                               `json:"toggle_all_tcp,omitempty"`
}

type brutalBatchResult struct {
	name    string
	config  *protocol.NodeBrutalConfig
	updated int
	changed bool
}

// --- 两个编辑入口共用格式和端口校验，读取旧配置时保留默认值 ---
func prepareNodeBrutalConfig(tx *gorm.DB, id uint, cfg *protocol.NodeBrutalConfig, raw string) (*protocol.NodeBrutalConfig, string, error) {
	if cfg == nil {
		current := protocol.DefaultNodeBrutalConfig()
		if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &current) != nil {
			return nil, "", nodeEditError{errors.New("配置格式无效")}
		}
		cfg = protocol.ParseNodeBrutalConfig(raw)
	} else if cfg.TotalRateMbps >= 10 {
		// 显式提交了有效服务器带宽（>=10 Mbps）即标记本机已设置过速率，后续使用无需二次设置；
		// 若仅保存免填速率的 Skyline 配置且未填写带宽，传 total_rate_mbps=0 & rate_configured=false 可保持未设置状态。
		cfg.RateConfigured = true
	}
	cfg.Normalize()
	if err := validateNodeBrutalCustomPorts(tx, id, cfg); err != nil {
		return nil, "", err
	}
	data, err := json.Marshal(cfg)
	return cfg, string(data), err
}

func saveBrutalBatch(db *gorm.DB, id uint, req brutalBatchRequest) (brutalBatchResult, error) {
	var result brutalBatchResult
	err := db.Transaction(func(tx *gorm.DB) error {
		var node store.Node
		if err := tx.Select("id", "name", "brutal_config_json").First(&node, id).Error; err != nil {
			return err
		}
		// --- 接管开关可能改变实际监听协议。先写入同一事务，端口冲突时一起回滚 ---
		if req.ToggleAllTCP != nil || len(req.InboundOverrides) > 0 {
			updated, err := updateBatchInbounds(tx, id, req)
			if err != nil {
				return err
			}
			result.updated = updated
		}
		cfg, encoded, err := prepareNodeBrutalConfig(tx, id, req.Config, node.BrutalConfigJSON)
		if err != nil {
			return err
		}
		result.name, result.config = node.Name, cfg
		// --- 仅更改入站时保留原始服务器配置，包括新版本扩展字段 ---
		patch := map[string]any{}
		if req.Config != nil && encoded != node.BrutalConfigJSON {
			patch["brutal_config_json"] = encoded
		}
		result.changed = len(patch) > 0 || result.updated > 0
		return writeNodeFields(tx, &node, patch, result.changed)
	})
	return result, err
}

func updateBatchInbounds(tx *gorm.DB, id uint, req brutalBatchRequest) (int, error) {
	var rows []store.Inbound
	query := tx.Select("id", "node_id", "protocol", "settings_json").Where("node_id = ?", id)
	if err := query.Order("id").Find(&rows).Error; err != nil {
		return 0, err
	}
	matched, updated := 0, 0
	for _, row := range rows {
		spec, explicit := req.InboundOverrides[row.ID]
		// --- 管理页提交全部入站，先核对归属，再跳过不支持的协议 ---
		if explicit {
			matched++
		}
		if (!explicit && req.ToggleAllTCP == nil) || !protocol.SupportsTCPBrutalProtocol(row.Protocol) {
			continue
		}
		var toggle *bool
		if !explicit {
			toggle = req.ToggleAllTCP
		}
		next, err := mergeBatchSettings(row, spec, toggle)
		if err != nil {
			return 0, err
		}
		if next == row.SettingsJSON {
			continue
		}
		if err := writeInboundSettings(tx, row, next); err != nil {
			return 0, err
		}
		updated++
	}
	if matched != len(req.InboundOverrides) {
		return 0, nodeEditError{errors.New("入站列表已变更，请刷新后重试")}
	}
	return updated, nil
}

// --- 各批量操作只替换自己的字段，保留其他配置的原始数值精度 ---
func readInboundSettings(row store.Inbound) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	if strings.TrimSpace(row.SettingsJSON) != "" {
		if err := protocol.UnmarshalUniqueObject([]byte(row.SettingsJSON), &fields); err != nil {
			return nil, invalidInboundSettings(row.ID)
		}
	}
	return fields, nil
}

func invalidInboundSettings(id uint) error {
	return nodeEditError{fmt.Errorf("入站 %d 配置格式无效，请先修复", id)}
}

func writeInboundSettings(tx *gorm.DB, row store.Inbound, next string) error {
	// --- 合并后的新字段可能和旧配置仅大小写不同，整批提交前再次核对 ---
	if err := validateSettingsText(next); err != nil {
		return invalidInboundSettings(row.ID)
	}
	return requireSingleWrite(tx.Model(&store.Inbound{}).
		Where("id = ? AND node_id = ?", row.ID, row.NodeID).Update("settings_json", next))
}

func mergeBatchSettings(row store.Inbound, spec protocol.InboundBrutalSpec, toggle *bool) (string, error) {
	fields, err := readInboundSettings(row)
	if err != nil {
		return "", err
	}
	var data []byte
	if toggle != nil {
		options := map[string]json.RawMessage{}
		if raw, ok := fields["tcpBrutal"]; ok {
			if protocol.UnmarshalUniqueObject(raw, &options) != nil {
				return "", invalidInboundSettings(row.ID)
			}
		}
		enabled := strconv.FormatBool(*toggle)
		if string(options["enabled"]) == enabled || (!*toggle && options["enabled"] == nil) {
			return row.SettingsJSON, nil
		}
		options["enabled"] = json.RawMessage(enabled)
		data, err = json.Marshal(options)
	} else if spec.Enabled || spec.Engine != "" || spec.Strategy != "" || spec.RateMbps > 0 || spec.CwndGain > 0 {
		data, err = json.Marshal(spec)
	}
	if err != nil {
		return "", err
	}
	if data == nil {
		if _, ok := fields["tcpBrutal"]; !ok {
			return row.SettingsJSON, nil
		}
		delete(fields, "tcpBrutal")
	} else {
		fields["tcpBrutal"] = data
	}
	encoded, err := json.Marshal(fields)
	return string(encoded), err
}
