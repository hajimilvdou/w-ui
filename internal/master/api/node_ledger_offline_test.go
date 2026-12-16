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

func TestOfflineNodeLedgerHistory(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	now := time.Now().UTC()
	today := now.Format(time.DateOnly)
	old := now.AddDate(0, 0, -40).Format(time.DateOnly)
	node := store.Node{Name: "current", MonthlyQuotaBytes: 1000, QuotaResetDay: 1}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	inb := store.Inbound{NodeID: node.ID, Name: "current", Protocol: "vless"}
	if err := st.DB().Create(&inb).Error; err != nil {
		t.Fatal(err)
	}
	// --- 两组已删除的编号只合并一次，日期范围外的记录不能混入 ---
	if err := st.DB().Create(&[]store.TrafficDaily{
		{StatDate: today, NodeID: node.ID, InboundID: inb.ID, UserID: 1, RawUpBytes: 7},
		{StatDate: today, NodeID: node.ID, InboundID: 101, UserID: 2, RawUpBytes: 12},
		{StatDate: today, NodeID: 102, InboundID: 102, UserID: 3, RawDownBytes: 18},
		{StatDate: old, NodeID: 102, InboundID: 102, UserID: 3, RawDownBytes: 90},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&[]store.NodeTrafficDaily{
		{StatDate: today, NodeID: node.ID, NICTotalBytes: 70, ProxyTotalBytes: 19},
		{StatDate: today, NodeID: 102, NICTotalBytes: 10, ProxyTotalBytes: 18, ChainTotalBytes: 2},
		{StatDate: today, NodeID: 103, NICTotalBytes: 30, ChainTotalBytes: 10},
		{StatDate: old, NodeID: 102, NICTotalBytes: 90},
		{StatDate: now.AddDate(0, 0, 2).Format(time.DateOnly), NodeID: node.ID, NICTotalBytes: 300},
	}).Error; err != nil {
		t.Fatal(err)
	}
	a := NewAnalyticsHandler(st, hub.NewHub(st))
	read := func(fn http.HandlerFunc, query string, out any) {
		t.Helper()
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/?"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("统计失败，状态码 %d", rec.Code)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	var entries struct {
		KPI       map[string]any
		Nodes     []map[string]any
		Protocols []map[string]any `json:"protocol_dist"`
	}
	read(a.HandleNodesAnalytics, "range=week", &entries)
	if entries.KPI["period_total_bytes"] != 37.0 || entries.KPI["total_nodes"] != 1.0 || entries.KPI["active_nodes"] != 1.0 || entries.KPI["busiest_bytes"] != 7.0 ||
		len(entries.Nodes) != 2 || entries.Nodes[1]["id"] != 0.0 || entries.Nodes[1]["up_bytes"] != 12.0 || entries.Nodes[1]["down_bytes"] != 18.0 ||
		len(entries.Protocols) != 2 || entries.Protocols[0]["count"] != 0.0 || entries.Protocols[0]["bytes"] != 30.0 {
		t.Errorf("入站明细与历史流量不符 %+v", entries)
	}
	var dash struct {
		KPI    map[string]any
		Dest   []map[string]any `json:"server_dest"`
		Status []map[string]any `json:"server_statuses"`
	}
	read(a.HandleDashboard, "range=week", &dash)
	if dash.KPI["period_node_bytes"] != 37.0 || dash.KPI["period_used_bytes"] != 120.0 || len(dash.Status) != 1 ||
		len(dash.Dest) != 2 || dash.Dest[1]["node_id"] != 0.0 || dash.Dest[1]["bytes"] != 50.0 {
		t.Errorf("历史去向与概览不符 %+v", dash)
	}
	var cards struct {
		KPI     map[string]any
		Servers []map[string]any
	}
	read(a.HandleServersAnalytics, "", &cards)
	if cards.KPI["period_used"] != 70.0 || len(cards.Servers) != 1 {
		t.Errorf("服务器页误计已删除服务器或未来流量 %+v", cards)
	}
	traffic, err := hub.QueryNodesCycleTraffic(st.ReadDB().WithContext(t.Context()), []store.Node{node}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := traffic[node.ID].Used; got != 70 {
		t.Errorf("当前周期用量应为 70，实际 %d", got)
	}
	var detail struct {
		KPI                map[string]any
		Servers, Forecasts []map[string]any
	}
	read(a.HandleTrafficDetail, "", &detail)
	if detail.KPI["nic_total_bytes"] != 120.0 || detail.KPI["quota_remaining"] != 930.0 || len(detail.Forecasts) != 1 ||
		len(detail.Servers) != 2 || detail.Servers[1]["node_id"] != 0.0 || detail.Servers[1]["nic_bytes"] != 50.0 ||
		detail.Servers[1]["proxy_bytes"] != 18.0 || detail.Servers[1]["chain_bytes"] != 12.0 || detail.Servers[1]["other_bytes"] != 20.0 {
		t.Errorf("历史明细或配额不符 %+v", detail)
	}
	read(a.HandleTrafficDetail, "from="+old+"&to="+old, &detail)
	if detail.KPI["nic_total_bytes"] != 90.0 || len(detail.Forecasts) != 1 || detail.Forecasts[0]["avg7_daily"] != 10.0 || detail.Forecasts[0]["used_bytes"] != 70.0 {
		t.Errorf("历史筛选干扰了当前配额或预测 %+v", detail)
	}
}

func TestOfflineNodeLedgerReadFailure(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	if err := st.DB().Migrator().DropTable(&store.TrafficDaily{}, &store.NodeTrafficDaily{}); err != nil {
		t.Fatal(err)
	}
	a := NewAnalyticsHandler(st, hub.NewHub(st))
	for _, fn := range []http.HandlerFunc{a.HandleNodesAnalytics, a.HandleServersAnalytics, a.HandleTrafficDetail} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("缺少日账时不应返回成功，实际 %d", rec.Code)
		}
	}
}

// --- 同一天的差额才可归类，不能让两天的调整与未归类用量互相抵消 ---
func TestOfflineLedgerReconciliation(t *testing.T) {
	var totals serverBytes
	for _, recorded := range []int64{80, 100} {
		row := store.NodeTrafficDaily{NICTotalBytes: recorded, ProxyTotalBytes: 70, ChainTotalBytes: 20}
		totals.add(row, effectiveNICBytes(row))
	}
	dto := totals.row(1, "")
	if totals.nic != 190 || dto["recorded_bytes"] != int64(180) || dto["adjustment_bytes"] != int64(10) || totals.other != 10 {
		t.Fatalf("对账明细错误: %+v", totals)
	}
}
