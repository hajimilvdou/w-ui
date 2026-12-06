package api

import (
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// AnalyticsHandler aggregates SQLite daily ledgers and live Hub ring buffers for
// the complete 4-tab 流量信息 views and 3-layer 流量明细 reconciliation view.
type AnalyticsHandler struct {
	store *store.Store
	hub   *hub.Hub
}

func NewAnalyticsHandler(st *store.Store, h *hub.Hub) *AnalyticsHandler {
	return &AnalyticsHandler{store: st, hub: h}
}

func dateWindowForRange(rangeName string, now time.Time) (startDate, endDate string) {
	endDate = now.Format("2006-01-02")
	switch strings.ToLower(strings.TrimSpace(rangeName)) {
	case "today":
		startDate = endDate
	case "week":
		startDate = now.AddDate(0, 0, -6).Format("2006-01-02")
	default: // month (last 30 days)
		startDate = now.AddDate(0, 0, -29).Format("2006-01-02")
	}
	return startDate, endDate
}

// effectiveNICBytes computes the reconciled OS-level total for a daily node ledger row,
// ensuring NIC total is never less than the observed proxy + chain traffic on that day.
func effectiveNICBytes(nd store.NodeTrafficDaily) int64 {
	nic := nd.NICTotalBytes
	floor := nd.ProxyTotalBytes + nd.ChainTotalBytes
	if nic < floor {
		nic = floor
	}
	return nic
}

// HandleDashboard serves GET /api/analytics/dashboard?range=today|week|month.
func (a *AnalyticsHandler) HandleDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now().UTC()
	startDate, endDate := dateWindowForRange(r.URL.Query().Get("range"), now)

	rdb := a.store.ReadDB().WithContext(ctx)
	var nodes []store.Node
	var users []store.User
	var inbounds []store.Inbound
	_ = rdb.Order("id asc").Find(&nodes).Error
	_ = rdb.Preload("Plan").Order("id asc").Find(&users).Error
	_ = rdb.Select("id, node_id, name, protocol").Order("id asc").Find(&inbounds).Error

	liveMap, globalSpeedBuf := a.hub.LiveSummarySnapshot(true)

	// Live speed & online counts.
	var totalUpBps, totalDownBps, peakSpeedBps int64
	var onlineServers, totalConns, onlineUsers int
	onlineIPSet := 0
	for _, n := range nodes {
		if st, ok := liveMap[n.ID]; ok && st.Online {
			onlineServers++
			totalUpBps += st.LastTelemetry.NetUpBps
			totalDownBps += st.LastTelemetry.NetDownBps
			totalConns += st.LastTelemetry.ActiveConns
			onlineUsers += st.LastTelemetry.OnlineUsers
			for _, us := range st.UserSpeeds {
				onlineIPSet += us.OnlineIPs
			}
		}
	}
	for _, pt := range globalSpeedBuf {
		if sp := pt.UpBps + pt.DownBps; sp > peakSpeedBps {
			peakSpeedBps = sp
		}
	}

	// Single query covering both trailing 30-day chart window and each node's active monthly cycle.
	d30Start := now.AddDate(0, 0, -29).Format("2006-01-02")
	fetchStart := d30Start
	for _, n := range nodes {
		if sd := hub.TrafficCycleStartDate(now, n.QuotaResetDay); sd < fetchStart {
			fetchStart = sd
		}
	}
	var nodeDaily []store.NodeTrafficDaily
	_ = rdb.
		Where("stat_date >= ? AND stat_date <= ?", fetchStart, endDate).
		Find(&nodeDaily).Error

	dayTotals := make(map[string]int64, 32)
	dayRx := make(map[string]int64, 32)
	dayTx := make(map[string]int64, 32)
	dayProxy := make(map[string]int64, 32)
	dayChain := make(map[string]int64, 32)
	dayOther := make(map[string]int64, 32)
	dayPeak := make(map[string]int64, 32)
	nodePeriodBytes := make(map[uint]int64, len(nodes))
	nodePeriodProxy := make(map[uint]int64, len(nodes))
	nodePeriodChain := make(map[uint]int64, len(nodes))
	nodePeriodOther := make(map[uint]int64, len(nodes))
	var periodUsedBytes, periodProxyBytes, periodChainBytes, periodOtherBytes int64
	for _, nd := range nodeDaily {
		if nd.StatDate < d30Start {
			continue
		}
		bytesVal := effectiveNICBytes(nd)
		otherVal := bytesVal - nd.ProxyTotalBytes - nd.ChainTotalBytes
		if otherVal < 0 {
			otherVal = 0
		}
		dayTotals[nd.StatDate] += bytesVal
		dayRx[nd.StatDate] += nd.NICRxBytes
		dayTx[nd.StatDate] += nd.NICTxBytes
		dayProxy[nd.StatDate] += nd.ProxyTotalBytes
		dayChain[nd.StatDate] += nd.ChainTotalBytes
		dayOther[nd.StatDate] += otherVal
		if nd.PeakSpeedBps > dayPeak[nd.StatDate] {
			dayPeak[nd.StatDate] = nd.PeakSpeedBps
		}
		if nd.StatDate >= startDate && nd.StatDate <= endDate {
			periodUsedBytes += bytesVal
			periodProxyBytes += nd.ProxyTotalBytes
			periodChainBytes += nd.ChainTotalBytes
			periodOtherBytes += otherVal
			nodePeriodBytes[nd.NodeID] += bytesVal
			nodePeriodProxy[nd.NodeID] += nd.ProxyTotalBytes
			nodePeriodChain[nd.NodeID] += nd.ChainTotalBytes
			nodePeriodOther[nd.NodeID] += otherVal
		}
	}

	type dailyPoint struct {
		Date         string `json:"date"`
		Bytes        int64  `json:"bytes"`
		Avg7Bytes    int64  `json:"avg7_bytes"`
		RxBytes      int64  `json:"rx_bytes"`
		TxBytes      int64  `json:"tx_bytes"`
		ProxyBytes   int64  `json:"proxy_bytes"`
		ChainBytes   int64  `json:"chain_bytes"`
		OtherBytes   int64  `json:"other_bytes"`
		PeakSpeedBps int64  `json:"peak_speed_bps"`
	}
	dailySeries := make([]dailyPoint, 0, 30)
	for i := 29; i >= 0; i-- {
		d := now.AddDate(0, 0, -i).Format("2006-01-02")
		dailySeries = append(dailySeries, dailyPoint{
			Date:         d,
			Bytes:        dayTotals[d],
			RxBytes:      dayRx[d],
			TxBytes:      dayTx[d],
			ProxyBytes:   dayProxy[d],
			ChainBytes:   dayChain[d],
			OtherBytes:   dayOther[d],
			PeakSpeedBps: dayPeak[d],
		})
	}
	for i := range dailySeries {
		var sum int64
		cnt := 0
		for j := maxInt(0, i-6); j <= i; j++ {
			sum += dailySeries[j].Bytes
			cnt++
		}
		if cnt > 0 {
			dailySeries[i].Avg7Bytes = sum / int64(cnt)
		}
	}

	// Top users & top nodes in selected window (strictly scoped to startDate..endDate).
	var userDaily []store.TrafficDaily
	_ = a.store.ReadDB().WithContext(ctx).
		Where("stat_date >= ? AND stat_date <= ?", startDate, endDate).
		Find(&userDaily).Error

	userUp := map[uint]int64{}
	userDown := map[uint]int64{}
	userBilled := map[uint]int64{}
	inbBytes := map[uint]int64{}
	var periodUserRawBytes, periodNodeBytes int64
	for _, td := range userDaily {
		raw := td.RawUpBytes + td.RawDownBytes
		userUp[td.UserID] += td.RawUpBytes
		userDown[td.UserID] += td.RawDownBytes
		userBilled[td.UserID] += td.BilledBytes
		inbBytes[td.InboundID] += raw
		periodUserRawBytes += raw
	}

	userMap := map[uint]store.User{}
	var overLimitUsers, expiringUsers int
	var alerts []map[string]any
	for _, u := range users {
		userMap[u.ID] = u
		limit := u.EffectiveTrafficLimit()
		if limit > 0 && u.TrafficUsedBytes >= limit {
			overLimitUsers++
			alerts = append(alerts, map[string]any{
				"severity": "high",
				"kind":     "user_over_limit",
				"title":    "用户流量超额已停用",
				"detail":   u.Username,
			})
		}
		if u.ExpireAt != nil {
			remDays := int(math.Ceil(u.ExpireAt.Sub(now).Hours() / 24.0))
			if remDays >= 0 && remDays <= 7 {
				expiringUsers++
				alerts = append(alerts, map[string]any{
					"severity": "medium",
					"kind":     "user_expiring",
					"title":    "用户 7 天内到期",
					"detail":   u.Username,
					"days":     remDays,
				})
			}
		}
	}

	// Detect historical traffic generated by users that have since been deleted so totals stay transparent.
	var deletedUserUp, deletedUserDown, deletedUserTotal int64
	for uid, up := range userUp {
		if _, exists := userMap[uid]; !exists {
			down := userDown[uid]
			deletedUserUp += up
			deletedUserDown += down
			deletedUserTotal += up + down
		}
	}

	type topUserRow struct {
		UserID      uint   `json:"user_id"`
		Username    string `json:"username"`
		UpBytes     int64  `json:"up_bytes"`
		DownBytes   int64  `json:"down_bytes"`
		Total       int64  `json:"total_bytes"`
		BilledBytes int64  `json:"billed_bytes"`
		Deleted     bool   `json:"deleted,omitempty"`
	}
	topUsers := make([]topUserRow, 0, len(users)+1)
	for _, u := range users {
		rawTot := userUp[u.ID] + userDown[u.ID]
		billed := userBilled[u.ID]
		topUsers = append(topUsers, topUserRow{
			UserID:      u.ID,
			Username:    u.Username,
			UpBytes:     userUp[u.ID],
			DownBytes:   userDown[u.ID],
			Total:       rawTot,
			BilledBytes: billed,
		})
	}
	if deletedUserTotal > 0 {
		topUsers = append(topUsers, topUserRow{
			UserID:    0,
			Username:  "已删除/历史用户",
			UpBytes:   deletedUserUp,
			DownBytes: deletedUserDown,
			Total:     deletedUserTotal,
			Deleted:   true,
		})
	}
	sort.Slice(topUsers, func(i, j int) bool {
		if topUsers[i].Total != topUsers[j].Total {
			return topUsers[i].Total > topUsers[j].Total
		}
		return topUsers[i].Username < topUsers[j].Username
	})
	if len(topUsers) > 8 {
		topUsers = topUsers[:8]
	}

	nodeNameByID := map[uint]string{}
	nodeRegionByID := map[uint]string{}
	for _, n := range nodes {
		nodeNameByID[n.ID] = n.Name
		nodeRegionByID[n.ID] = n.RegionCode
	}

	type topNodeRow struct {
		InboundID  uint   `json:"inbound_id"`
		Name       string `json:"name"`
		Protocol   string `json:"protocol"`
		ServerName string `json:"server_name"`
		RegionCode string `json:"region_code"`
		Bytes      int64  `json:"bytes"`
	}
	inbMap := make(map[uint]struct{}, len(inbounds))
	topNodes := make([]topNodeRow, 0, len(inbounds)+1)
	for _, inb := range inbounds {
		inbMap[inb.ID] = struct{}{}
		b := inbBytes[inb.ID]
		periodNodeBytes += b
		topNodes = append(topNodes, topNodeRow{
			InboundID:  inb.ID,
			Name:       inb.Name,
			Protocol:   inb.Protocol,
			ServerName: nodeNameByID[inb.NodeID],
			RegionCode: nodeRegionByID[inb.NodeID],
			Bytes:      b,
		})
	}
	var deletedInbBytes int64
	for iid, b := range inbBytes {
		if _, exists := inbMap[iid]; !exists {
			deletedInbBytes += b
			periodNodeBytes += b
		}
	}
	if deletedInbBytes > 0 {
		topNodes = append(topNodes, topNodeRow{
			InboundID:  0,
			Name:       "已删除入站节点",
			Protocol:   "HISTORICAL",
			ServerName: "历史记录",
			Bytes:      deletedInbBytes,
		})
	}
	sort.Slice(topNodes, func(i, j int) bool {
		if topNodes[i].Bytes != topNodes[j].Bytes {
			return topNodes[i].Bytes > topNodes[j].Bytes
		}
		return topNodes[i].Name < topNodes[j].Name
	})
	if len(topNodes) > 8 {
		topNodes = topNodes[:8]
	}

	// Server status with cycle-elapsed tick & cycle-accurate quota ratio (reuses single nodeDaily query).
	cycleTraffic := hub.ComputeNodesCycleTrafficFromRows(nodes, nodeDaily, now)
	var limitedQuotaSum, limitedUsedSum int64
	serverStatuses := make([]map[string]any, 0, len(nodes))
	serverDest := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		periodUsed := nodePeriodBytes[n.ID]
		cycleUsed := cycleTraffic[n.ID].Used
		elapsedPct := computeCycleElapsedPct(now, n.QuotaResetDay)
		var quotaPct float64
		status := "normal"
		if n.MonthlyQuotaBytes > 0 {
			limitedQuotaSum += n.MonthlyQuotaBytes
			limitedUsedSum += cycleUsed
			quotaPct = math.Min(100, float64(cycleUsed)/float64(n.MonthlyQuotaBytes)*100.0)
			if quotaPct > elapsedPct*1.2 && quotaPct > 15 {
				status = "fast"
			}
			if elapsedPct > 5 && (quotaPct/elapsedPct)*100.0 >= 100.0 {
				status = "exhaust_early"
				alerts = append(alerts, map[string]any{
					"severity": "high",
					"kind":     "server_quota_early",
					"title":    "服务器配额预计提前用完",
					"detail":   n.Name,
				})
			}
		}
		var downBps int64
		online := false
		if st, ok := liveMap[n.ID]; ok && st.Online {
			online = true
			downBps = st.LastTelemetry.NetDownBps
		} else {
			alerts = append(alerts, map[string]any{
				"severity": "high",
				"kind":     "server_offline",
				"title":    "服务器 Agent 离线",
				"detail":   n.Name,
			})
		}
		serverStatuses = append(serverStatuses, map[string]any{
			"node_id":             n.ID,
			"name":                n.Name,
			"region_code":         n.RegionCode,
			"online":              online,
			"down_bps":            downBps,
			"used_bytes":          cycleUsed,
			"monthly_quota_bytes": n.MonthlyQuotaBytes,
			"quota_pct":           math.Round(quotaPct*10) / 10,
			"elapsed_pct":         math.Round(elapsedPct*10) / 10,
			"pace_status":         status,
		})
		serverDest = append(serverDest, map[string]any{
			"node_id":     n.ID,
			"name":        n.Name,
			"bytes":       periodUsed,
			"proxy_bytes": nodePeriodProxy[n.ID],
			"chain_bytes": nodePeriodChain[n.ID],
			"other_bytes": nodePeriodOther[n.ID],
		})
	}
	sort.Slice(serverDest, func(i, j int) bool {
		return serverDest[i]["bytes"].(int64) > serverDest[j]["bytes"].(int64)
	})

	var limitedQuotaPct float64
	if limitedQuotaSum > 0 {
		limitedQuotaPct = math.Round(float64(limitedUsedSum)/float64(limitedQuotaSum)*1000) / 10
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"kpi": map[string]any{
			"period_used_bytes":  periodUsedBytes,
			"period_proxy_bytes": periodProxyBytes,
			"period_chain_bytes": periodChainBytes,
			"period_other_bytes": periodOtherBytes,
			"period_user_bytes":  periodUserRawBytes,
			"period_node_bytes":  periodNodeBytes,
			"deleted_user_bytes": deletedUserTotal,
			"counted_servers":    len(nodes),
			"live_up_bps":        totalUpBps,
			"live_down_bps":      totalDownBps,
			"peak_speed_bps":     peakSpeedBps,
			"online_users":       onlineUsers,
			"active_conns":       totalConns,
			"online_ips":         onlineIPSet,
			"online_servers":     onlineServers,
			"total_servers":      len(nodes),
			"limited_quota_pct":  limitedQuotaPct,
			"over_limit_users":   overLimitUsers,
			"expiring_users":     expiringUsers,
			"total_users":        len(users),
		},
		"daily_30d":         dailySeries,
		"live_speed_series": globalSpeedBuf,
		"top_users":         topUsers,
		"top_nodes":         topNodes,
		"server_dest":       serverDest,
		"alerts":            alerts,
		"server_statuses":   serverStatuses,
	})
}

// HandleUsersAnalytics serves GET /api/analytics/users?range=today|week|month.
func (a *AnalyticsHandler) HandleUsersAnalytics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now().UTC()
	startDate, endDate := dateWindowForRange(r.URL.Query().Get("range"), now)

	var users []store.User
	_ = a.store.ReadDB().WithContext(ctx).Preload("Plan").Order("id asc").Find(&users).Error

	d30Start := now.AddDate(0, 0, -29).Format("2006-01-02")
	var daily []store.TrafficDaily
	_ = a.store.ReadDB().WithContext(ctx).Where("stat_date >= ? AND stat_date <= ?", d30Start, endDate).Find(&daily).Error

	dauSets := map[string]map[uint]struct{}{}
	userUp := map[uint]int64{}
	userDown := map[uint]int64{}
	for _, d := range daily {
		if d.RawUpBytes+d.RawDownBytes > 0 {
			if dauSets[d.StatDate] == nil {
				dauSets[d.StatDate] = map[uint]struct{}{}
			}
			dauSets[d.StatDate][d.UserID] = struct{}{}
		}
		if d.StatDate >= startDate && d.StatDate <= endDate {
			userUp[d.UserID] += d.RawUpBytes
			userDown[d.UserID] += d.RawDownBytes
		}
	}

	dau30 := make([]map[string]any, 0, 30)
	for i := 29; i >= 0; i-- {
		dt := now.AddDate(0, 0, -i).Format("2006-01-02")
		dau30 = append(dau30, map[string]any{"date": dt, "count": len(dauSets[dt])})
	}

	liveMap, _ := a.hub.LiveSummarySnapshot(false)
	liveByUser := map[uint]struct {
		up, down   int64
		conns, ips int
	}{}
	for _, st := range liveMap {
		if !st.Online {
			continue
		}
		for uid, us := range st.UserSpeeds {
			cur := liveByUser[uid]
			cur.up += us.UpBps
			cur.down += us.DownBps
			cur.conns += us.ActiveConns
			cur.ips += us.OnlineIPs
			liveByUser[uid] = cur
		}
	}

	buckets := map[string]int{"0-20%": 0, "20-50%": 0, "50-80%": 0, "80-100%": 0, "超额": 0, "不限流量": 0}
	planCounts := map[string]int{}
	planUsage := map[string]int64{}
	planPeriodUsage := map[string]int64{}
	var totalBilled, totalPeriodUserBytes int64
	var overCnt, nearCnt, exp7Cnt, expiredCnt int

	rows := make([]map[string]any, 0, len(users))
	for _, u := range users {
		limit := u.EffectiveTrafficLimit()
		pBytes := userUp[u.ID] + userDown[u.ID]
		totalBilled += u.TrafficUsedBytes
		totalPeriodUserBytes += pBytes
		planCounts[u.Plan.Name]++
		planUsage[u.Plan.Name] += u.TrafficUsedBytes
		planPeriodUsage[u.Plan.Name] += pBytes

		if limit > 0 {
			pct := float64(u.TrafficUsedBytes) / float64(limit) * 100.0
			switch {
			case pct >= 100:
				buckets["超额"]++
				overCnt++
			case pct >= 80:
				buckets["80-100%"]++
				nearCnt++
			case pct >= 50:
				buckets["50-80%"]++
			case pct >= 20:
				buckets["20-50%"]++
			default:
				buckets["0-20%"]++
			}
		} else {
			buckets["不限流量"]++
		}
		if u.ExpireAt != nil {
			rem := u.ExpireAt.Sub(now)
			if rem < 0 {
				expiredCnt++
			} else if rem <= 7*24*time.Hour {
				exp7Cnt++
			}
		}

		lv := liveByUser[u.ID]
		rows = append(rows, map[string]any{
			"id":            u.ID,
			"username":      u.Username,
			"plan_name":     u.Plan.Name,
			"up_bytes":      userUp[u.ID],
			"down_bytes":    userDown[u.ID],
			"used_bytes":    u.TrafficUsedBytes,
			"limit_bytes":   limit,
			"live_up_bps":   lv.up,
			"live_down_bps": lv.down,
			"conns":         lv.conns,
			"online_ips":    lv.ips,
			"online":        lv.conns > 0,
			"expire_at":     u.ExpireAt,
			"enabled":       u.Enabled,
		})
	}

	var avgBytes int64
	if len(users) > 0 {
		avgBytes = totalBilled / int64(len(users))
	}

	planDist := make([]map[string]any, 0, len(planCounts))
	for name, cnt := range planCounts {
		planDist = append(planDist, map[string]any{
			"name":         name,
			"users":        cnt,
			"bytes":        planUsage[name],
			"period_bytes": planPeriodUsage[name],
		})
	}
	sort.Slice(planDist, func(i, j int) bool {
		bi, bj := planDist[i]["bytes"].(int64), planDist[j]["bytes"].(int64)
		if bi != bj {
			return bi > bj
		}
		ui, uj := planDist[i]["users"].(int), planDist[j]["users"].(int)
		if ui != uj {
			return ui > uj
		}
		return planDist[i]["name"].(string) < planDist[j]["name"].(string)
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"kpi": map[string]any{
			"total_users":        len(users),
			"today_active":       len(dauSets[endDate]),
			"avg_bytes":          avgBytes,
			"total_billed_bytes": totalBilled,
			"period_total_bytes": totalPeriodUserBytes,
			"over_limit":         overCnt,
			"near_limit":         nearCnt,
			"expiring_7d":        exp7Cnt,
			"expired_count":      expiredCnt,
		},
		"quota_buckets": buckets,
		"plan_dist":     planDist,
		"dau_30d":       dau30,
		"users":         rows,
	})
}

// HandleNodesAnalytics serves GET /api/analytics/nodes?range=today|week|month.
func (a *AnalyticsHandler) HandleNodesAnalytics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now().UTC()
	startDate, endDate := dateWindowForRange(r.URL.Query().Get("range"), now)

	var nodes []store.Node
	var inbounds []store.Inbound
	_ = a.store.ReadDB().WithContext(ctx).Find(&nodes).Error
	_ = a.store.ReadDB().WithContext(ctx).Order("sort_order asc, id asc").Find(&inbounds).Error

	nodeMap := map[uint]store.Node{}
	for _, n := range nodes {
		nodeMap[n.ID] = n
	}

	var daily []store.TrafficDaily
	_ = a.store.ReadDB().WithContext(ctx).Where("stat_date >= ? AND stat_date <= ?", startDate, endDate).Find(&daily).Error
	inbUp := map[uint]int64{}
	inbDown := map[uint]int64{}
	for _, d := range daily {
		inbUp[d.InboundID] += d.RawUpBytes
		inbDown[d.InboundID] += d.RawDownBytes
	}

	protoCount := map[string]int{}
	protoBytes := map[string]int64{}
	var busiestName string
	var busiestBytes, periodTotalBytes int64
	activeInbCount := 0

	rows := make([]map[string]any, 0, len(inbounds))
	for _, inb := range inbounds {
		tot := inbUp[inb.ID] + inbDown[inb.ID]
		periodTotalBytes += tot
		p := strings.ToUpper(inb.Protocol)
		protoCount[p]++
		protoBytes[p] += tot
		if tot > 0 {
			activeInbCount++
		}
		if tot > busiestBytes {
			busiestBytes = tot
			busiestName = inb.Name
		}
		srv := nodeMap[inb.NodeID]
		rows = append(rows, map[string]any{
			"id":            inb.ID,
			"name":          inb.Name,
			"server_name":   srv.Name,
			"region_code":   srv.RegionCode,
			"protocol":      p,
			"entry_ip_mode": inb.EntryIPMode,
			"exit_ip_mode":  inb.ExitIPMode,
			"up_bytes":      inbUp[inb.ID],
			"down_bytes":    inbDown[inb.ID],
			"total_bytes":   tot,
			"enabled":       inb.Enabled,
		})
	}

	protoDist := make([]map[string]any, 0, len(protoCount))
	for p, cnt := range protoCount {
		protoDist = append(protoDist, map[string]any{"protocol": p, "count": cnt, "bytes": protoBytes[p]})
	}
	sort.Slice(protoDist, func(i, j int) bool {
		bi, bj := protoDist[i]["bytes"].(int64), protoDist[j]["bytes"].(int64)
		if bi != bj {
			return bi > bj
		}
		ci, cj := protoDist[i]["count"].(int), protoDist[j]["count"].(int)
		if ci != cj {
			return ci > cj
		}
		return protoDist[i]["protocol"].(string) < protoDist[j]["protocol"].(string)
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"kpi": map[string]any{
			"total_nodes":        len(inbounds),
			"server_count":       len(nodes),
			"active_nodes":       activeInbCount,
			"busiest_name":       busiestName,
			"busiest_bytes":      busiestBytes,
			"period_total_bytes": periodTotalBytes,
		},
		"protocol_dist": protoDist,
		"nodes":         rows,
	})
}

// HandleServersAnalytics serves GET /api/analytics/servers (includes 45° quota slope & 60-day renewal calendar).
func (a *AnalyticsHandler) HandleServersAnalytics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now().UTC()

	var nodes []store.Node
	_ = a.store.ReadDB().WithContext(ctx).Order("id asc").Find(&nodes).Error

	cycleTraffic := hub.QueryNodesCycleTraffic(ctx, a.store, nodes, now)
	fxRates := hub.LoadFXRates(ctx, a.store)

	liveMap, _ := a.hub.LiveSummarySnapshot(false)
	var onlineCount, totalConns, tightCount int
	var totalUp, totalDown, totalUsed int64
	var thisMonthDueCNY, nextMonthDueCNY float64

	slopePoints := make([]map[string]any, 0, len(nodes))
	renewals := make([]map[string]any, 0, len(nodes))
	cards := make([]map[string]any, 0, len(nodes))

	for _, n := range nodes {
		used := cycleTraffic[n.ID].Used
		totalUsed += used
		elapsedPct := computeCycleElapsedPct(now, n.QuotaResetDay)
		var usedPct float64
		if n.MonthlyQuotaBytes > 0 {
			usedPct = math.Min(100, float64(used)/float64(n.MonthlyQuotaBytes)*100.0)
			if usedPct > elapsedPct && usedPct > 20 {
				tightCount++
			}
			slopePoints = append(slopePoints, map[string]any{
				"node_id":     n.ID,
				"name":        n.Name,
				"elapsed_pct": math.Round(elapsedPct*10) / 10,
				"used_pct":    math.Round(usedPct*10) / 10,
			})
		}

		val := hub.ComputeNodeAssetValuation(n, fxRates, now)
		rate := fxRates[strings.ToUpper(n.BillingCurrency)]
		if rate <= 0 {
			rate = 1.0
		}
		if val.ExpireDays != nil && *val.ExpireDays >= 0 && *val.ExpireDays <= 60 {
			remDays := *val.ExpireDays
			expShort := val.ExpireDate
			if len(expShort) >= 10 {
				expShort = expShort[5:10]
			}
			renewals = append(renewals, map[string]any{
				"node_id":     n.ID,
				"name":        n.Name,
				"days_left":   remDays,
				"expire_date": expShort,
				"currency":    n.BillingCurrency,
				"amount":      n.BillingAmount,
				"amount_cny":  math.Round(n.BillingAmount*rate*100) / 100,
			})
			if remDays <= 30 {
				thisMonthDueCNY += n.BillingAmount * rate
			} else {
				nextMonthDueCNY += n.BillingAmount * rate
			}
		}

		st := liveMap[n.ID]
		online := st != nil && st.Online
		var upBps, downBps int64
		var conns, oUsers int
		var speedHist []hub.LiveSpeedPoint
		if st != nil {
			if online {
				onlineCount++
				upBps = st.LastTelemetry.NetUpBps
				downBps = st.LastTelemetry.NetDownBps
				conns = st.LastTelemetry.ActiveConns
				oUsers = st.LastTelemetry.OnlineUsers
				totalUp += upBps
				totalDown += downBps
				totalConns += conns
			}
			speedHist = st.SpeedHistory
		}

		cards = append(cards, map[string]any{
			"id":                  n.ID,
			"name":                n.Name,
			"region_code":         n.RegionCode,
			"online":              online,
			"up_bps":              upBps,
			"down_bps":            downBps,
			"used_bytes":          used,
			"monthly_quota_bytes": n.MonthlyQuotaBytes,
			"used_pct":            math.Round(usedPct*10) / 10,
			"elapsed_pct":         math.Round(elapsedPct*10) / 10,
			"reset_day":           n.QuotaResetDay,
			"conns":               conns,
			"online_users":        oUsers,
			"billing_currency":    n.BillingCurrency,
			"billing_amount":      n.BillingAmount,
			"billing_expire_at":   n.BillingExpireAt,
			"speed_history":       speedHist,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"kpi": map[string]any{
			"online_servers": onlineCount,
			"total_servers":  len(nodes),
			"total_up_bps":   totalUp,
			"total_down_bps": totalDown,
			"period_used":    totalUsed,
			"tight_servers":  tightCount,
			"active_conns":   totalConns,
			"this_month_cny": math.Round(thisMonthDueCNY*100) / 100,
			"next_month_cny": math.Round(nextMonthDueCNY*100) / 100,
		},
		"slope_points": slopePoints,
		"renewals_60d": renewals,
		"servers":      cards,
	})
}

// HandleTrafficDetail serves GET /api/analytics/detail?from=YYYY-MM-DD&to=YYYY-MM-DD
// powering 3-layer NIC vs Proxy vs Chain vs System Other reconciliation and 7-day burn-rate forecasts.
func (a *AnalyticsHandler) HandleTrafficDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now().UTC()
	todayStr := now.Format("2006-01-02")
	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	if len(from) != 10 {
		from = now.AddDate(0, 0, -29).Format("2006-01-02")
	}
	if len(to) != 10 {
		to = todayStr
	}

	var nodes []store.Node
	_ = a.store.ReadDB().WithContext(ctx).Order("id asc").Find(&nodes).Error

	var nds []store.NodeTrafficDaily
	_ = a.store.ReadDB().WithContext(ctx).Where("stat_date >= ? AND stat_date <= ?", from, to).Find(&nds).Error

	cycleTraffic := hub.QueryNodesCycleTraffic(ctx, a.store, nodes, now)

	var nicTotal, proxyTotal, chainTotal int64
	type dayAgg struct {
		Date       string `json:"date"`
		ProxyBytes int64  `json:"proxy_bytes"`
		ChainBytes int64  `json:"chain_bytes"`
		OtherBytes int64  `json:"other_bytes"`
	}
	dayMap := map[string]*dayAgg{}
	nodeTotals := map[uint][3]int64{} // [nic, proxy, chain]
	node7dSum := map[uint]int64{}
	d7Start := now.AddDate(0, 0, -6).Format("2006-01-02")
	coversRecent7 := from <= d7Start && to >= todayStr

	for _, nd := range nds {
		nic := effectiveNICBytes(nd)
		other := nic - nd.ProxyTotalBytes - nd.ChainTotalBytes
		if other < 0 {
			other = 0
		}
		nicTotal += nic
		proxyTotal += nd.ProxyTotalBytes
		chainTotal += nd.ChainTotalBytes

		da, ok := dayMap[nd.StatDate]
		if !ok {
			da = &dayAgg{Date: nd.StatDate}
			dayMap[nd.StatDate] = da
		}
		da.ProxyBytes += nd.ProxyTotalBytes
		da.ChainBytes += nd.ChainTotalBytes
		da.OtherBytes += other

		nt := nodeTotals[nd.NodeID]
		nt[0] += nic
		nt[1] += nd.ProxyTotalBytes
		nt[2] += nd.ChainTotalBytes
		nodeTotals[nd.NodeID] = nt

		if coversRecent7 && nd.StatDate >= d7Start && nd.StatDate <= todayStr {
			node7dSum[nd.NodeID] += nic
		}
	}

	// Ensure 7-day burn-rate forecast always uses real trailing 7 days even when user filters a historical window.
	if !coversRecent7 {
		var nds7 []store.NodeTrafficDaily
		_ = a.store.ReadDB().WithContext(ctx).
			Where("stat_date >= ? AND stat_date <= ?", d7Start, todayStr).
			Find(&nds7).Error
		for _, nd := range nds7 {
			node7dSum[nd.NodeID] += effectiveNICBytes(nd)
		}
	}

	otherTotal := nicTotal - proxyTotal - chainTotal
	if otherTotal < 0 {
		otherTotal = 0
	}

	dailyStacked := make([]dayAgg, 0, len(dayMap))
	for _, v := range dayMap {
		dailyStacked = append(dailyStacked, *v)
	}
	sort.Slice(dailyStacked, func(i, j int) bool { return dailyStacked[i].Date < dailyStacked[j].Date })

	var totalQuotaRemain, totalQuotaCap int64
	forecasts := make([]map[string]any, 0, len(nodes))
	serverRows := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		nt := nodeTotals[n.ID]
		nOther := nt[0] - nt[1] - nt[2]
		if nOther < 0 {
			nOther = 0
		}
		avg7 := node7dSum[n.ID] / 7
		daysToReset := daysUntilResetDay(now, n.QuotaResetDay)

		if n.MonthlyQuotaBytes > 0 {
			cycleUsed := cycleTraffic[n.ID].Used
			rem := n.MonthlyQuotaBytes - cycleUsed
			if rem < 0 {
				rem = 0
			}
			totalQuotaRemain += rem
			totalQuotaCap += n.MonthlyQuotaBytes

			var daysToExhaust int
			var earlyDays int
			if avg7 > 0 && rem > 0 {
				daysToExhaust = int(rem / avg7)
				if daysToExhaust < daysToReset {
					earlyDays = daysToReset - daysToExhaust
				}
			}
			forecasts = append(forecasts, map[string]any{
				"node_id":         n.ID,
				"name":            n.Name,
				"used_bytes":      cycleUsed,
				"remaining_bytes": rem,
				"quota_bytes":     n.MonthlyQuotaBytes,
				"avg7_daily":      avg7,
				"days_to_reset":   daysToReset,
				"days_to_exhaust": daysToExhaust,
				"early_days":      earlyDays,
			})
		}

		serverRows = append(serverRows, map[string]any{
			"node_id":     n.ID,
			"name":        n.Name,
			"nic_bytes":   nt[0],
			"proxy_bytes": nt[1],
			"chain_bytes": nt[2],
			"other_bytes": nOther,
			"quota_bytes": n.MonthlyQuotaBytes,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"from": from,
		"to":   to,
		"kpi": map[string]any{
			"nic_total_bytes":   nicTotal,
			"proxy_total_bytes": proxyTotal,
			"chain_total_bytes": chainTotal,
			"other_total_bytes": otherTotal,
			"quota_remaining":   totalQuotaRemain,
			"quota_capacity":    totalQuotaCap,
		},
		"daily_stacked": dailyStacked,
		"forecasts":     forecasts,
		"servers":       serverRows,
	})
}

func computeCycleElapsedPct(now time.Time, resetDay int) float64 {
	if resetDay < 1 || resetDay > 28 {
		resetDay = 1
	}
	day := now.Day()
	elapsed := day - resetDay
	if elapsed < 0 {
		elapsed += 30
	}
	pct := float64(elapsed) / 30.0 * 100.0
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func daysUntilResetDay(now time.Time, resetDay int) int {
	if resetDay < 1 || resetDay > 28 {
		resetDay = 1
	}
	next := time.Date(now.Year(), now.Month(), resetDay, 0, 0, 0, 0, time.UTC)
	if !next.After(now) {
		next = next.AddDate(0, 1, 0)
	}
	return int(math.Ceil(next.Sub(now).Hours() / 24.0))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
