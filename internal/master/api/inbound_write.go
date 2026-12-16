package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// --- 数据库只保存对象，结构检查与入口地址族约束分离；旧同步帧 null 兼容不适用于管理接口 ---
func validateSettingsText(value string) error {
	_, err := protocol.ValidateInboundSettingsObject(json.RawMessage(value), false)
	return err
}

// --- 局部编辑的字段清单，同时决定业务管理员可操作的范围 ---
type inboundFieldRole uint8

const (
	certificateField inboundFieldRole = iota
	businessField
)

var allowedSettingsPatchKeys = map[string]inboundFieldRole{
	"tlsCertSource": certificateField,
	"autoTlsCert":   certificateField,
	"tlsCertPem":    certificateField,
	"tlsKeyPem":     certificateField,
	"certSha256":    certificateField,
	"certFile":      certificateField,
	"keyFile":       certificateField,
	"paddingScheme": businessField,
	"obfsPassword":  businessField,
	"upMbps":        businessField,
	"downMbps":      businessField,
	"tcpBrutal":     businessField,
}

func isPrivateSettingsKey(key string) bool {
	norm := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(strings.TrimSpace(key)))
	switch norm {
	case "tlskeypem", "privatekey", "keypem", "key":
		return true
	}
	return strings.HasSuffix(norm, "keypem") || strings.HasSuffix(norm, "privatekey")
}

// --- 递归写入非私钥字段摘要，避免在版本比较或日志中读取私钥内容 ---
func writePublicJSONDigest(w io.Writer, raw []byte) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		_, _ = io.WriteString(w, "empty;")
		return
	}
	if trimmed[0] == '{' {
		var obj map[string]json.RawMessage
		if err := protocol.UnmarshalUniqueObject(trimmed, &obj); err != nil {
			fmt.Fprintf(w, "invalid-obj:%d;", len(trimmed))
			return
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		_, _ = io.WriteString(w, "{")
		for _, k := range keys {
			fmt.Fprintf(w, "%q:", k)
			if isPrivateSettingsKey(k) {
				v := bytes.TrimSpace(obj[k])
				if len(v) > 0 && !bytes.Equal(v, []byte("null")) && !bytes.Equal(v, []byte(`""`)) {
					_, _ = io.WriteString(w, "set;")
				} else {
					_, _ = io.WriteString(w, "unset;")
				}
				continue
			}
			writePublicJSONDigest(w, obj[k])
		}
		_, _ = io.WriteString(w, "};")
		return
	}
	if trimmed[0] == '[' {
		var arr []json.RawMessage
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			fmt.Fprintf(w, "invalid-arr:%d;", len(trimmed))
			return
		}
		_, _ = io.WriteString(w, "[")
		for _, item := range arr {
			writePublicJSONDigest(w, item)
		}
		_, _ = io.WriteString(w, "];")
		return
	}
	_, _ = w.Write(trimmed)
	_, _ = io.WriteString(w, ";")
}

// --- 生成入站编辑前置版本摘要，兼容无 If-Match 的旧客户端，同时阻止旧表单覆盖新配置 ---
func inboundEditVersion(row *store.Inbound) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%d:%d:%t:%d:%d:%s:%s:%s:%s:%s:%s:%s:%s:%s:",
		row.ID, row.NodeID, row.UpdatedAt.UnixNano(), row.Enabled, row.ListenPort, row.SortOrder,
		row.Tag, row.Name, row.Protocol, row.PortHopRange, row.TLSMode,
		row.SNIOrDomain, row.EntryIPMode, row.ExitIPMode, row.TagsJSON)
	writePublicJSONDigest(h, []byte(row.SettingsJSON))
	return fmt.Sprintf("%x", h.Sum(nil))
}

// --- 校验新提交的限速，保留未编辑的历史配置 ---
func validateSubmittedInboundBrutalRate(rawSettings string) error {
	if strings.TrimSpace(rawSettings) == "" {
		return nil
	}
	var wrapper struct {
		TCPBrutal struct {
			RateMbps int `json:"rate_mbps"`
		} `json:"tcpBrutal"`
	}
	if err := json.Unmarshal([]byte(rawSettings), &wrapper); err != nil {
		return protocol.ErrInboundSettings
	}
	return protocol.ValidatePortBrutalRate(wrapper.TCPBrutal.RateMbps)
}

func applyInboundSettingsPatch(currentRaw string, patch map[string]json.RawMessage) (string, error) {
	fields := map[string]json.RawMessage{}
	trimmed := strings.TrimSpace(currentRaw)
	if trimmed != "" {
		if !strings.HasPrefix(trimmed, "{") || protocol.UnmarshalUniqueObject([]byte(trimmed), &fields) != nil {
			return "", protocol.ErrInboundSettings
		}
	}
	for k, v := range patch {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			delete(fields, k)
		} else {
			fields[k] = v
		}
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return "", protocol.ErrInboundSettings
	}
	next := string(encoded)
	if err := validateSettingsText(next); err != nil {
		return "", err
	}
	if _, touchedBrutal := patch["tcpBrutal"]; touchedBrutal {
		if err := validateSubmittedInboundBrutalRate(next); err != nil {
			return "", err
		}
	}
	return next, nil
}

// --- 旧版字段名和下划线写法统一解码，校验、数据库更新和证书处理共用同一份字段清单 ---
type inboundEdit struct {
	row           store.Inbound
	fields        []string
	settingsPatch map[string]json.RawMessage
	allowCDN      bool
}

func (edit *inboundEdit) has(field string) bool {
	return slices.Contains(edit.fields, field)
}

func readInboundFields(r *http.Request, allowSettingsPatch bool) (inboundEdit, error) {
	var edit inboundEdit
	var rawPatch json.RawMessage
	row := &edit.row
	targets := map[string]any{
		"NodeID": &row.NodeID, "Tag": &row.Tag, "Name": &row.Name, "Protocol": &row.Protocol,
		"ListenPort": &row.ListenPort, "PortHopRange": &row.PortHopRange,
		"TLSMode": &row.TLSMode, "SNIOrDomain": &row.SNIOrDomain,
		"EntryIPMode": &row.EntryIPMode, "ExitIPMode": &row.ExitIPMode,
		"TagsJSON": &row.TagsJSON, "SettingsJSON": &row.SettingsJSON,
		"SortOrder": &row.SortOrder, "Enabled": &row.Enabled, "AllowCDNSNI": &edit.allowCDN,
	}
	if allowSettingsPatch {
		targets["SettingsPatch"] = &rawPatch
	}
	fields, err := decodeEditFields(r, targets)
	if err != nil {
		return inboundEdit{}, err
	}
	hasPatch := slices.Contains(fields, "SettingsPatch")
	// --- 风险确认与局部设置补丁不直接映射数据库列 ---
	edit.fields = slices.DeleteFunc(fields, func(name string) bool {
		return name == "AllowCDNSNI" || name == "SettingsPatch"
	})
	if hasPatch && edit.has("SettingsJSON") {
		return inboundEdit{}, protocol.ErrInboundSettings
	}
	if hasPatch {
		var patch map[string]json.RawMessage
		if err := protocol.UnmarshalUniqueObject(rawPatch, &patch); err != nil {
			return inboundEdit{}, protocol.ErrInboundSettings
		}
		for k := range patch {
			if _, ok := allowedSettingsPatchKeys[k]; !ok {
				return inboundEdit{}, protocol.ErrInboundSettings
			}
		}
		if len(patch) > 0 {
			edit.settingsPatch = patch
		}
	}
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
		if err := validateSubmittedInboundBrutalRate(row.SettingsJSON); err != nil {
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

func readInboundEdit(r *http.Request) (inboundEdit, error) {
	return readInboundFields(r, true)
}

// --- 创建与编辑复用同一字段解码与别名约束，仅在创建路径补齐默认协议与初始值 ---
func readInboundCreate(r *http.Request) (inboundEdit, error) {
	edit, err := readInboundFields(r, false)
	if err != nil {
		return inboundEdit{}, err
	}
	if !edit.has("NodeID") {
		return inboundEdit{}, errInboundNode
	}
	if !edit.has("ListenPort") {
		return inboundEdit{}, errInboundPort
	}
	if !edit.has("SettingsJSON") {
		edit.row.SettingsJSON = "{}"
	}
	if !edit.has("Enabled") {
		edit.row.Enabled = true
	}
	return edit, nil
}

// --- 逐列核对归一化后的字段值，区分显式零值改动与无实际变化的重复提交 ---
func diffInboundFields(current, next *store.Inbound, fields []string) []string {
	changed := make([]string, 0, len(fields))
	for _, field := range fields {
		var differs bool
		switch field {
		case "NodeID":
			differs = current.NodeID != next.NodeID
		case "Tag":
			differs = current.Tag != next.Tag
		case "Name":
			differs = current.Name != next.Name
		case "Protocol":
			differs = current.Protocol != next.Protocol
		case "ListenPort":
			differs = current.ListenPort != next.ListenPort
		case "PortHopRange":
			differs = current.PortHopRange != next.PortHopRange
		case "TLSMode":
			differs = current.TLSMode != next.TLSMode
		case "SNIOrDomain":
			differs = current.SNIOrDomain != next.SNIOrDomain
		case "EntryIPMode":
			differs = current.EntryIPMode != next.EntryIPMode
		case "ExitIPMode":
			differs = current.ExitIPMode != next.ExitIPMode
		case "TagsJSON":
			differs = current.TagsJSON != next.TagsJSON
		case "SettingsJSON":
			differs = current.SettingsJSON != next.SettingsJSON
		case "SortOrder":
			differs = current.SortOrder != next.SortOrder
		case "Enabled":
			differs = current.Enabled != next.Enabled
		}
		if differs {
			changed = append(changed, field)
		}
	}
	return changed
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
