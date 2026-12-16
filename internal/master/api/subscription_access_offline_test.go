package api

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// --- 同一账号同时核对门户和订阅接口，所有请求只经过内存路由 ---
func portalRequest(t *testing.T, f *subscriptionFixture) func(method, path string, secure bool) *httptest.ResponseRecorder {
	t.Helper()
	auth := f.handler.auth
	session, err := auth.IssueUserToken(&f.user, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	router := NewUserRouter(f.st, hub.NewHub(f.st), auth)
	return func(method, path string, secure bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		if secure {
			req.TLS = &tls.ConnectionState{}
		}
		req.AddCookie(&http.Cookie{Name: UserCookieName, Value: session})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("用户资料或订阅响应允许缓存")
		}
		return rec
	}
}

func TestOfflineSubscriptionAccess(t *testing.T) {
	f := newSubscriptionFixture(t)
	send := portalRequest(t, f)
	update := func(patch map[string]any) {
		t.Helper()
		if err := f.st.DB().Model(&f.user).Updates(patch).Error; err != nil {
			t.Fatal(err)
		}
	}
	set := func(key, value string) {
		t.Helper()
		if err := f.st.SetSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	check := func(available, secure bool) {
		t.Helper()
		rec := send(http.MethodGet, "/api/me", secure)
		var profile struct {
			URL   string `json:"sub_url"`
			Count int    `json:"node_count"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &profile) != nil {
			t.Fatalf("账号资料不可读，状态码 %d", rec.Code)
		}
		path := "/s/" + f.user.SubToken
		req := httptest.NewRequest(http.MethodGet, path+"?t=clash", nil)
		if secure {
			req.TLS = &tls.ConnectionState{}
		}
		pull := httptest.NewRecorder()
		f.handler.ServeHTTP(pull, req)
		if pull.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("订阅响应允许缓存")
		}
		if available {
			if !strings.HasSuffix(profile.URL, path) || profile.Count != 1 || pull.Code != http.StatusOK || pull.Body.Len() == 0 {
				t.Fatalf("可用账号订阅信息不一致，节点数 %d，订阅状态码 %d", profile.Count, pull.Code)
			}
		} else if profile.URL != "" || profile.Count != 0 || pull.Code != http.StatusNotFound ||
			pull.Body.Len() != 0 || pull.Header().Get("Subscription-Userinfo") != "" {
			t.Fatalf("暂停期间仍返回链接或配置，节点数 %d，订阅状态码 %d", profile.Count, pull.Code)
		}
	}
	check(true, false)
	update(map[string]any{"traffic_used_bytes": f.plan.TrafficLimitBytes})
	check(true, false)
	update(map[string]any{"expire_at": time.Now().UTC().Add(-time.Minute)})
	check(false, true)
	update(map[string]any{"expire_at": time.Now().UTC().Add(time.Hour), "traffic_used_bytes": 0})
	check(true, false)
	set(store.SettingSubGlobalEnabled, "false")
	check(false, true)
	set(store.SettingSubGlobalEnabled, "true")
	set(store.SettingSubForceHTTPS, "true")
	check(false, false)
	check(true, true)
	update(map[string]any{"sub_enabled": false})
	check(false, true)

	update(map[string]any{"portal_access": store.PortalReset})
	rotated := send(http.MethodPost, "/api/me/reset-token", true)
	var result struct {
		OK  bool   `json:"ok"`
		URL string `json:"sub_url"`
	}
	if rotated.Code != http.StatusOK || json.Unmarshal(rotated.Body.Bytes(), &result) != nil || !result.OK || result.URL != "" {
		t.Fatal("暂停期间应能撤销链接，但不返回新地址")
	}
	var current store.User
	if err := f.st.DB().First(&current, f.user.ID).Error; err != nil || current.SubToken == f.user.SubToken || current.SubEnabled {
		t.Fatal("重置未生效或改变了订阅开关")
	}
	update(map[string]any{"sub_enabled": true})
	set(store.SettingSubForceHTTPS, "false")
	if resp := f.pull("clash"); resp.Code != http.StatusNotFound {
		t.Fatal("恢复订阅后旧链接重新生效")
	}
	f.user.SubToken = current.SubToken
	check(true, false)
	update(map[string]any{"enabled": false})
	if resp := f.pull("clash"); resp.Code != http.StatusNotFound || send(http.MethodGet, "/api/me", false).Code != http.StatusUnauthorized {
		t.Fatal("停用后仍能拉取订阅或访问用户资料")
	}
}

// --- 模拟登录校验通过后、资料读取前的会话撤销 ---
func TestOfflineSubscriptionRevokedSession(t *testing.T) {
	f := newDiskSubscriptionFixture(t)
	send := portalRequest(t, f)
	revoked := false
	if err := f.st.ReadDB().Callback().Query().After("gorm:query").Register("test:revoke_portal", func(tx *gorm.DB) {
		if revoked || tx.Statement.Table != "users" {
			return
		}
		revoked = true
		if err := f.st.DB().Model(&f.user).Update("session_epoch", gorm.Expr("session_epoch + 1")).Error; err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	rec := send(http.MethodGet, "/api/me", false)
	if !revoked || rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), f.user.SubToken) {
		t.Fatalf("旧会话仍能读取用户资料，状态码 %d", rec.Code)
	}
}

// --- 用户门户展示当前套餐口径、个人覆盖和各节点独立执行的限制 ---
func TestOfflinePortalPlanLimits(t *testing.T) {
	f := newSubscriptionFixture(t)
	send := portalRequest(t, f)
	db := f.st.DB()
	if err := db.Model(&f.plan).Updates(map[string]any{
		"traffic_calc_mode": "down_only", "monthly_reset_enabled": false,
		"speed_limit_kbps": 2500, "max_connections": 30, "max_online_ips": 2, "over_limit_action": "warn_only",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&f.user).Updates(map[string]any{
		"traffic_used_bytes": f.plan.TrafficLimitBytes, "speed_limit_override": 1536,
	}).Error; err != nil {
		t.Fatal(err)
	}
	check := func(day int, notice string) {
		t.Helper()
		rec := send(http.MethodGet, "/api/me", false)
		var profile struct {
			Mode        string `json:"traffic_calc_mode"`
			Speed       int    `json:"speed_limit_kbps"`
			Connections int    `json:"max_connections"`
			IPs         int    `json:"max_online_ips"`
			Action      string `json:"over_limit_action"`
			Reset       bool   `json:"monthly_reset_enabled"`
			Day         int    `json:"reset_day"`
			Alerts      []struct{ Code, Message string }
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &profile) != nil {
			t.Fatalf("无法读取用户资料，状态码 %d", rec.Code)
		}
		if profile.Mode != "down_only" || profile.Speed != 1536 || profile.Connections != 30 ||
			profile.IPs != 2 || profile.Action != "warn_only" || profile.Day != day || profile.Reset != (day > 0) {
			t.Fatal("用户资料与实际生效的套餐或个人设置不一致")
		}
		if len(profile.Alerts) != 1 || profile.Alerts[0].Code != "quota_exceeded" || !strings.Contains(profile.Alerts[0].Message, notice) {
			t.Fatal("额度用尽后的提示与重置规则不一致")
		}
	}
	check(0, "未开启按月重置")
	if err := db.Model(&f.user).Update("custom_reset_day", 31).Error; err != nil {
		t.Fatal(err)
	}
	check(31, "等待下次重置")
}

func TestOfflinePortalRenewalAdvice(t *testing.T) {
	due := time.Date(2030, 3, 1, 0, 0, 0, 0, time.UTC)
	u := store.User{Enabled: true, SubEnabled: true, ExpireAt: &due}
	for _, action := range []string{"disable", "throttle", "auto_renew"} {
		u.Plan.ExpireAction = action
		for _, now := range []time.Time{due.Add(-time.Hour), due} {
			alerts := buildUserPortalAlerts(&u, 0, now)
			if len(alerts) != 1 {
				t.Fatal("缺少到期提醒")
			}
			message := alerts[0]["message"].(string)
			if strings.Contains(message, "自动续期") != (action == "auto_renew") ||
				strings.Contains(message, "联系管理员续期") == (action == "auto_renew") {
				t.Fatalf("到期提醒不符合套餐策略 %s", action)
			}
		}
	}
}

func TestOfflineSubscriptionBoundaries(t *testing.T) {
	due := time.Now().UTC()
	u := store.User{Enabled: true, SubEnabled: true, ExpireAt: &due}
	if !canPullSubscription(&u, due.Add(-time.Nanosecond)) || canPullSubscription(&u, due) {
		t.Fatal("订阅未按到期时刻停止")
	}
	u.ExpireAt = nil
	u.Enabled = false
	if canPullSubscription(&u, due) {
		t.Fatal("已停用账号仍能获取订阅")
	}
	u.Enabled = true
	u.Plan.TrafficLimitBytes = math.MaxInt64
	for _, tc := range []struct {
		used int64
		code string
		pct  int
	}{
		{math.MaxInt64 - 1, "quota_warning", 99},
		{math.MaxInt64, "quota_exceeded", 100},
	} {
		u.TrafficUsedBytes = tc.used
		alerts := buildUserPortalAlerts(&u, u.EffectiveTrafficLimit(), due)
		if len(alerts) != 1 || alerts[0]["code"] != tc.code || alerts[0]["pct"] != tc.pct ||
			u.IsBlockedAt(due) != (tc.pct == 100) || !canPullSubscription(&u, due) {
			t.Fatal("流量提示、订阅和节点封锁规则不一致")
		}
	}
}

// --- 管理员保留手动导出能力，但不应把已暂停的订阅当作可直接导入 ---
func TestOfflineAdminSubscriptionDelivery(t *testing.T) {
	st, send := offlinePlanRouter(t)
	plan := store.Plan{Name: "delivery"}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	set := func(key, value string) {
		t.Helper()
		if err := st.SetSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	type delivery struct {
		URL     string `json:"sub_url"`
		Allowed bool   `json:"sub_transport_allowed"`
	}
	set(store.SettingSubForceHTTPS, "true")
	body := fmt.Sprintf(`{"username":"delivery","plan_id":%d}`, plan.ID)
	res := send(http.MethodPost, "users", body, http.StatusCreated)
	var created delivery
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil || created.Allowed || !strings.HasPrefix(created.URL, "http://") {
		t.Fatal("开户时明文地址不应标为可用")
	}
	check := func(allowed bool) {
		t.Helper()
		var rows []delivery
		res := send(http.MethodGet, "users", "", http.StatusOK)
		if err := json.Unmarshal(res.Body.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].URL != created.URL || rows[0].Allowed != allowed {
			t.Fatalf("订阅地址或状态不一致，预期可用 %t", allowed)
		}
	}
	check(false)
	set(store.SettingSubForceHTTPS, "false")
	check(true)
	set(store.SettingSubGlobalEnabled, "false")
	check(false)
}
