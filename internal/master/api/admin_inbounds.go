package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/agent/checker"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 与内核保持一致，显式 SNI 优先，否则核对高级设置中的实际回落目标 ---
func realityTarget(in store.Inbound) string {
	var settings struct {
		Stream struct {
			Security string
			Reality  struct{ Target, Dest string } `json:"realitySettings"`
		} `json:"streamSettings"`
	}
	_ = json.Unmarshal([]byte(in.SettingsJSON), &settings)
	mode := settings.Stream.Security
	if mode == "" {
		mode = in.TLSMode
	}
	if !strings.EqualFold(strings.TrimSpace(mode), "reality") {
		return ""
	}
	for _, host := range []string{in.SNIOrDomain, settings.Stream.Reality.Target, settings.Stream.Reality.Dest} {
		if h := strings.TrimSpace(host); h != "" {
			return h
		}
	}
	return ""
}

func checkInboundTarget(w http.ResponseWriter, r *http.Request, in store.Inbound) bool {
	host := realityTarget(in)
	if host == "" {
		return true
	}
	risk := checker.CheckDomainCDNRisk(r.Context(), host)
	if risk.IsCloudflare {
		writeErr(w, http.StatusBadRequest, risk.Reason+"，请更换目标域名")
		return false
	}
	return true
}

// --- 向导只需确认入站身份与状态，不读取或回传协议配置 ---
type wizardInboundSummary struct {
	ID, NodeID                    uint
	Tag, Name, Protocol, TagsJSON string
	ListenPort                    int
	Enabled                       bool
}

// --- 狂暴加速页面仅按服务器读取必要字段，避免传输完整证书和私钥 ---
type brutalInboundSummary struct {
	ID         uint                       `json:"ID"`
	NodeID     uint                       `json:"NodeID"`
	Tag        string                     `json:"Tag"`
	Name       string                     `json:"Name"`
	Protocol   string                     `json:"Protocol"`
	ListenPort int                        `json:"ListenPort"`
	Enabled    bool                       `json:"Enabled"`
	TCPBrutal  protocol.InboundBrutalSpec `json:"tcpBrutal"`
}

type adminInboundRow struct {
	store.Inbound
	EditVersion string `json:",omitempty"`
}

// --- 业务账号可以新建自动签发的入口。已有配置只允许局部修改，避免整段覆盖证书或把密钥迁到另一台机器 ---
func (c *AuthClaims) canCreateInbound(inb store.Inbound) bool {
	settings, err := protocol.DecodeInboundSettings([]byte(inb.SettingsJSON))
	if err != nil {
		return false
	}
	if !c.allows("servers", true) {
		for key := range settings {
			if strings.EqualFold(key, "tcpBrutal") {
				return false
			}
		}
	}
	source := settings["tlsCertSource"]
	if source != nil && source != "" && source != "self_signed" {
		return false
	}
	cert, err := protocol.ResolveInboundCertificate(inb.Protocol, settings)
	return err == nil && !cert.Nested && cert.CertFile == "" && cert.SHA256 == ""
}

func (c *AuthClaims) canEditInbound(edit inboundEdit) bool {
	if edit.has("SettingsJSON") || edit.has("NodeID") || edit.has("TLSMode") || edit.has("Protocol") {
		return false
	}
	for key := range edit.settingsPatch {
		if allowedSettingsPatchKeys[key] != businessField || key == "tcpBrutal" && !c.allows("servers", true) {
			return false
		}
	}
	return true
}

// --- 业务管理员仅需可编辑字段和证书来源，列表与创建回执使用同一视图 ---
func inboundForAdmin(r *http.Request, inb store.Inbound) (store.Inbound, error) {
	claims := currentAdminClaims(r)
	if claims == nil || claims.OperatorRevision == 0 {
		return inb, nil
	}
	if viewOnly(r, "nodes") {
		inb.SettingsJSON = "{}"
		return inb, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(inb.SettingsJSON), &fields); err != nil {
		return inb, err
	}
	for key := range fields {
		if allowedSettingsPatchKeys[key] != businessField && key != "tlsCertSource" {
			delete(fields, key)
		}
	}
	raw, err := json.Marshal(fields)
	inb.SettingsJSON = string(raw)
	return inb, err
}

func registerAdminInboundRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub

	// ---- Inbounds / Proxy Nodes (节点管理) ----
	pr.Get("/api/inbounds", func(w http.ResponseWriter, r *http.Request) {
		db := st.ReadDB().WithContext(r.Context()).Model(&store.Inbound{}).Order("sort_order asc, id asc")
		if r.URL.Query().Get("summary") == "1" {
			nodeID, err := strconv.ParseUint(r.URL.Query().Get("node_id"), 10, 63)
			if err != nil || nodeID == 0 {
				writeErr(w, http.StatusBadRequest, "请选择有效的服务器")
				return
			}
			var rows []wizardInboundSummary
			if err := db.Where("node_id = ?", nodeID).Find(&rows).Error; err != nil {
				writeErr(w, http.StatusInternalServerError, "读取入站列表失败")
				return
			}
			writeJSON(w, http.StatusOK, rows)
			return
		}
		if r.URL.Query().Get("view") == "brutal" {
			nodeID, err := strconv.ParseUint(r.URL.Query().Get("node_id"), 10, 63)
			if err != nil || nodeID == 0 {
				writeErr(w, http.StatusBadRequest, "请选择有效的服务器")
				return
			}
			var list []store.Inbound
			if err := db.Select("id, node_id, tag, name, protocol, listen_port, enabled, settings_json").
				Where("node_id = ?", nodeID).Find(&list).Error; err != nil {
				writeErr(w, http.StatusInternalServerError, "读取入站列表失败")
				return
			}
			rows := make([]brutalInboundSummary, len(list))
			for i, inb := range list {
				rows[i] = brutalInboundSummary{
					ID: inb.ID, NodeID: inb.NodeID, Tag: inb.Tag, Name: inb.Name,
					Protocol: inb.Protocol, ListenPort: inb.ListenPort, Enabled: inb.Enabled,
					TCPBrutal: protocol.ParseInboundBrutalSpec(json.RawMessage(inb.SettingsJSON)),
				}
			}
			writeJSON(w, http.StatusOK, rows)
			return
		}
		var list []store.Inbound
		if err := db.Find(&list).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "读取入站列表失败")
			return
		}
		rows := make([]adminInboundRow, len(list))
		for i, inb := range list {
			view, err := inboundForAdmin(r, inb)
			if err != nil {
				writeErr(w, 500, "读取节点配置失败")
				return
			}
			rows[i] = adminInboundRow{
				Inbound:     view,
				EditVersion: inboundEditVersion(&inb),
			}
		}
		writeJSON(w, http.StatusOK, rows)
	})

	pr.Post("/api/inbounds", func(w http.ResponseWriter, r *http.Request) {
		create, err := readInboundCreate(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		inb := create.row
		if claims := currentAdminClaims(r); claims != nil && claims.OperatorRevision != 0 && !claims.canCreateInbound(inb) {
			writeErr(w, 403, "请检查证书或加速设置的管理权限")
			return
		}
		inb.ID = 0
		inb.CreatedAt, inb.UpdatedAt = time.Time{}, time.Time{}
		protoLow := strings.ToLower(strings.TrimSpace(inb.Protocol))
		switch protoLow {
		case "vless-reality", "vless_reality", "vless-vision":
			inb.Protocol = "vless"
			if strings.TrimSpace(inb.TLSMode) == "" {
				inb.TLSMode = "reality"
			}
		default:
			if protoLow != "" {
				inb.Protocol = protoLow
			}
		}
		wantEnabled := inb.Enabled
		if !create.allowCDN && !checkInboundTarget(w, r, inb) {
			return
		}
		if inb.Tag == "" {
			inb.Tag = fmt.Sprintf("%s-%d-%d", strings.ToLower(inb.Protocol), inb.ListenPort, time.Now().Unix()%10000)
		}
		if inb.Name == "" {
			inb.Name = inb.Tag
		}
		if strings.EqualFold(inb.TLSMode, "self_signed") || strings.EqualFold(inb.TLSMode, "self-signed") {
			inb.TLSMode = "tls"
		}
		if strings.EqualFold(inb.Protocol, "anytls") || strings.EqualFold(inb.Protocol, "hysteria2") {
			inb.TLSMode = "tls"
		}
		if strings.EqualFold(inb.Protocol, "socks5") || strings.EqualFold(inb.Protocol, "http") || strings.HasPrefix(strings.ToLower(inb.Protocol), "ss") {
			inb.TLSMode = "none"
		}
		if inb.EntryIPMode == "" {
			inb.EntryIPMode = string(protocol.IPModeDualPreferV4)
		}
		if inb.ExitIPMode == "" {
			inb.ExitIPMode = string(protocol.IPModeDualPreferV4)
		}
		if inb.TagsJSON == "" {
			inb.TagsJSON = "[]"
		}
		if _, err := hub.EnsureInboundAutoTLS(&inb, false); err != nil {
			writeInboundError(w, err)
			return
		}
		var overrides map[string]any
		if !wantEnabled {
			overrides = map[string]any{"enabled": false}
		}
		var syncIDs []uint
		err = st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := createWithOverrides(tx, &inb, overrides); err != nil {
				return err
			}
			inb.Enabled = wantEnabled
			if err := validateInboundPorts(tx, &inb); err != nil {
				return err
			}
			var err error
			syncIDs, err = bumpInboundVersions(tx, 0, inb.NodeID)
			return err
		})
		if err != nil {
			writeInboundError(w, err)
			return
		}
		h.PushNodeConfigsAsync(syncIDs)
		auditAdmin(r, st, "inbound.create", inb.Name, fmt.Sprintf("创建节点 id=%d proto=%s port=%d node_id=%d", inb.ID, inb.Protocol, inb.ListenPort, inb.NodeID))
		if r.URL.Query().Get("summary") == "1" {
			writeJSON(w, http.StatusCreated, wizardInboundSummary{
				ID: inb.ID, NodeID: inb.NodeID, Tag: inb.Tag, Name: inb.Name,
				Protocol: inb.Protocol, TagsJSON: inb.TagsJSON, ListenPort: inb.ListenPort, Enabled: inb.Enabled,
			})
			return
		}
		view, err := inboundForAdmin(r, inb)
		if err != nil {
			writeErr(w, 500, "节点已创建，读取配置失败")
			return
		}
		writeJSON(w, http.StatusCreated, view)
	})

	pr.Put("/api/inbounds/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeErr(w, http.StatusNotFound, "入站不存在")
			return
		}
		var existing store.Inbound
		if err := st.ReadDB().WithContext(r.Context()).Select("id, node_id, updated_at, enabled, tls_mode, sni_or_domain, settings_json").
			First(&existing, id).Error; err != nil {
			writeInboundError(w, err)
			return
		}
		edit, err := readInboundEdit(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if claims := currentAdminClaims(r); claims != nil && claims.OperatorRevision != 0 && !claims.canEditInbound(edit) {
			writeErr(w, 403, "没有修改此节点配置的权限")
			return
		}
		ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
		if len(edit.fields) == 0 && len(edit.settingsPatch) == 0 && ifMatch == "" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}

		// --- 局部补丁只允许证书、限速等字段，不能修改回落目标。合并留在写事务内 ---
		sniChanged := edit.has("SNIOrDomain") && strings.TrimSpace(edit.row.SNIOrDomain) != strings.TrimSpace(existing.SNIOrDomain)
		enabling := edit.has("Enabled") && edit.row.Enabled && !existing.Enabled
		if !edit.allowCDN && (sniChanged || edit.has("TLSMode") || edit.has("SettingsJSON") || enabling) {
			candidate := existing
			if edit.has("TLSMode") {
				candidate.TLSMode = edit.row.TLSMode
			}
			if edit.has("SNIOrDomain") {
				candidate.SNIOrDomain = edit.row.SNIOrDomain
			}
			if edit.has("SettingsJSON") {
				candidate.SettingsJSON = edit.row.SettingsJSON
			}
			if !checkInboundTarget(w, r, candidate) {
				return
			}
		}

		var reloaded store.Inbound
		var syncIDs []uint
		err = st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			// --- 事务外的检查可能耗时，提交前重新核对归属、修改时间与客户端编辑版本 ---
			var current store.Inbound
			if err := tx.First(&current, id).Error; err != nil {
				return err
			}
			if current.NodeID != existing.NodeID || !current.UpdatedAt.Equal(existing.UpdatedAt) {
				return errInboundChanged
			}
			if ifMatch != "" && ifMatch != "*" && ifMatch != fmt.Sprintf("%q", inboundEditVersion(&current)) {
				return errInboundChanged
			}
			updateFields := edit.fields
			if len(edit.settingsPatch) > 0 {
				merged, patchErr := applyInboundSettingsPatch(current.SettingsJSON, edit.settingsPatch)
				if patchErr != nil {
					return patchErr
				}
				edit.row.SettingsJSON = merged
				updateFields = append(append([]string(nil), updateFields...), "SettingsJSON")
			}
			if len(updateFields) == 0 {
				return nil
			}
			changedFields := diffInboundFields(&current, &edit.row, updateFields)
			checkTLS := sniChanged || edit.has("SettingsJSON") || len(edit.settingsPatch) > 0 ||
				edit.has("TLSMode") || edit.has("Protocol") || (edit.has("Enabled") && edit.row.Enabled)
			if len(changedFields) == 0 {
				// --- 字段归一化后完全一致时，仅在需要补全证书或存在配置冲突时才写入/报错 ---
				if err := validateInboundPorts(tx, &current); err != nil {
					return err
				}
				if !checkTLS {
					return nil
				}
				candidate := current
				certChanged, err := hub.EnsureInboundAutoTLS(&candidate, false)
				if err != nil {
					return err
				}
				if !certChanged {
					return nil
				}
				if err := requireSingleWrite(tx.Model(&candidate).Update("settings_json", candidate.SettingsJSON)); err != nil {
					return err
				}
				var bumpErr error
				syncIDs, bumpErr = bumpInboundVersions(tx, current.NodeID, current.NodeID, id)
				return bumpErr
			}
			// --- 保留更新前的快照，用于核对节点迁移和链式路由变更 ---
			result := tx.Model(&store.Inbound{}).Where("id = ?", id).Select(changedFields).Updates(&edit.row)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return errInboundChanged
			}
			if err := tx.First(&reloaded, id).Error; err != nil {
				return err
			}
			if err := validateInboundPorts(tx, &reloaded); err != nil {
				return err
			}
			if current.NodeID != reloaded.NodeID {
				var links int64
				if err := tx.Model(&store.ChainRoute{}).Where(inboundChainFilter, id, id).Count(&links).Error; err != nil {
					return err
				}
				if links > 0 {
					return errInboundLinked
				}
			}
			if checkTLS {
				changed, err := hub.EnsureInboundAutoTLS(&reloaded, sniChanged)
				if err != nil {
					return err
				}
				if changed {
					if err := requireSingleWrite(tx.Model(&reloaded).Update("settings_json", reloaded.SettingsJSON)); err != nil {
						return err
					}
				}
			}
			// --- 只改显示名称或排序时，避免无关中转节点重载 ---
			var landingIDs []uint
			if current.Enabled != reloaded.Enabled || current.Protocol != reloaded.Protocol ||
				current.ListenPort != reloaded.ListenPort || current.TLSMode != reloaded.TLSMode ||
				current.SNIOrDomain != reloaded.SNIOrDomain || current.SettingsJSON != reloaded.SettingsJSON {
				landingIDs = []uint{id}
			}
			var bumpErr error
			syncIDs, bumpErr = bumpInboundVersions(tx, current.NodeID, reloaded.NodeID, landingIDs...)
			return bumpErr
		})
		if err != nil {
			writeInboundError(w, err)
			return
		}
		h.PushNodeConfigsAsync(syncIDs)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	pr.Delete("/api/inbounds/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeErr(w, http.StatusNotFound, "入站不存在")
			return
		}

		var entry store.Inbound
		var syncIDs []uint
		err := st.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Select("id", "node_id", "name", "protocol", "listen_port").First(&entry, id).Error; err != nil {
				return err
			}
			var chains []store.ChainRoute
			if err := tx.Select("transit_node_id", "landing_node_id").Where(inboundChainFilter, id, id).Find(&chains).Error; err != nil {
				return err
			}
			deleted := tx.Where(inboundChainFilter, id, id).Delete(&store.ChainRoute{})
			if deleted.Error != nil {
				return deleted.Error
			}
			if deleted.RowsAffected != int64(len(chains)) {
				return errors.New("关联路由删除不完整")
			}
			if err := requireSingleWrite(tx.Delete(&store.Inbound{}, id)); err != nil {
				return err
			}
			affected := map[uint]struct{}{entry.NodeID: {}}
			for _, ch := range chains {
				affected[ch.TransitNodeID] = struct{}{}
				affected[ch.LandingNodeID] = struct{}{}
			}
			var bumpErr error
			syncIDs, bumpErr = store.BumpNodeVersions(tx, affected)
			return bumpErr
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "删除入站失败")
			return
		}

		h.PushNodeConfigsAsync(syncIDs)
		auditAdmin(r, st, "inbound.delete", entry.Name,
			fmt.Sprintf("删除入站 id=%d proto=%s port=%d", entry.ID, entry.Protocol, entry.ListenPort))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	registerAdminChainRoutes(pr, deps)
	registerExternalSubRoutes(pr, st, fetchRemoteSubscription)
}
