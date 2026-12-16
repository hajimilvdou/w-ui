package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"unicode"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

var errInvalidChain = errors.New("链式路由配置无效")

func registerAdminChainRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	pr.Get("/api/chains", func(w http.ResponseWriter, r *http.Request) {
		db := st.ReadDB().WithContext(r.Context()).Order("id asc")
		if viewOnly(r, "chains") || r.URL.Query().Get("summary") == "1" {
			// --- 列表与向导只需要认证状态，避免把出口账密装入页面缓存 ---
			var rows []struct {
				ID, TransitNodeID, TransitInboundID, LandingNodeID, LandingInboundID uint
				Name, ChainType, DeliveryMode, ExitHost                              string
				ExitPort                                                             int
				Enabled, HideLandingNode, HasAuth                                    bool
			}
			const columns = `id, name, chain_type, delivery_mode, transit_node_id, transit_inbound_id,
				landing_node_id, landing_inbound_id, exit_host, exit_port, hide_landing_node, enabled,
				(COALESCE(exit_username, '') <> '' OR COALESCE(exit_password, '') <> '') AS has_auth`
			if err := db.Model(&store.ChainRoute{}).Select(columns).Find(&rows).Error; err != nil {
				writeErr(w, http.StatusInternalServerError, "读取链式路由失败")
				return
			}
			writeJSON(w, http.StatusOK, rows)
			return
		}
		var list []store.ChainRoute
		if err := db.Find(&list).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "读取链式路由失败")
			return
		}
		writeJSON(w, http.StatusOK, list)
	})

	// --- 创建和更新共用校验。先读完请求体，避免持有数据库事务等待客户端 ---
	save := func(w http.ResponseWriter, r *http.Request) {
		create := r.Method == http.MethodPost
		id := parseID(chi.URLParam(r, "id"))
		if !create && id == 0 {
			writeChainError(w, gorm.ErrRecordNotFound)
			return
		}
		values, err := readEditFields(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		var ch store.ChainRoute
		var syncIDs []uint
		err = st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			var before store.ChainRoute
			if create {
				ch.Enabled = true
			} else {
				if err := tx.First(&before, id).Error; err != nil {
					return err
				}
				// --- ORM 更新会回填模型，原始端点必须独立保存 ---
				ch = before
			}
			if err := applyChainFields(&ch, values); err != nil {
				return err
			}
			if err := validateChainEndpoints(tx, ch); err != nil {
				return err
			}
			if !create && ch == before {
				return nil
			}
			if create {
				var overrides map[string]any
				if !ch.Enabled {
					overrides = map[string]any{"enabled": false}
				}
				if err := createWithOverrides(tx, &ch, overrides); err != nil {
					return err
				}
			} else {
				result := tx.Model(&ch).Select("*").Omit("ID", "CreatedAt").Updates(&ch)
				if err := requireSingleWrite(result); err != nil {
					return err
				}
			}
			var err error
			syncIDs, err = bumpChainVersions(tx, before, ch)
			return err
		})
		if err != nil {
			writeChainError(w, err)
			return
		}
		deps.Hub.PushNodeConfigsAsync(syncIDs)
		if create {
			if r.URL.Query().Get("summary") == "1" {
				writeJSON(w, http.StatusCreated, map[string]uint{"ID": ch.ID})
				return
			}
			writeJSON(w, http.StatusCreated, ch)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
	pr.Post("/api/chains", save)
	pr.Post("/api/chains/batch", createWizardChains(deps))
	pr.Put("/api/chains/{id}", save)

	pr.Delete("/api/chains/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeChainError(w, gorm.ErrRecordNotFound)
			return
		}
		var syncIDs []uint
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			var ch store.ChainRoute
			err := tx.Select("id", "transit_node_id", "landing_node_id").First(&ch, id).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := requireSingleWrite(tx.Delete(&ch)); err != nil {
				return err
			}
			syncIDs, err = bumpChainVersions(tx, ch)
			return err
		})
		if err != nil {
			writeChainError(w, err)
			return
		}
		deps.Hub.PushNodeConfigsAsync(syncIDs)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
}

// --- 端点迁移时，新旧两端都需重新获取配置。相同服务器只递增一次 ---
func bumpChainVersions(tx *gorm.DB, routes ...store.ChainRoute) ([]uint, error) {
	ids := make(map[uint]struct{}, 2*len(routes))
	for _, ch := range routes {
		ids[ch.TransitNodeID] = struct{}{}
		ids[ch.LandingNodeID] = struct{}{}
	}
	return store.BumpNodeVersions(tx, ids)
}

func writeChainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(w, http.StatusNotFound, "链式路由不存在")
	case errors.Is(err, errInvalidChain):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, gorm.ErrDuplicatedKey), strings.Contains(err.Error(), "UNIQUE constraint"):
		writeErr(w, http.StatusBadRequest, "链式路由名称已存在")
	default:
		writeErr(w, http.StatusInternalServerError, "链式路由操作失败，请刷新后重试")
	}
}

// --- 仅允许指定字段，明确区分缺省和显式零值。允许单独停用已损坏的历史记录 ---
func applyChainFields(ch *store.ChainRoute, values map[string]json.RawMessage) error {
	previousType := ch.ChainType
	fields, err := decodeEditValues(values, map[string]any{
		"Name": &ch.Name, "Enabled": &ch.Enabled, "ChainType": &ch.ChainType, "DeliveryMode": &ch.DeliveryMode,
		"TransitNodeID": &ch.TransitNodeID, "TransitInboundID": &ch.TransitInboundID,
		"LandingNodeID": &ch.LandingNodeID, "LandingInboundID": &ch.LandingInboundID,
		"ExitHost": &ch.ExitHost, "ExitPort": &ch.ExitPort, "ExitUsername": &ch.ExitUsername,
		"ExitPassword": &ch.ExitPassword, "HideLandingNode": &ch.HideLandingNode,
	})
	if err != nil {
		return fmt.Errorf("%w：%v", errInvalidChain, err)
	}
	if len(fields) == 0 {
		return fmt.Errorf("%w：请提交需要修改的字段", errInvalidChain)
	}
	if ch.ID != 0 && len(fields) == 1 && fields[0] == "Enabled" && !ch.Enabled {
		return nil
	}
	ch.Name = strings.TrimSpace(ch.Name)
	if ch.Name == "" || ch.TransitNodeID == 0 || ch.TransitInboundID == 0 {
		return fmt.Errorf("%w：请填写名称并选择前置入口", errInvalidChain)
	}
	ch.DeliveryMode = strings.ToLower(strings.TrimSpace(ch.DeliveryMode))
	switch ch.DeliveryMode {
	case "":
		ch.DeliveryMode = "server_xray"
	case "server_xray", "client_dialer":
	default:
		return fmt.Errorf("%w：不支持的下发方式", errInvalidChain)
	}
	ch.ChainType = strings.ToLower(strings.TrimSpace(ch.ChainType))
	switch ch.ChainType {
	case "", "node_to_node":
		ch.ChainType = "node_to_node"
		if ch.LandingNodeID == 0 || ch.LandingInboundID == 0 || ch.TransitInboundID == ch.LandingInboundID {
			return fmt.Errorf("%w：请选择不同于前置入口的落地入站", errInvalidChain)
		}
		if ch.ID == 0 || previousType != ch.ChainType {
			ch.ExitHost, ch.ExitPort, ch.ExitUsername, ch.ExitPassword = "", 0, "", ""
		}
	case "node_to_socks5", "node_to_http":
		ch.ExitHost = chainHost(ch.ExitHost)
		if ch.ExitHost == "" || ch.ExitPort < 1 || ch.ExitPort > 65535 {
			return fmt.Errorf("%w：落地地址或端口无效", errInvalidChain)
		}
		if strings.ContainsFunc(ch.ExitUsername, unicode.IsControl) || strings.ContainsFunc(ch.ExitPassword, unicode.IsControl) {
			return fmt.Errorf("%w：认证字段不能包含控制字符", errInvalidChain)
		}
		if ch.ID == 0 || previousType != ch.ChainType {
			ch.LandingNodeID, ch.LandingInboundID, ch.HideLandingNode = 0, 0, false
		} else if ch.LandingNodeID != 0 || ch.LandingInboundID != 0 || ch.HideLandingNode {
			return fmt.Errorf("%w：外部落地不能关联自建落地入站", errInvalidChain)
		}
	default:
		return fmt.Errorf("%w：不支持的链路类型", errInvalidChain)
	}
	return nil
}

// --- 主机与端口分开存储。只在内存中校验，不解析域名或连接出口 ---
func chainHost(raw string) string {
	host := strings.TrimSpace(raw)
	if strings.ContainsAny(host, "[]:") {
		if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return ""
		}
		return ip.String()
	}
	if strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return ""
	}
	for _, r := range host {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '.' && r != '-' && r != '_' {
			return ""
		}
	}
	return host
}

func validateChainEndpoints(tx *gorm.DB, ch store.ChainRoute) error {
	if !ch.Enabled {
		return nil
	}
	check := func(role string, nodeID, inboundID uint) error {
		var inb store.Inbound
		err := tx.Select("id").Where("id = ? AND node_id = ? AND enabled = ?",
			inboundID, nodeID, true).Take(&inb).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w：%s入站不存在、已停用或不属于所选服务器", errInvalidChain, role)
		}
		return err
	}

	if err := check("前置", ch.TransitNodeID, ch.TransitInboundID); err != nil {
		return err
	}
	if ch.ChainType == "node_to_node" {
		if err := check("落地", ch.LandingNodeID, ch.LandingInboundID); err != nil {
			return err
		}
	}
	// --- 服务端按入口标签选取唯一出口，客户端合成链路不占用服务端出口 ---
	if ch.DeliveryMode == "server_xray" {
		var count int64
		if err := tx.Model(&store.ChainRoute{}).
			Where("enabled = ? AND transit_inbound_id = ? AND id <> ?", true, ch.TransitInboundID, ch.ID).
			Where("LOWER(delivery_mode) <> ?", "client_dialer").Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return fmt.Errorf("%w：该前置入站已有启用的服务端链路，请先停用原链路", errInvalidChain)
		}
	}
	return nil
}
