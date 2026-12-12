package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

type chartTestSource struct {
	*hub.Hub
	nodeID uint
	point  hub.LiveSpeedPoint
}

func (s chartTestSource) LiveDashboardSnapshot(nodes []store.Node) hub.DashboardLive {
	return hub.DashboardLive{
		OnlineDownBps: map[uint]int64{s.nodeID: s.point.DownBps},
		SpeedHistory:  []hub.LiveSpeedPoint{s.point},
		UpBps:         s.point.UpBps, DownBps: s.point.DownBps, OnlineUsers: 2, ActiveConns: 3, OnlineIPs: 4,
	}
}

func (s chartTestSource) LiveNodeSnapshot(includeSpeedHistory bool) map[uint]*hub.NodeLiveState {
	st := &hub.NodeLiveState{Online: true}
	if includeSpeedHistory {
		st.SpeedHistory = []hub.LiveSpeedPoint{s.point}
	}
	return map[uint]*hub.NodeLiveState{s.nodeID: st}
}

func TestAnalyticsLiveCharts(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	node := store.Node{Name: "chart"}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	point := hub.LiveSpeedPoint{Timestamp: 100, UpBps: 20, DownBps: 30}
	ah := &AnalyticsHandler{store: st, hub: chartTestSource{Hub: hub.NewHub(st), nodeID: node.ID, point: point}}
	read := func(path string, handle http.HandlerFunc, result any) {
		t.Helper()
		rec := httptest.NewRecorder()
		handle(rec, httptest.NewRequest(http.MethodGet, "/api/analytics/"+path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 状态码 %d", path, rec.Code)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
	var dashboard struct {
		KPI    map[string]float64   `json:"kpi"`
		Series []hub.LiveSpeedPoint `json:"live_speed_series"`
	}
	read("dashboard", ah.HandleDashboard, &dashboard)
	for key, want := range map[string]float64{
		"online_users": 2, "active_conns": 3, "online_ips": 4, "online_servers": 1,
		"live_up_bps": 20, "live_down_bps": 30, "peak_speed_bps": 50,
	} {
		if dashboard.KPI[key] != want {
			t.Fatalf("%s = %v，预期 %v", key, dashboard.KPI[key], want)
		}
	}
	if len(dashboard.Series) != 1 || dashboard.Series[0] != point {
		t.Fatal("仪表盘没有返回全局速率曲线")
	}
	var servers struct {
		Servers []struct {
			History []hub.LiveSpeedPoint `json:"speed_history"`
		} `json:"servers"`
	}
	read("servers", ah.HandleServersAnalytics, &servers)
	if len(servers.Servers) != 1 || len(servers.Servers[0].History) != 1 || servers.Servers[0].History[0] != point {
		t.Fatal("服务器卡片没有返回节点速率曲线")
	}
}

func TestAnalyticsThreeLayerReconciliationAndWindowIsolation(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	h := hub.NewHub(st)
	ah := NewAnalyticsHandler(st, h)

	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	oldDay := now.AddDate(0, 0, -10).Format("2006-01-02")

	n1 := store.Node{Name: "srv-a", RegionCode: "US", MonthlyQuotaBytes: 1000 * 1024 * 1024, QuotaResetDay: 1}
	n2 := store.Node{Name: "srv-b", RegionCode: "JP", QuotaResetDay: 1}
	if err := st.DB().Create(&n1).Error; err != nil {
		t.Fatalf("create n1: %v", err)
	}
	if err := st.DB().Create(&n2).Error; err != nil {
		t.Fatalf("create n2: %v", err)
	}

	inb1 := store.Inbound{NodeID: n1.ID, Name: "srv-a-VLESS", Protocol: "vless", ListenPort: 443, Enabled: true}
	if err := st.DB().Create(&inb1).Error; err != nil {
		t.Fatalf("create inbound: %v", err)
	}

	plan := store.Plan{Name: "default-plan", TrafficLimitBytes: 10 * 1024 * 1024 * 1024}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatalf("create plan: %v", err)
	}
	u1 := store.User{Username: "alice", UUID: "u-alice", PlanID: plan.ID, Enabled: true, TrafficUsedBytes: 500 * 1024 * 1024}
	if err := st.DB().Create(&u1).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	// Node 1 today: NIC 1000, Proxy 200, Chain 50 -> Other 750.
	// Node 2 today: NIC 100 < Proxy 120 + Chain 30 -> clamped effectiveNICBytes = 150, Other 0.
	// Node 1 10 days ago: NIC 400, Proxy 100, Chain 0 -> Other 300.
	rows := []store.NodeTrafficDaily{
		{StatDate: today, NodeID: n1.ID, NICTotalBytes: 1000, ProxyTotalBytes: 200, ChainTotalBytes: 50},
		{StatDate: today, NodeID: n2.ID, NICTotalBytes: 100, ProxyTotalBytes: 120, ChainTotalBytes: 30},
		{StatDate: oldDay, NodeID: n1.ID, NICTotalBytes: 400, ProxyTotalBytes: 100, ChainTotalBytes: 0},
	}
	for _, r := range rows {
		if err := st.DB().Create(&r).Error; err != nil {
			t.Fatalf("create node daily: %v", err)
		}
	}

	// TrafficDaily: alice had 0 today, 100 ten days ago; deleted user #999 had 200 today.
	tds := []store.TrafficDaily{
		{StatDate: oldDay, UserID: u1.ID, NodeID: n1.ID, InboundID: inb1.ID, RawUpBytes: 40, RawDownBytes: 60, BilledBytes: 100},
		{StatDate: today, UserID: 999, NodeID: n1.ID, InboundID: inb1.ID, RawUpBytes: 80, RawDownBytes: 120, BilledBytes: 200},
	}
	for _, td := range tds {
		if err := st.DB().Create(&td).Error; err != nil {
			t.Fatalf("create traffic daily: %v", err)
		}
	}

	// 1. Month dashboard must match 30d TrafficDetail byte-for-byte!
	dashReq := httptest.NewRequest(http.MethodGet, "/api/analytics/dashboard?range=month", nil)
	dashRec := httptest.NewRecorder()
	ah.HandleDashboard(dashRec, dashReq)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("dashboard status %d", dashRec.Code)
	}
	var dashResp struct {
		KPI struct {
			PeriodUsedBytes  int64 `json:"period_used_bytes"`
			PeriodProxyBytes int64 `json:"period_proxy_bytes"`
			PeriodChainBytes int64 `json:"period_chain_bytes"`
			PeriodOtherBytes int64 `json:"period_other_bytes"`
			DeletedUserBytes int64 `json:"deleted_user_bytes"`
		} `json:"kpi"`
		ServerDest []struct {
			Name       string `json:"name"`
			Bytes      int64  `json:"bytes"`
			ProxyBytes int64  `json:"proxy_bytes"`
			ChainBytes int64  `json:"chain_bytes"`
			OtherBytes int64  `json:"other_bytes"`
		} `json:"server_dest"`
	}
	if err := json.Unmarshal(dashRec.Body.Bytes(), &dashResp); err != nil {
		t.Fatalf("unmarshal dashboard: %v", err)
	}

	// Total effective NIC = 1000 + 150 + 400 = 1550
	// Proxy = 200 + 120 + 100 = 420, Chain = 50 + 30 = 80, Other = 750 + 0 + 300 = 1050
	if dashResp.KPI.PeriodUsedBytes != 1550 {
		t.Fatalf("expected period_used_bytes=1550, got %d", dashResp.KPI.PeriodUsedBytes)
	}
	if dashResp.KPI.PeriodProxyBytes != 420 || dashResp.KPI.PeriodChainBytes != 80 || dashResp.KPI.PeriodOtherBytes != 1050 {
		t.Fatalf("unexpected 3-layer split: %+v", dashResp.KPI)
	}
	if dashResp.KPI.PeriodProxyBytes+dashResp.KPI.PeriodChainBytes+dashResp.KPI.PeriodOtherBytes != dashResp.KPI.PeriodUsedBytes {
		t.Fatalf("3-layer sum mismatch")
	}
	if dashResp.KPI.DeletedUserBytes != 200 {
		t.Fatalf("expected deleted_user_bytes=200, got %d", dashResp.KPI.DeletedUserBytes)
	}

	// Compare with HandleTrafficDetail over same 30-day window.
	d30Start := now.AddDate(0, 0, -29).Format("2006-01-02")
	detReq := httptest.NewRequest(http.MethodGet, "/api/analytics/detail?from="+d30Start+"&to="+today, nil)
	detRec := httptest.NewRecorder()
	ah.HandleTrafficDetail(detRec, detReq)
	var detResp struct {
		KPI struct {
			NICTotalBytes   int64 `json:"nic_total_bytes"`
			ProxyTotalBytes int64 `json:"proxy_total_bytes"`
			ChainTotalBytes int64 `json:"chain_total_bytes"`
			OtherTotalBytes int64 `json:"other_total_bytes"`
		} `json:"kpi"`
	}
	if err := json.Unmarshal(detRec.Body.Bytes(), &detResp); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	if detResp.KPI.NICTotalBytes != dashResp.KPI.PeriodUsedBytes ||
		detResp.KPI.ProxyTotalBytes != dashResp.KPI.PeriodProxyBytes ||
		detResp.KPI.ChainTotalBytes != dashResp.KPI.PeriodChainBytes ||
		detResp.KPI.OtherTotalBytes != dashResp.KPI.PeriodOtherBytes {
		t.Fatalf("dashboard vs detail mismatch: dash=%+v detail=%+v", dashResp.KPI, detResp.KPI)
	}

	// 2. Today range MUST NOT leak alice's all-time TrafficUsedBytes (500MB)!
	todayReq := httptest.NewRequest(http.MethodGet, "/api/analytics/dashboard?range=today", nil)
	todayRec := httptest.NewRecorder()
	ah.HandleDashboard(todayRec, todayReq)
	var todayResp struct {
		TopUsers []struct {
			Username string `json:"username"`
			Total    int64  `json:"total_bytes"`
			Deleted  bool   `json:"deleted"`
		} `json:"top_users"`
	}
	if err := json.Unmarshal(todayRec.Body.Bytes(), &todayResp); err != nil {
		t.Fatalf("unmarshal today: %v", err)
	}
	for _, u := range todayResp.TopUsers {
		if u.Username == "alice" && u.Total != 0 {
			t.Fatalf("expected alice today total=0 (no all-time leak), got %d", u.Total)
		}
	}
	if len(todayResp.TopUsers) == 0 || !todayResp.TopUsers[0].Deleted || todayResp.TopUsers[0].Total != 200 {
		t.Fatalf("expected deleted historical user attributed first with 200 bytes, got %+v", todayResp.TopUsers)
	}

	// 3. Historical detail range MUST still compute real trailing 7-day forecast!
	histReq := httptest.NewRequest(http.MethodGet, "/api/analytics/detail?from="+oldDay+"&to="+oldDay, nil)
	histRec := httptest.NewRecorder()
	ah.HandleTrafficDetail(histRec, histReq)
	var histResp struct {
		Forecasts []struct {
			Name      string `json:"name"`
			Avg7Daily int64  `json:"avg7_daily"`
		} `json:"forecasts"`
	}
	if err := json.Unmarshal(histRec.Body.Bytes(), &histResp); err != nil {
		t.Fatalf("unmarshal historical detail: %v", err)
	}
	if len(histResp.Forecasts) != 1 || histResp.Forecasts[0].Avg7Daily != 1000/7 {
		t.Fatalf("expected independent 7-day avg=%d, got %+v", 1000/7, histResp.Forecasts)
	}
}
