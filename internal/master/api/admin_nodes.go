package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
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
	pr.Post("/api/nodes/{id}/network-check", networkCheck(deps))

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
		autoFirewall := st.GetSetting(r.Context(), store.SettingAutoFirewall, "true") == "true"
		for _, n := range nodes {
			inbCnt := inbCounts[n.ID]
			lv := liveMap[n.ID]
			online := lv != nil && lv.Online
			var upBps, downBps, appliedCfgVer int64
			var agentVer, lastCfgErr string
			osInfo, cpuModel, arch, kernel, virt := n.OSInfo, n.CPUModel, n.Arch, n.KernelVersion, n.Virtualization
			if lv != nil {
				upBps = lv.LastTelemetry.NetUpBps
				downBps = lv.LastTelemetry.NetDownBps
				agentVer = lv.LastTelemetry.AgentVersion
				appliedCfgVer = lv.AppliedConfigVersion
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
				"id":                     n.ID,
				"name":                   n.Name,
				"group_name":             n.GroupName,
				"region_code":            n.RegionCode,
				"sort_order":             n.SortOrder,
				"public_host":            n.PublicHost,
				"public_ipv4":            n.PublicIPv4,
				"public_ipv6":            n.PublicIPv6,
				"has_ipv4":               n.HasIPv4,
				"has_ipv6":               n.HasIPv6,
				"nic_interface":          n.NICInterface,
				"traffic_multiplier":     n.TrafficMultiplier,
				"monthly_quota_bytes":    n.MonthlyQuotaBytes,
				"traffic_calc_mode":      n.EffectiveTrafficMode(),
				"traffic_offset_rx":      n.TrafficOffsetRx,
				"traffic_offset_tx":      n.TrafficOffsetTx,
				"quota_reset_day":        n.QuotaResetDay,
				"cycle_start_date":       ct.CycleStartDate,
				"monthly_used_bytes":     ct.Used,
				"monthly_rx_bytes":       ct.Rx,
				"monthly_tx_bytes":       ct.Tx,
				"raw_monthly_rx_bytes":   ct.RawRx,
				"raw_monthly_tx_bytes":   ct.RawTx,
				"billing_currency":       n.BillingCurrency,
				"billing_amount":         n.BillingAmount,
				"billing_cycle":          n.BillingCycle,
				"billing_expire_at":      n.BillingExpireAt,
				"billing_auto_renew":     n.BillingAutoRenew,
				"monthly_cny":            math.Round(val.MonthlyCNY*100) / 100,
				"yearly_cny":             math.Round(val.YearlyCNY*100) / 100,
				"remaining_cny":          math.Round(val.RemainingCNY*100) / 100,
				"effective_expire_date":  val.ExpireDate,
				"expire_days":            val.ExpireDays,
				"tags_json":              n.TagsJSON,
				"remark":                 n.Remark,
				"monitor_only":           n.MonitorOnly,
				"firewall_mode":          n.FirewallMode,
				"auto_firewall":          n.ManagesPorts(autoFirewall),
				"auto_firewall_default":  autoFirewall,
				"telemetry_sec":          n.TelemetrySec,
				"report_sec":             n.ReportSec,
				"ping_mode":              n.PingMode,
				"custom_targets_json":    n.CustomTargetsJSON,
				"brutal_config_json":     n.BrutalConfigJSON,
				"os_info":                osInfo,
				"cpu_model":              cpuModel,
				"arch":                   arch,
				"kernel_version":         kernel,
				"virtualization":         virt,
				"public_visible":         n.PublicVisible,
				"is_standalone":          n.IsStandalone,
				"online":                 online,
				"inbound_count":          inbCnt,
				"live_up_bps":            upBps,
				"live_down_bps":          downBps,
				"agent_version":          agentVer,
				"config_version":         n.ConfigVersion,
				"applied_config_version": appliedCfgVer,
				"last_config_error":      lastCfgErr,
				"last_seen_at":           n.LastSeenAt,
			})
		}
		writeJSON(w, http.StatusOK, out)
	})

	pr.Post("/api/nodes/local", func(w http.ResponseWriter, r *http.Request) {
		if deps.LocalAgent == nil {
			writeErr(w, http.StatusServiceUnavailable, "当前主控实例未启用内置本机节点控制器，请使用 --standalone 参数重启主控")
			return
		}
		node, alreadyRunning, online, err := deps.LocalAgent.Enable(r.Context())
		if err != nil {
			log.Printf("[nodes] 启用本机内置节点失败: %v", err)
			writeErr(w, http.StatusInternalServerError, "启用本机内置节点失败: "+err.Error())
			return
		}
		auditAdmin(r, st, "node.enable_local", node.Name, fmt.Sprintf("一键启用本机内置节点 id=%d online=%v already_running=%v", node.ID, online, alreadyRunning))
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"already_running": alreadyRunning,
			"online":          online,
			"node": map[string]any{
				"id":            node.ID,
				"name":          node.Name,
				"region_code":   node.RegionCode,
				"public_ipv4":   node.PublicIPv4,
				"public_ipv6":   node.PublicIPv6,
				"is_standalone": node.IsStandalone,
				"online":        online,
			},
		})
	})

	pr.Post("/api/nodes/reorder", func(w http.ResponseWriter, r *http.Request) {
		changed := saveListOrder(w, r, &store.Node{}, func(change func(*gorm.DB) error) error {
			return st.DB().WithContext(r.Context()).Transaction(change)
		})
		if changed && h != nil {
			go h.BroadcastProbeRefresh(context.Background())
		}
	})

	pr.Post("/api/nodes", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name              string             `json:"name"`
			GroupName         string             `json:"group_name"`
			RegionCode        string             `json:"region_code"`
			SortOrder         int                `json:"sort_order"`
			PublicHost        string             `json:"public_host"`
			PublicIPv4        string             `json:"public_ipv4"`
			PublicIPv6        string             `json:"public_ipv6"`
			NICInterface      string             `json:"nic_interface"`
			TrafficMultiplier *nodeBillingNumber `json:"traffic_multiplier"`
			MonthlyQuotaBytes int64              `json:"monthly_quota_bytes"`
			TrafficCalcMode   json.RawMessage    `json:"traffic_calc_mode"`
			LegacyCalcMode    json.RawMessage    `json:"TrafficCalcMode"`
			TrafficOffsetRx   int64              `json:"traffic_offset_rx"`
			TrafficOffsetTx   int64              `json:"traffic_offset_tx"`
			QuotaResetDay     int                `json:"quota_reset_day"`
			BillingCurrency   string             `json:"billing_currency"`
			BillingAmount     nodeBillingNumber  `json:"billing_amount"`
			BillingCycle      string             `json:"billing_cycle"`
			BillingExpireAt   string             `json:"billing_expire_at"`
			BillingAutoRenew  bool               `json:"billing_auto_renew"`
			TagsJSON          string             `json:"tags_json"`
			Remark            string             `json:"remark"`
			MonitorOnly       bool               `json:"monitor_only"`
			TelemetrySec      int                `json:"telemetry_sec"`
			ReportSec         int                `json:"report_sec"`
			PingMode          string             `json:"ping_mode"`
			CustomTargetsJSON string             `json:"custom_targets_json"`
			PublicVisible     *bool              `json:"public_visible"`
		}
		if err := readJSON(r, &req); errors.Is(err, errNodeBillingNumber) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		} else if err != nil || strings.TrimSpace(req.Name) == "" {
			writeErr(w, http.StatusBadRequest, "节点名称不能为空")
			return
		}
		if req.MonthlyQuotaBytes < 0 {
			writeErr(w, http.StatusBadRequest, "月流量额度不能为负数")
			return
		}
		billingExpireAt, err := parseNodeExpiry(req.BillingExpireAt)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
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
			trafficMult = float64(*req.TrafficMultiplier)
		}
		if req.LegacyCalcMode != nil {
			if req.TrafficCalcMode != nil {
				writeErr(w, http.StatusBadRequest, "服务器流量模式重复")
				return
			}
			req.TrafficCalcMode = req.LegacyCalcMode
		}
		calcMode, err := readNodeTrafficMode(req.TrafficCalcMode)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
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
			TrafficCalcMode:    calcMode,
			TrafficOffsetRx:    req.TrafficOffsetRx,
			TrafficOffsetTx:    req.TrafficOffsetTx,
			QuotaResetDay:      req.QuotaResetDay,
			BillingCurrency:    req.BillingCurrency,
			BillingAmount:      float64(req.BillingAmount),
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
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, map[string]any{
			"node":            node,
			"install_token":   installTok,
			"install_command": buildAgentInstallCommand(r, installTok, node.MonitorOnly),
			"docker_command":  buildAgentDockerCommand(r, installTok, node.MonitorOnly),
		})
	})

	pr.Put("/api/nodes/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeErr(w, http.StatusNotFound, "服务器不存在")
			return
		}
		var fields map[string]json.RawMessage
		if err := readJSON(r, &fields); err != nil || fields == nil {
			writeErr(w, http.StatusBadRequest, "无效的服务器资料")
			return
		}
		patch, err := parseNodePatch(fields)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		change, err := saveNodePatch(st.DB().WithContext(r.Context()), id, patch)
		if err != nil {
			writeNodeEditError(w, err)
			return
		}
		h.PushNodeConfigsAsync(change.syncIDs)
		if h != nil && len(patch) > 0 {
			if change.targets {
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
			// L01: Commit standalone_enabled=false inside the EXACT SAME transaction as deleting the standalone node
			// so a crash or request cancellation after delete can never resurrect the deleted node on reboot.
			return st.UpdateWithDynamicSettings(ctx, func(tx *gorm.DB) (map[string]string, error) {
				if err := tx.Select("id", "name", "is_standalone").First(&delNode, id).Error; err != nil {
					return nil, err
				}
				const chainFilter = "transit_node_id = ? OR landing_node_id = ?"
				var relatedChains []store.ChainRoute
				if err := tx.Select("transit_node_id", "landing_node_id").
					Where(chainFilter, id, id).Find(&relatedChains).Error; err != nil {
					return nil, err
				}
				deleted := tx.Where(chainFilter, id, id).Delete(&store.ChainRoute{})
				if deleted.Error != nil {
					return nil, deleted.Error
				}
				if deleted.RowsAffected != int64(len(relatedChains)) {
					return nil, errors.New("关联路由删除不完整")
				}
				for _, model := range []any{
					&store.Inbound{}, &store.AgentReportState{}, &store.AgentReportBootState{},
					&store.NodeMetricsHistory{}, &store.NodeLatencyLog{},
				} {
					if err := tx.Where("node_id = ?", id).Delete(model).Error; err != nil {
						return nil, err
					}
					// --- 删除后只检查是否残留一条，避免先统计整张历史表 ---
					var left []uint
					if err := tx.Model(model).Where("node_id = ?", id).Limit(1).Pluck("node_id", &left).Error; err != nil {
						return nil, err
					}
					if len(left) > 0 {
						return nil, fmt.Errorf("服务器关联记录删除不完整: %T", model)
					}
				}
				if err := requireSingleWrite(tx.Delete(&store.Node{}, id)); err != nil {
					return nil, err
				}
				affected := make(map[uint]struct{}, len(relatedChains)*2)
				for _, ch := range relatedChains {
					affected[ch.TransitNodeID] = struct{}{}
					affected[ch.LandingNodeID] = struct{}{}
				}
				delete(affected, id)
				var bumpErr error
				syncIDs, bumpErr = store.BumpNodeVersions(tx, affected)
				if bumpErr != nil {
					return nil, bumpErr
				}
				if delNode.IsStandalone {
					return map[string]string{store.SettingStandaloneEnabled: "false"}, nil
				}
				return nil, nil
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
		if delNode.IsStandalone && deps.LocalAgent != nil {
			stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if stopErr := deps.LocalAgent.StopIfNodeID(stopCtx, delNode.ID); stopErr != nil {
				log.Printf("[nodes] 停止本机内置节点 %d 失败: %v", delNode.ID, stopErr)
			}
			cancel()
		}
		h.PushNodeConfigsAsync(syncIDs)
		targetName := delNode.Name
		if targetName == "" {
			targetName = fmt.Sprintf("node#%d", id)
		}
		auditAdmin(r, st, "node.delete", targetName, fmt.Sprintf("删除服务器 id=%d", id))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// --- 重签令牌可替换现有 Agent 的身份并接收完整配置 ---
	pr.With(requireOwner).Post("/api/nodes/{id}/token", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeErr(w, http.StatusNotFound, "服务器不存在")
			return
		}
		var node store.Node
		tok, err := protocol.GenerateSecureToken(16)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "生成安装令牌失败")
			return
		}
		// --- 只有新令牌已成功写入，才返回可用的安装命令；本机内置节点不允许签发外置令牌 (L04) ---
		err = st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Select("id, monitor_only, is_standalone").First(&node, id).Error; err != nil {
				return err
			}
			if node.IsStandalone {
				return nodeEditError{errors.New("本机内置节点由主控直接管理，不支持签发外置安装令牌")}
			}
			return requireSingleWrite(tx.Model(&node).Update("install_token_hash", protocol.HashToken(tok)))
		})
		if err != nil {
			writeNodeEditError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"install_token":   tok,
			"install_command": buildAgentInstallCommand(r, tok, node.MonitorOnly),
			"docker_command":  buildAgentDockerCommand(r, tok, node.MonitorOnly),
		})
	})

	pr.Post("/api/nodes/{id}/cmd", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "无法读取维护命令")
			return
		}
		req, err := protocol.ParseCommandRequest(raw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if c := currentAdminClaims(r); c != nil && !c.allowsCommand(req.Action) {
			writeErr(w, 403, "当前账号没有此操作权限")
			return
		}
		if req.Action == "self_update" {
			writeErr(w, 403, "请由主管理员从系统更新页面升级")
			return
		}
		if req.Action == "open_firewall_port" {
			writeErr(w, 400, "请使用网络诊断中的端口托管，避免遗留临时放行规则")
			return
		}
		res, err := h.SendCommand(r.Context(), id, req.Action, req.Payload)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		switch req.Action {
		case "tune_network", "rollback_network", "shape_network", "harden_swap", "install_iperf3", "tcpfit_archives",
			"brutal_install", "brutal_uninstall":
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

	// B08: Single-transaction snapshot of node Brutal config, config_version, applied_config_version,
	// and all node inbounds (same brutalInboundSummary shape as ?view=brutal) so UI edits never
	// combine stale inbounds with a newer config_version!
	pr.Get("/api/nodes/{id}/brutal/state", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var node store.Node
		var list []store.Inbound
		err := st.ReadDB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Select("id", "name", "monitor_only", "config_version", "brutal_config_json").First(&node, id).Error; err != nil {
				return err
			}
			return tx.Select("id, node_id, tag, name, protocol, listen_port, enabled, settings_json").
				Where("node_id = ?", id).Order("id asc").Find(&list).Error
		})
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				writeErr(w, http.StatusNotFound, "node not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, "读取节点加速状态失败")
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
		var online bool
		var appliedCfgVer int64
		var lastCfgErr string
		if h != nil {
			if lv := h.LiveNodeSnapshot(false)[id]; lv != nil {
				online = lv.Online
				appliedCfgVer = lv.AppliedConfigVersion
				lastCfgErr = lv.LastConfigError
			}
		}
		cfg := protocol.ParseNodeBrutalConfig(node.BrutalConfigJSON)
		writeJSON(w, http.StatusOK, map[string]any{
			"node_id":                node.ID,
			"name":                   node.Name,
			"online":                 online,
			"monitor_only":           node.MonitorOnly,
			"config_version":         node.ConfigVersion,
			"applied_config_version": appliedCfgVer,
			"last_config_error":      lastCfgErr,
			"brutal_config_json":     node.BrutalConfigJSON,
			"config":                 cfg,
			"inbounds":               rows,
		})
	})

	// --- 服务器与入站一起提交，仅在数据变更后通知节点 ---
	pr.Post("/api/nodes/{id}/brutal/config", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var req brutalBatchRequest
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid brutal config payload")
			return
		}
		result, err := saveBrutalBatch(st.DB().WithContext(r.Context()), id, req)
		if err != nil {
			writeNodeEditError(w, err)
			return
		}
		if result.changed {
			h.PushNodeConfigsAsync([]uint{id})
		}
		cfg := result.config
		auditAdmin(r, st, "node.brutal_config", result.name, fmt.Sprintf("更新 TCP 加速配置 engine=%s strategy=%s rate=%dMbps custom_ports=%d updated_inbounds=%d",
			cfg.DefaultEngine, cfg.Strategy, cfg.TotalRateMbps, len(cfg.CustomPorts), result.updated))
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"config":           cfg,
			"config_version":   result.configVersion,
			"updated_inbounds": result.updated,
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
		saveListOrder(w, r, &store.ProbeTarget{}, func(change func(*gorm.DB) error) error {
			return h.UpdateProbeTargets(r.Context(), change)
		})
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

func validateNodeBrutalCustomPorts(db *gorm.DB, nodeID uint, cfg *protocol.NodeBrutalConfig) error {
	if cfg == nil || len(cfg.CustomPorts) == 0 {
		return nil
	}
	if err := cfg.ValidateCustomTCPPorts(nil); err != nil {
		return nodeEditError{err}
	}
	var active []int
	for i := range cfg.CustomPorts {
		cp := &cfg.CustomPorts[i]
		cp.ID = cp.EffectiveID(i)
		if cp.Enabled {
			active = append(active, cp.ListenPort)
		} else if err := cp.ValidateEndpoint(i); err != nil {
			// --- 未启用的规则也要格式正确，但不占用监听端口 ---
			return nodeEditError{err}
		}
	}
	if len(active) == 0 {
		return nil
	}

	// --- 只读取同端口的入站设置，按本次事务内最终生效的协议判断 ---
	var rows []store.Inbound
	if err := db.Select("tag", "protocol", "listen_port", "settings_json").
		Where("node_id = ? AND enabled = ? AND listen_port IN ?", nodeID, true, active).
		Order("id").Find(&rows).Error; err != nil {
		return err
	}
	for i := range rows {
		inb := inboundPortSpec(&rows[i])
		if err := inb.CheckTCPPortAvailable(); err != nil {
			return nodeEditError{err}
		}
	}
	return nil
}
