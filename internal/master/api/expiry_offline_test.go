package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
)

// --- 直接驱动内存路由，覆盖套餐与用户接口，不启动服务 ---
func offlinePlanRouter(t *testing.T) (*store.Store, func(method, path, body string, status int) *httptest.ResponseRecorder) {
	t.Helper()
	return offlineAdminRouter(t, func(router chi.Router, deps AdminDeps) {
		registerAdminPlanRoutes(router, deps)
		registerAdminUserRoutes(router, deps)
		registerWizardRoutes(router, deps)
	})
}

func offlineAdminRouter(t *testing.T, register func(chi.Router, AdminDeps)) (*store.Store, func(method, path, body string, status int) *httptest.ResponseRecorder) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	router := chi.NewRouter()
	register(router, AdminDeps{Store: st})
	send := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, "/api/"+path, strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("%s %s 返回 %d，期望 %d", method, path, rec.Code, status)
		}
		return rec
	}
	return st, send
}

func TestOfflinePlanExpiryDefaults(t *testing.T) {
	st, send := offlinePlanRouter(t)
	create := func(body string, days int, monthly bool) store.Plan {
		t.Helper()
		rec := send(http.MethodPost, "plans", body, http.StatusCreated)
		var response, saved store.Plan
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if err := st.ReadDB().First(&saved, response.ID).Error; err != nil {
			t.Fatal(err)
		}
		if saved.DefaultExpireDays != days || response.DefaultExpireDays != days || saved.MonthlyResetEnabled != monthly || response.MonthlyResetEnabled != monthly {
			t.Errorf("期望 %d 天，实际响应 %d 天，保存 %d 天，月度重置 %v", days, response.DefaultExpireDays, saved.DefaultExpireDays, saved.MonthlyResetEnabled)
		}
		return saved
	}
	create(`{"Name":"default"}`, 30, true)
	create(`{"Name":"fortnight","DefaultExpireDays":14}`, 14, true)
	p := create(`{"Name":"permanent","DefaultExpireDays":0,"MonthlyResetEnabled":false}`, 0, false)
	planPath := fmt.Sprintf("plans/%d", p.ID)
	send(http.MethodPost, "plans", `{"Name":"invalid","DefaultExpireDays":-1}`, http.StatusBadRequest)
	send(http.MethodPut, planPath, `{"default_expire_days":-1}`, http.StatusBadRequest)
	send(http.MethodPut, planPath, `{"default_expire_days":1.5}`, http.StatusBadRequest)
	send(http.MethodPut, planPath, `{"DefaultExpireDays":999999999}`, http.StatusBadRequest)
	send(http.MethodPost, "users", fmt.Sprintf(`{"username":"invalid","plan_id":%d,"expire_days":-1}`, p.ID), http.StatusBadRequest)
	send(http.MethodPost, "users/batch", fmt.Sprintf(`{"count":1,"plan_id":%d,"expire_days":-1}`, p.ID), http.StatusBadRequest)
	send(http.MethodPost, "users", fmt.Sprintf(`{"username":"single","plan_id":%d}`, p.ID), http.StatusCreated)
	send(http.MethodPost, "users/batch", fmt.Sprintf(`{"prefix":"batch","count":1,"plan_id":%d}`, p.ID), http.StatusCreated)
	var users []store.User
	if err := st.ReadDB().Where("plan_id = ?", p.ID).Order("id DESC").Find(&users).Error; err != nil || len(users) != 2 {
		t.Fatalf("创建用户失败，数量 %d，错误 %v", len(users), err)
	}
	for _, u := range users {
		if u.ExpireAt != nil {
			t.Errorf("永久套餐被设置了到期时间: %v", u.ExpireAt)
		}
	}
	user := users[0]
	userPath := fmt.Sprintf("users/%d", user.ID)
	send(http.MethodPut, userPath, `{"expire_at":false}`, http.StatusBadRequest)
	send(http.MethodPut, userPath, `{"expire_at":"2028-02-29T08:00:00+08:00"}`, http.StatusOK)
	if err := st.ReadDB().First(&user, user.ID).Error; err != nil || user.ExpireAt == nil || user.ExpireAt.Format(time.RFC3339) != "2028-02-29T00:00:00Z" {
		t.Errorf("到期时间未按 UTC 保存: %v, %v", user.ExpireAt, err)
	}

	// --- 手动续期保留已计用量，超出日期可表示范围时整批不写入 ---
	if err := st.DB().Model(&user).Update("traffic_used_bytes", 415).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, userPath, `{"expire_at":"9999-12-30"}`, http.StatusOK)
	send(http.MethodPost, userPath+"/renew", `{"days":1}`, http.StatusOK)
	send(http.MethodPost, userPath+"/renew", `{"days":1}`, http.StatusBadRequest)
	send(http.MethodPost, "users/batch-action", fmt.Sprintf(`{"action":"renew_days","days":1,"user_ids":[%d,%d]}`, users[1].ID, user.ID), http.StatusBadRequest)
	if err := st.ReadDB().First(&user, user.ID).Error; err != nil || user.ExpireAt == nil || user.ExpireAt.Format(time.DateOnly) != "9999-12-31" || user.TrafficUsedBytes != 415 {
		t.Fatalf("手动续期改变了已用流量或日期错误: %v", err)
	}
	var other store.User
	if err := st.ReadDB().First(&other, users[1].ID).Error; err != nil || other.ExpireAt != nil {
		t.Fatalf("批量续期失败后部分生效: %v", err)
	}
}
