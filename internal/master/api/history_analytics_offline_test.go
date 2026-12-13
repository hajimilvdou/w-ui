package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestOfflineDeletedUserLedger(t *testing.T) {
	st, send := offlinePlanRouter(t)
	now := time.Now().UTC()
	plan := store.Plan{Name: "history"}
	node := store.Node{Name: "offline", TrafficMultiplier: 1}
	insert := func(v any) {
		t.Helper()
		if err := st.DB().Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	insert(&plan)
	insert(&node)
	old := store.User{Username: "same-name", PlanID: plan.ID}
	insert(&old)
	insert(&store.TrafficDaily{NodeID: node.ID, UserID: old.ID, InboundID: 1, StatDate: now.Format(time.DateOnly), RawUpBytes: 40, RawDownBytes: 60, BilledBytes: 200})
	insert(&store.TrafficDaily{NodeID: node.ID, UserID: old.ID, InboundID: 1, StatDate: now.AddDate(0, 0, -10).Format(time.DateOnly), RawUpBytes: 900, BilledBytes: 900})
	send(http.MethodDelete, fmt.Sprintf("users/%d", old.ID), "", http.StatusOK)
	current := store.User{Username: old.Username, PlanID: plan.ID}
	insert(&current)
	if old.ID == current.ID {
		t.Fatal("同名新用户复用了历史编号")
	}
	// --- 同一个离线批次包含旧账号和新账号，重放后只应入账一次 ---
	report := protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "offline", Seq: 1, BatchID: "mixed", StatDate: now.Format(time.DateOnly),
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: old.ID, InboundID: 2, DownBytes: 50},
			{UserID: current.ID, InboundID: 1, UpBytes: 13},
		},
	}
	for i := 0; i < 2; i++ {
		result, err := st.IngestTrafficReport(t.Context(), report, now)
		if err != nil || result.Duplicate != (i == 1) {
			t.Fatalf("第 %d 次入账错误: %v", i+1, err)
		}
	}
	if err := st.ReadDB().First(&current, current.ID).Error; err != nil || current.TrafficUsedBytes != 13 {
		t.Fatalf("同名新用户的用量应为 13，实际 %d，错误 %v", current.TrafficUsedBytes, err)
	}
	analytics := NewAnalyticsHandler(st, hub.NewHub(st))
	read := func(handler http.HandlerFunc, out any) {
		t.Helper()
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodGet, "/?range=week", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("统计接口返回 %d", rec.Code)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	var dash struct {
		KPI map[string]int64 `json:"kpi"`
		Top []struct {
			ID      uint  `json:"user_id"`
			Deleted bool  `json:"deleted"`
			Total   int64 `json:"total_bytes"`
			Billed  int64 `json:"billed_bytes"`
		} `json:"top_users"`
	}
	read(analytics.HandleDashboard, &dash)
	if len(dash.Top) != 2 || !dash.Top[0].Deleted || dash.Top[0].ID != 0 || dash.Top[0].Total != 150 || dash.Top[0].Billed != 250 || dash.Top[1].ID != current.ID || dash.Top[1].Total != 13 {
		t.Errorf("历史用户汇总与新用户账单不符: %+v", dash.Top)
	}
	var users struct {
		KPI   map[string]int64 `json:"kpi"`
		Users []struct {
			ID uint `json:"id"`
		} `json:"users"`
	}
	read(analytics.HandleUsersAnalytics, &users)
	if len(users.Users) != 1 || users.Users[0].ID != current.ID || users.KPI["total_billed_bytes"] != 13 {
		t.Error("当前用户名单或本周期用量混入历史记录")
	}
	if users.KPI["period_total_bytes"] != 163 || dash.KPI["period_user_bytes"] != 163 {
		t.Errorf("两页原始流量应均为 163，实际 %d 和 %d", users.KPI["period_total_bytes"], dash.KPI["period_user_bytes"])
	}
	for _, kpi := range []map[string]int64{dash.KPI, users.KPI} {
		if kpi["deleted_user_bytes"] != 150 || kpi["deleted_user_billed_bytes"] != 250 || kpi["period_billed_bytes"] != 263 {
			t.Errorf("历史及本期账单不符: %+v", kpi)
		}
	}
}

// --- 三个统计入口共用同一批历史日账，验证分组内与分组间的累加边界 ---
func TestOfflineAnalyticsLargeTotals(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	plan := store.Plan{Name: "large", TrafficLimitBytes: math.MaxInt64}
	inbound := store.Inbound{Name: "entry", Tag: "first", NodeID: 1, Protocol: "vless"}
	insert := func(row any) {
		t.Helper()
		if err := st.DB().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	insert(&plan)
	insert(&inbound)
	second := store.Inbound{Name: "entry2", Tag: "second", NodeID: 1, Protocol: inbound.Protocol}
	insert(&second)
	for _, name := range []string{"first", "second"} {
		insert(&store.User{Username: name, UUID: name, SubToken: name, PlanID: plan.ID, TrafficUsedBytes: math.MaxInt64 - 1})
	}
	now := time.Now().UTC()
	today := now.Format(time.DateOnly)
	// --- 同日同用户同入站跨服务器，且混入已删除的用户与入站 ---
	const historicalBytes = 1<<60 + 13
	insert(&[]store.TrafficDaily{
		{StatDate: today, UserID: 1, NodeID: 1, InboundID: inbound.ID, RawUpBytes: math.MaxInt64 - 2, BilledBytes: math.MaxInt64 - 1},
		{StatDate: today, UserID: 1, NodeID: 2, InboundID: inbound.ID, RawUpBytes: 3, BilledBytes: 2},
		{StatDate: today, UserID: 2, NodeID: 1, InboundID: second.ID, RawDownBytes: 11, BilledBytes: 5},
		{StatDate: today, UserID: 3, NodeID: 1, InboundID: 99, RawUpBytes: 1<<60 - 1, RawDownBytes: 4, BilledBytes: 7},
		{StatDate: today, UserID: 3, NodeID: 2, InboundID: 99, RawUpBytes: 10},
		{StatDate: now.AddDate(0, 0, -10).Format(time.DateOnly), UserID: 3, NodeID: 1, InboundID: 99, RawUpBytes: 100},
	})
	a := NewAnalyticsHandler(st, hub.NewHub(st))
	for _, tc := range []struct {
		name   string
		handle http.HandlerFunc
		want   map[string]int64
	}{
		{"dashboard", a.HandleDashboard, map[string]int64{
			"period_user_bytes": math.MaxInt64, "period_node_bytes": math.MaxInt64,
			"period_billed_bytes": math.MaxInt64, "deleted_user_bytes": historicalBytes,
			"deleted_inbound_bytes": historicalBytes, "over_limit_users": 0,
		}},
		{"users", a.HandleUsersAnalytics, map[string]int64{
			"total_billed_bytes": math.MaxInt64, "avg_bytes": math.MaxInt64 - 1,
			"period_total_bytes": math.MaxInt64, "period_billed_bytes": math.MaxInt64,
			"deleted_user_bytes": historicalBytes, "today_active": 3, "over_limit": 0, "near_limit": 2,
		}},
		{"inbounds", a.HandleNodesAnalytics, map[string]int64{
			"period_total_bytes": math.MaxInt64, "busiest_bytes": math.MaxInt64,
			"deleted_inbound_bytes": historicalBytes,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.handle(rec, httptest.NewRequest(http.MethodGet, "/?range=week", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("读取日账返回 %d", rec.Code)
			}
			var reply struct {
				KPI   map[string]json.RawMessage
				Plans []struct {
					Bytes  int64
					Period int64 `json:"period_bytes"`
				} `json:"plan_dist"`
				Protocols []struct {
					Protocol string
					Bytes    int64
				} `json:"protocol_dist"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			if tc.name == "users" && (len(reply.Plans) != 1 || reply.Plans[0].Bytes != math.MaxInt64 || reply.Plans[0].Period != math.MaxInt64) {
				t.Errorf("套餐合计错误: %+v", reply.Plans)
			}
			if tc.name == "inbounds" && (len(reply.Protocols) != 2 || reply.Protocols[0].Protocol != "VLESS" || reply.Protocols[0].Bytes != math.MaxInt64 || reply.Protocols[1].Bytes != historicalBytes) {
				t.Errorf("协议合计错误: %+v", reply.Protocols)
			}
			for key, want := range tc.want {
				var value int64
				if err := json.Unmarshal(reply.KPI[key], &value); err != nil || value != want {
					t.Errorf("%s 得到 %d，期望 %d: %v", key, value, want, err)
				}
			}
		})
	}
}

// --- 第二组 ID 损坏时，不能把第一组当成整份报表 ---
func TestOfflineAnalyticsIncompleteLedger(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	today := time.Now().UTC().Format(time.DateOnly)
	if err := st.DB().Exec("INSERT INTO traffic_dailies (stat_date, user_id, node_id, inbound_id, raw_up_bytes) VALUES (?, 1, 1, 1, 42), (?, 'invalid', 2, 'invalid', 9)", today, today).Error; err != nil {
		t.Fatal(err)
	}
	a := NewAnalyticsHandler(st, hub.NewHub(st))
	for _, handler := range []http.HandlerFunc{a.HandleDashboard, a.HandleUsersAnalytics, a.HandleNodesAnalytics} {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("日账读取不完整，实际返回 %d", rec.Code)
		}
	}
}

// --- 30 天、500 个历史用户、3 个历史入站。仅统计查询与响应构造耗时 ---
// BenchmarkOfflineUsage 对比不同分组方式的内存和耗时。
func BenchmarkOfflineUsage(b *testing.B) {
	st, err := store.Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	a := NewAnalyticsHandler(st, hub.NewHub(st))
	now := time.Now().UTC()
	for day := 0; day < 30; day++ {
		rows := make([]store.TrafficDaily, 0, 1500)
		date := now.AddDate(0, 0, -day).Format(time.DateOnly)
		for u := uint(1); u <= 500; u++ {
			for id := uint(1); id <= 3; id++ {
				rows = append(rows, store.TrafficDaily{UserID: u, InboundID: id, NodeID: id, StatDate: date, RawUpBytes: 1, RawDownBytes: 2, BilledBytes: 3})
			}
		}
		if err := st.DB().CreateInBatches(&rows, 100).Error; err != nil {
			b.Fatal(err)
		}
	}
	for name, handle := range map[string]http.HandlerFunc{"users": a.HandleUsersAnalytics, "dashboard": a.HandleDashboard, "inbounds": a.HandleNodesAnalytics} {
		b.Run(name, func(b *testing.B) {
			req := httptest.NewRequest(http.MethodGet, "/?range=month", nil)
			for b.Loop() {
				rec := httptest.NewRecorder()
				handle(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatal(rec.Code)
				}
			}
		})
	}
}

func TestOfflineAnalyticsRejectsIncompleteUsers(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	analytics := NewAnalyticsHandler(st, hub.NewHub(st))
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test:analytics_users", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			tx.AddError(errors.New("模拟用户表读取失败"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, handler := range []http.HandlerFunc{analytics.HandleDashboard, analytics.HandleUsersAnalytics} {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("资料读取失败不应当作用户已删除，实际返回 %d", rec.Code)
		}
	}
}

func TestOfflineAnalyticsSnapshotAcrossDeletion(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	plan := store.Plan{Name: "snapshot"}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{Username: "snapshot", PlanID: plan.ID}
	if err := st.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// --- 读完用户名单、尚未读日账时，另一个连接同时提交最后一笔流量和删除 ---
	switched := false
	if err := st.ReadDB().Callback().Query().After("gorm:query").Register("test:delete_member", func(tx *gorm.DB) {
		if switched || tx.Statement.Table != "users" {
			return
		}
		switched = true
		err := st.DB().Transaction(func(writer *gorm.DB) error {
			if err := writer.Create(&store.TrafficDaily{UserID: user.ID, StatDate: time.Now().UTC().Format(time.DateOnly), RawDownBytes: 93, BilledBytes: 186}).Error; err != nil {
				return err
			}
			return writer.Delete(&user).Error
		})
		if err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	analytics := NewAnalyticsHandler(st, hub.NewHub(st))
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		analytics.HandleUsersAnalytics(rec, httptest.NewRequest(http.MethodGet, "/?range=week", nil))
		var reply struct {
			KPI map[string]int64 `json:"kpi"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != http.StatusOK || !switched {
			t.Fatalf("未能核对快照: %v, %d", err, rec.Code)
		}
		if reply.KPI["total_users"] != int64(1-i) || reply.KPI["period_total_bytes"] != int64(i*93) || reply.KPI["deleted_user_billed_bytes"] != int64(i*186) {
			t.Fatalf("第 %d 次查询混用了删除前后的数据: %+v", i+1, reply.KPI)
		}
	}
}
