package hub

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

const probeAuthCookieName = "wui_probe_auth"

// minuteMetricsBucket accumulates 2s telemetry frames into one 1-minute SQLite row.
type minuteMetricsBucket struct {
	minute       int64 // unix_sec / 60
	count        int
	cpuSum       float64
	memPctSum    float64
	swapPctSum   float64
	diskPctSum   float64
	load1Sum     float64
	netUpSum     int64
	netDownSum   int64
	diskReadSum  int64
	diskWriteSum int64
	tcpSum       int64
	udpSum       int64
	procSum      int64
}

func (b *minuteMetricsBucket) toRecord(nodeID uint) store.NodeMetricsHistory {
	c := float64(b.count)
	if c <= 0 {
		c = 1
	}
	return store.NodeMetricsHistory{
		NodeID:       nodeID,
		SampledAt:    time.Unix(b.minute*60, 0).UTC(),
		CPUPct:       math.Round((b.cpuSum/c)*100) / 100,
		MemPct:       math.Round((b.memPctSum/c)*100) / 100,
		SwapPct:      math.Round((b.swapPctSum/c)*100) / 100,
		DiskPct:      math.Round((b.diskPctSum/c)*100) / 100,
		Load1:        math.Round((b.load1Sum/c)*100) / 100,
		NetUpBps:     b.netUpSum / int64(b.count),
		NetDownBps:   b.netDownSum / int64(b.count),
		DiskReadBps:  b.diskReadSum / int64(b.count),
		DiskWriteBps: b.diskWriteSum / int64(b.count),
		TCPConns:     int(b.tcpSum / int64(b.count)),
		UDPConns:     int(b.udpSum / int64(b.count)),
		Processes:    int(b.procSum / int64(b.count)),
	}
}

// foldMetricsBucket aggregates 2s telemetry into 1-minute buckets and flushes completed minutes to SQLite.
func (h *Hub) foldMetricsBucket(ctx context.Context, tp protocol.TelemetryPushPayload, now time.Time) {
	if h.store == nil || tp.NodeID == 0 {
		return
	}
	curMin := now.UTC().Unix() / 60
	var memPct, swapPct, diskPct float64
	if tp.MemTotal > 0 {
		memPct = float64(tp.MemUsed) / float64(tp.MemTotal) * 100.0
	}
	if tp.SwapTotal > 0 {
		swapPct = float64(tp.SwapUsed) / float64(tp.SwapTotal) * 100.0
	}
	if tp.DiskTotal > 0 {
		diskPct = float64(tp.DiskUsed) / float64(tp.DiskTotal) * 100.0
	}

	var flushRec *store.NodeMetricsHistory

	h.mu.Lock()
	if h.metricsBuckets == nil {
		h.metricsBuckets = make(map[uint]*minuteMetricsBucket)
	}
	b, ok := h.metricsBuckets[tp.NodeID]
	if !ok {
		b = &minuteMetricsBucket{minute: curMin}
		h.metricsBuckets[tp.NodeID] = b
	} else if b.minute != curMin && b.count > 0 {
		rec := b.toRecord(tp.NodeID)
		flushRec = &rec
		*b = minuteMetricsBucket{minute: curMin}
	}
	b.count++
	b.cpuSum += tp.CPUPercent
	b.memPctSum += memPct
	b.swapPctSum += swapPct
	b.diskPctSum += diskPct
	b.load1Sum += tp.Load1
	b.netUpSum += tp.NetUpBps
	b.netDownSum += tp.NetDownBps
	b.diskReadSum += tp.DiskReadBps
	b.diskWriteSum += tp.DiskWriteBps
	b.tcpSum += int64(tp.TCPConns)
	b.udpSum += int64(tp.UDPConns)
	b.procSum += int64(tp.Processes)
	h.mu.Unlock()

	if flushRec != nil {
		_ = h.store.DB().WithContext(ctx).Create(flushRec).Error
	}
}

// parseHistoryRange normalizes range param into (label, duration, downsampleBucketSec).
func parseHistoryRange(raw string) (string, time.Duration, int64) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1h":
		return "1h", 1 * time.Hour, 60
	case "6h":
		return "6h", 6 * time.Hour, 180
	case "12h":
		return "12h", 12 * time.Hour, 360
	case "24h":
		return "24h", 24 * time.Hour, 720
	case "7d":
		return "7d", 7 * 24 * time.Hour, 3600
	default:
		return "6h", 6 * time.Hour, 180
	}
}

// BuildProbeHistory compiles SQL-downsampled hardware, network, disk I/O, connection, and multi-carrier
// latency history plus 24h/7d SLA uptime % and P95/Jitter tail quality metrics for one public_visible node.
func (h *Hub) BuildProbeHistory(ctx context.Context, nodeID uint, rangeParam string) (*protocol.ProbeHistoryResponse, error) {
	rdb := h.store.ReadDB().WithContext(ctx)
	var node store.Node
	if err := rdb.First(&node, nodeID).Error; err != nil {
		return nil, err
	}
	if !node.PublicVisible {
		return nil, errors.New("node not visible")
	}

	label, dur, bucketSec := parseHistoryRange(rangeParam)
	now := time.Now().UTC()
	cutoff := now.Add(-dur)

	// 1. Hardware & network time-series via SQLite GROUP BY downsampling (avoids loading raw rows into Go memory).
	type sqlHWRow struct {
		BucketTS     int64   `gorm:"column:bucket_ts"`
		CPUPct       float64 `gorm:"column:cpu_pct"`
		MemPct       float64 `gorm:"column:mem_pct"`
		SwapPct      float64 `gorm:"column:swap_pct"`
		DiskPct      float64 `gorm:"column:disk_pct"`
		Load1        float64 `gorm:"column:load1"`
		NetUpBps     float64 `gorm:"column:net_up_bps"`
		NetDownBps   float64 `gorm:"column:net_down_bps"`
		DiskReadBps  float64 `gorm:"column:disk_read_bps"`
		DiskWriteBps float64 `gorm:"column:disk_write_bps"`
		TCPConns     float64 `gorm:"column:tcp_conns"`
		UDPConns     float64 `gorm:"column:udp_conns"`
		Processes    float64 `gorm:"column:processes"`
	}
	var sqlHW []sqlHWRow
	_ = rdb.Raw(`
		SELECT
			(CAST(strftime('%s', substr(sampled_at, 1, 19)) AS INTEGER) / ?) * ? AS bucket_ts,
			AVG(cpu_pct)        AS cpu_pct,
			AVG(mem_pct)        AS mem_pct,
			AVG(swap_pct)       AS swap_pct,
			AVG(disk_pct)       AS disk_pct,
			AVG(load1)          AS load1,
			AVG(net_up_bps)     AS net_up_bps,
			AVG(net_down_bps)   AS net_down_bps,
			AVG(disk_read_bps)  AS disk_read_bps,
			AVG(disk_write_bps) AS disk_write_bps,
			AVG(tcp_conns)      AS tcp_conns,
			AVG(udp_conns)      AS udp_conns,
			AVG(processes)      AS processes
		FROM node_metrics_histories
		WHERE node_id = ? AND sampled_at >= ?
		GROUP BY bucket_ts
		ORDER BY bucket_ts ASC
	`, bucketSec, bucketSec, nodeID, cutoff).Scan(&sqlHW).Error

	points := make([]protocol.ProbeHistoryPoint, 0, len(sqlHW)+1)
	for _, r := range sqlHW {
		if r.BucketTS <= 0 {
			continue
		}
		points = append(points, protocol.ProbeHistoryPoint{
			TS:           r.BucketTS,
			CPUPct:       math.Round(r.CPUPct*100) / 100,
			MemPct:       math.Round(r.MemPct*100) / 100,
			SwapPct:      math.Round(r.SwapPct*100) / 100,
			DiskPct:      math.Round(r.DiskPct*100) / 100,
			Load1:        math.Round(r.Load1*100) / 100,
			NetUpBps:     int64(math.Round(r.NetUpBps)),
			NetDownBps:   int64(math.Round(r.NetDownBps)),
			DiskReadBps:  int64(math.Round(r.DiskReadBps)),
			DiskWriteBps: int64(math.Round(r.DiskWriteBps)),
			TCPConns:     int(math.Round(r.TCPConns)),
			UDPConns:     int(math.Round(r.UDPConns)),
			Processes:    int(math.Round(r.Processes)),
		})
	}

	// Fold live reading so freshly started servers immediately render smooth charts without waiting 1 minute.
	h.mu.RLock()
	st := h.liveStates[nodeID]
	nodeOnline := st != nil && st.Online
	var livePoint *protocol.ProbeHistoryPoint
	if nodeOnline {
		t := st.LastTelemetry
		var memPct, swapPct, diskPct float64
		if t.MemTotal > 0 {
			memPct = float64(t.MemUsed) / float64(t.MemTotal) * 100.0
		}
		if t.SwapTotal > 0 {
			swapPct = float64(t.SwapUsed) / float64(t.SwapTotal) * 100.0
		}
		if t.DiskTotal > 0 {
			diskPct = float64(t.DiskUsed) / float64(t.DiskTotal) * 100.0
		}
		livePoint = &protocol.ProbeHistoryPoint{
			TS:           st.LastUpdated.UTC().Unix(),
			CPUPct:       math.Round(t.CPUPercent*100) / 100,
			MemPct:       math.Round(memPct*100) / 100,
			SwapPct:      math.Round(swapPct*100) / 100,
			DiskPct:      math.Round(diskPct*100) / 100,
			Load1:        math.Round(t.Load1*100) / 100,
			NetUpBps:     t.NetUpBps,
			NetDownBps:   t.NetDownBps,
			DiskReadBps:  t.DiskReadBps,
			DiskWriteBps: t.DiskWriteBps,
			TCPConns:     t.TCPConns,
			UDPConns:     t.UDPConns,
			Processes:    t.Processes,
		}
	}
	h.mu.RUnlock()

	if livePoint != nil {
		if len(points) == 0 || livePoint.TS > points[len(points)-1].TS {
			points = append(points, *livePoint)
		}
	}

	// 2. Multi-carrier SQL-downsampled latency & loss series + P95 / Jitter quality metrics.
	showCarriers := !strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeShowCarriers, "true"), "false")
	carriers := make([]protocol.ProbeLatencySeries, 0)
	var allAvgSum, allP95Sum, allJitterSum float64
	var carrierStatsCount int

	if showCarriers {
		var globalTargets []store.ProbeTarget
		_ = rdb.Where("enabled = ?", true).Order("sort_order asc, id asc").Find(&globalTargets).Error
		effectiveTargets := ResolveNodeProbeTargets(node, globalTargets)

		type sqlLatBucket struct {
			TargetID uint     `gorm:"column:target_id"`
			BucketTS int64    `gorm:"column:bucket_ts"`
			Total    int      `gorm:"column:total_cnt"`
			Lost     int      `gorm:"column:lost_cnt"`
			AvgRTT   *float64 `gorm:"column:avg_rtt"`
		}
		var latBuckets []sqlLatBucket
		_ = rdb.Raw(`
			SELECT
				target_id,
				(CAST(strftime('%s', substr(sampled_at, 1, 19)) AS INTEGER) / ?) * ? AS bucket_ts,
				COUNT(*) AS total_cnt,
				SUM(CASE WHEN rtt_ms < 0 THEN 1 ELSE 0 END) AS lost_cnt,
				AVG(CASE WHEN rtt_ms >= 0 THEN rtt_ms ELSE NULL END) AS avg_rtt
			FROM node_latency_logs
			WHERE node_id = ? AND sampled_at >= ?
			GROUP BY target_id, bucket_ts
			ORDER BY target_id ASC, bucket_ts ASC
		`, bucketSec, bucketSec, nodeID, cutoff).Scan(&latBuckets).Error

		byTarget := make(map[uint][]sqlLatBucket)
		for _, b := range latBuckets {
			if b.BucketTS <= 0 {
				continue
			}
			byTarget[b.TargetID] = append(byTarget[b.TargetID], b)
		}

		carriers = make([]protocol.ProbeLatencySeries, 0, len(effectiveTargets))
		for _, tgt := range effectiveTargets {
			buckets := byTarget[tgt.TargetID]
			if len(buckets) == 0 {
				continue
			}
			tsList := make([]int64, 0, len(buckets))
			avgList := make([]float64, 0, len(buckets))
			lossList := make([]float64, 0, len(buckets))
			var totalSamples, totalLost int
			for _, b := range buckets {
				tsList = append(tsList, b.BucketTS)
				if b.AvgRTT != nil {
					avgList = append(avgList, math.Round(*b.AvgRTT*10)/10)
				} else {
					avgList = append(avgList, -1)
				}
				totalSamples += b.Total
				totalLost += b.Lost
				lossPct := 0.0
				if b.Total > 0 {
					lossPct = math.Round((float64(b.Lost)/float64(b.Total))*1000) / 10
				}
				lossList = append(lossList, lossPct)
			}

			// Compute exact P95 and Jitter (mean consecutive |ΔRTT|) over up to 2,000 recent valid samples
			// using the composite (node_id, target_id, sampled_at) index.
			var validRTTs []float64
			_ = rdb.Raw(`
				SELECT rtt_ms FROM (
					SELECT rtt_ms, sampled_at FROM node_latency_logs
					WHERE node_id = ? AND target_id = ? AND sampled_at >= ? AND rtt_ms >= 0
					ORDER BY sampled_at DESC
					LIMIT 2000
				) ORDER BY sampled_at ASC
			`, nodeID, tgt.TargetID, cutoff).Scan(&validRTTs).Error

			avgOverall, p95, jitter := computeLatencyQuality(validRTTs)
			lossOverall := 0.0
			if totalSamples > 0 {
				lossOverall = math.Round((float64(totalLost)/float64(totalSamples))*1000) / 10
			}
			if avgOverall > 0 {
				allAvgSum += avgOverall
				allP95Sum += p95
				allJitterSum += jitter
				carrierStatsCount++
			}

			pt := tgt.ProbeType
			if pt == "" {
				pt = "tcping"
			}
			carriers = append(carriers, protocol.ProbeLatencySeries{
				Name:           tgt.Name,
				ProbeType:      pt,
				Timestamps:     tsList,
				AvgMs:          avgList,
				LossPct:        lossList,
				AvgMsOverall:   avgOverall,
				P95Ms:          p95,
				JitterMs:       jitter,
				LossPctOverall: lossOverall,
			})
		}
	}

	// 3. 24h & 7d SLA availability uptime % from NodeMetricsHistory minute buckets.
	u24, cnt24 := h.computeNodeWindowSLA(ctx, node, 24*time.Hour, now, nodeOnline)
	u7d, cnt7d := h.computeNodeWindowSLA(ctx, node, 7*24*time.Hour, now, nodeOnline)
	sla := &protocol.ProbeSLAStats{
		Uptime24hPct: u24,
		Uptime7dPct:  u7d,
		Samples24h:   cnt24,
		Samples7d:    cnt7d,
	}
	if carrierStatsCount > 0 {
		sla.OverallAvgMs = math.Round((allAvgSum/float64(carrierStatsCount))*10) / 10
		sla.OverallP95Ms = math.Round((allP95Sum/float64(carrierStatsCount))*10) / 10
		sla.OverallJitterMs = math.Round((allJitterSum/float64(carrierStatsCount))*10) / 10
	}

	return &protocol.ProbeHistoryResponse{
		NodeID:   nodeID,
		Range:    label,
		Points:   points,
		Carriers: carriers,
		SLA:      sla,
	}, nil
}

// computeLatencyQuality calculates (avgMs, p95Ms, jitterMs) from chronologically ordered positive RTT samples.
// Jitter is computed as mean absolute difference between consecutive samples (RFC 3550-style IPDV).
func computeLatencyQuality(rtts []float64) (avgMs, p95Ms, jitterMs float64) {
	n := len(rtts)
	if n == 0 {
		return 0, 0, 0
	}
	var sum float64
	for _, v := range rtts {
		sum += v
	}
	avgMs = math.Round((sum/float64(n))*10) / 10

	if n >= 2 {
		var diffSum float64
		for i := 1; i < n; i++ {
			diffSum += math.Abs(rtts[i] - rtts[i-1])
		}
		jitterMs = math.Round((diffSum/float64(n-1))*10) / 10
	}

	sorted := make([]float64, n)
	copy(sorted, rtts)
	sort.Float64s(sorted)
	idx := int(math.Ceil(0.95*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	p95Ms = math.Round(sorted[idx]*10) / 10
	return avgMs, p95Ms, jitterMs
}

func (h *Hub) computeNodeWindowSLA(ctx context.Context, node store.Node, window time.Duration, now time.Time, currentlyOnline bool) (float64, int) {
	cutoff := now.Add(-window)
	type slaAgg struct {
		Cnt     int    `gorm:"column:cnt"`
		FirstTS string `gorm:"column:first_ts"`
	}
	var agg slaAgg
	_ = h.store.ReadDB().WithContext(ctx).Raw(`
		SELECT COUNT(*) AS cnt, COALESCE(MIN(sampled_at), '') AS first_ts
		FROM node_metrics_histories
		WHERE node_id = ? AND sampled_at >= ?
	`, node.ID, cutoff).Scan(&agg).Error

	var globalFirstRaw string
	_ = h.store.ReadDB().WithContext(ctx).Raw(`
		SELECT COALESCE(MIN(sampled_at), '') FROM node_metrics_histories
	`).Scan(&globalFirstRaw).Error

	windowMins := int(window.Minutes())
	if windowMins < 1 {
		windowMins = 1
	}
	if agg.Cnt == 0 {
		if currentlyOnline {
			return 100.0, 1
		}
		return 0.0, 0
	}

	effectiveStart := cutoff
	if !node.CreatedAt.IsZero() && node.CreatedAt.UTC().After(effectiveStart) {
		effectiveStart = node.CreatedAt.UTC()
	}
	if gFirst, ok := parseSQLiteTime(globalFirstRaw); ok && gFirst.After(effectiveStart) {
		effectiveStart = gFirst
	}
	if firstT, ok := parseSQLiteTime(agg.FirstTS); ok && firstT.After(effectiveStart) && node.CreatedAt.IsZero() {
		effectiveStart = firstT
	}

	expectedMins := int(now.Sub(effectiveStart).Minutes()) + 1
	if expectedMins < 1 {
		expectedMins = 1
	}
	if expectedMins > windowMins {
		expectedMins = windowMins
	}
	actual := agg.Cnt
	if currentlyOnline && actual < expectedMins {
		// Account for the active in-memory minute bucket not yet flushed.
		actual++
	}
	if actual > expectedMins {
		actual = expectedMins
	}
	pct := math.Round((float64(actual)/float64(expectedMins))*10000) / 100
	if pct > 100 {
		pct = 100
	}
	return pct, agg.Cnt
}

func parseSQLiteTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// getCached24hSLAMap returns nodeID -> 24h SLA uptime %, refreshed at most once every 60s via ReadDB.
func (h *Hub) getCached24hSLAMap(ctx context.Context, nodes []store.Node, now time.Time) map[uint]float64 {
	h.slaCacheMu.RLock()
	if h.sla24hCache != nil && now.Sub(h.slaCacheAt) < 60*time.Second {
		cp := make(map[uint]float64, len(h.sla24hCache))
		for k, v := range h.sla24hCache {
			cp[k] = v
		}
		h.slaCacheMu.RUnlock()
		return cp
	}
	h.slaCacheMu.RUnlock()

	cutoff := now.Add(-24 * time.Hour)
	type row struct {
		NodeID uint `gorm:"column:node_id"`
		Cnt    int  `gorm:"column:cnt"`
	}
	var rows []row
	_ = h.store.ReadDB().WithContext(ctx).Raw(`
		SELECT node_id, COUNT(*) AS cnt
		FROM node_metrics_histories
		WHERE sampled_at >= ?
		GROUP BY node_id
	`, cutoff).Scan(&rows).Error

	var globalFirstRaw string
	_ = h.store.ReadDB().WithContext(ctx).Raw(`
		SELECT COALESCE(MIN(sampled_at), '') FROM node_metrics_histories
	`).Scan(&globalFirstRaw).Error
	globalFirst, hasGlobalFirst := parseSQLiteTime(globalFirstRaw)

	cntByNode := make(map[uint]int, len(rows))
	for _, r := range rows {
		cntByNode[r.NodeID] = r.Cnt
	}

	h.mu.RLock()
	onlineMap := make(map[uint]bool, len(h.liveStates))
	for nid, st := range h.liveStates {
		onlineMap[nid] = st != nil && st.Online
	}
	h.mu.RUnlock()

	fresh := make(map[uint]float64, len(nodes))
	for _, n := range nodes {
		cnt := cntByNode[n.ID]
		online := onlineMap[n.ID]
		if cnt == 0 {
			if online {
				fresh[n.ID] = 100.0
			}
			continue
		}
		effectiveStart := cutoff
		if !n.CreatedAt.IsZero() && n.CreatedAt.UTC().After(effectiveStart) {
			effectiveStart = n.CreatedAt.UTC()
		}
		if hasGlobalFirst && globalFirst.After(effectiveStart) {
			effectiveStart = globalFirst
		}
		expMins := int(now.Sub(effectiveStart).Minutes()) + 1
		if expMins < 1 {
			expMins = 1
		}
		if expMins > 1440 {
			expMins = 1440
		}
		actual := cnt
		if online && actual < expMins {
			actual++
		}
		if actual > expMins {
			actual = expMins
		}
		pct := math.Round((float64(actual)/float64(expMins))*10000) / 100
		if pct > 100 {
			pct = 100
		}
		fresh[n.ID] = pct
	}

	h.slaCacheMu.Lock()
	h.sla24hCache = fresh
	h.slaCacheAt = now
	h.slaCacheMu.Unlock()
	return fresh
}

// ==================== PROBE ACCESS PASSWORD GATE (ISOLATED FROM ADMIN AUTH) ====================

func (h *Hub) probeAccessToken(ctx context.Context, password string) string {
	serverSalt := ""
	if h.store != nil {
		serverSalt = h.store.GetSetting(ctx, "internal_jwt_secret", "")
	}
	mac := hmac.New(sha256.New, []byte("wui-probe-gate-v2:"+serverSalt))
	mac.Write([]byte(password))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Hub) probeAccessPassword(ctx context.Context) string {
	if h.store == nil {
		return ""
	}
	return strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeAccessPassword, ""))
}

// IsProbeAuthorized returns true when no probe access password is configured or the request carries a valid probe cookie.
func (h *Hub) IsProbeAuthorized(r *http.Request) bool {
	pw := h.probeAccessPassword(r.Context())
	if pw == "" {
		return true
	}
	c, err := r.Cookie(probeAuthCookieName)
	if err != nil || c == nil || c.Value == "" {
		return false
	}
	expected := h.probeAccessToken(r.Context(), pw)
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(expected)) == 1
}

// HandleProbeAuthStatus serves GET /api/probe/auth-status (strictly sanitized public metadata).
func (h *Hub) HandleProbeAuthStatus(w http.ResponseWriter, r *http.Request) {
	if !h.IsProbeEnabled(r.Context()) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	ctx := r.Context()
	pw := h.probeAccessPassword(ctx)
	siteTitle := h.store.GetSetting(ctx, store.SettingProbeSiteTitle, "Server Monitor")
	theme := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeTheme, "classic"))
	if theme == "" {
		theme = "classic"
	}
	night := !strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeNight, "true"), "false")
	lang := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeDefaultLang, "zh"))
	if lang == "" {
		lang = "zh"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"auth_required": pw != "",
		"authed":        h.IsProbeAuthorized(r),
		"site_title":    siteTitle,
		"builtin_theme": theme,
		"builtin_night": night,
		"default_lang":  lang,
	})
}

func probeClientIP(r *http.Request) string {
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	remoteIP := net.ParseIP(host)
	if remoteIP != nil && remoteIP.IsLoopback() {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			var fallback string
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				ip := net.ParseIP(cand)
				if ip == nil {
					continue
				}
				if fallback == "" {
					fallback = ip.String()
				}
				if !ip.IsLoopback() && !ip.IsPrivate() {
					return ip.String()
				}
			}
			if fallback != "" {
				return fallback
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if ip := net.ParseIP(xri); ip != nil {
				return ip.String()
			}
		}
	}
	return host
}

// HandleProbeAuth serves POST /api/probe/auth to verify visitor access password when probe lock is enabled.
func (h *Hub) HandleProbeAuth(w http.ResponseWriter, r *http.Request) {
	if !h.IsProbeEnabled(r.Context()) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	pw := h.probeAccessPassword(ctx)
	if pw == "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		return
	}

	ip := probeClientIP(r)
	now := time.Now()
	h.probeAuthMu.Lock()
	if until, locked := h.probeAuthLocked[ip]; locked {
		if now.Before(until) {
			h.probeAuthMu.Unlock()
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "too_many_attempts"})
			return
		}
		delete(h.probeAuthLocked, ip)
	}
	h.probeAuthMu.Unlock()

	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid request"}`, http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(req.Password)), []byte(pw)) != 1 {
		h.probeAuthMu.Lock()
		if len(h.probeAuthFails) > 2048 {
			clear(h.probeAuthFails)
		}
		if len(h.probeAuthLocked) > 2048 {
			for k, u := range h.probeAuthLocked {
				if !now.Before(u) {
					delete(h.probeAuthLocked, k)
				}
			}
		}
		cutoff := now.Add(-10 * time.Minute)
		hist := h.probeAuthFails[ip]
		kept := hist[:0]
		for _, ts := range hist {
			if ts.After(cutoff) {
				kept = append(kept, ts)
			}
		}
		kept = append(kept, now)
		if len(kept) >= 10 {
			h.probeAuthLocked[ip] = now.Add(10 * time.Minute)
			delete(h.probeAuthFails, ip)
		} else {
			h.probeAuthFails[ip] = kept
		}
		h.probeAuthMu.Unlock()

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_password"})
		return
	}

	h.probeAuthMu.Lock()
	delete(h.probeAuthFails, ip)
	delete(h.probeAuthLocked, ip)
	h.probeAuthMu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     probeAuthCookieName,
		Value:    h.probeAccessToken(ctx, pw),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
		MaxAge:   7 * 86400,
	})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// HandleProbeHistory serves GET /api/probe/history?node_id=<id>&range=1h|6h|12h|24h|7d.
func (h *Hub) HandleProbeHistory(w http.ResponseWriter, r *http.Request) {
	if !h.IsProbeEnabled(r.Context()) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !h.IsProbeAuthorized(r) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"auth_required": true})
		return
	}
	nodeID64, err := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("node_id")), 10, 64)
	if err != nil || nodeID64 == 0 {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "node_id required"})
		return
	}
	resp, err := h.BuildProbeHistory(r.Context(), uint(nodeID64), r.URL.Query().Get("range"))
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(resp)
}
