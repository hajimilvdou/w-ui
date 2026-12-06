package hub

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"w-ui/internal/master/store"
)

// HandleProbeBadgeSVG serves GET /api/probe/badge/{id}.svg (strictly sanitized SVG status badge).
// Real IPs, remarks, ports, and proxy metadata are NEVER included.
func (h *Hub) HandleProbeBadgeSVG(w http.ResponseWriter, r *http.Request) {
	if !h.IsProbeEnabled(r.Context()) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !h.IsProbeAuthorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	raw := strings.TrimPrefix(r.URL.Path, "/api/probe/badge/")
	raw = strings.TrimSuffix(raw, ".svg")
	raw = strings.Trim(raw, "/")
	nodeID64, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || nodeID64 == 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	var node store.Node
	if err := h.store.ReadDB().WithContext(r.Context()).First(&node, uint(nodeID64)).Error; err != nil || !node.PublicVisible {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	h.mu.RLock()
	st := h.liveStates[node.ID]
	var online bool
	var cpuPct, memPct float64
	var uptimeDays int
	if st != nil {
		online = st.Online
		cpuPct = st.LastTelemetry.CPUPercent
		if st.LastTelemetry.MemTotal > 0 {
			memPct = float64(st.LastTelemetry.MemUsed) / float64(st.LastTelemetry.MemTotal) * 100
		}
		uptimeDays = int(st.LastTelemetry.UptimeSec / 86400)
	}
	h.mu.RUnlock()

	label := strings.TrimSpace(r.URL.Query().Get("label"))
	if label == "" {
		label = node.Name
	}
	if len([]rune(label)) > 28 {
		label = string([]rune(label)[:28])
	}

	var statusText, statusColor string
	if online {
		statusColor = "#22c55e"
		statusText = fmt.Sprintf("Online · CPU %.0f%% · RAM %.0f%% · %dd", cpuPct, memPct, uptimeDays)
	} else {
		statusColor = "#ef4444"
		statusText = "Offline"
	}

	leftW := estimateBadgeWidth(label) + 18
	rightW := estimateBadgeWidth(statusText) + 18
	totalW := leftW + rightW

	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="22" role="img" aria-label="%s: %s">
  <title>%s: %s</title>
  <linearGradient id="s" x2="0" y2="100%%">
    <stop offset="0" stop-color="#fff" stop-opacity=".12"/>
    <stop offset="1" stop-opacity=".12"/>
  </linearGradient>
  <clipPath id="r"><rect width="%d" height="22" rx="5" fill="#fff"/></clipPath>
  <g clip-path="url(#r)">
    <rect width="%d" height="22" fill="#2b313c"/>
    <rect x="%d" width="%d" height="22" fill="%s"/>
    <rect width="%d" height="22" fill="url(#s)"/>
  </g>
  <g fill="#fff" text-anchor="middle" font-family="ui-sans-serif,system-ui,-apple-system,Segoe UI,sans-serif" font-size="11" font-weight="600">
    <text x="%d" y="15">%s</text>
    <text x="%d" y="15">%s</text>
  </g>
</svg>`,
		totalW, html.EscapeString(label), html.EscapeString(statusText),
		html.EscapeString(label), html.EscapeString(statusText),
		totalW, leftW, leftW, rightW, statusColor, totalW,
		leftW/2, html.EscapeString(label),
		leftW+rightW/2, html.EscapeString(statusText),
	)

	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, max-age=10")
	_, _ = w.Write([]byte(svg))
}

func estimateBadgeWidth(s string) int {
	w := 0.0
	for _, r := range s {
		if r > 0x7f {
			w += 11.5
		} else {
			w += 6.6
		}
	}
	res := int(math.Ceil(w))
	if res < 36 {
		return 36
	}
	return res
}

// ProbeSummaryNode is a compact sanitized node summary tailored for Scriptable / desktop widgets.
type ProbeSummaryNode struct {
	ID          uint    `json:"id"`
	Alias       string  `json:"alias"`
	GroupName   string  `json:"group_name"`
	RegionCode  string  `json:"region_code"`
	Online      bool    `json:"online"`
	CPUPercent  float64 `json:"cpu_percent"`
	MemPercent  float64 `json:"mem_percent"`
	DiskPercent float64 `json:"disk_percent"`
	NetUpBps    int64   `json:"net_up_bps"`
	NetDownBps  int64   `json:"net_down_bps"`
	UptimeDays  int     `json:"uptime_days"`
}

// ProbeSummaryResponse is returned by GET /api/probe/summary (zero sensitive metadata).
type ProbeSummaryResponse struct {
	SiteTitle       string             `json:"site_title"`
	Subtitle        string             `json:"subtitle,omitempty"`
	OnlineCount     int                `json:"online_count"`
	TotalCount      int                `json:"total_count"`
	TotalUpBps      int64              `json:"total_up_bps"`
	TotalDownBps    int64              `json:"total_down_bps"`
	GeneratedAtUnix int64              `json:"generated_at"`
	Nodes           []ProbeSummaryNode `json:"nodes"`
}

// HandleProbeSummary serves GET /api/probe/summary for lightweight widgets (iOS Scriptable, Raycast, status embeds).
func (h *Hub) HandleProbeSummary(w http.ResponseWriter, r *http.Request) {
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

	snap := h.BuildPublicProbeSnapshot(r.Context())
	nodes := make([]ProbeSummaryNode, 0, len(snap.Nodes))
	for _, n := range snap.Nodes {
		var memPct, diskPct float64
		if n.MemTotal > 0 {
			memPct = math.Round(float64(n.MemUsed)/float64(n.MemTotal)*1000) / 10
		}
		if n.DiskTotal > 0 {
			diskPct = math.Round(float64(n.DiskUsed)/float64(n.DiskTotal)*1000) / 10
		}
		nodes = append(nodes, ProbeSummaryNode{
			ID:          n.ID,
			Alias:       n.Alias,
			GroupName:   n.GroupName,
			RegionCode:  n.RegionCode,
			Online:      n.Online,
			CPUPercent:  n.CPUPercent,
			MemPercent:  memPct,
			DiskPercent: diskPct,
			NetUpBps:    n.NetUpBps,
			NetDownBps:  n.NetDownBps,
			UptimeDays:  n.UptimeDays,
		})
	}

	resp := ProbeSummaryResponse{
		SiteTitle:       snap.SiteTitle,
		Subtitle:        snap.Subtitle,
		OnlineCount:     snap.OnlineCount,
		TotalCount:      snap.TotalCount,
		TotalUpBps:      snap.TotalUpBps,
		TotalDownBps:    snap.TotalDownBps,
		GeneratedAtUnix: time.Now().UTC().Unix(),
		Nodes:           nodes,
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(resp)
}

// HandleProbeManifest serves GET /manifest.webmanifest for PWA mobile installability.
func (h *Hub) HandleProbeManifest(w http.ResponseWriter, r *http.Request) {
	if !h.IsProbeEnabled(r.Context()) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	ctx := r.Context()
	title := "Server Monitor"
	subtitle := "Real-time server telemetry & status monitor"
	if h.IsProbeAuthorized(r) {
		if t := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeSiteTitle, "Server Monitor")); t != "" {
			title = t
		}
		if s := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeSubtitle, "")); s != "" {
			subtitle = s
		}
	}
	iconSVG := "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'%3E%3Crect width='64' height='64' rx='16' fill='%23161b24'/%3E%3Cpath d='M12 36h10l6-14 8 24 6-14h10' fill='none' stroke='%2322c55e' stroke-width='5' stroke-linecap='round' stroke-linejoin='round'/%3E%3C/svg%3E"

	manifest := map[string]any{
		"name":             title,
		"short_name":       title,
		"description":      subtitle,
		"start_url":        "/",
		"scope":            "/",
		"display":          "standalone",
		"background_color": "#0f131a",
		"theme_color":      "#161b24",
		"icons": []map[string]any{
			{
				"src":     iconSVG,
				"sizes":   "any",
				"type":    "image/svg+xml",
				"purpose": "any maskable",
			},
		},
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, max-age=300")
	_ = json.NewEncoder(w).Encode(manifest)
}
