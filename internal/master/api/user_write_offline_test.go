package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
)

// --- 从列表取确认依据，覆盖同日重置、正常计费与重复提交 ---
func TestOfflineQuotaResetVersion(t *testing.T) {
	var router chi.Router
	st, send := offlineAdminRouter(t, func(r chi.Router, deps AdminDeps) {
		router = r
		registerAdminUserRoutes(r, deps)
	})
	db := st.DB()
	plan := store.Plan{Name: "monthly"}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{PlanID: plan.ID, Username: "meter", UUID: "meter"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("users/%d/reset-traffic", user.ID)
	read := func(want int64) string {
		t.Helper()
		var rows []struct {
			Version string `json:"quota_reset_version"`
			Used    int64  `json:"traffic_used_bytes"`
		}
		rec := send(http.MethodGet, "users", "", http.StatusOK)
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].Used != want || len(rows[0].Version) != 64 {
			t.Fatalf("清零前后用户用量或周期错误，期望用量 %d，结果 %v，错误 %v", want, rows, err)
		}
		return rows[0].Version
	}
	reset := func(version string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/"+path, nil)
		req.Header.Set("If-Match", fmt.Sprintf("%q", version))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("清零返回 %d，期望 %d", rec.Code, want)
		}
	}
	old := read(0)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{start, start.Add(time.Nanosecond)} {
		patch := store.QuotaResetStamp(at)
		patch["traffic_used_bytes"] = 27
		if err := db.Model(&user).Updates(patch).Error; err != nil {
			t.Fatal(err)
		}
		reset(old, http.StatusPreconditionFailed)
		old = read(27)
	}
	recordUsage := func() {
		t.Helper()
		if err := db.Model(&user).Update("traffic_used_bytes", 45).Error; err != nil {
			t.Fatal(err)
		}
	}
	recordUsage()
	reset(old, http.StatusOK)
	current := read(0)
	recordUsage()
	reset(old, http.StatusPreconditionFailed)
	if read(45) != current {
		t.Fatal("计费或重复请求改变了流量周期")
	}
	send(http.MethodPost, path, "", http.StatusOK)
	read(0)
}

// --- 同一节点多个静态认证入站仅更新一次，其他节点继续走原有增量通知 ---
func TestOfflineUserWriteVersions(t *testing.T) {
	st, send := offlinePlanRouter(t)
	db := st.DB()
	nodes := []store.Node{{Name: "static", ConfigVersion: 5}, {Name: "dynamic", ConfigVersion: 5}}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	rows := []store.Inbound{
		{NodeID: nodes[0].ID, Tag: "one", Protocol: "socks5"},
		{NodeID: nodes[0].ID, Tag: "two", Protocol: "HTTP"},
		{NodeID: nodes[1].ID, Tag: "three", Protocol: "vless"},
		{NodeID: nodes[1].ID, Tag: "four", Protocol: "socks"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&rows[3]).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	plan := store.Plan{Name: "current"}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{PlanID: plan.ID, Username: "offline", UUID: "offline", Enabled: true, TrafficUsedBytes: 55}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("users/%d", user.ID)
	const batch = "users/batch-action"
	body := fmt.Sprintf(`{"action":"disable","user_ids":[%d,%d]}`, user.ID, user.ID)
	if err := db.Exec("CREATE TRIGGER skip_version BEFORE UPDATE OF config_version ON nodes BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, "{}", 200)
	send(http.MethodPut, path, `{"remark":"saved","session_epoch":7,"quota_reset_utc_date":"2099-01-01"}`, 200)
	send(http.MethodPut, path, `{"remark":"reverted","traffic_limit_override":0,"speed_limit_override":256}`, 500)
	send(http.MethodPost, "users", fmt.Sprintf(`{"username":"new","plan_id":%d}`, plan.ID), 500)
	send(http.MethodPost, "users/batch", fmt.Sprintf(`{"count":2,"plan_id":%d}`, plan.ID), 500)
	var count int64
	if err := db.Model(&store.User{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("unexpected users after rollback: %d, %v", count, err)
	}
	send(http.MethodPut, path, `{"enabled":false}`, 500)
	send(http.MethodPost, path+"/reset-traffic", "", 500)
	send(http.MethodPost, path+"/renew", `{"days":1}`, 500)
	send(http.MethodPost, batch, body, 500)
	send(http.MethodDelete, path, "", 500)
	var current store.User
	if err := db.First(&current, user.ID).Error; err != nil || !current.Enabled || current.ExpireAt != nil || current.TrafficUsedBytes != 55 {
		t.Fatalf("user changed despite failed version: %v", err)
	}
	if current.Remark != "saved" || current.SessionEpoch != user.SessionEpoch || current.QuotaResetUTCDate != "" {
		t.Fatal("profile change lost or protected fields modified")
	}
	if current.TrafficLimitOverride != nil || current.SpeedLimitOverride != nil {
		t.Fatal("overrides committed despite failed version")
	}
	if err := db.Exec("DROP TRIGGER skip_version").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, `{"enabled":false}`, 200)
	send(http.MethodPost, path+"/renew", `{"days":1}`, 200)
	if err := db.First(&current, user.ID).Error; err != nil || !current.Enabled || current.ExpireAt == nil {
		t.Fatalf("renewal missing: %v", err)
	}
	res := send(http.MethodPost, batch, body, 200)
	var result struct{ Affected int }
	if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || result.Affected != 1 {
		t.Fatalf("affected=%d, %v", result.Affected, err)
	}
	if err := db.First(&current, user.ID).Error; err != nil || current.Enabled {
		t.Fatalf("user was not disabled: %v", err)
	}
	send(http.MethodDelete, path, "", 200)
	send(http.MethodDelete, path, "", 200)
	var got []store.Node
	if err := db.Order("id").Find(&got).Error; err != nil || len(got) != 2 || got[0].ConfigVersion != 9 || got[1].ConfigVersion != 5 {
		t.Fatalf("incorrect version count: %v", err)
	}
}

func TestOfflineRenewalSnapshot(t *testing.T) {
	st, send := offlinePlanRouter(t)
	db := st.DB()
	plan := store.Plan{Name: "current"}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	// --- 第 501 人状态变化时，前 500 人已写入的续期也必须回滚 ---
	expiry := time.Now().UTC().AddDate(0, 0, 10)
	users := make([]store.User, 501)
	for i := range users {
		name := fmt.Sprintf("member-%d", i)
		users[i] = store.User{Username: name, UUID: name, SubToken: name, PlanID: plan.ID, Enabled: true, ExpireAt: &expiry}
	}
	if err := db.CreateInBatches(&users, 100).Error; err != nil {
		t.Fatal(err)
	}
	ids := make([]uint, len(users))
	expected := make(map[uint]any)
	for i, u := range users {
		ids[i] = u.ID
		expected[u.ID] = map[string]any{"enabled": true, "expire_at": expiry}
	}
	last := users[len(users)-1].ID
	if err := db.Model(&store.User{}).Where("id = ?", last).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	post := func(path, action string, status int) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"action": action, "user_ids": ids, "days": 30, "expected_renewals": expected})
		if err != nil {
			t.Fatal(err)
		}
		send(http.MethodPost, path, string(body), status)
	}
	const batch = "users/batch-action"
	post(batch, "renew_days", http.StatusConflict)
	post(batch, "never_expire", http.StatusConflict)
	var first store.User
	if err := db.First(&first, ids[0]).Error; err != nil || first.ExpireAt == nil || !first.ExpireAt.Equal(expiry) {
		t.Fatalf("跨分块回滚失败 %v", err)
	}
	ids = []uint{first.ID, last}
	delete(expected, last)
	post(batch, "renew_days", http.StatusConflict)
	expected[last] = map[string]any{"enabled": false, "expire_at": expiry}
	post(batch, "never_expire", http.StatusOK)
	post(batch, "renew_days", http.StatusConflict)

	// --- 已确认的永久转限期可以执行一次，重复提交相同快照不能再加天数 ---
	path := fmt.Sprintf("users/%d/renew", last)
	post(path, "", http.StatusConflict)
	expected = map[uint]any{last: map[string]any{"enabled": true, "expire_at": nil}}
	post(path, "", http.StatusOK)
	post(path, "", http.StatusConflict)
	var renewed store.User
	if err := db.First(&renewed, last).Error; err != nil || renewed.ExpireAt == nil || !renewed.Enabled ||
		renewed.ExpireAt.After(time.Now().UTC().AddDate(0, 0, 30)) {
		t.Fatalf("重复续期或用户未启用 %v", err)
	}
}

func TestOfflineUserWriteBatchRollback(t *testing.T) {
	for _, action := range []string{"enable", "disable", "never_expire", "renew_days", "delete", "set_plan"} {
		t.Run(action, func(t *testing.T) {
			st, send := offlinePlanRouter(t)
			db := st.DB()
			plans := []store.Plan{{Name: "current"}, {Name: "target"}}
			if err := db.Create(&plans).Error; err != nil {
				t.Fatal(err)
			}
			expiry := time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)
			users := []store.User{
				{PlanID: plans[0].ID, Username: "one", UUID: "one", SubToken: "one", ExpireAt: &expiry},
				{PlanID: plans[0].ID, Username: "two", UUID: "two", SubToken: "two", ExpireAt: &expiry},
			}
			if err := db.Create(&users).Error; err != nil {
				t.Fatal(err)
			}
			startEnabled := action != "enable"
			if !startEnabled {
				if err := db.Model(&store.User{}).Where("id > 0").Update("enabled", false).Error; err != nil {
					t.Fatal(err)
				}
			}
			change := func(last uint, status int) {
				t.Helper()
				body := fmt.Sprintf(`{"action":%q,"user_ids":[%d,%d],"days":3,"plan_id":%d}`, action, users[0].ID, last, plans[1].ID)
				send(http.MethodPost, "users/batch-action", body, status)
			}
			change(999, 404)
			op := "UPDATE"
			if action == "delete" {
				op = "DELETE"
			}
			if err := db.Exec("CREATE TRIGGER skip_user BEFORE " + op + " ON users WHEN OLD.username='two' BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
				t.Fatal(err)
			}
			change(users[1].ID, 500)
			if action == "delete" {
				send(http.MethodDelete, fmt.Sprintf("users/%d", users[1].ID), "", 500)
			}
			var after []store.User
			if err := db.Find(&after).Error; err != nil || len(after) != 2 {
				t.Fatalf("incomplete rollback: %v", err)
			}
			for _, user := range after {
				if user.Enabled != startEnabled || user.ExpireAt == nil || !user.ExpireAt.Equal(expiry) || user.PlanID != users[0].PlanID {
					t.Fatal("partial batch committed")
				}
			}
			var count int64
			if err := db.Model(&store.AuditLog{}).Where("status = ?", "ok").Count(&count).Error; err != nil || count != 0 {
				t.Fatal("unexpected success audit")
			}
		})
	}
}
