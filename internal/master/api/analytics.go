package api

import (
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 流量页只读取快照，统计逻辑无需依赖在线连接 ---
type analyticsLiveSource interface {
	LiveDashboardSnapshot([]store.Node) hub.DashboardLive
	LiveNodeSnapshot(bool) map[uint]*hub.NodeLiveState
	LiveUserTotals() map[uint]protocol.UserLiveSpeed
}

// AnalyticsHandler aggregates SQLite daily ledgers and live Hub ring buffers for
// the complete 4-tab 流量信息 views and 3-layer 流量明细 reconciliation view.
type AnalyticsHandler struct {
	store *store.Store
	hub   analyticsLiveSource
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
	floor := hub.AdjustTrafficBytes(nd.ProxyTotalBytes, nd.ChainTotalBytes)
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
	var nodeDaily []store.NodeTrafficDaily
	var usage, entries periodUsage
	d30Start := now.AddDate(0, 0, -29).Format(time.DateOnly)
	err := rdb.Transaction(func(tx *gorm.DB) error {
		if err := readServerLedger(tx, now, d30Start, "", "", &nodes, &nodeDaily); err != nil {
			return err
		}
		if err := readAnalyticsUsers(tx, &users); err != nil {
			return err
		}
		if err := tx.Select("id, node_id, name, protocol").Order("id asc").Find(&inbounds).Error; err != nil {
			return err
		}
		usage, entries = userUsage(users), inboundUsage(inbounds)
		var row store.TrafficDaily
		return scanUsage(tx, startDate, endDate, "user_id, inbound_id", userTrafficSums, func() {
			usage.add(row.UserID, row)
			entries.add(row.InboundID, row)
		}, &row.UserID, &row.InboundID, &row.RawUpBytes, &row.RawDownBytes, &row.BilledBytes)
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取流量概览失败")
		return
	}

	live := a.hub.LiveDashboardSnapshot(nodes)
	var peakSpeedBps int64
	for _, pt := range live.SpeedHistory {
		peakSpeedBps = max(peakSpeedBps, pt.UpBps+pt.DownBps)
	}

	// --- 按日期合并同一行的流量、方向和峰值，避免反复查找多个映射 ---
	type dayUsage struct {
		serverBytes
		rx, tx, peak int64
	}
	days := make(map[string]dayUsage, 32)
	servers := newServerUsage(nodes)
	for _, nd := range nodeDaily {
		if nd.StatDate < d30Start {
			continue
		}
		bytesVal := effectiveNICBytes(nd)
		day := days[nd.StatDate]
		day.add(nd, bytesVal)
		rx, tx := nd.NICDirections()
		day.rx = hub.AdjustTrafficBytes(day.rx, rx)
		day.tx = hub.AdjustTrafficBytes(day.tx, tx)
		day.peak = max(day.peak, nd.PeakSpeedBps)
		days[nd.StatDate] = day
		if nd.StatDate >= startDate && nd.StatDate <= endDate {
			servers.add(nd, bytesVal)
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
		day := days[d]
		dailySeries = append(dailySeries, dailyPoint{
			Date: d, Bytes: day.nic, RxBytes: day.rx, TxBytes: day.tx,
			ProxyBytes: day.proxy, ChainBytes: day.chain, OtherBytes: day.other, PeakSpeedBps: day.peak,
		})
	}
	for i := range dailySeries {
		var sum byteSum
		for j := max(0, i-6); j <= i; j++ {
			sum.add(dailySeries[j].Bytes)
		}
		dailySeries[i].Avg7Bytes = sum.average(uint64(min(i+1, 7)))
	}

	// --- 流量查看权限保留总数，账号和节点明细沿用各自的查看权限。 ---
	showUsers := canView(r, "users")
	showNodes := canView(r, "nodes")
	showServers := canView(r, "servers")
	var overLimitUsers, expiringUsers int
	var alerts []map[string]any
	for _, u := range users {
		limit := u.EffectiveTrafficLimit()
		if limit > 0 && u.TrafficUsedBytes >= limit {
			overLimitUsers++
			if showUsers {
				alerts = append(alerts, map[string]any{
					"severity": "high",
					"kind":     "user_over_limit",
					"title":    "用户流量超额已停用",
					"detail":   u.Username,
				})
			}
		}
		if u.ExpireAt != nil && !u.ExpiredAt(now) {
			remDays := int(math.Ceil(u.ExpireAt.Sub(now).Hours() / 24.0))
			if remDays >= 0 && remDays <= 7 {
				expiringUsers++
				if showUsers {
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
	topUsers := []topUserRow{}
	if showUsers {
		topUsers = make([]topUserRow, 0, len(users)+1)
		for _, u := range users {
			v := usage.current[u.ID]
			topUsers = append(topUsers, topUserRow{
				UserID: u.ID, Username: u.Username, UpBytes: v.up, DownBytes: v.down,
				Total: v.raw(), BilledBytes: v.billed,
			})
		}
		if v := usage.historical; v.raw() > 0 || v.billed > 0 {
			topUsers = append(topUsers, topUserRow{
				Username: "已删除/历史用户", Deleted: true, UpBytes: v.up, DownBytes: v.down,
				Total: v.raw(), BilledBytes: v.billed,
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
	}

	type topNodeRow struct {
		InboundID  uint   `json:"inbound_id"`
		Name       string `json:"name"`
		Protocol   string `json:"protocol"`
		ServerName string `json:"server_name"`
		RegionCode string `json:"region_code"`
		Bytes      int64  `json:"bytes"`
	}
	topNodes := []topNodeRow{}
	if showNodes {
		nodeNameByID := map[uint]string{}
		nodeRegionByID := map[uint]string{}
		if showServers {
			for _, n := range nodes {
				nodeNameByID[n.ID] = n.Name
				nodeRegionByID[n.ID] = n.RegionCode
			}
		}
		topNodes = make([]topNodeRow, 0, len(inbounds)+1)
		for _, inb := range inbounds {
			b := entries.current[inb.ID].raw()
			topNodes = append(topNodes, topNodeRow{
				InboundID:  inb.ID,
				Name:       inb.Name,
				Protocol:   inb.Protocol,
				ServerName: nodeNameByID[inb.NodeID],
				RegionCode: nodeRegionByID[inb.NodeID],
				Bytes:      b,
			})
		}
		if deletedInbBytes := entries.historical.raw(); deletedInbBytes > 0 {
			topNodes = append(topNodes, topNodeRow{
				InboundID:  0,
				Name:       historicalInbound,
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
	}

	// Server status with cycle-elapsed tick & cycle-accurate quota ratio (reuses single nodeDaily query).
	cycleTraffic := hub.ComputeNodesCycleTrafficFromRows(nodes, nodeDaily, now)
	var limitedQuotaSum, limitedUsedSum float64
	serverStatuses := make([]map[string]any, 0, len(nodes))
	serverDest := []map[string]any{}
	for _, n := range nodes {
		cycleUsed := cycleTraffic[n.ID].Used
		elapsedPct := computeCycleElapsedPct(now, n.QuotaResetDay)
		var quotaPct float64
		status := "normal"
		if n.MonthlyQuotaBytes > 0 {
			limitedQuotaSum += float64(n.MonthlyQuotaBytes)
			limitedUsedSum += float64(cycleUsed)
			quotaPct = math.Min(100, float64(cycleUsed)/float64(n.MonthlyQuotaBytes)*100.0)
			status = quotaPace(quotaPct, elapsedPct, cycleUsed >= n.MonthlyQuotaBytes)
			if showServers && (status == "exhaust_early" || status == "exhausted") {
				title := "服务器配额预计提前用完"
				if status == "exhausted" {
					title = "服务器配额已耗尽"
				}
				alerts = append(alerts, map[string]any{
					"severity": "high",
					"kind":     "server_quota_early",
					"title":    title,
					"detail":   n.Name,
				})
			}
		}
		if !showServers {
			continue
		}
		downBps, online := live.OnlineDownBps[n.ID]
		if !online {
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
	}
	if showServers {
		serverDest = servers.rows(nodes, false)
		sort.Slice(serverDest, func(i, j int) bool {
			return serverDest[i]["bytes"].(int64) > serverDest[j]["bytes"].(int64)
		})
	}

	var limitedQuotaPct float64
	if limitedQuotaSum > 0 {
		limitedQuotaPct = math.Round(limitedUsedSum/limitedQuotaSum*1000) / 10
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"kpi": map[string]any{
			"period_used_bytes":         servers.all.nic,
			"period_proxy_bytes":        servers.all.proxy,
			"period_chain_bytes":        servers.all.chain,
			"period_other_bytes":        servers.all.other,
			"period_user_bytes":         usage.all.raw(),
			"period_billed_bytes":       usage.all.billed,
			"period_node_bytes":         entries.all.raw(),
			"deleted_inbound_bytes":     entries.historical.raw(),
			"deleted_server_bytes":      servers.historical.nic,
			"deleted_user_bytes":        usage.historical.raw(),
			"deleted_user_billed_bytes": usage.historical.billed,
			"counted_servers":           len(nodes),
			"live_up_bps":               live.UpBps,
			"live_down_bps":             live.DownBps,
			"peak_speed_bps":            peakSpeedBps,
			"online_users":              live.OnlineUsers,
			"active_conns":              live.ActiveConns,
			"online_ips":                live.OnlineIPs,
			"online_servers":            len(live.OnlineDownBps),
			"total_servers":             len(nodes),
			"limited_quota_pct":         limitedQuotaPct,
			"over_limit_users":          overLimitUsers,
			"expiring_users":            expiringUsers,
			"total_users":               len(users),
		},
		"daily_30d":         dailySeries,
		"live_speed_series": live.SpeedHistory,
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
	var usage periodUsage
	dauCounts := make(map[string]int, 30)
	d30Start := now.AddDate(0, 0, -29).Format(time.DateOnly)
	err := a.store.ReadDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := readAnalyticsUsers(tx, &users); err != nil {
			return err
		}
		usage = userUsage(users)
		var row store.TrafficDaily
		return scanUsage(tx, d30Start, endDate, "stat_date, user_id", userTrafficSums, func() {
			// --- 日活固定统计近 30 天，流量只取选定区间 ---
			if row.RawUpBytes > 0 || row.RawDownBytes > 0 {
				dauCounts[row.StatDate]++
			}
			if row.StatDate >= startDate {
				usage.add(row.UserID, row)
			}
		}, &row.StatDate, &row.UserID, &row.RawUpBytes, &row.RawDownBytes, &row.BilledBytes)
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取用户流量统计失败")
		return
	}

	dau30 := make([]map[string]any, 0, 30)
	for i := 29; i >= 0; i-- {
		dt := now.AddDate(0, 0, -i).Format("2006-01-02")
		dau30 = append(dau30, map[string]any{"date": dt, "count": dauCounts[dt]})
	}

	liveByUser := a.hub.LiveUserTotals()

	buckets := map[string]int{"0-20%": 0, "20-50%": 0, "50-80%": 0, "80-100%": 0, "超额": 0, "不限流量": 0}
	planCounts := map[string]int{}
	planUsage := map[string]int64{}
	planPeriodUsage := map[string]int64{}
	var totalBilled byteSum
	var overCnt, nearCnt, exp7Cnt, expiredCnt int

	rows := make([]map[string]any, 0, len(users))
	for _, u := range users {
		limit := u.EffectiveTrafficLimit()
		v := usage.current[u.ID]
		totalBilled.add(u.TrafficUsedBytes)
		planCounts[u.Plan.Name]++
		planUsage[u.Plan.Name] = hub.AdjustTrafficBytes(planUsage[u.Plan.Name], u.TrafficUsedBytes)
		planPeriodUsage[u.Plan.Name] = hub.AdjustTrafficBytes(planPeriodUsage[u.Plan.Name], v.raw())

		if limit > 0 {
			// --- 先除后乘，按整数向上取整，避免临界值被浮点数舍入到下一档 ---
			reached := func(pct int64) bool {
				return u.TrafficUsedBytes >= limit/100*pct+(limit%100*pct+99)/100
			}
			switch {
			case u.TrafficUsedBytes >= limit:
				buckets["超额"]++
				overCnt++
			case reached(80):
				buckets["80-100%"]++
				nearCnt++
			case reached(50):
				buckets["50-80%"]++
			case reached(20):
				buckets["20-50%"]++
			default:
				buckets["0-20%"]++
			}
		} else {
			buckets["不限流量"]++
		}
		if u.ExpireAt != nil {
			rem := u.ExpireAt.Sub(now)
			if u.ExpiredAt(now) {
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
			"up_bytes":      v.up,
			"down_bytes":    v.down,
			"used_bytes":    u.TrafficUsedBytes,
			"limit_bytes":   limit,
			"live_up_bps":   lv.UpBps,
			"live_down_bps": lv.DownBps,
			"conns":         lv.ActiveConns,
			"online_ips":    lv.OnlineIPs,
			"online":        lv.ActiveConns > 0,
			"expire_at":     u.ExpireAt,
			"enabled":       u.Enabled,
		})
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
			"total_users":               len(users),
			"today_active":              dauCounts[endDate],
			"avg_bytes":                 totalBilled.average(uint64(len(users))),
			"total_billed_bytes":        totalBilled.total(),
			"period_total_bytes":        usage.all.raw(),
			"period_billed_bytes":       usage.all.billed,
			"deleted_user_bytes":        usage.historical.raw(),
			"deleted_user_billed_bytes": usage.historical.billed,
			"over_limit":                overCnt,
			"near_limit":                nearCnt,
			"expiring_7d":               exp7Cnt,
			"expired_count":             expiredCnt,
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
	var entries periodUsage
	err := a.store.ReadDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Select("id", "name", "region_code").Find(&nodes).Error; err != nil {
			return err
		}
		if err := tx.Select("id", "node_id", "name", "protocol", "entry_ip_mode", "exit_ip_mode", "enabled").
			Order("sort_order asc, id asc").Find(&inbounds).Error; err != nil {
			return err
		}
		entries = inboundUsage(inbounds)
		var row store.TrafficDaily
		return scanUsage(tx, startDate, endDate, "inbound_id", rawTrafficSums, func() {
			entries.add(row.InboundID, row)
		}, &row.InboundID, &row.RawUpBytes, &row.RawDownBytes)
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取入站流量失败")
		return
	}
	nodeMap := make(map[uint]*store.Node, len(nodes))
	if canView(r, "servers") {
		for i := range nodes {
			nodeMap[nodes[i].ID] = &nodes[i]
		}
	}
	protoCount := map[string]int{}
	protoBytes := map[string]int64{}
	var busiestName string
	var busiestBytes int64
	activeInbCount := 0

	rows := make([]map[string]any, 0, len(inbounds)+1)
	for _, inb := range inbounds {
		amount := entries.current[inb.ID]
		tot := amount.raw()
		p := strings.ToUpper(inb.Protocol)
		protoCount[p]++
		protoBytes[p] = hub.AdjustTrafficBytes(protoBytes[p], tot)
		if tot > 0 {
			activeInbCount++
		}
		if tot > busiestBytes {
			busiestBytes = tot
			busiestName = inb.Name
		}
		var serverName, regionCode string
		if srv := nodeMap[inb.NodeID]; srv != nil {
			serverName, regionCode = srv.Name, srv.RegionCode
		}
		rows = append(rows, map[string]any{
			"id":            inb.ID,
			"name":          inb.Name,
			"server_name":   serverName,
			"region_code":   regionCode,
			"protocol":      p,
			"entry_ip_mode": inb.EntryIPMode,
			"exit_ip_mode":  inb.ExitIPMode,
			"up_bytes":      amount.up,
			"down_bytes":    amount.down,
			"total_bytes":   tot,
			"enabled":       inb.Enabled,
		})
	}

	protoDist := make([]map[string]any, 0, len(protoCount)+1)
	if hist := entries.historical; hist.raw() > 0 {
		rows = append(rows, map[string]any{
			"id": 0, "name": historicalInbound, "server_name": "历史记录", "protocol": "HISTORICAL",
			"up_bytes": hist.up, "down_bytes": hist.down, "total_bytes": hist.raw(), "enabled": false,
		})
		protoDist = append(protoDist, map[string]any{"protocol": "HISTORICAL", "count": 0, "bytes": hist.raw()})
	}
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
			"total_nodes":           len(inbounds),
			"server_count":          len(nodes),
			"active_nodes":          activeInbCount,
			"busiest_name":          busiestName,
			"busiest_bytes":         busiestBytes,
			"period_total_bytes":    entries.all.raw(),
			"deleted_inbound_bytes": entries.historical.raw(),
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
	var daily []store.NodeTrafficDaily
	err := a.store.ReadDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return readServerLedger(tx, now, now.Format(time.DateOnly), "", "", &nodes, &daily)
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取服务器用量失败")
		return
	}
	cycleTraffic := hub.ComputeNodesCycleTrafficFromRows(nodes, daily, now)
	fxRates := hub.LoadFXRates(ctx, a.store)

	liveMap := a.hub.LiveNodeSnapshot(true)
	var onlineCount, totalConns, tightCount int
	var totalUp, totalDown, totalUsed int64
	var thisMonthDueCNY, nextMonthDueCNY float64

	slopePoints := make([]map[string]any, 0, len(nodes))
	renewals := make([]map[string]any, 0, len(nodes))
	cards := make([]map[string]any, 0, len(nodes))

	for _, n := range nodes {
		used := cycleTraffic[n.ID].Used
		totalUsed = hub.AdjustTrafficBytes(totalUsed, used)
		elapsedPct := computeCycleElapsedPct(now, n.QuotaResetDay)
		var usedPct float64
		if n.MonthlyQuotaBytes > 0 {
			usedPct = math.Min(100, float64(used)/float64(n.MonthlyQuotaBytes)*100.0)
			if used >= n.MonthlyQuotaBytes || (usedPct > elapsedPct && usedPct > 20) {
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
	var nds []store.NodeTrafficDaily
	d7Start := now.AddDate(0, 0, -6).Format(time.DateOnly)
	err := a.store.ReadDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return readServerLedger(tx, now, d7Start, from, to, &nodes, &nds)
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取流量明细失败")
		return
	}
	cycleTraffic := hub.ComputeNodesCycleTrafficFromRows(nodes, nds, now)
	servers := newServerUsage(nodes)
	type dayAgg struct {
		Date       string `json:"date"`
		ProxyBytes int64  `json:"proxy_bytes"`
		ChainBytes int64  `json:"chain_bytes"`
		OtherBytes int64  `json:"other_bytes"`
	}
	dayMap := map[string]serverBytes{}
	node7dSum := recentNIC(nds, d7Start, todayStr)
	for _, nd := range nds {
		nic := effectiveNICBytes(nd)
		if nd.StatDate < from || nd.StatDate > to {
			continue
		}
		servers.add(nd, nic)
		day := dayMap[nd.StatDate]
		day.add(nd, nic)
		dayMap[nd.StatDate] = day
	}

	dailyStacked := make([]dayAgg, 0, len(dayMap))
	for date, v := range dayMap {
		dailyStacked = append(dailyStacked, dayAgg{Date: date, ProxyBytes: v.proxy, ChainBytes: v.chain, OtherBytes: v.other})
	}
	sort.Slice(dailyStacked, func(i, j int) bool { return dailyStacked[i].Date < dailyStacked[j].Date })

	showServers := canView(r, "servers")
	serverRows := []map[string]any{}
	if showServers {
		serverRows = servers.rows(nodes, true)
	}
	var totalQuotaRemain, totalQuotaCap int64
	forecasts := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		if n.MonthlyQuotaBytes > 0 {
			cycle := cycleTraffic[n.ID]
			rem := max(int64(0), n.MonthlyQuotaBytes-cycle.Used)
			totalQuotaRemain = hub.AdjustTrafficBytes(totalQuotaRemain, rem)
			totalQuotaCap = hub.AdjustTrafficBytes(totalQuotaCap, n.MonthlyQuotaBytes)
			if !showServers {
				continue
			}
			daysLeft := daysUntilResetDay(now, n.QuotaResetDay)
			forecast := forecastQuota(n, cycle, node7dSum[n.ID], daysLeft)
			forecasts = append(forecasts, map[string]any{
				"node_id":             n.ID,
				"name":                n.Name,
				"used_bytes":          cycle.Used,
				"remaining_bytes":     rem,
				"quota_bytes":         n.MonthlyQuotaBytes,
				"avg7_daily":          forecast.average,
				"days_to_reset":       math.Ceil(daysLeft),
				"days_to_exhaust":     forecast.daysToExhaust,
				"early_days":          forecast.earlyDays,
				"projected_add_bytes": forecast.projected,
				"exhausted":           rem == 0,
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"from": from,
		"to":   to,
		"kpi": map[string]any{
			"nic_total_bytes":      servers.all.nic,
			"recorded_bytes":       servers.all.recorded,
			"adjustment_bytes":     servers.all.nic - servers.all.recorded,
			"proxy_total_bytes":    servers.all.proxy,
			"chain_total_bytes":    servers.all.chain,
			"other_total_bytes":    servers.all.other,
			"deleted_server_bytes": servers.historical.nic,
			"quota_remaining":      totalQuotaRemain,
			"quota_capacity":       totalQuotaCap,
		},
		"daily_stacked": dailyStacked,
		"forecasts":     forecasts,
		"servers":       serverRows,
	})
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
