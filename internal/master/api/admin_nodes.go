package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func registerAdminNodeRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub

	// ---- Servers / Nodes (服务管理) ----
	pr.Get("/api/nodes", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now().UTC()
		rdb := st.ReadDB().WithContext(r.Context())
		var nodes []store.Node
		var cycleTraffic map[uint]hub.NodeCycleTraffic

		type inbCountRow struct {
			NodeID uint  `gorm:"column:node_id"`
			Cnt    int64 `gorm:"column:cnt"`
		}
		var inbCountRows []inbCountRow
		err := rdb.Transaction(func(tx *gorm.DB) error {
			if err := tx.Omit("Secret", "SecretHash", "InstallTokenHash").Order("sort_order asc, id asc").Find(&nodes).Error; err != nil {
				return err
			}
			if err := tx.Model(&store.Inbound{}).Select("node_id, COUNT(*) AS cnt").Group("node_id").Scan(&inbCountRows).Error; err != nil {
				return err
			}
			var err error
			cycleTraffic, err = hub.QueryNodesCycleTraffic(tx, nodes, now)
			return err
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取服务器列表和周期用量失败")
			return
		}
		inbCounts := make(map[uint]int64, len(inbCountRows))
		for _, row := range inbCountRows {
			inbCounts[row.NodeID] = row.Cnt
		}

		liveMap := h.LiveNodeSnapshot(false)
		fxRates := hub.LoadFXRates(r.Context(), st)
		out := make([]map[string]any, 0, len(nodes))
		for _, n := range nodes {
			inbCnt := inbCounts[n.ID]
			lv := liveMap[n.ID]
			online := lv != nil && lv.Online
			var upBps, downBps int64
			var agentVer, lastCfgErr string
			osInfo, cpuModel, arch, kernel, virt := n.OSInfo, n.CPUModel, n.Arch, n.KernelVersion, n.Virtualization
			if lv != nil {
				upBps = lv.LastTelemetry.NetUpBps
				downBps = lv.LastTelemetry.NetDownBps
				agentVer = lv.LastTelemetry.AgentVersion
				lastCfgErr = lv.LastConfigError
				if lv.LastTelemetry.OS != "" {
					osInfo = lv.LastTelemetry.OS
				}
				if lv.LastTelemetry.CPUModel != "" {
					cpuModel = lv.LastTelemetry.CPUModel
				}
				if lv.LastTelemetry.Arch != "" {
					arch = lv.LastTelemetry.Arch
				}
				if lv.LastTelemetry.Kernel != "" {
					kernel = lv.LastTelemetry.Kernel
				}
				if lv.LastTelemetry.Virtualization != "" {
					virt = lv.LastTelemetry.Virtualization
				}
			}
			ct := cycleTraffic[n.ID]
			val := hub.ComputeNodeAssetValuation(n, fxRates, now)
			out = append(out, map[string]any{
				"id":                    n.ID,
				"name":                  n.Name,
				"group_name":            n.GroupName,
				"region_code":           n.RegionCode,
				"sort_order":            n.SortOrder,
				"public_host":           n.PublicHost,
				"public_ipv4":           n.PublicIPv4,
				"public_ipv6":           n.PublicIPv6,
				"has_ipv4":              n.HasIPv4,
				"has_ipv6":              n.HasIPv6,
				"nic_interface":         n.NICInterface,
				"traffic_multiplier":    n.TrafficMultiplier,
				"monthly_quota_bytes":   n.MonthlyQuotaBytes,
				"traffic_calc_mode":     n.TrafficCalcMode,
				"traffic_offset_rx":     n.TrafficOffsetRx,
				"traffic_offset_tx":     n.TrafficOffsetTx,
				"quota_reset_day":       n.QuotaResetDay,
				"cycle_start_date":      ct.CycleStartDate,
				"monthly_used_bytes":    ct.Used,
				"monthly_rx_bytes":      ct.Rx,
				"monthly_tx_bytes":      ct.Tx,
				"raw_monthly_rx_bytes":  ct.RawRx,
				"raw_monthly_tx_bytes":  ct.RawTx,
				"billing_currency":      n.BillingCurrency,
				"billing_amount":        n.BillingAmount,
				"billing_cycle":         n.BillingCycle,
				"billing_expire_at":     n.BillingExpireAt,
				"billing_auto_renew":    n.BillingAutoRenew,
				"monthly_cny":           math.Round(val.MonthlyCNY*100) / 100,
				"yearly_cny":            math.Round(val.YearlyCNY*100) / 100,
				"remaining_cny":         math.Round(val.RemainingCNY*100) / 100,
				"effective_expire_date": val.ExpireDate,
				"expire_days":           val.ExpireDays,
				"tags_json":             n.TagsJSON,
				"remark":                n.Remark,
				"monitor_only":          n.MonitorOnly,
				"telemetry_sec":         n.TelemetrySec,
				"report_sec":            n.ReportSec,
				"ping_mode":             n.PingMode,
				"custom_targets_json":   n.CustomTargetsJSON,
				"brutal_config_json":    n.BrutalConfigJSON,
				"os_info":               osInfo,
				"cpu_model":             cpuModel,
				"arch":                  arch,
				"kernel_version":        kernel,
				"virtualization":        virt,
				"public_visible":        n.PublicVisible,
				"is_standalone":         n.IsStandalone,
				"online":                online,
				"inbound_count":         inbCnt,
				"live_up_bps":           upBps,
				"live_down_bps":         downBps,
				"agent_version":         agentVer,
				"last_config_error":     lastCfgErr,
				"last_seen_at":          n.LastSeenAt,
			})
		}
		writeJSON(w, http.StatusOK, out)
	})

	pr.Post("/api/nodes/reorder", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			IDs []uint `json:"ids"`
		}
		if err := readJSON(r, &req); err != nil || len(req.IDs) == 0 {
			writeErr(w, http.StatusBadRequest, "ids required")
			return
		}
		_ = st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			for idx, nid := range req.IDs {
				if err := tx.Model(&store.Node{}).Where("id = ?", nid).Update("sort_order", idx+1).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if h != nil {
			go h.BroadcastProbeRefresh(context.Background())
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	pr.Post("/api/nodes", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name              string   `json:"name"`
			GroupName         string   `json:"group_name"`
			RegionCode        string   `json:"region_code"`
			SortOrder         int      `json:"sort_order"`
			PublicHost        string   `json:"public_host"`
			PublicIPv4        string   `json:"public_ipv4"`
			PublicIPv6        string   `json:"public_ipv6"`
			NICInterface      string   `json:"nic_interface"`
			TrafficMultiplier *float64 `json:"traffic_multiplier"`
			MonthlyQuotaBytes int64    `json:"monthly_quota_bytes"`
			TrafficCalcMode   string   `json:"traffic_calc_mode"`
			TrafficOffsetRx   int64    `json:"traffic_offset_rx"`
			TrafficOffsetTx   int64    `json:"traffic_offset_tx"`
			QuotaResetDay     int      `json:"quota_reset_day"`
			BillingCurrency   string   `json:"billing_currency"`
			BillingAmount     float64  `json:"billing_amount"`
			BillingCycle      string   `json:"billing_cycle"`
			BillingExpireAt   string   `json:"billing_expire_at"`
			BillingAutoRenew  bool     `json:"billing_auto_renew"`
			TagsJSON          string   `json:"tags_json"`
			Remark            string   `json:"remark"`
			MonitorOnly       bool     `json:"monitor_only"`
			TelemetrySec      int      `json:"telemetry_sec"`
			ReportSec         int      `json:"report_sec"`
			PingMode          string   `json:"ping_mode"`
			CustomTargetsJSON string   `json:"custom_targets_json"`
			PublicVisible     *bool    `json:"public_visible"`
		}
		if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Name) == "" {
			writeErr(w, http.StatusBadRequest, "节点名称不能为空")
			return
		}
		var billingExpireAt *time.Time
		if expStr := strings.TrimSpace(req.BillingExpireAt); expStr != "" {
			if t, err := time.Parse(time.RFC3339, expStr); err == nil {
				billingExpireAt = &t
			} else if t, err := time.Parse("2006-01-02", expStr); err == nil {
				billingExpireAt = &t
			} else {
				writeErr(w, http.StatusBadRequest, "无效的到期日期格式")
				return
			}
		}
		if req.GroupName == "" {
			req.GroupName = "Default"
		}
		req.RegionCode = strings.ToUpper(strings.TrimSpace(req.RegionCode))
		if req.RegionCode == "" {
			req.RegionCode = "AUTO"
		}
		trafficMult := 1.0
		if req.TrafficMultiplier != nil {
			if *req.TrafficMultiplier < 0 {
				writeErr(w, http.StatusBadRequest, "流量倍率不能为负数")
				return
			}
			trafficMult = *req.TrafficMultiplier
		}
		if req.TrafficCalcMode == "" {
			req.TrafficCalcMode = "both"
		}
		if req.QuotaResetDay < 1 {
			req.QuotaResetDay = 1
		}
		if req.QuotaResetDay > 28 {
			req.QuotaResetDay = 28
		}
		if req.BillingCurrency == "" {
			req.BillingCurrency = "USD"
		}
		if req.BillingCycle == "" {
			req.BillingCycle = "monthly"
		}
		if strings.TrimSpace(req.TagsJSON) == "" {
			req.TagsJSON = "[]"
		}
		pubVis := true
		if req.PublicVisible != nil {
			pubVis = *req.PublicVisible
		}

		targetsJSON, nextTargetID, err := hub.NormalizeNodeCustomTargets(store.Node{}, req.CustomTargetsJSON)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		installTok, err := protocol.GenerateSecureToken(16)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "token gen failed")
			return
		}
		node := store.Node{
			Name:               strings.TrimSpace(req.Name),
			GroupName:          req.GroupName,
			RegionCode:         req.RegionCode,
			SortOrder:          req.SortOrder,
			PublicHost:         strings.TrimSpace(req.PublicHost),
			PublicIPv4:         strings.TrimSpace(req.PublicIPv4),
			PublicIPv6:         strings.TrimSpace(req.PublicIPv6),
			HasIPv4:            req.PublicIPv4 != "" || req.PublicIPv6 == "",
			HasIPv6:            req.PublicIPv6 != "",
			NICInterface:       strings.TrimSpace(req.NICInterface),
			TrafficMultiplier:  trafficMult,
			MonthlyQuotaBytes:  req.MonthlyQuotaBytes,
			TrafficCalcMode:    req.TrafficCalcMode,
			TrafficOffsetRx:    req.TrafficOffsetRx,
			TrafficOffsetTx:    req.TrafficOffsetTx,
			QuotaResetDay:      req.QuotaResetDay,
			BillingCurrency:    req.BillingCurrency,
			BillingAmount:      req.BillingAmount,
			BillingCycle:       req.BillingCycle,
			BillingExpireAt:    billingExpireAt,
			BillingAutoRenew:   req.BillingAutoRenew,
			TagsJSON:           req.TagsJSON,
			Remark:             strings.TrimSpace(req.Remark),
			MonitorOnly:        req.MonitorOnly,
			TelemetrySec:       req.TelemetrySec,
			ReportSec:          req.ReportSec,
			PingMode:           strings.ToLower(strings.TrimSpace(req.PingMode)),
			CustomTargetsJSON:  targetsJSON,
			CustomTargetNextID: nextTargetID,
			PublicVisible:      pubVis,
			InstallTokenHash:   protocol.HashToken(installTok),
		}
		wantHasIPv4 := node.HasIPv4
		overrides := map[string]any{}
		if !pubVis {
			overrides["public_visible"] = false
		}
		if !wantHasIPv4 {
			overrides["has_ipv4"] = false
		}
		if trafficMult == 0 {
			overrides["traffic_multiplier"] = float64(0)
		}
		if err := createWithOverrides(st.DB().WithContext(r.Context()), &node, overrides); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		node.PublicVisible, node.HasIPv4, node.TrafficMultiplier = pubVis, wantHasIPv4, trafficMult
		if h != nil {
			go h.BroadcastProbeRefresh(context.Background())
		}
		auditAdmin(r, st, "node.create", node.Name, fmt.Sprintf("新增服务器 id=%d group=%s region=%s", node.ID, node.GroupName, node.RegionCode))
		writeJSON(w, http.StatusCreated, map[string]any{
			"node":            node,
			"install_token":   installTok,
			"install_command": buildAgentInstallCommand(r, installTok, node.MonitorOnly),
			"docker_command":  buildAgentDockerCommand(r, installTok, node.MonitorOnly),
		})
	})

	pr.Put("/api/nodes/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var node store.Node
		if err := st.DB().WithContext(r.Context()).First(&node, id).Error; err != nil {
			writeErr(w, http.StatusNotFound, "node not found")
			return
		}
		var patch map[string]any
		if err := readJSON(r, &patch); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		stripProtectedKeys(patch, "id", "secret", "secret_hash", "install_token_hash", "is_standalone", "custom_target_next_id", "created_at", "updated_at")
		// Normalize billing_expire_at so empty strings cleanly NULL the column instead of storing invalid text.
		if rawExp, exists := patch["billing_expire_at"]; exists {
			switch v := rawExp.(type) {
			case nil:
				patch["billing_expire_at"] = nil
			case string:
				s := strings.TrimSpace(v)
				if s == "" {
					patch["billing_expire_at"] = nil
				} else if t, err := time.Parse(time.RFC3339, s); err == nil {
					patch["billing_expire_at"] = t
				} else if t, err := time.Parse("2006-01-02", s); err == nil {
					patch["billing_expire_at"] = t
				} else {
					writeErr(w, http.StatusBadRequest, "无效的到期日期格式")
					return
				}
			}
		}
		if rawRD, exists := patch["quota_reset_day"]; exists {
			if f, ok := rawRD.(float64); ok {
				rd := int(f)
				if rd < 1 {
					rd = 1
				} else if rd > 28 {
					rd = 28
				}
				patch["quota_reset_day"] = rd
			}
		}
		if rawBrutal, exists := patch["brutal_config_json"]; exists {
			rawStr, _ := rawBrutal.(string)
			parsedCfg := protocol.ParseNodeBrutalConfig(rawStr)
			if err := validateNodeBrutalCustomPorts(r.Context(), st, node.ID, parsedCfg); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			normBytes, _ := json.Marshal(parsedCfg)
			patch["brutal_config_json"] = string(normBytes)
		}
		var targetValue any
		targetKeySeen := false
		for key, value := range patch {
			if strings.ToLower(strings.ReplaceAll(key, "_", "")) != "customtargetsjson" {
				continue
			}
			if targetKeySeen {
				writeErr(w, http.StatusBadRequest, "自定义测点列表重复提交")
				return
			}
			targetValue, targetKeySeen = value, true
			delete(patch, key)
		}
		if targetKeySeen {
			patch["custom_targets_json"] = targetValue
		}
		syncKeys := []string{"nic_interface", "monitor_only", "telemetry_sec", "report_sec", "ping_mode", "custom_targets_json", "brutal_config_json"}
		needsConfigSync := false
		for _, k := range syncKeys {
			if _, ok := patch[k]; ok {
				needsConfigSync = true
				break
			}
		}
		_, targetsChanged := patch["custom_targets_json"]
		db := st.DB().WithContext(r.Context())
		var updateErr error
		if raw, changed := patch["custom_targets_json"]; changed {
			requested, ok := raw.(string)
			if !ok {
				writeErr(w, http.StatusBadRequest, "自定义测点必须是 JSON 字符串")
				return
			}
			updateErr = db.Transaction(func(tx *gorm.DB) error {
				var current store.Node
				if err := tx.Select("id", "custom_targets_json", "custom_target_next_id").
					First(&current, node.ID).Error; err != nil {
					return err
				}
				encoded, next, err := hub.NormalizeNodeCustomTargets(current, requested)
				if err != nil {
					return err
				}
				patch["custom_targets_json"], patch["custom_target_next_id"] = encoded, next
				return tx.Model(&current).Updates(patch).Error
			})
		} else {
			updateErr = db.Model(&node).Updates(patch).Error
		}
		if errors.Is(updateErr, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "node not found")
			return
		}
		if updateErr != nil {
			writeErr(w, http.StatusBadRequest, updateErr.Error())
			return
		}
		if h != nil {
			if needsConfigSync {
				bumpNodeVersionAndSync(r.Context(), st, h, node.ID)
			}
			if targetsChanged {
				go h.PruneStaleCarriers(context.Background())
			} else {
				go h.BroadcastProbeRefresh(context.Background())
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	pr.Delete("/api/nodes/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeErr(w, http.StatusNotFound, "服务器不存在")
			return
		}
		var delNode store.Node
		var syncIDs []uint
		deleteDB := func() error {
			return st.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				if err := tx.Select("id", "name").First(&delNode, id).Error; err != nil {
					return err
				}
				const chainFilter = "transit_node_id = ? OR landing_node_id = ?"
				var relatedChains []store.ChainRoute
				if err := tx.Select("transit_node_id", "landing_node_id").
					Where(chainFilter, id, id).Find(&relatedChains).Error; err != nil {
					return err
				}
				if err := tx.Where(chainFilter, id, id).Delete(&store.ChainRoute{}).Error; err != nil {
					return err
				}
				for _, model := range []any{
					&store.Inbound{}, &store.AgentReportState{}, &store.AgentReportBootState{},
					&store.NodeMetricsHistory{}, &store.NodeLatencyLog{},
				} {
					if err := tx.Where("node_id = ?", id).Delete(model).Error; err != nil {
						return err
					}
				}
				if err := tx.Delete(&store.Node{}, id).Error; err != nil {
					return err
				}
				affected := make(map[uint]struct{}, len(relatedChains)*2)
				for _, ch := range relatedChains {
					affected[ch.TransitNodeID] = struct{}{}
					affected[ch.LandingNodeID] = struct{}{}
				}
				delete(affected, id)
				var bumpErr error
				syncIDs, bumpErr = bumpAffectedNodeVersions(tx, affected)
				return bumpErr
			})
		}
		var err error
		if h != nil {
			err = h.RemoveNode(id, deleteDB)
		} else {
			err = deleteDB()
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "服务器不存在")
			return
		}
		if err != nil {
			log.Printf("[nodes] 删除节点 %d: %v", id, err)
			writeErr(w, http.StatusInternalServerError, "删除服务器失败")
			return
		}
		pushAffectedNodeConfigs(h, syncIDs)
		targetName := delNode.Name
		if targetName == "" {
			targetName = fmt.Sprintf("node#%d", id)
		}
		auditAdmin(r, st, "node.delete", targetName, fmt.Sprintf("删除服务器 id=%d", id))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	pr.Post("/api/nodes/{id}/token", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var node store.Node
		_ = st.DB().WithContext(r.Context()).Select("id, monitor_only").First(&node, id).Error
		tok, _ := protocol.GenerateSecureToken(16)
		if err := st.DB().WithContext(r.Context()).Model(&store.Node{}).Where("id = ?", id).
			Update("install_token_hash", protocol.HashToken(tok)).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"install_token":   tok,
			"install_command": buildAgentInstallCommand(r, tok, node.MonitorOnly),
			"docker_command":  buildAgentDockerCommand(r, tok, node.MonitorOnly),
		})
	})

	pr.Post("/api/nodes/{id}/cmd", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var req struct {
			Action  string          `json:"action"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := readJSON(r, &req); err != nil || req.Action == "" {
			writeErr(w, http.StatusBadRequest, "missing action")
			return
		}
		res, err := h.SendCommand(r.Context(), id, req.Action, req.Payload)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		switch req.Action {
		case "tune_network", "rollback_network", "shape_network", "harden_swap", "install_iperf3", "tcpfit_archives",
			"brutal_install", "brutal_uninstall", "skyline_install", "skyline_configure", "skyline_uninstall":
			if res.OK {
				var node store.Node
				_ = st.DB().WithContext(r.Context()).Select("id, name").First(&node, id).Error
				target := node.Name
				if target == "" {
					target = fmt.Sprintf("node#%d", id)
				}
				auditAdmin(r, st, "node."+req.Action, target, fmt.Sprintf("执行服务器调优/加速命令 action=%s", req.Action))
			}
		}
		writeJSON(w, http.StatusOK, res)
	})

	// Atomic TCP Brutal / Skyline configuration + optional batch inbound takeover toggle.
	pr.Post("/api/nodes/{id}/brutal/config", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var node store.Node
		if err := st.DB().WithContext(r.Context()).First(&node, id).Error; err != nil {
			writeErr(w, http.StatusNotFound, "node not found")
			return
		}
		var req struct {
			Config           *protocol.NodeBrutalConfig          `json:"config"`
			InboundOverrides map[uint]protocol.InboundBrutalSpec `json:"inbound_overrides,omitempty"`
			ToggleAllTCP     *bool                               `json:"toggle_all_tcp,omitempty"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid brutal config payload")
			return
		}
		cfg := protocol.ParseNodeBrutalConfig(node.BrutalConfigJSON)
		if req.Config != nil {
			cfg = req.Config
			cfg.Normalize()
		}
		if err := validateNodeBrutalCustomPorts(r.Context(), st, node.ID, cfg); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		cfgBytes, _ := json.Marshal(cfg)
		if err := st.DB().WithContext(r.Context()).Model(&node).Update("brutal_config_json", string(cfgBytes)).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		updatedInbounds := 0
		if req.ToggleAllTCP != nil || len(req.InboundOverrides) > 0 {
			var inbounds []store.Inbound
			_ = st.DB().WithContext(r.Context()).Where("node_id = ?", node.ID).Find(&inbounds).Error
			for _, inb := range inbounds {
				if !protocol.SupportsTCPBrutalProtocol(inb.Protocol) {
					continue
				}
				var nextSpec *protocol.InboundBrutalSpec
				if ov, ok := req.InboundOverrides[inb.ID]; ok {
					cp := ov
					nextSpec = &cp
				} else if req.ToggleAllTCP != nil {
					cur := protocol.ParseInboundBrutalSpec(json.RawMessage(inb.SettingsJSON))
					cur.Enabled = *req.ToggleAllTCP
					nextSpec = &cur
				}
				if nextSpec == nil {
					continue
				}
				extra := map[string]any{}
				if strings.TrimSpace(inb.SettingsJSON) != "" {
					_ = json.Unmarshal([]byte(inb.SettingsJSON), &extra)
				}
				if nextSpec.Enabled || nextSpec.Engine != "" || nextSpec.Strategy != "" || nextSpec.RateMbps > 0 || nextSpec.CwndGain > 0 {
					extra["tcpBrutal"] = nextSpec
				} else {
					delete(extra, "tcpBrutal")
				}
				rawNext, _ := json.Marshal(extra)
				if err := st.DB().WithContext(r.Context()).Model(&store.Inbound{}).Where("id = ?", inb.ID).Update("settings_json", string(rawNext)).Error; err == nil {
					updatedInbounds++
				}
			}
		}

		bumpNodeVersionAndSync(r.Context(), st, h, node.ID)
		auditAdmin(r, st, "node.brutal_config", node.Name, fmt.Sprintf("更新 TCP 加速配置 engine=%s strategy=%s rate=%dMbps custom_ports=%d updated_inbounds=%d",
			cfg.DefaultEngine, cfg.Strategy, cfg.TotalRateMbps, len(cfg.CustomPorts), updatedInbounds))
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"config":           cfg,
			"updated_inbounds": updatedInbounds,
		})
	})

	// Master-orchestrated TCPFit task launcher: seamlessly starts an ephemeral authenticated
	// native TCP_INFO sink on a sibling W-UI peer node when peer_node_id is selected.
	pr.Post("/api/nodes/{id}/tcpfit/run", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var req struct {
			Mode        string `json:"mode"`         // probe | sweep | verify | auto
			PeerNodeID  uint   `json:"peer_node_id"` // sibling managed W-UI node ID (zero-dependency native TCP_INFO)
			PeerKind    string `json:"peer_kind"`    // wui_node | iperf3
			PeerHost    string `json:"peer_host"`
			PeerPort    int    `json:"peer_port"`
			PeerLabel   string `json:"peer_label"`
			Role        string `json:"role"`
			RTTMs       int    `json:"rtt_ms"`
			MaxBWMbps   int    `json:"max_bw_mbps"`
			DurationSec int    `json:"duration_sec"`
			ApplyResult bool   `json:"apply_result"`
			ForceSweep  bool   `json:"force_sweep"`
		}
		if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Mode) == "" {
			writeErr(w, http.StatusBadRequest, "invalid tcpfit run request")
			return
		}

		peerKind := strings.TrimSpace(req.PeerKind)
		peerHost := strings.TrimSpace(req.PeerHost)
		peerPort := req.PeerPort
		peerToken := ""
		peerLabel := strings.TrimSpace(req.PeerLabel)

		if req.PeerNodeID > 0 {
			if req.PeerNodeID == id {
				writeErr(w, http.StatusBadRequest, "测速对端不能选择当前同一台服务器，请选择另一台在线节点或公共 iperf3 节点")
				return
			}
			var peerNode store.Node
			if err := st.DB().WithContext(r.Context()).First(&peerNode, req.PeerNodeID).Error; err != nil {
				writeErr(w, http.StatusNotFound, "所选对端节点不存在")
				return
			}
			peerHost = strings.TrimSpace(peerNode.PublicIPv4)
			if peerHost == "" {
				peerHost = strings.TrimSpace(peerNode.PublicHost)
			}
			if peerHost == "" {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("对端节点「%s」尚未上报公网 IP，请先刷新或填写公网地址", peerNode.Name))
				return
			}
			tok, _ := protocol.GenerateSecureToken(12)
			sinkRes, err := h.SendCommand(r.Context(), peerNode.ID, "tcpfit_sink_start", map[string]any{
				"token":   tok,
				"ttl_sec": 600,
			})
			if err != nil || !sinkRes.OK {
				errMsg := "对端节点不在线或启动测速接收器失败"
				if err != nil {
					errMsg = err.Error()
				} else if sinkRes.Error != "" {
					errMsg = sinkRes.Error
				}
				writeErr(w, http.StatusBadGateway, errMsg)
				return
			}
			var sinkInfo struct {
				Port  int    `json:"port"`
				Token string `json:"token"`
			}
			if err := json.Unmarshal(sinkRes.Output, &sinkInfo); err != nil || sinkInfo.Port <= 0 {
				writeErr(w, http.StatusBadGateway, "对端节点未返回有效测速端口")
				return
			}
			peerKind = "wui_node"
			peerPort = sinkInfo.Port
			peerToken = sinkInfo.Token
			if peerLabel == "" {
				peerLabel = fmt.Sprintf("%s (%s:%d)", peerNode.Name, peerHost, peerPort)
			}
		} else {
			if peerKind == "" {
				peerKind = "iperf3"
			}
			if peerPort <= 0 {
				peerPort = 5201
			}
			if peerHost == "" {
				if peerLabel == "" {
					peerLabel = "自动优选 18 个公共 iperf3 节点"
				}
			} else if peerLabel == "" {
				peerLabel = fmt.Sprintf("%s:%d", peerHost, peerPort)
			}
		}

		startRes, err := h.SendCommand(r.Context(), id, "tcpfit_start_task", map[string]any{
			"mode":         req.Mode,
			"peer_kind":    peerKind,
			"peer_host":    peerHost,
			"peer_port":    peerPort,
			"peer_token":   peerToken,
			"peer_label":   peerLabel,
			"role":         req.Role,
			"rtt_ms":       req.RTTMs,
			"max_bw_mbps":  req.MaxBWMbps,
			"duration_sec": req.DurationSec,
			"apply_result": req.ApplyResult,
			"force_sweep":  req.ForceSweep,
		})
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		if !startRes.OK {
			writeErr(w, http.StatusBadRequest, startRes.Error)
			return
		}
		var targetNode store.Node
		_ = st.DB().WithContext(r.Context()).Select("id, name").First(&targetNode, id).Error
		targetName := targetNode.Name
		if targetName == "" {
			targetName = fmt.Sprintf("node#%d", id)
		}
		auditAdmin(r, st, "node.tcpfit."+req.Mode, targetName, fmt.Sprintf("启动 TCPFit %s 任务 · 对端 %s", req.Mode, peerLabel))
		writeJSON(w, http.StatusOK, startRes)
	})

	pr.Post("/api/nodes/{id}/sync", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		if err := h.PushConfigSync(r.Context(), id); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// ---- Probe Targets & Custom User-Uploaded Probe Skins ----
	noNewTargets := errors.New("preset already imported")
	updateTargets := func(w http.ResponseWriter, r *http.Request, change func(*gorm.DB) error) bool {
		err := h.UpdateProbeTargets(r.Context(), change)
		switch {
		case err == nil, errors.Is(err, noNewTargets):
			return true
		case errors.Is(err, gorm.ErrRecordNotFound):
			writeErr(w, http.StatusNotFound, "target not found")
		case errors.Is(err, gorm.ErrDuplicatedKey), strings.Contains(err.Error(), "UNIQUE constraint"):
			writeErr(w, http.StatusBadRequest, "target name already exists")
		default:
			log.Printf("[api] 更新测点失败: %v", err)
			writeErr(w, http.StatusInternalServerError, "failed to update probe targets")
		}
		return false
	}
	maxTargetOrder := func(tx *gorm.DB) (int, error) {
		var last int
		err := tx.Model(&store.ProbeTarget{}).Select("COALESCE(MAX(sort_order), 0)").Scan(&last).Error
		return last, err
	}
	pr.Get("/api/probe-targets", func(w http.ResponseWriter, r *http.Request) {
		var list []store.ProbeTarget
		if err := st.ReadDB().WithContext(r.Context()).Order("sort_order asc, id asc").Find(&list).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to load probe targets")
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	pr.Post("/api/probe-targets", func(w http.ResponseWriter, r *http.Request) {
		var pt store.ProbeTarget
		if err := readJSON(r, &pt); err != nil || strings.TrimSpace(pt.Name) == "" || strings.TrimSpace(pt.HostPort) == "" {
			writeErr(w, http.StatusBadRequest, "name and host_port required")
			return
		}
		pt.Name = strings.TrimSpace(pt.Name)
		pt.HostPort = strings.TrimSpace(pt.HostPort)
		if strings.ToLower(strings.TrimSpace(pt.ProbeType)) == "icmp" {
			pt.ProbeType = "icmp"
		} else {
			pt.ProbeType = "tcping"
		}
		if pt.IntervalSec <= 0 {
			pt.IntervalSec = 30
		}
		pt.Enabled = true
		pt.ID = 0
		if !updateTargets(w, r, func(tx *gorm.DB) error {
			if pt.SortOrder == 0 {
				last, err := maxTargetOrder(tx)
				if err != nil {
					return err
				}
				pt.SortOrder = last + 1
			}
			return tx.Create(&pt).Error
		}) {
			return
		}
		writeJSON(w, http.StatusCreated, pt)
	})
	pr.Put("/api/probe-targets/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var pt store.ProbeTarget
		var req struct {
			Name        *string `json:"Name"`
			HostPort    *string `json:"HostPort"`
			ProbeType   *string `json:"ProbeType"`
			IntervalSec *int    `json:"IntervalSec"`
			SortOrder   *int    `json:"SortOrder"`
			Enabled     *bool   `json:"Enabled"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		if !updateTargets(w, r, func(tx *gorm.DB) error {
			if err := tx.First(&pt, id).Error; err != nil {
				return err
			}
			if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
				pt.Name = strings.TrimSpace(*req.Name)
			}
			if req.HostPort != nil && strings.TrimSpace(*req.HostPort) != "" {
				pt.HostPort = strings.TrimSpace(*req.HostPort)
			}
			if req.ProbeType != nil {
				if strings.EqualFold(strings.TrimSpace(*req.ProbeType), "icmp") {
					pt.ProbeType = "icmp"
				} else {
					pt.ProbeType = "tcping"
				}
			}
			if req.IntervalSec != nil && *req.IntervalSec > 0 {
				pt.IntervalSec = *req.IntervalSec
			}
			if req.SortOrder != nil {
				pt.SortOrder = *req.SortOrder
			}
			if req.Enabled != nil {
				pt.Enabled = *req.Enabled
			}
			return tx.Save(&pt).Error
		}) {
			return
		}
		writeJSON(w, http.StatusOK, pt)
	})
	pr.Post("/api/probe-targets/reorder", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			IDs []uint `json:"ids"`
		}
		if err := readJSON(r, &req); err != nil || len(req.IDs) == 0 {
			writeErr(w, http.StatusBadRequest, "ids required")
			return
		}
		seen := make(map[uint]bool, len(req.IDs))
		for _, id := range req.IDs {
			if id == 0 || seen[id] {
				writeErr(w, http.StatusBadRequest, "invalid or duplicate target id")
				return
			}
			seen[id] = true
		}
		if !updateTargets(w, r, func(tx *gorm.DB) error {
			for idx, tid := range req.IDs {
				result := tx.Model(&store.ProbeTarget{}).Where("id = ?", tid).Update("sort_order", idx+1)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected == 0 {
					return gorm.ErrRecordNotFound
				}
			}
			return nil
		}) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	pr.Post("/api/probe-targets/presets", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Preset string `json:"preset"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		var items []store.ProbeTarget
		switch req.Preset {
		case "cf_zstatic_cn":
			items = []store.ProbeTarget{
				{Name: "广东电信", HostPort: "gd-ct-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "广东联通", HostPort: "gd-cu-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "广东移动", HostPort: "gd-cm-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "河南电信", HostPort: "ha-ct-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "河南联通", HostPort: "ha-cu-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "河南移动", HostPort: "ha-cm-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "BGP 综合", HostPort: "ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
			}
		case "cn_icmp":
			items = []store.ProbeTarget{
				{Name: "广东电信 ICMP", HostPort: "gd-ct-dualstack.ip.zstaticcdn.com", ProbeType: "icmp", IntervalSec: 30, Enabled: true},
				{Name: "广东联通 ICMP", HostPort: "gd-cu-dualstack.ip.zstaticcdn.com", ProbeType: "icmp", IntervalSec: 30, Enabled: true},
				{Name: "广东移动 ICMP", HostPort: "gd-cm-dualstack.ip.zstaticcdn.com", ProbeType: "icmp", IntervalSec: 30, Enabled: true},
			}
		case "global_tcping":
			items = []store.ProbeTarget{
				{Name: "Cloudflare TCP", HostPort: "1.1.1.1:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "Google TCP", HostPort: "8.8.8.8:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "GitHub TCP", HostPort: "github.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
			}
		case "global_icmp":
			items = []store.ProbeTarget{
				{Name: "Cloudflare ICMP", HostPort: "1.1.1.1", ProbeType: "icmp", IntervalSec: 30, Enabled: true},
				{Name: "Google DNS ICMP", HostPort: "8.8.8.8", ProbeType: "icmp", IntervalSec: 30, Enabled: true},
				{Name: "Quad9 ICMP", HostPort: "9.9.9.9", ProbeType: "icmp", IntervalSec: 30, Enabled: true},
			}
		default: // cn_tcping (reliable HTTPS 443 dual-stack edge endpoints)
			items = []store.ProbeTarget{
				{Name: "广东电信 TCP", HostPort: "gd-ct-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "广东联通 TCP", HostPort: "gd-cu-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
				{Name: "广东移动 TCP", HostPort: "gd-cm-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true},
			}
		}
		added := 0
		if !updateTargets(w, r, func(tx *gorm.DB) error {
			last, err := maxTargetOrder(tx)
			if err != nil {
				return err
			}
			// --- 只跳过已存在的同名预设，其余错误均回滚整批导入 ---
			conflict := clause.OnConflict{Columns: []clause.Column{{Name: "name"}}, DoNothing: true}
			for _, it := range items {
				it.SortOrder = last + added + 1
				result := tx.Clauses(conflict).Create(&it)
				if result.Error != nil {
					return result.Error
				}
				added += int(result.RowsAffected)
			}
			// --- 全部重复时撤销自增计数变化，也无需重发配置 ---
			if added == 0 {
				return noNewTargets
			}
			return nil
		}) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "added": added})
	})
	pr.Delete("/api/probe-targets/{id}", func(w http.ResponseWriter, r *http.Request) {
		tid := parseID(chi.URLParam(r, "id"))
		if !updateTargets(w, r, func(tx *gorm.DB) error {
			result := tx.Delete(&store.ProbeTarget{}, tid)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			return tx.Where("target_id = ?", tid).Delete(&store.NodeLatencyLog{}).Error
		}) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

}

func validateNodeBrutalCustomPorts(ctx context.Context, st *store.Store, nodeID uint, cfg *protocol.NodeBrutalConfig) error {
	if cfg == nil || len(cfg.CustomPorts) == 0 {
		return nil
	}
	var inbounds []store.Inbound
	_ = st.DB().WithContext(ctx).Where("node_id = ? AND enabled = ?", nodeID, true).Find(&inbounds).Error
	usedByInbound := make(map[int]string, len(inbounds))
	for _, inb := range inbounds {
		if inb.ListenPort > 0 {
			usedByInbound[inb.ListenPort] = inb.Name
		}
	}
	seenCustom := make(map[int]bool, len(cfg.CustomPorts))
	for i := range cfg.CustomPorts {
		cp := &cfg.CustomPorts[i]
		if cp.ID == "" {
			cp.ID = fmt.Sprintf("custom-%d-%d", cp.ListenPort, i+1)
		}
		if cp.ListenPort < 1 || cp.ListenPort > 65535 {
			return fmt.Errorf("自定义透明端口「%s」监听端口 %d 无效（必须为 1~65535）", cp.Name, cp.ListenPort)
		}
		host, portStr, err := net.SplitHostPort(cp.TargetAddr)
		if err != nil || strings.TrimSpace(host) == "" || strings.TrimSpace(portStr) == "" {
			return fmt.Errorf("自定义透明端口「%s」目标地址 %q 格式无效，请填写如 127.0.0.1:443", cp.Name, cp.TargetAddr)
		}
		if !cp.Enabled {
			continue
		}
		if seenCustom[cp.ListenPort] {
			return fmt.Errorf("自定义透明端口 :%d 重复冲突", cp.ListenPort)
		}
		seenCustom[cp.ListenPort] = true
		if inbName, conflict := usedByInbound[cp.ListenPort]; conflict {
			return fmt.Errorf("自定义透明端口 :%d 与本机订阅节点「%s」冲突（订阅节点请直接在节点列表开启接管，无需添加自定义转发）", cp.ListenPort, inbName)
		}
	}
	return nil
}
