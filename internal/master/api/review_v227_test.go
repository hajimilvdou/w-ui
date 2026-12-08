package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"w-ui/internal/master/api"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
)

func TestReviewV227ProxyRateLimitUpdaterSHA256RenewAndResetDate(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "v227.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// ---- R05: Registered local proxy missing X-Forwarded-For MUST still be rate-limited ----
	authSvc, err := api.NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetSettings(ctx, map[string]string{
		store.SettingNeverBanLocalIP:  "true",
		store.SettingLoginMaxAttempts: "2",
		store.SettingLoginLockMinutes: "5",
	})
	trustedPeers := map[netip.Addr]struct{}{netip.MustParseAddr("127.0.0.1"): {}}
	var checkedErr error
	proxyHandler := gateway.WithTrustedHTTPSProxies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authSvc.RecordLoginFailure(ctx, r)
		checkedErr = authSvc.CheckLoginAllowed(ctx, r)
		w.WriteHeader(http.StatusOK)
	}), trustedPeers)

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest("POST", "/api/auth/login", nil)
		req.RemoteAddr = "127.0.0.1:40001"
		req.Header.Set("X-Forwarded-Proto", "https")
		// Intentionally omit X-Forwarded-For!
		proxyHandler.ServeHTTP(httptest.NewRecorder(), req)
	}
	if checkedErr == nil {
		t.Fatal("R05 violation: trusted local proxy missing X-Forwarded-For must NOT bypass login rate limiting")
	}

	// Reset rate limit settings to high defaults before API tests.
	_ = st.SetSettings(ctx, map[string]string{store.SettingLoginMaxAttempts: "20"})

	// ---- Setup Admin & User routers ----
	h := hub.NewHub(st)
	tlsMgr, err := gateway.NewTLSManager(filepath.Join(tmpDir, "certs"))
	if err != nil {
		t.Fatal(err)
	}
	skinMgr, err := skin.NewManager(filepath.Join(tmpDir, "skins"))
	if err != nil {
		t.Fatal(err)
	}
	gw := gateway.NewGateway(&gateway.DomainConfig{AdminPath: "/w-test", UserPath: "/u-test"}, gateway.Handlers{})
	adminSrv := httptest.NewServer(api.NewAdminRouter(api.AdminDeps{
		Store:   st,
		Hub:     h,
		Auth:    authSvc,
		Gateway: gw,
		TLS:     tlsMgr,
		Skins:   skinMgr,
		DataDir: tmpDir,
	}))
	defer adminSrv.Close()
	userSrv := httptest.NewServer(api.NewUserRouter(st, h, authSvc))
	defer userSrv.Close()

	reqJSON := func(baseURL, method, path string, ck *http.Cookie, body any) (int, []byte, []*http.Cookie) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, baseURL+path, rdr)
		req.Header.Set("Content-Type", "application/json")
		if ck != nil {
			req.AddCookie(ck)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, raw, resp.Cookies()
	}

	code, raw, cookies := reqJSON(adminSrv.URL, "POST", "/api/auth/setup", nil, map[string]any{
		"username": "admin", "password": "Password123!",
	})
	if code != 200 && code != 201 {
		t.Fatalf("setup failed: %d %s", code, raw)
	}
	adminCookie := cookies[0]

	// ---- R07: Network binary update MUST reject missing/invalid SHA-256 BEFORE downloading ----
	var fakeHits atomic.Int32
	fakeBinSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fakeHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0x7f, 'E', 'L', 'F', 1, 2, 3, 4})
	}))
	defer fakeBinSrv.Close()

	code, raw, _ = reqJSON(adminSrv.URL, "POST", "/api/system/update/apply", adminCookie, map[string]any{
		"download_url": fakeBinSrv.URL + "/w-ui-master",
		"sha256":       "",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("R07 expected 400 on missing sha256, got %d %s", code, raw)
	}
	if fakeHits.Load() != 0 {
		t.Fatalf("R07 violation: downloader hit remote URL %d times despite missing sha256", fakeHits.Load())
	}

	// ---- R08: Concurrent user renew accumulates both intervals + deleted user reset-token returns 404 ----
	plan := store.Plan{
		Name:                "NoResetPlan",
		TrafficLimitBytes:   10 << 30,
		MonthlyResetEnabled: false,
		ResetDay:            31,
	}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	code, raw, _ = reqJSON(adminSrv.URL, "POST", "/api/users", adminCookie, map[string]any{
		"username": "alice", "password": "AlicePass1!", "plan_id": plan.ID, "expire_days": 10,
	})
	if code != http.StatusCreated {
		t.Fatalf("create user failed: %d %s", code, raw)
	}
	var created struct {
		User store.User `json:"user"`
	}
	_ = json.Unmarshal(raw, &created)
	initialExp := *created.User.ExpireAt

	// Fire 2 concurrent +10 day renewals -> must accumulate +20 days!
	var wg sync.WaitGroup
	errs := make(chan string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, b, _ := reqJSON(adminSrv.URL, "POST", fmt.Sprintf("/api/users/%d/renew", created.User.ID), adminCookie, map[string]any{"days": 10})
			if c != http.StatusOK {
				errs <- fmt.Sprintf("renew failed: %d %s", c, b)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	var afterRenew store.User
	if err := st.ReadDB().First(&afterRenew, created.User.ID).Error; err != nil {
		t.Fatal(err)
	}
	expectedExp := initialExp.AddDate(0, 0, 20)
	if afterRenew.ExpireAt == nil || afterRenew.ExpireAt.Sub(expectedExp).Abs() > 2*time.Second {
		t.Fatalf("R08 concurrent renew lost days: got %v want ~%v (initial %v)", afterRenew.ExpireAt, expectedExp, initialExp)
	}

	// Admin reset-token on valid user persists to DB, and on missing user returns 404.
	oldSubToken := created.User.SubToken
	code, raw, _ = reqJSON(adminSrv.URL, "POST", fmt.Sprintf("/api/users/%d/reset-token", created.User.ID), adminCookie, nil)
	if code != http.StatusOK {
		t.Fatalf("admin reset-token failed: %d %s", code, raw)
	}
	var resetResp struct {
		SubToken string `json:"sub_token"`
	}
	_ = json.Unmarshal(raw, &resetResp)
	if resetResp.SubToken == "" || resetResp.SubToken == oldSubToken {
		t.Fatalf("expected rotated sub_token, got %q", resetResp.SubToken)
	}
	var afterReset store.User
	_ = st.ReadDB().First(&afterReset, created.User.ID).Error
	if afterReset.SubToken != resetResp.SubToken {
		t.Fatalf("R08 reset-token did not persist to DB: resp=%q db=%q", resetResp.SubToken, afterReset.SubToken)
	}

	code, _, _ = reqJSON(adminSrv.URL, "POST", "/api/users/999999/reset-token", adminCookie, nil)
	if code != http.StatusNotFound {
		t.Fatalf("R08 expected 404 for nonexistent user reset-token, got %d", code)
	}

	// ---- R09: Unified UTC monthly reset rules (leap/non-leap Feb, bind_date, CustomResetDay override, ranToday) ----
	febLeap := store.TrafficResetDate(time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC), 31)
	if febLeap.Format("2006-01-02") != "2024-02-29" {
		t.Fatalf("expected leap Feb 31 -> 2024-02-29, got %s", febLeap.Format("2006-01-02"))
	}
	febNonLeap := store.TrafficResetDate(time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC), 31)
	if febNonLeap.Format("2006-01-02") != "2025-02-28" {
		t.Fatalf("expected non-leap Feb 31 -> 2025-02-28, got %s", febNonLeap.Format("2006-01-02"))
	}
	bindUser := store.User{
		CreatedAt: time.Date(2026, 1, 30, 12, 0, 0, 0, time.UTC),
		Plan:      store.Plan{MonthlyResetEnabled: true, ResetMode: "bind_date", ResetDay: 1},
	}
	if d, ok := bindUser.TrafficResetDay(); !ok || d != 30 {
		t.Fatalf("expected bind_date reset day=30 enabled=true, got %d %v", d, ok)
	}

	// User custom_reset_day overrides disabled plan reset and /api/me reflects today's ranToday state!
	nowUTC := time.Now().UTC()
	todayDay := nowUTC.Day()
	_ = st.DB().Model(&store.User{}).Where("id = ?", created.User.ID).Update("custom_reset_day", todayDay).Error

	code, raw, uCookies := reqJSON(userSrv.URL, "POST", "/api/auth/login", nil, map[string]any{
		"username": "alice", "password": "AlicePass1!",
	})
	if code != http.StatusOK || len(uCookies) == 0 {
		t.Fatalf("user login failed: %d %s", code, raw)
	}
	userCookie := uCookies[0]

	// Before scheduler marks today done -> monthly_reset_enabled=true, reset_day=todayDay, days_until_reset=0!
	code, raw, _ = reqJSON(userSrv.URL, "GET", "/api/me", userCookie, nil)
	if code != http.StatusOK {
		t.Fatalf("/api/me failed: %d %s", code, raw)
	}
	var meBefore struct {
		MonthlyResetEnabled bool `json:"monthly_reset_enabled"`
		ResetDay            int  `json:"reset_day"`
		DaysUntilReset      int  `json:"days_until_reset"`
	}
	_ = json.Unmarshal(raw, &meBefore)
	if !meBefore.MonthlyResetEnabled || meBefore.ResetDay != todayDay || meBefore.DaysUntilReset != 0 {
		t.Fatalf("R09 /api/me before reset mismatch: %+v (want enabled=true day=%d days=0)", meBefore, todayDay)
	}

	// After scheduler marks today done -> days_until_reset advances to next month (>0)!
	_ = st.SetSetting(ctx, store.SettingLastTrafficResetDate, nowUTC.Format("2006-01-02"))
	code, raw, _ = reqJSON(userSrv.URL, "GET", "/api/me", userCookie, nil)
	if code != http.StatusOK {
		t.Fatalf("/api/me after reset failed: %d %s", code, raw)
	}
	var meAfter struct {
		DaysUntilReset int `json:"days_until_reset"`
	}
	_ = json.Unmarshal(raw, &meAfter)
	if meAfter.DaysUntilReset < 27 {
		t.Fatalf("R09 /api/me after scheduler ran today should show next cycle (>=27 days), got %d", meAfter.DaysUntilReset)
	}

	// Deleted user: store.ResetUserSubscriptionToken returns ErrRecordNotFound and portal /api/me/reset-token rejects (401/404).
	_ = st.DB().Delete(&store.User{}, created.User.ID).Error
	if _, rerr := st.ResetUserSubscriptionToken(ctx, created.User.ID); rerr == nil {
		t.Fatal("R08 expected ResetUserSubscriptionToken to fail on deleted user")
	}
	code, _, _ = reqJSON(userSrv.URL, "POST", "/api/me/reset-token", userCookie, nil)
	if code != http.StatusNotFound && code != http.StatusUnauthorized {
		t.Fatalf("R08 expected 404 or 401 on deleted user /api/me/reset-token, got %d", code)
	}
}
