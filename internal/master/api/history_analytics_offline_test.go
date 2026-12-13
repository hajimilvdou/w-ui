package api

import (
	"encoding/json"
	"errors"
	"fmt"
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
