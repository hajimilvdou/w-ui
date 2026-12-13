package api

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func TestOfflineQuotaCalendar(t *testing.T) {
	for _, tc := range []struct {
		at              string
		reset, daysLeft int
		progress        float64
	}{
		{"2026-01-31T00:00:00Z", 1, 1, 30.0 / 31},
		{"2026-02-15T00:00:00Z", 1, 14, 0.5},
		{"2024-03-01T12:00:00Z", 15, 14, 15.5 / 29},
		{"2026-01-01T00:00:00Z", 28, 27, 4.0 / 31},
		{"2026-01-01T07:00:00+08:00", 1, 1, 743.0 / 744},
		{"2026-04-28T00:00:00Z", 31, 30, 0},
		{"2026-04-01T00:00:00Z", 0, 30, 0},
	} {
		now, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		if got := computeCycleElapsedPct(now, tc.reset); math.Abs(got-100*tc.progress) > 1e-8 {
			t.Errorf("%s 重置日 %d，周期进度 %f，预期 %f", tc.at, tc.reset, got, 100*tc.progress)
		}
		if got := int(math.Ceil(daysUntilResetDay(now, tc.reset))); got != tc.daysLeft {
			t.Errorf("%s 重置日 %d，剩余 %d 天，预期 %d 天", tc.at, tc.reset, got, tc.daysLeft)
		}
	}
}

func TestOfflineQuotaForecastEdges(t *testing.T) {
	if quotaPace(50, 50, false) != "normal" || quotaPace(100, 0, true) != "exhausted" {
		t.Fatal("刚好跟上周期进度时不应提前告警，已用完配额时应立即提醒")
	}
	n := store.Node{MonthlyQuotaBytes: 100, TrafficCalcMode: "both"}
	cycle := hub.NodeCycleTraffic{Used: 95, Rx: 95}
	// --- 还差 5 字节，日均 10 字节。半天后重置正好用完，不能提前告警 ---
	var week weeklyNIC
	week.addDay(store.NodeTrafficDaily{NICTxBytes: 70})
	f := forecastQuota(n, cycle, week, 0.5)
	if f.earlyDays != 0 || f.projected != 5 {
		t.Fatalf("重置边界预测错误 %+v", f)
	}
	n.TrafficCalcMode = "max"
	f = forecastQuota(n, cycle, week, 3)
	if f.earlyDays != 0 || f.projected != 0 || f.daysToExhaust != 10 {
		t.Fatalf("出站增量不应直接叠加入站用量 %+v", f)
	}
	week.addDay(store.NodeTrafficDaily{NICRxBytes: 7})
	f = forecastQuota(n, cycle, week, 6)
	if f.earlyDays != 1 || f.projected != 6 || f.daysToExhaust != 5 {
		t.Fatalf("应以最早耗尽的方向为准 %+v", f)
	}
}

func TestOfflineQuotaDirections(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	today := time.Now().UTC().Format(time.DateOnly)
	// --- 校准值只进账一次，不能当作七日新增流量反复外推 ---
	expected := map[string]int64{"both": 100, "up_only": 10, "down_only": 90, "max": 90}
	for mode := range expected {
		node := store.Node{Name: mode, TrafficCalcMode: mode, TrafficOffsetTx: 35, MonthlyQuotaBytes: 100}
		if err := st.DB().Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		row := store.NodeTrafficDaily{NodeID: node.ID, StatDate: today, NICTotalBytes: 700, NICRxBytes: 630, NICTxBytes: 70}
		if err := st.DB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	NewAnalyticsHandler(st, hub.NewHub(st)).HandleTrafficDetail(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	var result struct {
		Forecasts []struct {
			Name      string
			Average   int64 `json:"avg7_daily"`
			Exhausted bool  `json:"exhausted"`
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || len(result.Forecasts) != len(expected) {
		t.Fatalf("预测读取失败，状态码 %d，错误 %v", rec.Code, err)
	}
	for _, f := range result.Forecasts {
		if f.Average != expected[f.Name] || !f.Exhausted {
			t.Errorf("%s 日均 %d，预期 %d，已耗尽 %v", f.Name, f.Average, expected[f.Name], f.Exhausted)
		}
	}
}

func TestOfflineQuotaMixedDailyCounters(t *testing.T) {
	now := time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)
	node := store.Node{ID: 1, QuotaResetDay: 1, TrafficCalcMode: "both"}
	// --- 旧记录缺少方向，升级当日也可能仅有部分流量带方向 ---
	rows := []store.NodeTrafficDaily{
		{StatDate: "2026-12-01", NodeID: 1, NICTotalBytes: 101},
		{StatDate: "2026-12-02", NodeID: 1, NICTotalBytes: 130, NICRxBytes: 20, NICTxBytes: 10},
		{StatDate: "2026-12-03", NodeID: 1, NICTotalBytes: 70, NICRxBytes: 60, NICTxBytes: 10},
	}
	got := hub.ComputeNodesCycleTrafficFromRows([]store.Node{node}, rows, now)[node.ID]
	if got.Used != 301 || got.Rx != 180 || got.Tx != 121 {
		t.Fatalf("混合日账应保留全部 301 字节，实际 %+v", got)
	}
	var week weeklyNIC
	for _, row := range rows {
		week.addDay(row)
	}
	for mode, want := range map[string]int64{"both": 43, "up_only": 17, "down_only": 25, "max": 25} {
		node.TrafficCalcMode = mode
		if got := forecastQuota(node, got, week, 1).average; got != want {
			t.Errorf("%s 七日均值 %d，预期 %d", mode, got, want)
		}
	}
}

func TestOfflineQuotaLargeDailyTotals(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	node := store.Node{Name: "large", MonthlyQuotaBytes: math.MaxInt64, TrafficOffsetRx: 10}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rows := make([]store.NodeTrafficDaily, 7)
	for i := range rows {
		rows[i] = store.NodeTrafficDaily{NodeID: node.ID, StatDate: now.AddDate(0, 0, -i).Format(time.DateOnly),
			NICTotalBytes: math.MaxInt64 - 1, NICRxBytes: math.MaxInt64 - 2, NICTxBytes: 1}
	}
	if err := st.DB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if n := hub.ComputeNodesCycleTrafficFromRows([]store.Node{node}, rows, now)[node.ID]; n.Used != math.MaxInt64 || n.Rx != math.MaxInt64 {
		t.Fatalf("校准及周期汇总不应回绕: %+v", n)
	}
	rec := httptest.NewRecorder()
	NewAnalyticsHandler(st, hub.NewHub(st)).HandleDashboard(rec, httptest.NewRequest(http.MethodGet, "/?range=week", nil))
	var dash struct {
		KPI struct {
			Used int64 `json:"period_used_bytes"`
		}
		Daily []struct {
			Average int64 `json:"avg7_bytes"`
		} `json:"daily_30d"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dash); err != nil || len(dash.Daily) != 30 {
		t.Fatalf("查询仪表盘失败: %v，状态码 %d", err, rec.Code)
	}
	if dash.KPI.Used != math.MaxInt64 || dash.Daily[29].Average != math.MaxInt64-1 {
		t.Fatalf("周期用量或日均越界: %d, %d", dash.KPI.Used, dash.Daily[29].Average)
	}
	rec = httptest.NewRecorder()
	NewAnalyticsHandler(st, hub.NewHub(st)).HandleTrafficDetail(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	var detail struct {
		Forecasts []struct {
			Average int64 `json:"avg7_daily"`
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil || len(detail.Forecasts) != 1 {
		t.Fatalf("查询节点预测失败: %v，状态码 %d", err, rec.Code)
	}
	if got := detail.Forecasts[0].Average; got != dash.Daily[29].Average {
		t.Fatalf("预测日均 %d 与仪表盘 %d 不符", got, dash.Daily[29].Average)
	}
}

func TestOfflineQuotaNegativeOffsets(t *testing.T) {
	// --- 上行有 30 字节校正余额，日增 10 字节，下行已用 50 字节且日增 5 字节 ---
	n := store.Node{MonthlyQuotaBytes: 110, TrafficOffsetTx: -40}
	var week weeklyNIC
	week.addDay(store.NodeTrafficDaily{NICRxBytes: 35, NICTxBytes: 70})
	for _, tc := range []struct {
		mode            string
		days, projected float64
	}{
		{"both", 6, 15},
		{"up_only", 14, 0},
		{"down_only", 12, 15},
		{"max", 12, 15},
	} {
		n.TrafficCalcMode = tc.mode
		used, rx, tx := hub.ComputeMonthlyNodeTraffic(n, 60, 50, 10)
		cycle := hub.NodeCycleTraffic{RawTotal: 60, RawRx: 50, RawTx: 10, Used: used, Rx: rx, Tx: tx}
		f := forecastQuota(n, cycle, week, 3)
		if f.daysToExhaust != tc.days || f.projected != tc.projected {
			t.Errorf("%s 校正后应在 %.0f 天耗尽，重置前新增 %.0f 字节，实际 %+v", tc.mode, tc.days, tc.projected, f)
		}
	}
}
