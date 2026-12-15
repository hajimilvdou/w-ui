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
	RawConfig             json.RawMessage                     `json:"config,omitempty"`
	FirstPacketRedundancy *bool                               `json:"first_packet_redundancy,omitempty"`
	InboundOverrides      map[uint]protocol.InboundBrutalSpec `json:"inbound_overrides,omitempty"`
	ToggleAllTCP          *bool                               `json:"toggle_all_tcp,omitempty"`
	ExpectedConfigVersion *int64                              `json:"expected_config_version,omitempty"`
}

type brutalBatchResult struct {
	name          string
	config        *protocol.NodeBrutalConfig
	configVersion int64
	updated       int
	changed       bool
}

// decodeSubmittedBrutalConfig parses an explicitly submitted `config` JSON object while enforcing
// F04/C03 invariants: explicit `rate_configured: true` MUST include a valid `total_rate_mbps`
// within [MinBrutalRateMbps, MaxBrutalRateMbps], and explicit `rate_configured: false` is preserved
// even when `total_rate_mbps` carries the normalized 200 Mbps display fallback.
func decodeSubmittedBrutalConfig(raw json.RawMessage) (*protocol.NodeBrutalConfig, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, false, nil
	}
	rawFields := map[string]json.RawMessage{}
	if err := protocol.UnmarshalUniqueObject([]byte(trimmed), &rawFields); err != nil {
		return nil, false, nodeEditError{errors.New("配置格式无效")}
	}
	cfg := protocol.DefaultNodeBrutalConfig()
	if err := json.Unmarshal([]byte(trimmed), &cfg); err != nil {
		return nil, false, nodeEditError{errors.New("配置格式无效")}
	}
	_, hasExplicitFlag := rawFields["rate_configured"]
	rawRate, hasExplicitRate := rawFields["total_rate_mbps"]
	parsedRate := 0
	if hasExplicitRate {
		if err := json.Unmarshal(rawRate, &parsedRate); err != nil {
			return nil, false, nodeEditError{errors.New("服务器目标带宽格式无效")}
		}
	}
	if hasExplicitFlag {
		if cfg.RateConfigured {
			if !hasExplicitRate || parsedRate < protocol.MinBrutalRateMbps || parsedRate > protocol.MaxBrutalRateMbps {
				return nil, false, nodeEditError{fmt.Errorf("确认服务器目标带宽时必须填写有效数值（%d ~ %d Mbps）", protocol.MinBrutalRateMbps, protocol.MaxBrutalRateMbps)}
			}
			cfg.TotalRateMbps = parsedRate
		} else if hasExplicitRate && parsedRate > 0 && (parsedRate < protocol.MinBrutalRateMbps || parsedRate > protocol.MaxBrutalRateMbps) {
			return nil, false, nodeEditError{fmt.Errorf("服务器目标带宽需在 %d ~ %d Mbps 之间", protocol.MinBrutalRateMbps, protocol.MaxBrutalRateMbps)}
		}
	} else if hasExplicitRate {
		if parsedRate > 0 && (parsedRate < protocol.MinBrutalRateMbps || parsedRate > protocol.MaxBrutalRateMbps) {
			return nil, false, nodeEditError{fmt.Errorf("服务器目标带宽需在 %d ~ %d Mbps 之间", protocol.MinBrutalRateMbps, protocol.MaxBrutalRateMbps)}
		}
		cfg.RateConfigured = parsedRate >= protocol.MinBrutalRateMbps && parsedRate <= protocol.MaxBrutalRateMbps
		if cfg.RateConfigured {
			cfg.TotalRateMbps = parsedRate
		}
	}
	for _, cp := range cfg.CustomPorts {
		if err := protocol.ValidatePortBrutalRate(cp.RateMbps); err != nil {
			return nil, false, nodeEditError{err}
		}
	}
	return &cfg, true, nil
}

// --- 两个编辑入口共用格式和端口校验，读取旧配置时保留默认值 ---
func prepareNodeBrutalConfig(tx *gorm.DB, id uint, cfg *protocol.NodeBrutalConfig, raw string) (*protocol.NodeBrutalConfig, string, error) {
	if cfg == nil {
		current := protocol.DefaultNodeBrutalConfig()
		if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &current) != nil {
			return nil, "", nodeEditError{errors.New("配置格式无效")}
		}
		cfg = protocol.ParseNodeBrutalConfig(raw)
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
		if err := tx.Select("id", "name", "config_version", "brutal_config_json").First(&node, id).Error; err != nil {
			return err
		}
		if req.ExpectedConfigVersion != nil && *req.ExpectedConfigVersion > 0 && node.ConfigVersion != *req.ExpectedConfigVersion {
			return nodeConflictError{errors.New("节点配置已在其他窗口更新，请刷新最新状态后再保存")}
		}
		submittedCfg, hasConfig, err := decodeSubmittedBrutalConfig(req.RawConfig)
		if err != nil {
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
		var targetCfg *protocol.NodeBrutalConfig
		var rawPatchedJSON string
		shouldWriteConfig := hasConfig
		if hasConfig {
			targetCfg = submittedCfg
			if req.FirstPacketRedundancy != nil {
				targetCfg.FirstPacketRedundancy = new(*req.FirstPacketRedundancy)
			}
		} else if req.FirstPacketRedundancy != nil {
			// --- 局部双发开关保留未知字段，移除已退役的引擎配置 ---
			if _, _, err := prepareNodeBrutalConfig(tx, id, nil, node.BrutalConfigJSON); err != nil {
				return err
			}
			rawFields := map[string]json.RawMessage{}
			if strings.TrimSpace(node.BrutalConfigJSON) != "" {
				if err := protocol.UnmarshalUniqueObject([]byte(node.BrutalConfigJSON), &rawFields); err != nil {
					return nodeEditError{errors.New("配置格式无效")}
				}
			}
			rawFields["first_packet_redundancy"] = json.RawMessage(strconv.FormatBool(*req.FirstPacketRedundancy))
			// R05: Clean retired Skyline fields on partial rewrite so raw DB JSON never contradicts parsed runtime config.
			if rawEng, ok := rawFields["default_engine"]; ok && strings.TrimSpace(string(rawEng)) != `"brutal"` {
				rawFields["default_engine"] = json.RawMessage(`"brutal"`)
			}
			delete(rawFields, "skyline_preset")
			delete(rawFields, "skyline_redundancy")
			marshaled, merr := json.Marshal(rawFields)
			if merr != nil {
				return merr
			}
			rawPatchedJSON = string(marshaled)
			targetCfg = protocol.ParseNodeBrutalConfig(rawPatchedJSON)
			shouldWriteConfig = true
		}

		cfg, encoded, err := prepareNodeBrutalConfig(tx, id, targetCfg, node.BrutalConfigJSON)
		if err != nil {
			return err
		}
		if rawPatchedJSON != "" {
			encoded = rawPatchedJSON
		}

		// B03/F04: Post-merge shared-pool Brutal rate guard across ALL enabled TCP inbounds and custom ports.
		if !cfg.RateConfigured && batchRequestEnablesSharedBrutal(req, hasConfig, cfg) {
			needsRate, err := nodeHasActiveSharedBrutal(tx, id, cfg)
			if err != nil {
				return err
			}
			if needsRate {
				return nodeEditError{fmt.Errorf("存在使用共享池 TCP Brutal 的节点或自定义端口，请先确认填写服务器目标带宽（%d ~ %d Mbps），或为端口设置独立限速", protocol.MinBrutalRateMbps, protocol.MaxBrutalRateMbps)}
			}
		}

		result.name, result.config = node.Name, cfg
		// --- 仅更改入站时保留原始服务器配置，包括新版本扩展字段 ---
		patch := map[string]any{}
		if shouldWriteConfig && encoded != node.BrutalConfigJSON {
			patch["brutal_config_json"] = encoded
		}
		result.changed = len(patch) > 0 || result.updated > 0
		if err := writeNodeFields(tx, &node, patch, result.changed); err != nil {
			return err
		}
		if result.changed {
			result.configVersion = node.ConfigVersion + 1
		} else {
			result.configVersion = node.ConfigVersion
		}
		return nil
	})
	return result, err
}

// batchRequestEnablesSharedBrutal reports whether this request attempts to activate or configure
// Brutal ports (as opposed to pure disable / turn-off operations that must always remain allowed).
func batchRequestEnablesSharedBrutal(req brutalBatchRequest, hasConfig bool, cfg *protocol.NodeBrutalConfig) bool {
	if req.ToggleAllTCP != nil && *req.ToggleAllTCP {
		return true
	}
	for _, spec := range req.InboundOverrides {
		if spec.Enabled {
			return true
		}
	}
	if hasConfig && cfg != nil {
		// Pure disable submitted with toggle_all_tcp=false and no enabled shared custom ports is allowed.
		if req.ToggleAllTCP != nil && !*req.ToggleAllTCP {
			for _, cp := range cfg.CustomPorts {
				if cp.Enabled && cp.RateMbps < protocol.MinBrutalRateMbps {
					return true
				}
			}
			return false
		}
		return true
	}
	return false
}

// nodeHasActiveSharedBrutal inspects the post-merge transaction state of all ENABLED TCP inbounds
// (F04: disabled inbounds are ignored) and custom ports on this node to check whether any active
// listener relies on the node's shared Brutal pool.
func nodeHasActiveSharedBrutal(tx *gorm.DB, nodeID uint, cfg *protocol.NodeBrutalConfig) (bool, error) {
	if cfg == nil {
		return false, nil
	}
	for _, cp := range cfg.CustomPorts {
		if !cp.Enabled {
			continue
		}
		if cp.RateMbps >= protocol.MinBrutalRateMbps {
			continue
		}
		return true, nil
	}
	var rows []store.Inbound
	if err := tx.Select("id", "protocol", "settings_json").Where("node_id = ? AND enabled = ?", nodeID, true).Find(&rows).Error; err != nil {
		return false, err
	}
	for _, row := range rows {
		if !protocol.SupportsTCPBrutalProtocol(row.Protocol) {
			continue
		}
		spec := protocol.ParseInboundBrutalSpec([]byte(row.SettingsJSON))
		if !spec.Enabled {
			continue
		}
		if spec.RateMbps >= protocol.MinBrutalRateMbps {
			continue
		}
		return true, nil
	}
	return false, nil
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
	options := map[string]json.RawMessage{}
	hasExisting := false
	if raw, ok := fields["tcpBrutal"]; ok {
		hasExisting = true
		if protocol.UnmarshalUniqueObject(raw, &options) != nil {
			return "", invalidInboundSettings(row.ID)
		}
	}

	var data []byte
	if toggle != nil {
		if *toggle {
			if err := validateSubmittedInboundBrutalRate(row.SettingsJSON); err != nil {
				return "", nodeEditError{err}
			}
		}
		enabled := strconv.FormatBool(*toggle)
		if string(options["enabled"]) == enabled || (!*toggle && options["enabled"] == nil) {
			return row.SettingsJSON, nil
		}
		options["enabled"] = json.RawMessage(enabled)
		data, err = json.Marshal(options)
	} else {
		// R02: Enforce unified per-port rate validation (0 = inherit, 5..20000 = independent pool).
		if err := protocol.ValidatePortBrutalRate(spec.RateMbps); err != nil {
			return "", nodeEditError{err}
		}
		// Normalize submitted spec and preserve unknown subfields inside tcpBrutal (C02).
		if strings.TrimSpace(spec.Engine) != "" {
			spec.Engine = string(protocol.BrutalEngineBrutal)
		} else {
			spec.Engine = ""
		}
		spec.Strategy = string(protocol.NormalizeBrutalStrategy(spec.Strategy, true))
		if spec.CwndGain > 80 {
			spec.CwndGain = 80
		}
		if spec.CwndGain > 0 && spec.CwndGain < 5 {
			spec.CwndGain = 5
		}

		// Skip re-encoding untouched inbounds to avoid spurious SettingsJSON diffs & Xray full restarts (C02).
		if hasExisting {
			prevSpec := protocol.ParseInboundBrutalSpec([]byte(row.SettingsJSON))
			if prevSpec == spec {
				return row.SettingsJSON, nil
			}
		} else if !spec.Enabled && spec.Engine == "" && spec.Strategy == "" && spec.RateMbps == 0 && spec.CwndGain == 0 {
			return row.SettingsJSON, nil
		}

		hasUnknown := false
		for k := range options {
			switch k {
			case "enabled", "engine", "strategy", "rate_mbps", "cwnd_gain":
			default:
				hasUnknown = true
			}
		}

		if spec.Enabled || spec.Engine != "" || spec.Strategy != "" || spec.RateMbps > 0 || spec.CwndGain > 0 || hasUnknown {
			options["enabled"] = json.RawMessage(strconv.FormatBool(spec.Enabled))
			if spec.Engine != "" {
				b, _ := json.Marshal(spec.Engine)
				options["engine"] = b
			} else {
				delete(options, "engine")
			}
			if spec.Strategy != "" {
				b, _ := json.Marshal(spec.Strategy)
				options["strategy"] = b
			} else {
				delete(options, "strategy")
			}
			if spec.RateMbps > 0 {
				options["rate_mbps"] = json.RawMessage(strconv.Itoa(spec.RateMbps))
			} else {
				delete(options, "rate_mbps")
			}
			if spec.CwndGain > 0 {
				options["cwnd_gain"] = json.RawMessage(strconv.Itoa(spec.CwndGain))
			} else {
				delete(options, "cwnd_gain")
			}
			data, err = json.Marshal(options)
		}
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
