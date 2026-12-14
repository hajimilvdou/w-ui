package api

import (
	"encoding/json"
	"errors"
	"fmt"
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
func normalizePortHopRange(spec string) (string, error) {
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

// --- 旧版字段名和下划线写法统一解码，校验、数据库更新和证书处理共用同一份字段清单 ---
type inboundEdit struct {
	row      store.Inbound
	fields   []string
	allowCDN bool
}

func (edit *inboundEdit) has(field string) bool {
	return slices.Contains(edit.fields, field)
}

func readInboundEdit(r *http.Request) (inboundEdit, error) {
	var edit inboundEdit
	row := &edit.row
	fields, err := decodeEditFields(r, map[string]any{
		"NodeID": &row.NodeID, "Tag": &row.Tag, "Name": &row.Name, "Protocol": &row.Protocol,
		"ListenPort": &row.ListenPort, "PortHopRange": &row.PortHopRange,
		"TLSMode": &row.TLSMode, "SNIOrDomain": &row.SNIOrDomain,
		"EntryIPMode": &row.EntryIPMode, "ExitIPMode": &row.ExitIPMode,
		"TagsJSON": &row.TagsJSON, "SettingsJSON": &row.SettingsJSON,
		"SortOrder": &row.SortOrder, "Enabled": &row.Enabled, "AllowCDNSNI": &edit.allowCDN,
	})
	if err != nil {
		return inboundEdit{}, err
	}
	// --- 风险确认仅用于本次请求，不能作为数据库列更新 ---
	edit.fields = slices.DeleteFunc(fields, func(name string) bool { return name == "AllowCDNSNI" })
	if edit.has("NodeID") && (row.NodeID == 0 || uint64(row.NodeID) >= 1<<53) {
		return inboundEdit{}, errInboundNode
	}
	if edit.has("ListenPort") && (row.ListenPort < 1 || row.ListenPort > 65535) {
		return inboundEdit{}, errInboundPort
	}
	if edit.has("PortHopRange") {
		row.PortHopRange, err = normalizePortHopRange(row.PortHopRange)
		if err != nil {
			return inboundEdit{}, err
		}
	}
	if edit.has("SettingsJSON") {
		if err := validateSettingsText(row.SettingsJSON); err != nil {
			return inboundEdit{}, err
		}
	}
	if edit.has("EntryIPMode") {
		if _, err := protocol.IPStackMode(row.EntryIPMode).EntryListenHost(nil); err != nil {
			return inboundEdit{}, err
		}
	}
	return edit, nil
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

// --- 归属变更时两端各更新一次，目标服务器必须实际存在 ---
func bumpInboundVersions(tx *gorm.DB, before, after uint, landingIDs ...uint) ([]uint, error) {
	affected := map[uint]struct{}{before: {}, after: {}}
	if err := store.AddLandingTransits(tx, affected, landingIDs); err != nil {
		return nil, err
	}
	ids, err := store.BumpNodeVersions(tx, affected)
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
