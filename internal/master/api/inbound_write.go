package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

const inboundChainFilter = "transit_inbound_id = ? OR landing_inbound_id = ?"

var (
	errInboundChanged = errors.New("入站已被修改，请刷新后重试")
	errInboundLinked  = errors.New("入站仍被链式路由引用，请先解除关联再更换服务器")
	errInboundNode    = errors.New("所选服务器无效或已删除")
	errInboundPort    = errors.New("入站端口必须是 1 到 65535 的整数")
)

// --- 统一入库格式，避免订阅端读到空格或带前导零的端口 ---
func normalizePortHopRange(value any) (string, error) {
	spec, ok := value.(string)
	if !ok {
		return "", protocol.ErrPortHopRange
	}
	if strings.TrimSpace(spec) == "" {
		return "", nil
	}
	start, end, err := protocol.ParsePortHopRange(spec)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d-%d", start, end), nil
}

// --- 创建和编辑接受同样的两种字段名，拒绝相互冲突的重复输入 ---
func createInboundString(camel, snake json.RawMessage, fallback string, invalid error) (string, error) {
	if camel != nil && snake != nil {
		return "", invalid
	}
	if camel == nil {
		camel = snake
	}
	if camel == nil {
		return fallback, nil
	}
	var value *string
	if err := json.Unmarshal(camel, &value); err != nil || value == nil {
		return "", invalid
	}
	return *value, nil
}

// --- 数据库只保存对象。旧同步帧中的 null 兼容逻辑不适用于管理接口 ---
func validateSettingsText(value string) error {
	if !strings.HasPrefix(strings.TrimSpace(value), "{") {
		return protocol.ErrInboundSettings
	}
	spec := protocol.InboundRuntimeSpec{SettingsJSON: json.RawMessage(value)}
	return spec.ValidateEntryListen()
}

// --- 与创建时的数值范围保持一致，避免数据库隐式转换小数和空值 ---
func validateInboundPatch(patch map[string]any) error {
	var hopKey, hopRange, settingsKey, entryKey string
	for key, value := range patch {
		switch strings.ToLower(strings.ReplaceAll(key, "_", "")) {
		case "nodeid":
			if v, ok := value.(float64); !ok || v < 1 || v > 1<<53-1 || v != math.Trunc(v) {
				return errInboundNode
			}
		case "porthoprange":
			if hopKey != "" {
				return protocol.ErrPortHopRange
			}
			spec, err := normalizePortHopRange(value)
			if err != nil {
				return err
			}
			hopKey, hopRange = key, spec
		case "settingsjson":
			raw, ok := value.(string)
			if settingsKey != "" || !ok {
				return protocol.ErrInboundSettings
			}
			if err := validateSettingsText(raw); err != nil {
				return err
			}
			settingsKey = key
		case "entryipmode":
			mode, ok := value.(string)
			if entryKey != "" || !ok {
				return protocol.ErrEntryListen
			}
			if _, err := protocol.IPStackMode(mode).EntryListenHost(nil); err != nil {
				return err
			}
			entryKey = key
		case "listenport":
			if v, ok := value.(float64); !ok || v < 1 || v > 65535 || v != math.Trunc(v) {
				return errInboundPort
			}
		}
	}
	if hopKey != "" {
		delete(patch, hopKey)
		patch["port_hop_range"] = hopRange
	}
	if settingsKey != "" && settingsKey != "settings_json" {
		patch["settings_json"] = patch[settingsKey]
		delete(patch, settingsKey)
	}
	if entryKey != "" && entryKey != "entry_ip_mode" {
		patch["entry_ip_mode"] = patch[entryKey]
		delete(patch, entryKey)
	}
	return nil
}

func inboundPortSpec(row *store.Inbound) protocol.InboundRuntimeSpec {
	return protocol.InboundRuntimeSpec{
		Tag: row.Tag, Protocol: row.Protocol, ListenPort: row.ListenPort,
		PortHopRange: row.PortHopRange, EntryIPMode: protocol.IPStackMode(row.EntryIPMode),
		SettingsJSON: json.RawMessage(row.SettingsJSON),
	}
}

// --- 在写事务内核对目标节点，只判断此次变动涉及的冲突，允许逐条修复历史数据 ---
func validateInboundPorts(tx *gorm.DB, row *store.Inbound) error {
	if !row.Enabled {
		return nil
	}
	spec := inboundPortSpec(row)
	if err := spec.ValidateEntryListen(); err != nil {
		return err
	}
	start, end, err := spec.PortHopPorts()
	if err != nil {
		return err
	}
	// --- 反向检查先创建的自定义转发，只核对本次编辑占用的端口 ---
	if protocol.SupportsTCPBrutalProtocol(row.Protocol) {
		var node store.Node
		if err := tx.Select("brutal_config_json").First(&node, row.NodeID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errInboundNode
			}
			return err
		}
		for _, cp := range protocol.ParseNodeBrutalConfig(node.BrutalConfigJSON).CustomPorts {
			if cp.Enabled && cp.ListenPort == spec.ListenPort {
				if err := spec.CheckTCPPortAvailable(); err != nil {
					return err
				}
				break
			}
		}
	}
	q := tx.Where("node_id = ? AND id <> ? AND enabled = ?", row.NodeID, row.ID, true)
	const fields = "tag, protocol, listen_port, entry_ip_mode, port_hop_range"
	if start == 0 {
		q = q.Select(fields).Where("port_hop_range <> ''")
	} else {
		// --- 仅对落入新范围的监听端口读取协议设置 ---
		q = q.Select(fields+", CASE WHEN listen_port BETWEEN ? AND ? THEN settings_json ELSE '' END AS settings_json", start, end).
			Where("(port_hop_range <> '' OR listen_port BETWEEN ? AND ?)", start, end)
	}
	var peers []store.Inbound
	if err := q.Order("id").Find(&peers).Error; err != nil {
		return err
	}
	pair := protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{spec, {}}}
	for i := range peers {
		pair.Inbounds[1] = inboundPortSpec(&peers[i])
		err := pair.ValidatePortHopping()
		if errors.Is(err, protocol.ErrPortHopRange) || errors.Is(err, protocol.ErrPortHopTarget) {
			// --- 当前入站已经单独校验。旧入站的范围无效时仍须保护它的监听端口 ---
			pair.Inbounds[1].PortHopRange = ""
			err = pair.ValidatePortHopping()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// --- 中转配置内含落地端口、证书指纹和传输设置，变更时必须一起更新版本 ---
func addLandingTransits(tx *gorm.DB, affected map[uint]struct{}, landingIDs []uint) error {
	for batch := range slices.Chunk(landingIDs, 500) {
		var nodes []uint
		err := tx.Table("chain_routes AS route").
			Joins("JOIN inbounds AS entry ON entry.id = route.transit_inbound_id AND entry.node_id = route.transit_node_id").
			Joins("JOIN inbounds AS landing ON landing.id = route.landing_inbound_id AND landing.node_id = route.landing_node_id").
			Where("route.landing_inbound_id IN ? AND route.enabled = ? AND entry.enabled = ? AND landing.enabled = ?", batch, true, true, true).
			Where("LOWER(route.delivery_mode) <> ? AND LOWER(TRIM(route.chain_type)) IN ?", "client_dialer", []string{"", "node_to_node"}).
			Distinct().Pluck("route.transit_node_id", &nodes).Error
		if err != nil {
			return err
		}
		for _, id := range nodes {
			affected[id] = struct{}{}
		}
	}
	return nil
}

// --- 归属变更时两端各更新一次，目标服务器必须实际存在 ---
func bumpInboundVersions(tx *gorm.DB, before, after uint, landingIDs ...uint) ([]uint, error) {
	affected := map[uint]struct{}{before: {}, after: {}}
	if err := addLandingTransits(tx, affected, landingIDs); err != nil {
		return nil, err
	}
	ids, err := bumpAffectedNodeVersions(tx, affected)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(ids, after) {
		return nil, errInboundNode
	}
	return ids, nil
}

func writeInboundError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errInboundPort), errors.Is(err, errInboundNode), errors.Is(err, protocol.ErrEntryListen), errors.Is(err, protocol.ErrInboundSettings),
		errors.Is(err, protocol.ErrInboundCertificate), errors.Is(err, protocol.ErrPortHopRange), errors.Is(err, protocol.ErrPortHopTarget):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errInboundChanged), errors.Is(err, errInboundLinked),
		errors.Is(err, protocol.ErrPortHopConflict), errors.Is(err, protocol.ErrCustomTCPConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(w, http.StatusNotFound, "入站不存在")
	case errors.Is(err, gorm.ErrDuplicatedKey), strings.Contains(err.Error(), "UNIQUE constraint"):
		writeErr(w, http.StatusBadRequest, "该服务器已存在同名入站标签")
	default:
		writeErr(w, http.StatusInternalServerError, "读写入站配置失败，请稍后重试")
	}
}
