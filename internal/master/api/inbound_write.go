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
func createPortHopRange(camel, snake json.RawMessage) (string, error) {
	if camel != nil && snake != nil {
		return "", protocol.ErrPortHopRange
	}
	if camel == nil {
		camel = snake
	}
	if camel == nil {
		return "", nil
	}
	var value *string
	if err := json.Unmarshal(camel, &value); err != nil || value == nil {
		return "", protocol.ErrPortHopRange
	}
	return normalizePortHopRange(*value)
}

// --- 与创建时的数值范围保持一致，避免数据库隐式转换小数和空值 ---
func validateInboundPatch(patch map[string]any) error {
	var hopKey, hopRange string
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
	return nil
}

// --- 归属变更时两端各更新一次，目标服务器必须实际存在 ---
func bumpInboundVersions(tx *gorm.DB, before, after uint) ([]uint, error) {
	ids, err := bumpAffectedNodeVersions(tx, map[uint]struct{}{before: {}, after: {}})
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
	case errors.Is(err, errInboundPort), errors.Is(err, errInboundNode),
		errors.Is(err, protocol.ErrPortHopRange), errors.Is(err, protocol.ErrPortHopTarget):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errInboundChanged), errors.Is(err, errInboundLinked):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(w, http.StatusNotFound, "入站不存在")
	case errors.Is(err, gorm.ErrDuplicatedKey), strings.Contains(err.Error(), "UNIQUE constraint"):
		writeErr(w, http.StatusBadRequest, "该服务器已存在同名入站标签")
	default:
		writeErr(w, http.StatusInternalServerError, "读写入站配置失败，请稍后重试")
	}
}
