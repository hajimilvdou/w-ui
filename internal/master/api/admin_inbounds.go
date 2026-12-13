package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/agent/checker"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
	"w-ui/pkg/protocol"
)

func registerAdminInboundRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub

	// ---- Inbounds / Proxy Nodes (节点管理) ----
	pr.Get("/api/inbounds", func(w http.ResponseWriter, r *http.Request) {
		var inbounds []store.Inbound
		if err := st.ReadDB().WithContext(r.Context()).Order("sort_order asc, id asc").Find(&inbounds).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "读取入站列表失败")
			return
		}
		writeJSON(w, http.StatusOK, inbounds)
	})

	pr.Post("/api/inbounds", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			store.Inbound
			Enabled     *bool `json:"Enabled"`
			AllowCDNSNI bool  `json:"allow_cdn_sni"`
		}
		if err := readJSON(r, &payload); err != nil || payload.NodeID == 0 || payload.ListenPort <= 0 || payload.ListenPort > 65535 {
			writeErr(w, http.StatusBadRequest, "invalid inbound payload")
			return
		}
		inb := payload.Inbound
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
		if inb.SettingsJSON == "" {
			inb.SettingsJSON = "{}"
		}
		hub.EnsureInboundAutoTLS(&inb, false)
		var overrides map[string]any
		if !wantEnabled {
			overrides = map[string]any{"enabled": false}
		}
		var syncIDs []uint
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := createWithOverrides(tx, &inb, overrides); err != nil {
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
		inb.Enabled = wantEnabled
		pushAffectedNodeConfigs(h, syncIDs)
		auditAdmin(r, st, "inbound.create", inb.Name, fmt.Sprintf("创建节点 id=%d proto=%s port=%d node_id=%d", inb.ID, inb.Protocol, inb.ListenPort, inb.NodeID))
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
			if err := tx.Select("id, node_id, updated_at").First(&current, id).Error; err != nil {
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
			if (sniChanged || settingsUpdated || tlsUpdated || protoUpdated) && hub.EnsureInboundAutoTLS(&reloaded, sniChanged) {
				if err := requireSingleWrite(tx.Model(&reloaded).Update("settings_json", reloaded.SettingsJSON)); err != nil {
					return err
				}
			}
			var bumpErr error
			syncIDs, bumpErr = bumpInboundVersions(tx, current.NodeID, reloaded.NodeID)
			return bumpErr
		})
		if err != nil {
			writeInboundError(w, err)
			return
		}
		pushAffectedNodeConfigs(h, syncIDs)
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
			syncIDs, bumpErr = bumpAffectedNodeVersions(tx, affected)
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

		pushAffectedNodeConfigs(h, syncIDs)
		auditAdmin(r, st, "inbound.delete", entry.Name,
			fmt.Sprintf("删除入站 id=%d proto=%s port=%d", entry.ID, entry.Protocol, entry.ListenPort))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// ---- Chained Proxy Routes (链式代理 / 转发管理) ----
	pr.Get("/api/chains", func(w http.ResponseWriter, r *http.Request) {
		var list []store.ChainRoute
		_ = st.ReadDB().WithContext(r.Context()).Order("id asc").Find(&list).Error
		writeJSON(w, http.StatusOK, list)
	})
	pr.Post("/api/chains", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			store.ChainRoute
			Enabled *bool `json:"Enabled"`
		}
		if err := readJSON(r, &payload); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid chain payload")
			return
		}
		ch := payload.ChainRoute
		wantEnabled := true
		if payload.Enabled != nil {
			wantEnabled = *payload.Enabled
		}
		ch.Enabled = wantEnabled
		ch.Name = strings.TrimSpace(ch.Name)
		if ch.ChainType == "" {
			ch.ChainType = "node_to_node"
		}
		if ch.DeliveryMode == "" {
			ch.DeliveryMode = "server_xray"
		}
		if ch.Name == "" || ch.TransitNodeID == 0 || ch.TransitInboundID == 0 {
			writeErr(w, http.StatusBadRequest, "请填写链式节点名称并选择前置入口节点")
			return
		}
		switch ch.ChainType {
		case "node_to_node":
			if ch.LandingNodeID == 0 || ch.LandingInboundID == 0 {
				writeErr(w, http.StatusBadRequest, "请选择后置落地节点")
				return
			}
			if ch.TransitInboundID == ch.LandingInboundID {
				writeErr(w, http.StatusBadRequest, "前置入口节点与后置落地节点不能是同一个入站")
				return
			}
		case "node_to_socks5", "node_to_http":
			ch.ExitHost = strings.TrimSpace(ch.ExitHost)
			if ch.ExitHost == "" || ch.ExitPort <= 0 || ch.ExitPort > 65535 {
				writeErr(w, http.StatusBadRequest, "请填写有效的落地 SOCKS5 / HTTP 代理地址与端口")
				return
			}
		default:
			writeErr(w, http.StatusBadRequest, "unsupported chain_type: "+ch.ChainType)
			return
		}
		var syncIDs []uint
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := validateChainEndpoints(tx, ch); err != nil {
				return err
			}
			var overrides map[string]any
			if !wantEnabled {
				overrides = map[string]any{"enabled": false}
			}
			if err := createWithOverrides(tx, &ch, overrides); err != nil {
				return err
			}
			ch.Enabled = wantEnabled
			var bumpErr error
			syncIDs, bumpErr = bumpAffectedNodeVersions(tx, map[uint]struct{}{
				ch.TransitNodeID: {},
				ch.LandingNodeID: {},
			})
			return bumpErr
		})
		if err != nil {
			if errors.Is(err, errInvalidChain) || strings.Contains(err.Error(), "UNIQUE constraint") {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		pushAffectedNodeConfigs(h, syncIDs)
		writeJSON(w, http.StatusCreated, ch)
	})
	pr.Put("/api/chains/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var patch map[string]any
		if err := readJSON(r, &patch); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		stripProtectedKeys(patch, "id", "created_at", "updated_at")
		var syncIDs []uint
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			var before, after store.ChainRoute
			if err := tx.First(&before, id).Error; err != nil {
				return err
			}
			if len(patch) > 0 {
				if err := tx.Model(&before).Updates(patch).Error; err != nil {
					return err
				}
			}
			if err := tx.First(&after, id).Error; err != nil {
				return err
			}
			if err := validateChainEndpoints(tx, after); err != nil {
				return err
			}
			var bumpErr error
			syncIDs, bumpErr = bumpAffectedNodeVersions(tx, map[uint]struct{}{
				before.TransitNodeID: {}, before.LandingNodeID: {},
				after.TransitNodeID: {}, after.LandingNodeID: {},
			})
			return bumpErr
		})
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				writeErr(w, http.StatusNotFound, "chain route not found")
				return
			}
			if errors.Is(err, errInvalidChain) || strings.Contains(err.Error(), "UNIQUE constraint") {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		pushAffectedNodeConfigs(h, syncIDs)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	pr.Delete("/api/chains/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeErr(w, http.StatusNotFound, "链式路由不存在")
			return
		}
		var syncIDs []uint
		err := st.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var ch store.ChainRoute
			if err := tx.Select("id", "transit_node_id", "landing_node_id").First(&ch, id).Error; err != nil {
				return err
			}
			if err := tx.Delete(&store.ChainRoute{}, id).Error; err != nil {
				return err
			}
			var bumpErr error
			syncIDs, bumpErr = bumpAffectedNodeVersions(tx, map[uint]struct{}{
				ch.TransitNodeID: {},
				ch.LandingNodeID: {},
			})
			return bumpErr
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "删除链式路由失败")
			return
		}
		pushAffectedNodeConfigs(h, syncIDs)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// ---- External Subs & Manual URI Import ----
	pr.Get("/api/external-subs", func(w http.ResponseWriter, r *http.Request) {
		var list []store.ExternalSub
		_ = st.ReadDB().WithContext(r.Context()).Order("id asc").Find(&list).Error
		writeJSON(w, http.StatusOK, list)
	})
	pr.Post("/api/external-subs/parse-preview", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Raw  string   `json:"raw"`
			Tags []string `json:"tags"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		filterRe := st.GetSetting(r.Context(), store.SettingExternalNodeFilter, "剩余|流量|到期|订阅|时间|重置")
		parsed := sub.ParseURILines(req.Raw, req.Tags, filterRe)
		writeJSON(w, http.StatusOK, map[string]any{"count": len(parsed), "nodes": parsed})
	})
	pr.Post("/api/external-subs", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name       string   `json:"name"`
			SourceType string   `json:"source_type"`
			URLOrURI   string   `json:"url_or_uri"`
			UserAgent  string   `json:"user_agent"`
			Tags       []string `json:"tags"`
		}
		if err := readJSON(r, &req); err != nil || req.Name == "" || req.URLOrURI == "" {
			writeErr(w, http.StatusBadRequest, "invalid external sub payload")
			return
		}
		if req.UserAgent == "" {
			req.UserAgent = "v2rayN"
		}
		rawContent := req.URLOrURI
		if req.SourceType == "sub_url" {
			fetched, err := fetchRemoteSubscription(r.Context(), req.URLOrURI, req.UserAgent)
			if err != nil {
				writeErr(w, http.StatusBadGateway, "拉取外部订阅失败: "+err.Error())
				return
			}
			rawContent = fetched
		}
		filterRe := st.GetSetting(r.Context(), store.SettingExternalNodeFilter, "剩余|流量|到期|订阅|时间|重置")
		parsed := sub.ParseURILines(rawContent, req.Tags, filterRe)
		tagsB, _ := json.Marshal(req.Tags)
		now := time.Now().UTC()
		es := store.ExternalSub{
			Name:            req.Name,
			SourceType:      req.SourceType,
			URLOrURI:        req.URLOrURI,
			UserAgent:       req.UserAgent,
			TagsJSON:        string(tagsB),
			ParsedNodesJSON: sub.MarshalParsedNodes(parsed),
			LastSyncAt:      &now,
			Enabled:         true,
		}
		if err := st.DB().WithContext(r.Context()).Create(&es).Error; err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"external_sub": es, "parsed_count": len(parsed)})
	})
	pr.Post("/api/external-subs/{id}/sync", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var es store.ExternalSub
		if err := st.DB().WithContext(r.Context()).First(&es, id).Error; err != nil {
			writeErr(w, http.StatusNotFound, "external sub not found")
			return
		}
		raw := es.URLOrURI
		if es.SourceType == "sub_url" {
			fetched, err := fetchRemoteSubscription(r.Context(), es.URLOrURI, es.UserAgent)
			if err != nil {
				writeErr(w, http.StatusBadGateway, err.Error())
				return
			}
			raw = fetched
		}
		var tags []string
		_ = json.Unmarshal([]byte(es.TagsJSON), &tags)
		filterRe := st.GetSetting(r.Context(), store.SettingExternalNodeFilter, "剩余|流量|到期|订阅|时间|重置")
		parsed := sub.ParseURILines(raw, tags, filterRe)
		now := time.Now().UTC()
		_ = st.DB().WithContext(r.Context()).Model(&es).Updates(map[string]any{
			"parsed_nodes_json": sub.MarshalParsedNodes(parsed),
			"last_sync_at":      &now,
		}).Error
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "parsed_count": len(parsed)})
	})
	pr.Delete("/api/external-subs/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = st.DB().WithContext(r.Context()).Delete(&store.ExternalSub{}, parseID(chi.URLParam(r, "id"))).Error
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
}

var errInvalidChain = errors.New("链式路由配置无效")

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
	switch strings.ToLower(strings.TrimSpace(ch.ChainType)) {
	case "", "node_to_node":
		if ch.TransitInboundID == ch.LandingInboundID {
			return fmt.Errorf("%w：前置和落地入站必须不同", errInvalidChain)
		}
		return check("落地", ch.LandingNodeID, ch.LandingInboundID)
	case "node_to_socks5", "node_to_http":
		if strings.TrimSpace(ch.ExitHost) == "" || ch.ExitPort < 1 || ch.ExitPort > 65535 {
			return fmt.Errorf("%w：落地地址或端口无效", errInvalidChain)
		}
		return nil
	default:
		return fmt.Errorf("%w：不支持的链路类型", errInvalidChain)
	}
}
