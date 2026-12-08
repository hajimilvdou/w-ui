package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func TestUpgradesU1U2U3U4U10U11(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wui.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	h := hub.NewHub(st)
	auth, err := NewAuthService(st)
	if err != nil {
		t.Fatalf("new auth: %v", err)
	}
	adminSrv := httptest.NewServer(NewAdminRouter(AdminDeps{
		Store:   st,
		Hub:     h,
		Auth:    auth,
		DataDir: dir,
	}))
	defer adminSrv.Close()

	userSrv := httptest.NewServer(NewUserRouter(st, h, auth))
	defer userSrv.Close()

	doJSON := func(base, method, path string, cookie *http.Cookie, body any) (*http.Response, []byte) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, base+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, raw
	}

	// Setup admin
	resSetup, _ := doJSON(adminSrv.URL, "POST", "/api/auth/setup", nil, map[string]any{
		"username": "rootadmin",
		"password": "OldPassword123!",
	})
	if resSetup.StatusCode != 200 || len(resSetup.Cookies()) == 0 {
		t.Fatalf("setup failed: %d", resSetup.StatusCode)
	}
	cookieA := resSetup.Cookies()[0]

	// Second login simulating device B
	resLoginB, _ := doJSON(adminSrv.URL, "POST", "/api/auth/login", nil, map[string]any{
		"username": "rootadmin",
		"password": "OldPassword123!",
	})
	if resLoginB.StatusCode != 200 || len(resLoginB.Cookies()) == 0 {
		t.Fatalf("login B failed: %d", resLoginB.StatusCode)
	}
	cookieB := resLoginB.Cookies()[0]

	// U1: Change password -> device B cookie MUST be immediately revoked while returned fresh cookie works!
	resChg, rawChg := doJSON(adminSrv.URL, "POST", "/api/auth/change-password", cookieA, map[string]any{
		"current_password": "OldPassword123!",
		"new_password":     "NewPassword456!",
	})
	if resChg.StatusCode != 200 || len(resChg.Cookies()) == 0 {
		t.Fatalf("change password failed: %d %s", resChg.StatusCode, string(rawChg))
	}
	freshCookie := resChg.Cookies()[0]

	resRevokedB, _ := doJSON(adminSrv.URL, "GET", "/api/settings", cookieB, nil)
	if resRevokedB.StatusCode != 401 {
		t.Fatalf("expected old device B session to be revoked (401), got %d", resRevokedB.StatusCode)
	}
	resFreshOK, _ := doJSON(adminSrv.URL, "GET", "/api/settings", freshCookie, nil)
	if resFreshOK.StatusCode != 200 {
		t.Fatalf("expected fresh cookie after password change to return 200, got %d", resFreshOK.StatusCode)
	}

	// U4: Create plan + 2 users, run batch renew / disable / enable
	p := store.Plan{Name: "BatchPlan", TrafficLimitBytes: 100 << 30, MonthlyResetEnabled: true, ResetDay: 20}
	_ = st.DB().Create(&p).Error
	_, rawU1 := doJSON(adminSrv.URL, "POST", "/api/users", freshCookie, map[string]any{
		"username": "u_batch_1", "password": "UserPass1!", "plan_id": p.ID, "expire_days": 3,
	})
	_, rawU2 := doJSON(adminSrv.URL, "POST", "/api/users", freshCookie, map[string]any{
		"username": "u_batch_2", "password": "UserPass2!", "plan_id": p.ID, "expire_days": 30,
	})
	var u1Wrap, u2Wrap struct {
		User store.User `json:"user"`
	}
	_ = json.Unmarshal(rawU1, &u1Wrap)
	_ = json.Unmarshal(rawU2, &u2Wrap)

	resBatch, rawBatch := doJSON(adminSrv.URL, "POST", "/api/users/batch-action", freshCookie, map[string]any{
		"user_ids": []uint{u1Wrap.User.ID, u2Wrap.User.ID},
		"action":   "disable",
	})
	if resBatch.StatusCode != 200 {
		t.Fatalf("batch disable failed: %d %s", resBatch.StatusCode, string(rawBatch))
	}
	resBatchEn, _ := doJSON(adminSrv.URL, "POST", "/api/users/batch-action", freshCookie, map[string]any{
		"user_ids": []uint{u1Wrap.User.ID, u2Wrap.User.ID},
		"action":   "enable",
	})
	if resBatchEn.StatusCode != 200 {
		t.Fatalf("batch enable failed: %d", resBatchEn.StatusCode)
	}

	// U10 + U11: Set u1 usage to 85% and login to User Portal -> verify alerts + days_until_reset + self-service password change!
	_ = st.DB().Model(&store.User{}).Where("id = ?", u1Wrap.User.ID).Update("traffic_used_bytes", int64(85)<<30).Error
	resULog, _ := doJSON(userSrv.URL, "POST", "/api/auth/login", nil, map[string]any{
		"username": "u_batch_1", "password": "UserPass1!",
	})
	if resULog.StatusCode != 200 || len(resULog.Cookies()) == 0 {
		t.Fatalf("user login failed: %d", resULog.StatusCode)
	}
	uCookie := resULog.Cookies()[0]
	resMe, rawMe := doJSON(userSrv.URL, "GET", "/api/me", uCookie, nil)
	if resMe.StatusCode != 200 {
		t.Fatalf("GET /api/me failed: %d", resMe.StatusCode)
	}
	var meData struct {
		DaysUntilReset int              `json:"days_until_reset"`
		Alerts         []map[string]any `json:"alerts"`
	}
	_ = json.Unmarshal(rawMe, &meData)
	if meData.DaysUntilReset < 1 || meData.DaysUntilReset > 31 {
		t.Fatalf("unexpected days_until_reset=%d", meData.DaysUntilReset)
	}
	if len(meData.Alerts) < 2 {
		t.Fatalf("expected >=2 alerts (expiring_soon + quota_warning), got %+v", meData.Alerts)
	}

	resUPwd, rawUPwd := doJSON(userSrv.URL, "POST", "/api/me/password", uCookie, map[string]any{
		"current_password": "UserPass1!",
		"new_password":     "UserNewPass9!",
	})
	if resUPwd.StatusCode != 200 {
		t.Fatalf("POST /api/me/password failed: %d %s", resUPwd.StatusCode, string(rawUPwd))
	}
	resULogNew, _ := doJSON(userSrv.URL, "POST", "/api/auth/login", nil, map[string]any{
		"username": "u_batch_1", "password": "UserNewPass9!",
	})
	if resULogNew.StatusCode != 200 {
		t.Fatalf("user login with new password failed: %d", resULogNew.StatusCode)
	}

	// U2: Download backup -> add extra node -> upload restore -> extra node disappears!
	resDl, backupBytes := doJSON(adminSrv.URL, "GET", "/api/backup/download", freshCookie, nil)
	if resDl.StatusCode != 200 || len(backupBytes) < 1024 {
		t.Fatalf("backup download failed: %d len=%d", resDl.StatusCode, len(backupBytes))
	}
	_ = st.DB().Create(&store.Node{Name: "temp-after-backup", PublicVisible: true}).Error

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("file", "backup.db")
	_, _ = fw.Write(backupBytes)
	_ = mw.Close()
	reqRest, _ := http.NewRequest("POST", adminSrv.URL+"/api/backup/restore", &mpBuf)
	reqRest.Header.Set("Content-Type", mw.FormDataContentType())
	reqRest.AddCookie(freshCookie)
	resRest, err := http.DefaultClient.Do(reqRest)
	if err != nil {
		t.Fatalf("restore req failed: %v", err)
	}
	rawRest, _ := io.ReadAll(resRest.Body)
	_ = resRest.Body.Close()
	if resRest.StatusCode != 200 {
		t.Fatalf("backup restore failed: %d %s", resRest.StatusCode, string(rawRest))
	}
	var cntTemp int64
	_ = st.ReadDB().WithContext(context.Background()).Model(&store.Node{}).Where("name = ?", "temp-after-backup").Count(&cntTemp).Error
	if cntTemp != 0 {
		t.Fatalf("expected temp-after-backup to be gone after restore, found %d", cntTemp)
	}

	// R03: Restore rotates JWT secret -> both pre-restore active session AND previously revoked session MUST return 401!
	resOldAfterRestore, _ := doJSON(adminSrv.URL, "GET", "/api/audit-logs?limit=50", freshCookie, nil)
	if resOldAfterRestore.StatusCode != 401 {
		t.Fatalf("expected pre-restore admin cookie to be invalidated (401), got %d", resOldAfterRestore.StatusCode)
	}
	resRevokedAfterRestore, _ := doJSON(adminSrv.URL, "GET", "/api/settings", cookieB, nil)
	if resRevokedAfterRestore.StatusCode != 401 {
		t.Fatalf("expected previously revoked cookie to stay invalid (401) after restore, got %d", resRevokedAfterRestore.StatusCode)
	}

	// Re-login using credentials from restored DB succeeds with the newly rotated JWT secret.
	resRelogin, rawRelogin := doJSON(adminSrv.URL, "POST", "/api/auth/login", nil, map[string]any{
		"username": "rootadmin",
		"password": "NewPassword456!",
	})
	if resRelogin.StatusCode != 200 || len(resRelogin.Cookies()) == 0 {
		t.Fatalf("re-login after restore failed: %d %s", resRelogin.StatusCode, string(rawRelogin))
	}
	postRestoreCookie := resRelogin.Cookies()[0]

	// U3: Verify audit logs captured key events
	resAudit, rawAudit := doJSON(adminSrv.URL, "GET", "/api/audit-logs?limit=50", postRestoreCookie, nil)
	if resAudit.StatusCode != 200 {
		t.Fatalf("GET /api/audit-logs failed: %d", resAudit.StatusCode)
	}
	var auditResp struct {
		Items []store.AuditLog `json:"items"`
		Total int64            `json:"total"`
	}
	_ = json.Unmarshal(rawAudit, &auditResp)
	if auditResp.Total == 0 || len(auditResp.Items) == 0 {
		t.Fatalf("expected non-empty audit logs, got total=%d", auditResp.Total)
	}

	// U1: Force revoke all admin sessions -> postRestoreCookie immediately returns 401!
	resRev, _ := doJSON(adminSrv.URL, "POST", "/api/auth/revoke-sessions", postRestoreCookie, nil)
	if resRev.StatusCode != 200 {
		t.Fatalf("revoke sessions failed: %d", resRev.StatusCode)
	}
	resAfterRev, _ := doJSON(adminSrv.URL, "GET", "/api/settings", postRestoreCookie, nil)
	if resAfterRev.StatusCode != 401 {
		t.Fatalf("expected 401 after revoke-sessions, got %d", resAfterRev.StatusCode)
	}
	_ = time.Now()
}
