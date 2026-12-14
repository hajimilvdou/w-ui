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

// --- 向导只需确认入站身份与状态，不读取或回传协议配置 ---
type wizardInboundSummary struct {
	ID, NodeID                    uint
	Tag, Name, Protocol, TagsJSON string
	ListenPort                    int
	Enabled                       bool
}

func registerAdminInboundRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub

	// ---- Inbounds / Proxy Nodes (节点管理) ----
	pr.Get("/api/inbounds", func(w http.ResponseWriter, r *http.Request) {
		db := st.ReadDB().WithContext(r.Context()).Model(&store.Inbound{}).Order("sort_order asc, id asc")
		var rows any = &[]store.Inbound{}
		if r.URL.Query().Get("summary") == "1" {
			nodeID, err := strconv.ParseUint(r.URL.Query().Get("node_id"), 10, 63)
			if err != nil || nodeID == 0 {
				writeErr(w, http.StatusBadRequest, "请选择有效的服务器")
				return
			}
			db = db.Where("node_id = ?", nodeID)
			rows = &[]wizardInboundSummary{}
		}
		if err := db.Find(rows).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "读取入站列表失败")
			return
		}
		writeJSON(w, http.StatusOK, rows)
	})

	pr.Post("/api/inbounds", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			store.Inbound
			HopCamel      json.RawMessage `json:"PortHopRange"`
			HopSnake      json.RawMessage `json:"port_hop_range"`
			SettingsCamel json.RawMessage `json:"SettingsJSON"`
			SettingsSnake json.RawMessage `json:"settings_json"`
			EntryCamel    json.RawMessage `json:"EntryIPMode"`
			EntrySnake    json.RawMessage `json:"entry_ip_mode"`
			Enabled       *bool           `json:"Enabled"`
			AllowCDNSNI   bool            `json:"allow_cdn_sni"`
		}
		if err := readJSON(r, &payload); err != nil || payload.NodeID == 0 || payload.ListenPort <= 0 || payload.ListenPort > 65535 {
			writeErr(w, http.StatusBadRequest, "invalid inbound payload")
			return
		}
		inb := payload.Inbound
		hop, hopErr := createInboundString(payload.HopCamel, payload.HopSnake, "", protocol.ErrPortHopRange)
		if hopErr != nil {
			writeInboundError(w, hopErr)
			return
		}
		inb.PortHopRange, hopErr = normalizePortHopRange(hop)
		if hopErr != nil {
			writeInboundError(w, hopErr)
			return
		}
		settings, settingsErr := createInboundString(payload.SettingsCamel, payload.SettingsSnake, "{}", protocol.ErrInboundSettings)
		if settingsErr == nil {
			settingsErr = validateSettingsText(settings)
		}
		if settingsErr != nil {
			writeInboundError(w, settingsErr)
			return
		}
		inb.SettingsJSON = settings
		entry, entryErr := createInboundString(payload.EntryCamel, payload.EntrySnake, "", protocol.ErrEntryListen)
		if entryErr != nil {
			writeInboundError(w, entryErr)
			return
		}
		inb.EntryIPMode = entry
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
		wantEnabled := true
		if payload.Enabled != nil {
			wantEnabled = *payload.Enabled
		}
		inb.Enabled = wantEnabled
		if strings.EqualFold(inb.TLSMode, "reality") && strings.TrimSpace(inb.SNIOrDomain) != "" && !payload.AllowCDNSNI {
			if risk := checker.CheckDomainCDNRisk(r.Context(), inb.SNIOrDomain); risk.IsCloudflare {
				ipNote := ""
				if risk.ResolvedIP != "" {
					ipNote = " (" + risk.ResolvedIP + ")"
				}
				writeErr(w, http.StatusBadRequest, fmt.Sprintf(
					"安全拦截：SNI「%s」受 Cloudflare CDN 保护%s，存在被伪造 Host 头偷跑 VPS 流量的高危风险！请更换为非 CF 域名（如 aws.amazon.com / learn.microsoft.com），或勾选忽略风险后强制保存。",
					inb.SNIOrDomain, ipNote,
				))
				return
			}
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
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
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
		writeJSON(w, http.StatusCreated, inb)
	})

	pr.Put("/api/inbounds/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeErr(w, http.StatusNotFound, "入站不存在")
			return
		}
		var existing store.Inbound
		if err := st.ReadDB().WithContext(r.Context()).Select("id, node_id, updated_at, tls_mode, sni_or_domain").
			First(&existing, id).Error; err != nil {
			writeInboundError(w, err)
			return
		}
		var patch map[string]any
		if err := readJSON(r, &patch); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		allowCDN, _ := patch["allow_cdn_sni"].(bool)
		stripProtectedKeys(patch, "allow_cdn_sni", "id", "created_at", "updated_at")
		if len(patch) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		if err := validateInboundPatch(patch); err != nil {
			writeInboundError(w, err)
			return
		}

		nextTLS := existing.TLSMode
		if v, ok := patch["tls_mode"].(string); ok && v != "" {
			nextTLS = v
		}
		sniChanged := false
		if sniVal, ok := patch["sni_or_domain"].(string); ok && strings.TrimSpace(sniVal) != "" {
			if strings.TrimSpace(sniVal) != strings.TrimSpace(existing.SNIOrDomain) {
				sniChanged = true
			}
			if strings.EqualFold(nextTLS, "reality") && !allowCDN {
				if risk := checker.CheckDomainCDNRisk(r.Context(), sniVal); risk.IsCloudflare {
					ipNote := ""
					if risk.ResolvedIP != "" {
						ipNote = " (" + risk.ResolvedIP + ")"
					}
					writeErr(w, http.StatusBadRequest, fmt.Sprintf(
						"安全拦截：SNI「%s」受 Cloudflare CDN 保护%s，存在被伪造 Host 头偷跑流量风险！请更换非 CF 安全域名。",
						sniVal, ipNote,
					))
					return
				}
			}
		}

		var reloaded store.Inbound
		var syncIDs []uint
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			// --- 事务外的检查可能耗时，提交前重新核对归属和最后修改时间 ---
			var current store.Inbound
			if err := tx.Select("id, node_id, updated_at, enabled, protocol, listen_port, tls_mode, sni_or_domain, settings_json").First(&current, id).Error; err != nil {
				return err
			}
			if current.NodeID != existing.NodeID || !current.UpdatedAt.Equal(existing.UpdatedAt) {
				return errInboundChanged
			}
			result := tx.Model(&store.Inbound{}).Where("id = ?", id).Updates(patch)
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
			_, settingsUpdated := patch["settings_json"]
			_, tlsUpdated := patch["tls_mode"]
			_, protoUpdated := patch["protocol"]
			_, enabledUpdated := patch["enabled"]
			_, enabledCamel := patch["Enabled"]
			if sniChanged || settingsUpdated || tlsUpdated || protoUpdated || ((enabledUpdated || enabledCamel) && reloaded.Enabled) {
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
