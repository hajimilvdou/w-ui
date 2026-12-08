package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"w-ui/internal/master/api"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func setupV228Env(t *testing.T) (
	st *store.Store,
	h *hub.Hub,
	auth *api.AuthService,
	gw *gateway.Gateway,
	httpsRT *gateway.HTTPSRuntime,
	srv *httptest.Server,
	adminClient *http.Client,
	adminPath string,
	userPath string,
) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	var err error
	st, err = store.Open(filepath.Join(dir, "v228.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	adminPath = st.GetSetting(ctx, store.SettingAdminPath, "/w-admin")
	userPath = st.GetSetting(ctx, store.SettingUserPath, "/u-box")
	h = hub.NewHub(st)
	auth, err = api.NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}
	tlsMgr, err := gateway.NewTLSManager(filepath.Join(dir, "certs"))
	if err != nil {
		t.Fatal(err)
	}
	skinMgr, err := skin.NewManager(filepath.Join(dir, "skins"))
	if err != nil {
		t.Fatal(err)
	}
	gw = gateway.NewGateway(&gateway.DomainConfig{
		AdminPath: adminPath,
		UserPath:  userPath,
	}, gateway.Handlers{})
	httpsRT = gateway.NewHTTPSRuntime(gw, tlsMgr, nil, "127.0.0.1:0", "", "127.0.0.1:12889")
	t.Cleanup(func() { httpsRT.Stop() })

	adminAPI := api.NewAdminRouter(api.AdminDeps{
		Store:        st,
		Hub:          h,
		Auth:         auth,
		Gateway:      gw,
		TLS:          tlsMgr,
		HTTPSRuntime: httpsRT,
		Skins:        skinMgr,
		DataDir:      dir,
	})
	userAPI := api.NewUserRouter(st, h, auth)
	gw.SetHandlers(gateway.Handlers{
		AdminAPI: adminAPI,
		UserAPI:  userAPI,
	})
	srv = httptest.NewServer(gw)
	t.Cleanup(srv.Close)

	jar, _ := cookiejar.New(nil)
	adminClient = &http.Client{Jar: jar}
	resp, err := adminClient.Post(srv.URL+adminPath+"/api/auth/setup", "application/json",
		strings.NewReader(`{"username":"admin","password":"Password123!"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("admin setup failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()
	return
}

func TestV04UserSessionEpochRevocationOnSelfChangeAndAdminReset(t *testing.T) {
	st, _, auth, _, _, srv, adminClient, adminPath, userPath := setupV228Env(t)

	plan := store.Plan{Name: "Basic", TrafficLimitBytes: 10 << 30}
	st.DB().Create(&plan)
	pwdHash, _ := api.HashPassword("initpass")
	u1 := store.User{Username: "alice", PasswordHash: pwdHash, UUID: "u-v04-1", SubToken: "tok-v04-1", PlanID: plan.ID, Enabled: true}
	u2 := store.User{Username: "bob", PasswordHash: pwdHash, UUID: "u-v04-2", SubToken: "tok-v04-2", PlanID: plan.ID, Enabled: true}
	st.DB().Create(&u1)
	st.DB().Create(&u2)

	loginUser := func(username, password string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		resp, err := c.Post(srv.URL+userPath+"/api/auth/login", "application/json",
			strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s failed: err=%v status=%v", username, err, resp)
		}
		_ = resp.Body.Close()
		return c
	}

	checkAuthed := func(c *http.Client) (statusAuthed bool, meCode int) {
		r1, err := c.Get(srv.URL + userPath + "/api/auth/status")
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Authed bool `json:"authed"`
		}
		_ = json.NewDecoder(r1.Body).Decode(&body)
		_ = r1.Body.Close()

		r2, err := c.Get(srv.URL + userPath + "/api/me")
		if err != nil {
			t.Fatal(err)
		}
		_ = r2.Body.Close()
		return body.Authed, r2.StatusCode
	}

	// Also verify legacy JWT with Epoch=0 works before first password change.
	legacyTok, err := auth.IssueToken(u1.ID, u1.Username, "user", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	reqLegacy, _ := http.NewRequest(http.MethodGet, srv.URL+userPath+"/api/me", nil)
	reqLegacy.AddCookie(&http.Cookie{Name: api.UserCookieName, Value: legacyTok})
	resLegacy, err := http.DefaultClient.Do(reqLegacy)
	if err != nil || resLegacy.StatusCode != http.StatusOK {
		t.Fatalf("expected legacy Epoch=0 token accepted before first password change, got err=%v resp=%v", err, resLegacy)
	}
	_ = resLegacy.Body.Close()

	// Two devices for alice + one device for bob.
	devA := loginUser("alice", "initpass")
	devB := loginUser("alice", "initpass")
	bobClient := loginUser("bob", "initpass")

	// Device A changes password -> Device A stays valid, Device B + legacy token are revoked!
	chgResp, err := devA.Post(srv.URL+userPath+"/api/me/password", "application/json",
		strings.NewReader(`{"current_password":"initpass","new_password":"newpass1"}`))
	if err != nil || chgResp.StatusCode != http.StatusOK {
		t.Fatalf("change password failed: err=%v status=%v", err, chgResp)
	}
	_ = chgResp.Body.Close()

	if authed, code := checkAuthed(devA); !authed || code != http.StatusOK {
		t.Fatalf("Device A should remain authenticated after self password change: authed=%v code=%d", authed, code)
	}
	if authed, code := checkAuthed(devB); authed || code != http.StatusUnauthorized {
		t.Fatalf("Device B must be revoked after Device A password change: authed=%v code=%d", authed, code)
	}
	resLegacy2, _ := http.DefaultClient.Do(reqLegacy)
	_ = resLegacy2.Body.Close()
	if resLegacy2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("legacy token must be revoked after password change, got %d", resLegacy2.StatusCode)
	}

	// Admin updating non-password profile fields (and attempting forged session_epoch/quota_reset_utc_date) must preserve Device A and ignore protected fields.
	putReq, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s%s/api/users/%d", srv.URL, adminPath, u1.ID),
		strings.NewReader(`{"remark":"vip","session_epoch":0,"quota_reset_utc_date":"2099-01-01"}`))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := adminClient.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("admin profile edit failed: err=%v resp=%v", err, putResp)
	}
	_ = putResp.Body.Close()
	var uAfterProfile store.User
	st.DB().First(&uAfterProfile, u1.ID)
	if uAfterProfile.SessionEpoch != 1 || uAfterProfile.QuotaResetUTCDate != "" {
		t.Fatalf("protected fields were modified: epoch=%d resetDate=%q", uAfterProfile.SessionEpoch, uAfterProfile.QuotaResetUTCDate)
	}
	if authed, code := checkAuthed(devA); !authed || code != http.StatusOK {
		t.Fatalf("Device A should stay authenticated after non-password admin edit: authed=%v code=%d", authed, code)
	}

	// Admin resets alice's password -> Device A is revoked too, while Bob stays authenticated!
	resetReq, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s%s/api/users/%d", srv.URL, adminPath, u1.ID),
		strings.NewReader(`{"password":"adminreset2"}`))
	resetReq.Header.Set("Content-Type", "application/json")
	resetResp, err := adminClient.Do(resetReq)
	if err != nil || resetResp.StatusCode != http.StatusOK {
		t.Fatalf("admin password reset failed: err=%v resp=%v", err, resetResp)
	}
	_ = resetResp.Body.Close()

	if authed, code := checkAuthed(devA); authed || code != http.StatusUnauthorized {
		t.Fatalf("Device A must be revoked after admin password reset: authed=%v code=%d", authed, code)
	}
	if authed, code := checkAuthed(bobClient); !authed || code != http.StatusOK {
		t.Fatalf("Bob must stay authenticated when Alice's password is reset: authed=%v code=%d", authed, code)
	}
}

func TestV03ResetTrafficSetsQuotaResetUTCDateAnd404sUnknown(t *testing.T) {
	st, _, _, _, _, srv, adminClient, adminPath, _ := setupV228Env(t)

	plan := store.Plan{Name: "P"}
	st.DB().Create(&plan)
	u := store.User{Username: "resetme", PasswordHash: "x", UUID: "u-v03-1", SubToken: "tok-v03-1", PlanID: plan.ID, TrafficUsedBytes: 99999, Enabled: true}
	st.DB().Create(&u)

	resp, err := adminClient.Post(fmt.Sprintf("%s%s/api/users/%d/reset-traffic", srv.URL, adminPath, u.ID), "application/json", nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("reset-traffic failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	var after store.User
	st.DB().First(&after, u.ID)
	today := time.Now().UTC().Format(time.DateOnly)
	if after.TrafficUsedBytes != 0 || after.QuotaResetUTCDate != today {
		t.Fatalf("expected used=0 & quota_reset_utc_date=%q, got used=%d date=%q", today, after.TrafficUsedBytes, after.QuotaResetUTCDate)
	}

	resp404, err := adminClient.Post(srv.URL+adminPath+"/api/users/999999/reset-traffic", "application/json", nil)
	if err != nil || resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for missing user reset-traffic, got err=%v resp=%v", err, resp404)
	}
	_ = resp404.Body.Close()
}

func TestV06CertsHTTPSEnableRollsBackOnBusyPort(t *testing.T) {
	ctx := context.Background()
	st, _, _, _, httpsRT, srv, adminClient, adminPath, _ := setupV228Env(t)

	if err := st.SetSettings(ctx, map[string]string{
		store.SettingProbeDomain: "panel.example.com",
		store.SettingPanelDomain: "panel.example.com",
	}); err != nil {
		t.Fatal(err)
	}

	// Start initial HTTPS listener via API on ephemeral loopback port.
	freeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr1 := freeLn.Addr().String()
	_ = freeLn.Close()

	postPanel := func(path, body string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+adminPath+path, strings.NewReader(body))
		req.Host = "panel.example.com"
		req.Header.Set("Content-Type", "application/json")
		for _, ck := range adminClient.Jar.Cookies(req.URL) {
			req.AddCookie(ck)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp1 := postPanel("/api/certs/https/enable", fmt.Sprintf(`{"mode":"mode_a","https_addr":%q}`, addr1))
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("initial https enable failed: status=%d", resp1.StatusCode)
	}
	_ = resp1.Body.Close()

	// Occupy a second port and try switching via API -> must return 400, keep addr1 active and persisted!
	busyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busyLn.Close() }()
	busyAddr := busyLn.Addr().String()

	resp2 := postPanel("/api/certs/https/enable", fmt.Sprintf(`{"mode":"mode_c","https_addr":%q}`, busyAddr))
	if resp2.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on busy port switch, got status=%d", resp2.StatusCode)
	}
	_ = resp2.Body.Close()

	if got := st.GetSetting(ctx, store.SettingHTTPSListenAddr, ""); got != addr1 {
		t.Fatalf("expected persisted https_listen_addr unchanged (%s), got %s", addr1, got)
	}
	if got := st.GetSetting(ctx, store.SettingIngressMode, ""); got != "mode_a" {
		t.Fatalf("expected persisted ingress_mode unchanged (mode_a), got %s", got)
	}
	status := httpsRT.Status("mode_a", addr1, []string{"panel.example.com"}, false, "")
	if !status.Active || status.HTTPSAddr != addr1 {
		t.Fatalf("expected old HTTPS listener still active on %s, got %+v", addr1, status)
	}
}

func TestV07UpdaterUploadAndDownloadSizeLimits(t *testing.T) {
	_, _, _, _, _, srv, adminClient, adminPath, _ := setupV228Env(t)

	// 1. Missing file in multipart upload -> 400 on both endpoints.
	for _, ep := range []string{"/api/system/update/apply", "/api/system/update/agents"} {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("sha256", "abc")
		_ = mw.Close()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+adminPath+ep, &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := adminClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s missing file: expected 400, got %d", ep, resp.StatusCode)
		}
	}

	// 2. Oversize (> 128 MiB) multipart upload streamed via io.Pipe -> 413 Request Entity Too Large on both endpoints.
	for _, ep := range []string{"/api/system/update/apply", "/api/system/update/agents"} {
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		go func() {
			part, err := mw.CreateFormFile("file", "huge.bin")
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_, _ = part.Write([]byte{0x7f, 'E', 'L', 'F'})
			chunk := make([]byte, 64<<10)
			// Write 128 MiB + 128 KiB to exceed MaxUpdateBinaryBytes + 64 KiB form overhead.
			rem := int64(protocol.MaxUpdateBinaryBytes) + (128 << 10)
			for rem > 0 {
				n := int64(len(chunk))
				if rem < n {
					n = rem
				}
				if _, err := part.Write(chunk[:n]); err != nil {
					_ = pw.Close()
					return
				}
				rem -= n
			}
			_ = mw.Close()
			_ = pw.Close()
		}()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+adminPath+ep, pr)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := adminClient.Do(req)
		if err != nil {
			t.Fatalf("%s oversize upload request err: %v", ep, err)
		}
		_ = resp.Body.Close()
		_ = pr.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s oversize upload: expected 413, got %d", ep, resp.StatusCode)
		}
	}

	// 3. Oversize download via /api/system/update/apply JSON URL -> rejected with 128 MiB error (not truncated).
	h := sha256.New()
	_, _ = h.Write([]byte{0x7f, 'E', 'L', 'F'})
	dummySHA := hex.EncodeToString(h.Sum(nil))
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0x7f, 'E', 'L', 'F'})
		chunk := make([]byte, 64<<10)
		rem := int64(protocol.MaxUpdateBinaryBytes) + 1 - 4
		for rem > 0 {
			n := int64(len(chunk))
			if rem < n {
				n = rem
			}
			if _, err := w.Write(chunk[:n]); err != nil {
				return
			}
			rem -= n
		}
	}))
	defer dlSrv.Close()

	respDL, err := adminClient.Post(srv.URL+adminPath+"/api/system/update/apply", "application/json",
		strings.NewReader(fmt.Sprintf(`{"download_url":%q,"sha256":%q}`, dlSrv.URL, dummySHA)))
	if err != nil {
		t.Fatal(err)
	}
	rawDL, _ := io.ReadAll(respDL.Body)
	_ = respDL.Body.Close()
	if respDL.StatusCode != http.StatusBadRequest || !strings.Contains(string(rawDL), "128 MiB") {
		t.Fatalf("expected 400 with 128 MiB error on oversize download, got %d %s", respDL.StatusCode, string(rawDL))
	}
}

func TestV08RestoreReturnsCanonicalGatewayAdminPath(t *testing.T) {
	ctx := context.Background()
	_, _, _, gw, _, srv, adminClient, adminPath, _ := setupV228Env(t)

	// Build a valid backup DB whose stored admin_path has a trailing slash & different prefix.
	candPath := filepath.Join(t.TempDir(), "backup.db")
	candStore, err := store.Open(candPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := candStore.SetSetting(ctx, store.SettingAdminPath, "/w-restored-path/"); err != nil {
		t.Fatal(err)
	}
	_ = candStore.Close()
	rawDB, err := os.ReadFile(candPath)
	if err != nil {
		t.Fatal(err)
	}

	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "backup.db")
	_, _ = fw.Write(rawDB)
	_ = mw.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+adminPath+"/api/backup/restore", &mp)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := adminClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		OK        bool   `json:"ok"`
		AdminPath string `json:"admin_path"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !out.OK {
		t.Fatalf("restore failed: status=%d out=%+v", resp.StatusCode, out)
	}
	if out.AdminPath != "/w-restored-path" || gw.Config().AdminPath != "/w-restored-path" {
		t.Fatalf("expected canonical /w-restored-path, got resp=%q gw=%q", out.AdminPath, gw.Config().AdminPath)
	}
}

func TestV09ConcurrentSingleAndBatchRenewAccumulateDays(t *testing.T) {
	st, _, _, _, _, srv, adminClient, adminPath, _ := setupV228Env(t)

	plan := store.Plan{Name: "P"}
	st.DB().Create(&plan)
	baseExp := time.Now().UTC().AddDate(0, 0, 10).Truncate(time.Second)
	u := store.User{Username: "renew-race", PasswordHash: "x", UUID: "u-v09-1", SubToken: "tok-v09-1", PlanID: plan.ID, ExpireAt: &baseExp, Enabled: true}
	st.DB().Create(&u)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		resp, err := adminClient.Post(fmt.Sprintf("%s%s/api/users/%d/renew", srv.URL, adminPath, u.ID),
			"application/json", strings.NewReader(`{"days":15}`))
		if err != nil {
			errs <- err
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			errs <- fmt.Errorf("single renew status %d", resp.StatusCode)
		}
	}()
	go func() {
		defer wg.Done()
		resp, err := adminClient.Post(srv.URL+adminPath+"/api/users/batch-action",
			"application/json", strings.NewReader(fmt.Sprintf(`{"user_ids":[%d],"action":"renew_days","days":25}`, u.ID)))
		if err != nil {
			errs <- err
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			errs <- fmt.Errorf("batch renew status %d", resp.StatusCode)
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	var after store.User
	st.DB().First(&after, u.ID)
	want := baseExp.AddDate(0, 0, 40)
	if after.ExpireAt == nil || after.ExpireAt.Sub(want).Abs() > 2*time.Second {
		t.Fatalf("expected cumulative +40 days (%s), got %v", want.Format(time.RFC3339), after.ExpireAt)
	}
}

func TestO01UsersAnalyticsSQLiteAggregationMatchesExactTotals(t *testing.T) {
	st, _, _, _, _, srv, adminClient, adminPath, _ := setupV228Env(t)

	plan := store.Plan{Name: "Pro", TrafficLimitBytes: 10 << 30}
	st.DB().Create(&plan)
	u1 := store.User{Username: "u1", PasswordHash: "x", UUID: "u-o01-1", SubToken: "tok-o01-1", PlanID: plan.ID, TrafficUsedBytes: 1500, Enabled: true}
	u2 := store.User{Username: "u2", PasswordHash: "x", UUID: "u-o01-2", SubToken: "tok-o01-2", PlanID: plan.ID, TrafficUsedBytes: 500, Enabled: true}
	st.DB().Create(&u1)
	st.DB().Create(&u2)

	now := time.Now().UTC()
	today := now.Format(time.DateOnly)
	dayMinus2 := now.AddDate(0, 0, -2).Format(time.DateOnly)
	dayMinus10 := now.AddDate(0, 0, -10).Format(time.DateOnly)

	// u1 spans 2 nodes & 2 inbounds on today (must count as 1 active user, sum raw bytes);
	// u2 has a 0-byte row on today (must NOT count as active today) + active row 10 days ago.
	rows := []store.TrafficDaily{
		{StatDate: today, UserID: u1.ID, NodeID: 1, InboundID: 1, RawUpBytes: 100, RawDownBytes: 200, BilledBytes: 300},
		{StatDate: today, UserID: u1.ID, NodeID: 2, InboundID: 2, RawUpBytes: 300, RawDownBytes: 400, BilledBytes: 700},
		{StatDate: today, UserID: u2.ID, NodeID: 1, InboundID: 1, RawUpBytes: 0, RawDownBytes: 0, BilledBytes: 0},
		{StatDate: dayMinus2, UserID: u1.ID, NodeID: 1, InboundID: 1, RawUpBytes: 50, RawDownBytes: 50, BilledBytes: 100},
		{StatDate: dayMinus2, UserID: u2.ID, NodeID: 1, InboundID: 1, RawUpBytes: 25, RawDownBytes: 75, BilledBytes: 100},
		{StatDate: dayMinus10, UserID: u2.ID, NodeID: 2, InboundID: 3, RawUpBytes: 400, RawDownBytes: 600, BilledBytes: 1000},
	}
	for _, r := range rows {
		if err := st.DB().Create(&r).Error; err != nil {
			t.Fatal(err)
		}
	}

	resp, err := adminClient.Get(srv.URL + adminPath + "/api/analytics/users?range=week")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("analytics users failed: err=%v resp=%v", err, resp)
	}
	var out struct {
		KPI struct {
			TodayActive      int   `json:"today_active"`
			PeriodTotalBytes int64 `json:"period_total_bytes"`
		} `json:"kpi"`
		DAU30 []struct {
			Date  string `json:"date"`
			Count int    `json:"count"`
		} `json:"dau_30d"`
		Users []struct {
			ID        uint  `json:"id"`
			UpBytes   int64 `json:"up_bytes"`
			DownBytes int64 `json:"down_bytes"`
		} `json:"users"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	_ = resp.Body.Close()

	if out.KPI.TodayActive != 1 {
		t.Fatalf("expected today_active=1 (u1 across 2 nodes, u2 0-byte excluded), got %d", out.KPI.TodayActive)
	}
	// Week range includes today + dayMinus2 (not dayMinus10): u1=(450 up, 650 down)=1100, u2=(25 up, 75 down)=100 => total 1200.
	if out.KPI.PeriodTotalBytes != 1200 {
		t.Fatalf("expected week period_total_bytes=1200, got %d", out.KPI.PeriodTotalBytes)
	}
	if len(out.DAU30) != 30 {
		t.Fatalf("expected 30 dau_30d points, got %d", len(out.DAU30))
	}
	dauByDate := map[string]int{}
	for _, pt := range out.DAU30 {
		dauByDate[pt.Date] = pt.Count
	}
	if dauByDate[today] != 1 || dauByDate[dayMinus2] != 2 || dauByDate[dayMinus10] != 1 {
		t.Fatalf("unexpected dau_30d counts: today=%d d-2=%d d-10=%d", dauByDate[today], dauByDate[dayMinus2], dauByDate[dayMinus10])
	}
	for _, u := range out.Users {
		if u.ID == u1.ID && (u.UpBytes != 450 || u.DownBytes != 650) {
			t.Fatalf("u1 week totals mismatch: up=%d down=%d", u.UpBytes, u.DownBytes)
		}
		if u.ID == u2.ID && (u.UpBytes != 25 || u.DownBytes != 75) {
			t.Fatalf("u2 week totals mismatch: up=%d down=%d", u.UpBytes, u.DownBytes)
		}
	}
}
