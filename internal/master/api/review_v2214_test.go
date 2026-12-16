package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

func TestB03StaleUserSessionRejectedMidFlightAcrossWrites(t *testing.T) {
	st, _, auth, _, _, srv, _, userPath := setupFreshV2213API(t)

	plan := store.Plan{Name: "Plan-B03"}
	st.DB().Create(&plan)
	pwHash, err := HashPassword("OldPass123!")
	if err != nil {
		t.Fatal(err)
	}
	u := store.User{
		PortalAccess: store.PortalTemplate | store.PortalReset,
		Username:     "alice-b03", PasswordHash: pwHash, UUID: "uuid-b03-u1", SubToken: "tok-b03-orig",
		PlanID: plan.ID, Enabled: true, SessionEpoch: 1,
	}
	st.DB().Create(&u)
	tpl := store.SubTemplate{Name: "TPL-B03", ClientFamily: "clash", UserVisible: true}
	st.DB().Create(&tpl)

	key, err := auth.getSecret()
	if err != nil {
		t.Fatal(err)
	}
	staleTok, err := signSessionToken(key, u.ID, u.Username, "user", 1, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	staleCookie := &http.Cookie{Name: UserCookieName, Value: staleTok}

	// Arm a callback that bumps session_epoch right before the user-portal UPDATE executes
	// (simulating an admin password reset / revoke landing AFTER requireUserToken passed).
	var bumpBeforeUpdate atomic.Bool
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:b03_bump_epoch", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "users" && bumpBeforeUpdate.CompareAndSwap(true, false) {
			_ = st.DB().Exec("UPDATE users SET session_epoch = session_epoch + 1 WHERE id = ?", u.ID).Error
		}
	}); err != nil {
		t.Fatal(err)
	}

	// 1. PUT /api/me/template with mid-flight epoch bump -> MUST return 401 and leave template unchanged!
	bumpBeforeUpdate.Store(true)
	reqTpl, _ := http.NewRequest(http.MethodPut, srv.URL+userPath+"/api/me/template",
		bytes.NewBufferString(fmt.Sprintf(`{"template_id":%d}`, tpl.ID)))
	reqTpl.Header.Set("Content-Type", "application/json")
	reqTpl.AddCookie(staleCookie)
	respTpl, err := http.DefaultClient.Do(reqTpl)
	if err != nil {
		t.Fatal(err)
	}
	_ = respTpl.Body.Close()
	if respTpl.StatusCode != http.StatusUnauthorized {
		t.Fatalf("B03 failed: stale PUT /api/me/template expected 401, got %d", respTpl.StatusCode)
	}
	var chk store.User
	st.ReadDB().First(&chk, u.ID)
	if chk.PreferredTemplateID != 0 {
		t.Fatalf("B03 failed: stale template write modified DB to %d", chk.PreferredTemplateID)
	}

	// 2. POST /api/me/reset-token with mid-flight disable -> MUST return 401 and preserve sub_token!
	tokEpoch2, _ := signSessionToken(key, u.ID, u.Username, "user", chk.SessionEpoch, time.Hour)
	cookie2 := &http.Cookie{Name: UserCookieName, Value: tokEpoch2}
	bumpBeforeUpdate.Store(true)
	reqReset, _ := http.NewRequest(http.MethodPost, srv.URL+userPath+"/api/me/reset-token", nil)
	reqReset.AddCookie(cookie2)
	respReset, err := http.DefaultClient.Do(reqReset)
	if err != nil {
		t.Fatal(err)
	}
	_ = respReset.Body.Close()
	if respReset.StatusCode != http.StatusUnauthorized {
		t.Fatalf("B03 failed: stale POST /api/me/reset-token expected 401, got %d", respReset.StatusCode)
	}
	st.ReadDB().First(&chk, u.ID)
	if chk.SubToken != "tok-b03-orig" {
		t.Fatalf("B03 failed: stale reset-token rotated token to %q", chk.SubToken)
	}

	// 3. POST /api/me/password with mid-flight epoch bump -> MUST return 401 and leave password unchanged!
	tokEpoch3, _ := signSessionToken(key, u.ID, u.Username, "user", chk.SessionEpoch, time.Hour)
	cookie3 := &http.Cookie{Name: UserCookieName, Value: tokEpoch3}
	bumpBeforeUpdate.Store(true)
	reqPwd, _ := http.NewRequest(http.MethodPost, srv.URL+userPath+"/api/me/password",
		bytes.NewBufferString(`{"current_password":"OldPass123!","new_password":"NewPass456!"}`))
	reqPwd.Header.Set("Content-Type", "application/json")
	reqPwd.AddCookie(cookie3)
	respPwd, err := http.DefaultClient.Do(reqPwd)
	if err != nil {
		t.Fatal(err)
	}
	_ = respPwd.Body.Close()
	if respPwd.StatusCode != http.StatusUnauthorized {
		t.Fatalf("B03 failed: stale POST /api/me/password expected 401, got %d", respPwd.StatusCode)
	}
	st.ReadDB().First(&chk, u.ID)
	if !CheckPassword(chk.PasswordHash, "OldPass123!") {
		t.Fatal("B03 failed: stale password change overwrote password hash")
	}

	// 4. Normal flow with current epoch succeeds and rotates session cookie to claims.Epoch + 1!
	curEpoch := chk.SessionEpoch
	tokCur, _ := signSessionToken(key, u.ID, u.Username, "user", curEpoch, time.Hour)
	cookieCur := &http.Cookie{Name: UserCookieName, Value: tokCur}

	reqPwdOK, _ := http.NewRequest(http.MethodPost, srv.URL+userPath+"/api/me/password",
		bytes.NewBufferString(`{"current_password":"OldPass123!","new_password":"NewPass456!"}`))
	reqPwdOK.Header.Set("Content-Type", "application/json")
	reqPwdOK.AddCookie(cookieCur)
	respPwdOK, err := http.DefaultClient.Do(reqPwdOK)
	if err != nil || respPwdOK.StatusCode != http.StatusOK {
		t.Fatalf("normal password change failed: err=%v resp=%v", err, respPwdOK)
	}
	var nextCookie *http.Cookie
	for _, c := range respPwdOK.Cookies() {
		if c.Name == UserCookieName {
			nextCookie = c
		}
	}
	_ = respPwdOK.Body.Close()
	if nextCookie == nil {
		t.Fatal("expected rotated user cookie after password change")
	}
	claims, err := auth.ParseToken(nextCookie.Value, "user")
	if err != nil || claims.Epoch != curEpoch+1 {
		t.Fatalf("expected rotated cookie epoch=%d, got err=%v claims=%+v", curEpoch+1, err, claims)
	}
}

func TestB04AndB06ChainAndInboundValidationTransactions(t *testing.T) {
	st, _, auth, _, _, srv, adminPath, _ := setupFreshV2213API(t)
	adminCookie := makeAdminCookieV2213(t, st, auth)

	n1 := store.Node{Name: "n1-b04", Secret: "s1", ConfigVersion: 1, HasIPv4: true}
	n2 := store.Node{Name: "n2-b04", Secret: "s2", ConfigVersion: 1, HasIPv4: true}
	st.DB().Create(&n1)
	st.DB().Create(&n2)

	inbT := store.Inbound{NodeID: n1.ID, Tag: "t-b04-api", Name: "T", Protocol: "vless", ListenPort: 26001, TLSMode: "tls", SNIOrDomain: "a.example.com", SettingsJSON: "{}", Enabled: true}
	inbL := store.Inbound{NodeID: n2.ID, Tag: "l-b04-api", Name: "L", Protocol: "vless", ListenPort: 26002, TLSMode: "none", SettingsJSON: "{}", Enabled: true}
	inbDisabled := store.Inbound{NodeID: n2.ID, Tag: "d-b04-api", Name: "D", Protocol: "vless", ListenPort: 26003, TLSMode: "none", SettingsJSON: "{}", Enabled: true}
	st.DB().Create(&inbT)
	st.DB().Create(&inbL)
	st.DB().Create(&inbDisabled)
	st.DB().Model(&store.Inbound{}).Where("id = ?", inbDisabled.ID).Update("enabled", false)

	doReq := func(method, path, body string) int {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+adminPath+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(adminCookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}

	// 1. POST /api/chains with mismatched node or disabled landing inbound -> 400 and version unchanged!
	if code := doReq(http.MethodPost, "/api/chains", fmt.Sprintf(
		`{"Name":"bad-node","ChainType":"node_to_node","TransitNodeID":%d,"TransitInboundID":%d,"LandingNodeID":%d,"LandingInboundID":%d}`,
		n1.ID, inbT.ID, n1.ID, inbL.ID,
	)); code != http.StatusBadRequest {
		t.Fatalf("B04 failed: mismatched landing node expected 400, got %d", code)
	}
	if code := doReq(http.MethodPost, "/api/chains", fmt.Sprintf(
		`{"Name":"bad-disabled","ChainType":"node_to_node","TransitNodeID":%d,"TransitInboundID":%d,"LandingNodeID":%d,"LandingInboundID":%d}`,
		n1.ID, inbT.ID, n2.ID, inbDisabled.ID,
	)); code != http.StatusBadRequest {
		t.Fatalf("B04 failed: disabled landing inbound expected 400, got %d", code)
	}
	var chkN1 store.Node
	st.ReadDB().First(&chkN1, n1.ID)
	if chkN1.ConfigVersion != 1 {
		t.Fatalf("B04 failed: rejected chain create bumped config_version to %d", chkN1.ConfigVersion)
	}

	// 2. Valid POST /api/chains -> 201 and bumps both transit & landing node versions!
	if code := doReq(http.MethodPost, "/api/chains", fmt.Sprintf(
		`{"Name":"good-chain","ChainType":"node_to_node","TransitNodeID":%d,"TransitInboundID":%d,"LandingNodeID":%d,"LandingInboundID":%d}`,
		n1.ID, inbT.ID, n2.ID, inbL.ID,
	)); code != http.StatusCreated {
		t.Fatalf("valid chain create expected 201, got %d", code)
	}
	var ch store.ChainRoute
	st.ReadDB().First(&ch, "name = ?", "good-chain")
	st.ReadDB().First(&chkN1, n1.ID)
	if chkN1.ConfigVersion != 2 {
		t.Fatalf("expected config_version=2 after valid chain create, got %d", chkN1.ConfigVersion)
	}

	// 3. PUT /api/chains/{id} patching to disabled landing inbound -> 400 and rolled back!
	if code := doReq(http.MethodPut, fmt.Sprintf("/api/chains/%d", ch.ID),
		fmt.Sprintf(`{"landing_inbound_id":%d}`, inbDisabled.ID)); code != http.StatusBadRequest {
		t.Fatalf("B04 failed: invalid chain edit expected 400, got %d", code)
	}
	st.ReadDB().First(&ch, ch.ID)
	if ch.LandingInboundID != inbL.ID {
		t.Fatalf("B04 failed: failed chain edit did not roll back landing_inbound_id, got %d", ch.LandingInboundID)
	}

	// 4. PUT /api/chains/{id} disabling a broken chain -> 200!
	st.DB().Model(&store.ChainRoute{}).Where("id = ?", ch.ID).Update("landing_inbound_id", inbDisabled.ID)
	if code := doReq(http.MethodPut, fmt.Sprintf("/api/chains/%d", ch.ID), `{"enabled":false}`); code != http.StatusOK {
		t.Fatalf("B04 failed: disabling an invalid legacy chain should succeed (200), got %d", code)
	}

	// 5. B06: PUT /api/inbounds/{id} editing SNI regenerates auto-TLS inside the SAME tx;
	//    if the settings_json update fails, the SNI change itself rolls back!
	var failSecondUpdate atomic.Int32
	failSecondUpdate.Store(0)
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:b06_fail_tls_update", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "inbounds" {
			if failSecondUpdate.Add(1) == 2 {
				_ = tx.AddError(errors.New("injected settings_json write error"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if code := doReq(http.MethodPut, fmt.Sprintf("/api/inbounds/%d", inbT.ID), `{"sni_or_domain":"b.example.com"}`); code == http.StatusOK {
		t.Fatal("B06 failed: expected PUT /api/inbounds/{id} to fail when auto-TLS settings_json write fails")
	}
	var chkInb store.Inbound
	st.ReadDB().First(&chkInb, inbT.ID)
	if chkInb.SNIOrDomain != "a.example.com" {
		t.Fatalf("B06 failed: failed auto-TLS update did not roll back SNI edit, got %q", chkInb.SNIOrDomain)
	}

	// Clear injected error -> retry succeeds and persists both new SNI and auto-TLS cert atomically!
	failSecondUpdate.Store(100)
	if code := doReq(http.MethodPut, fmt.Sprintf("/api/inbounds/%d", inbT.ID), `{"sni_or_domain":"b.example.com"}`); code != http.StatusOK {
		t.Fatalf("B06 retry PUT /api/inbounds/{id} expected 200, got %d", code)
	}
	st.ReadDB().First(&chkInb, inbT.ID)
	if chkInb.SNIOrDomain != "b.example.com" || !strings.Contains(chkInb.SettingsJSON, "tlsCertPem") {
		t.Fatalf("B06 failed: expected persisted SNI and auto-TLS cert, got sni=%q settings=%s", chkInb.SNIOrDomain, chkInb.SettingsJSON)
	}
}

func TestB07ProbeSkinAtomicityAndConcurrentPurgeVsRestore(t *testing.T) {
	ctx := context.Background()
	st, _, auth, _, skinMgr, srv, adminPath, _ := setupFreshV2213API(t)
	adminCookie := makeAdminCookieV2213(t, st, auth)

	// Install Skin A on live DB A and activate it.
	skA, err := skinMgr.InstallCSS([]byte("body{color:blue}"))
	if err != nil {
		t.Fatal(err)
	}
	st.DB().Create(&store.ProbeSkin{
		ID: skA.ID, Name: "skinA.css", Kind: skA.Kind, DirPath: skA.DirPath, SizeBytes: 16, Active: false,
	})

	doPost := func(path string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+adminPath+path, nil)
		req.AddCookie(adminCookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// 1. PUT /api/settings MUST strip active_probe_skin!
	reqSet, _ := http.NewRequest(http.MethodPut, srv.URL+adminPath+"/api/settings",
		strings.NewReader(`{"active_probe_skin":"forged-skin"}`))
	reqSet.Header.Set("Content-Type", "application/json")
	reqSet.AddCookie(adminCookie)
	respSet, err := http.DefaultClient.Do(reqSet)
	if err != nil || respSet.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/settings failed: err=%v resp=%v", err, respSet)
	}
	_ = respSet.Body.Close()
	if got := st.GetSetting(ctx, store.SettingActiveProbeSkin, ""); got != "" {
		t.Fatalf("B07 failed: PUT /api/settings modified protected active_probe_skin to %q", got)
	}

	// 2. Inject DB error during activate -> returns 500 AND keeps in-memory skinMgr nil + DB unchanged!
	var failSkinSave atomic.Bool
	failSkinSave.Store(true)
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:b07_fail_skin_save", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "probe_skins" && failSkinSave.Load() {
			_ = tx.AddError(errors.New("skin db write failed"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if code := doPost(fmt.Sprintf("/api/probe-skins/%s/activate", skA.ID)); code != http.StatusInternalServerError {
		t.Fatalf("B07 failed: activate DB failure expected 500, got %d", code)
	}
	if skinMgr.Active() != nil {
		t.Fatal("B07 failed: activate DB failure mutated in-memory active skin pointer")
	}

	// Allow activate -> succeeds cleanly!
	failSkinSave.Store(false)
	if code := doPost(fmt.Sprintf("/api/probe-skins/%s/activate", skA.ID)); code != http.StatusOK {
		t.Fatalf("activate expected 200, got %d", code)
	}
	if skinMgr.Active() == nil || skinMgr.Active().ID != skA.ID {
		t.Fatalf("expected active skin %s in memory, got %+v", skA.ID, skinMgr.Active())
	}

	// 3. Inject DB error during reset-default -> returns 500 AND keeps in-memory active skin intact!
	failSkinSave.Store(true)
	if code := doPost("/api/probe-skins/reset-default"); code != http.StatusInternalServerError {
		t.Fatalf("B07 failed: reset-default DB failure expected 500, got %d", code)
	}
	if skinMgr.Active() == nil || skinMgr.Active().ID != skA.ID {
		t.Fatal("B07 failed: reset-default DB failure cleared in-memory skin pointer")
	}
	failSkinSave.Store(false)

	// 4. Prepare Backup DB B containing Skin B (already present in skinMgr dir).
	skB, err := skinMgr.InstallCSS([]byte("body{color:green}"))
	if err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(t.TempDir(), "backup_b07.db")
	stB, err := store.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = stB.SetSettings(ctx, map[string]string{
		store.SettingProbeEnabled:    "true",
		store.SettingActiveProbeSkin: skB.ID,
		store.SettingAdminPath:       adminPath,
	})
	stB.DB().Create(&store.ProbeSkin{
		ID: skB.ID, Name: "skinB.css", Kind: skB.Kind, DirPath: skB.DirPath, SizeBytes: 17, Active: true,
	})
	if err := stB.Close(); err != nil {
		t.Fatal(err)
	}

	// Pause POST /api/probe/purge inside PurgeProbeSkins (while probeSkinMu is held), then start
	// POST /api/backup/restore concurrently -> restore MUST wait for purge to finish, so Skin B survives!
	enteredPurgeSkins := make(chan struct{})
	releasePurgeSkins := make(chan struct{})
	var armedPurge atomic.Bool
	armedPurge.Store(true)
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test:b07_pause_purge", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "probe_skins" && armedPurge.CompareAndSwap(true, false) {
			close(enteredPurgeSkins)
			<-releasePurgeSkins
		}
	}); err != nil {
		t.Fatal(err)
	}

	purgeDone := make(chan int, 1)
	go func() {
		purgeDone <- doPost("/api/probe/purge")
	}()
	select {
	case <-enteredPurgeSkins:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for purge to enter PurgeProbeSkins")
	}

	// Start concurrent backup restore of DB B while purge holds probeSkinMu!
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "backup_b07.db")
	rawBackup, _ := os.ReadFile(backupPath)
	_, _ = io.Copy(fw, bytes.NewReader(rawBackup))
	_ = mw.Close()

	restoreDone := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+adminPath+"/api/backup/restore", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.AddCookie(adminCookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			restoreDone <- 0
			return
		}
		_ = resp.Body.Close()
		restoreDone <- resp.StatusCode
	}()

	// Restore MUST NOT complete while purge is paused inside probeSkinMu!
	select {
	case code := <-restoreDone:
		t.Fatalf("B07 failed: backup/restore completed (status=%d) concurrently with probe/purge", code)
	case <-time.After(150 * time.Millisecond):
	}

	close(releasePurgeSkins)
	if code := <-purgeDone; code != http.StatusOK {
		t.Fatalf("probe/purge expected 200, got %d", code)
	}
	if code := <-restoreDone; code != http.StatusOK {
		t.Fatalf("backup/restore expected 200, got %d", code)
	}

	// Restored DB B's Skin B record, file, and active runtime pointer MUST all be intact!
	var recB store.ProbeSkin
	if err := st.ReadDB().First(&recB, "id = ?", skB.ID).Error; err != nil {
		t.Fatalf("B07 failed: concurrent purge deleted restored DB's Skin B record: %v", err)
	}
	if _, err := os.Stat(skB.DirPath); err != nil {
		t.Fatalf("B07 failed: concurrent purge deleted restored DB's Skin B file: %v", err)
	}
	if skinMgr.Active() == nil || skinMgr.Active().ID != skB.ID {
		t.Fatalf("B07 failed: expected active skin B (%s) after restore, got %+v", skB.ID, skinMgr.Active())
	}
}

func TestB09SubDisabledAndForceHTTPSDoNotConsumeRateLimit(t *testing.T) {
	ctx := context.Background()
	st, _, _, gw, _, srv, _, _ := setupFreshV2213API(t)
	tlsSrv := httptest.NewTLSServer(gw)
	defer tlsSrv.Close()

	plan := store.Plan{Name: "Plan-B09"}
	st.DB().Create(&plan)
	u := store.User{
		Username: "alice-b09", PasswordHash: "x", UUID: "uuid-b09-1", SubToken: "tokenb09valid1234",
		PlanID: plan.ID, Enabled: true, SubEnabled: true,
	}
	st.DB().Create(&u)

	if err := st.SetSettings(ctx, map[string]string{
		store.SettingNeverBanLocalIP:    "false",
		store.SettingSubRateLimitPerMin: "2",
		store.SettingSubForceHTTPS:      "true",
		store.SettingSubGlobalEnabled:   "true",
	}); err != nil {
		t.Fatal(err)
	}

	pull := func(https bool) int {
		t.Helper()
		client := http.DefaultClient
		base := srv.URL
		if https {
			client = tlsSrv.Client()
			base = tlsSrv.URL
		}
		req, _ := http.NewRequest(http.MethodGet, base+"/s/"+u.SubToken+"?t=base64", nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// 1. 5 plain HTTP requests under force_https=true MUST return 404 and consume ZERO rate-limit quota!
	for i := 0; i < 5; i++ {
		if code := pull(false); code != http.StatusNotFound {
			t.Fatalf("B09 failed: plain HTTP under force_https expected 404, got %d (attempt %d)", code, i+1)
		}
	}

	// 2. Immediately send 2 HTTPS requests -> BOTH MUST succeed (200), 3rd hits 429!
	if code := pull(true); code != http.StatusOK {
		t.Fatalf("B09 failed: 1st HTTPS pull expected 200 (quota should be untouched by HTTP 404s), got %d", code)
	}
	if code := pull(true); code != http.StatusOK {
		t.Fatalf("B09 failed: 2nd HTTPS pull expected 200, got %d", code)
	}
	if code := pull(true); code != http.StatusTooManyRequests {
		t.Fatalf("B09 failed: 3rd HTTPS pull expected 429, got %d", code)
	}

	// 3. Globally disable subscriptions -> already-rate-limited IP MUST receive silent 404 (NOT 429)!
	if err := st.SetSetting(ctx, store.SettingSubGlobalEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	if code := pull(true); code != http.StatusNotFound {
		t.Fatalf("B09 failed: disabled subscription expected 404 even after rate limit exhausted, got %d", code)
	}
}

func TestB10AdminResetTrafficAndProtectedQuotaResetUTCAt(t *testing.T) {
	st, _, auth, _, _, srv, adminPath, _ := setupFreshV2213API(t)
	adminCookie := makeAdminCookieV2213(t, st, auth)

	plan := store.Plan{Name: "Plan-B10-API"}
	st.DB().Create(&plan)
	u := store.User{
		Username: "bob-b10", PasswordHash: "x", UUID: "uuid-b10-api", SubToken: "tok-b10-api",
		PlanID: plan.ID, Enabled: true, TrafficUsedBytes: 9999,
	}
	st.DB().Create(&u)

	// 1. Forged quota_reset_utc_at in PUT /api/users/{id} MUST be ignored!
	reqForge, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s%s/api/users/%d", srv.URL, adminPath, u.ID),
		strings.NewReader(`{"remark":"ok","quota_reset_utc_at":"2099-01-01T00:00:00Z"}`))
	reqForge.Header.Set("Content-Type", "application/json")
	reqForge.AddCookie(adminCookie)
	respForge, err := http.DefaultClient.Do(reqForge)
	if err != nil || respForge.StatusCode != http.StatusOK {
		t.Fatalf("PUT user failed: err=%v resp=%v", err, respForge)
	}
	_ = respForge.Body.Close()
	var got store.User
	st.ReadDB().First(&got, u.ID)
	if got.QuotaResetUTCAt != nil {
		t.Fatalf("B10 failed: protected quota_reset_utc_at was overwritten via PUT /api/users/{id}: %v", got.QuotaResetUTCAt)
	}

	// 2. POST /api/users/{id}/reset-traffic sets both QuotaResetUTCDate and QuotaResetUTCAt!
	before := time.Now().UTC().Add(-time.Second)
	reqReset, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s%s/api/users/%d/reset-traffic", srv.URL, adminPath, u.ID), nil)
	reqReset.AddCookie(adminCookie)
	respReset, err := http.DefaultClient.Do(reqReset)
	if err != nil || respReset.StatusCode != http.StatusOK {
		t.Fatalf("reset-traffic failed: err=%v resp=%v", err, respReset)
	}
	_ = respReset.Body.Close()
	st.ReadDB().First(&got, u.ID)
	if got.TrafficUsedBytes != 0 || got.QuotaResetUTCAt == nil || got.QuotaResetUTCAt.Before(before) || got.QuotaResetUTCDate != got.QuotaResetUTCAt.UTC().Format(time.DateOnly) {
		t.Fatalf("B10 failed: reset-traffic did not stamp QuotaResetUTCAt cleanly: %+v", got)
	}
}

// --- 旧版套餐序列化样例，验证新解析器仍支持原有字段 ---
type planNodeOverridesDoc struct {
	ExplicitSelection *bool                             `json:"explicit_selection"`
	SelectedKeys      []string                          `json:"selected_keys"`
	Items             map[string]store.PlanNodeOverride `json:"items"`
}

func TestBO2BuildUserNodesIRPreFilterEquivalenceAndSavings(t *testing.T) {
	ctx := context.Background()
	st, _, _, _, _, _, _, _ := setupFreshV2213API(t)

	nHK := store.Node{Name: "HK-Edge", Secret: "s1", PublicHost: "hk.example.com", TrafficMultiplier: 1.5}
	nJP := store.Node{Name: "JP-Land", Secret: "s2", PublicHost: "jp.example.com", TrafficMultiplier: 1.0}
	st.DB().Create(&nHK)
	st.DB().Create(&nJP)

	inbHK := store.Inbound{NodeID: nHK.ID, Tag: "hk-1", Name: "HK-1", Protocol: "vless", ListenPort: 443, TagsJSON: `["vip"]`, SettingsJSON: `{"flow":"xtls-rprx-vision"}`, Enabled: true}
	inbJP := store.Inbound{NodeID: nJP.ID, Tag: "jp-1", Name: "JP-1", Protocol: "vless", ListenPort: 8443, TagsJSON: `["vip"]`, SettingsJSON: `{}`, Enabled: true}
	inbFree := store.Inbound{NodeID: nHK.ID, Tag: "free-1", Name: "Free-1", Protocol: "vless", ListenPort: 9443, TagsJSON: `["free"]`, SettingsJSON: `{}`, Enabled: true}
	st.DB().Create(&inbHK)
	st.DB().Create(&inbJP)
	st.DB().Create(&inbFree)

	// Client dialer chain with hidden landing node.
	ch := store.ChainRoute{
		Name: "HK->JP Dialer", ChainType: "node_to_node", DeliveryMode: "client_dialer",
		TransitNodeID: nHK.ID, TransitInboundID: inbHK.ID,
		LandingNodeID: nJP.ID, LandingInboundID: inbJP.ID,
		HideLandingNode: true, Enabled: true,
	}
	st.DB().Create(&ch)

	extVIPNodes, _ := json.Marshal([]sub.ProxyNodeIR{{ID: "e1", Name: "Ext-VIP-0", Protocol: "vless", Server: "1.1.1.1", Port: 443}})
	esVIP := store.ExternalSub{Name: "ExtVIP", SourceType: "manual_uri", URLOrURI: "x", TagsJSON: `["vip"]`, ParsedNodesJSON: string(extVIPNodes), Enabled: true}
	esUnused := store.ExternalSub{Name: "ExtUnused", SourceType: "manual_uri", URLOrURI: "x", TagsJSON: `["other"]`, ParsedNodesJSON: `[{"name":"unused"}]`, Enabled: true}
	st.DB().Create(&esVIP)
	st.DB().Create(&esUnused)

	// 1. Tag-filtered plan: HK-1 emitted, JP-1 hidden as standalone BUT synthesized into client_dialer chain, ExtVIP included, Free & ExtUnused excluded.
	tagUser := &store.User{
		UUID: "uuid-bo2-tag",
		Plan: store.Plan{Name: "VIP-Tag", NodeTagsJSON: `["vip"]`},
	}
	gotTag := BuildUserNodesIR(ctx, st, tagUser)
	if len(gotTag) != 3 {
		t.Fatalf("B-O2 tag mode expected 3 nodes (HK-1, Ext-VIP-0, HK->JP Dialer), got %d: %+v", len(gotTag), gotTag)
	}
	if gotTag[0].Name != "HK-1" || gotTag[1].Name != "Ext-VIP-0" || gotTag[2].Name != "HK->JP Dialer" || gotTag[2].DialerProxy != "HK-1" {
		t.Fatalf("B-O2 tag mode order/fields mismatch: %+v", gotTag)
	}

	// 2. Explicit selection with alias, multiplier override, external node, and exact ordering.
	expTrue := true
	mult := 0.5
	doc, _ := json.Marshal(planNodeOverridesDoc{
		ExplicitSelection: &expTrue,
		SelectedKeys: []string{
			fmt.Sprintf("ext:%d:0", esVIP.ID),
			fmt.Sprintf("inb:%d", inbHK.ID),
			fmt.Sprintf("inb:%d", inbJP.ID),
		},
		Items: map[string]store.PlanNodeOverride{
			fmt.Sprintf("inb:%d", inbHK.ID): {Alias: "Custom-HK", Multiplier: &mult},
		},
	})
	expUser := &store.User{
		UUID: "uuid-bo2-exp",
		Plan: store.Plan{Name: "VIP-Exp", UsePlanNodeNames: true, NodeOverridesJSON: string(doc)},
	}
	gotExp := BuildUserNodesIR(ctx, st, expUser)
	if len(gotExp) != 4 {
		t.Fatalf("B-O2 explicit mode expected 4 nodes (Ext, HK, JP, Dialer), got %d: %+v", len(gotExp), gotExp)
	}
	if gotExp[0].Name != "Ext-VIP-0" || gotExp[1].Name != "Custom-HK" || gotExp[1].Multiplier != 0.5 || gotExp[3].DialerProxy != "Custom-HK" {
		t.Fatalf("B-O2 explicit mode mismatch: %+v", gotExp)
	}

	// 3. Explicit empty selection skips external_subs SQL query completely and returns 0 nodes!
	emptyDoc, _ := json.Marshal(planNodeOverridesDoc{
		ExplicitSelection: &expTrue,
		SelectedKeys:      []string{},
	})
	var extSubQueries atomic.Int64
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test:bo2_count_ext", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "external_subs" {
			extSubQueries.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	emptyUser := &store.User{
		UUID: "uuid-bo2-empty",
		Plan: store.Plan{Name: "Empty-Exp", NodeOverridesJSON: string(emptyDoc)},
	}
	gotEmpty := BuildUserNodesIR(ctx, st, emptyUser)
	if len(gotEmpty) != 0 {
		t.Fatalf("B-O2 empty explicit plan expected 0 nodes, got %d", len(gotEmpty))
	}
	if extSubQueries.Load() != 0 {
		t.Fatalf("B-O2 failed: explicit plan without external keys should skip external_subs query, got %d queries", extSubQueries.Load())
	}
}

func BenchmarkBO2BuildUserNodesIRSelectivePlan(b *testing.B) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(b.TempDir(), "bench_bo2.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "Edge-Bench", Secret: "s", PublicHost: "edge.example.com", TrafficMultiplier: 1.0}
	st.DB().Create(&node)
	var firstInbID uint
	for i := 0; i < 60; i++ {
		inb := store.Inbound{
			NodeID: node.ID, Tag: fmt.Sprintf("inb-%02d", i), Name: fmt.Sprintf("Node-%02d", i),
			Protocol: "vless", ListenPort: 20000 + i, TLSMode: "reality",
			SettingsJSON: `{"flow":"xtls-rprx-vision","publicKey":"pubkey123","shortId":"abcd","tlsCertSource":"self_signed","autoTlsCert":true}`,
			TagsJSON:     `["bulk"]`, Enabled: true,
		}
		st.DB().Create(&inb)
		if i == 0 {
			firstInbID = inb.ID
		}
	}
	// Create 10 unselected external subs with 50 nodes each.
	bulkNodes := make([]sub.ProxyNodeIR, 50)
	for i := range bulkNodes {
		bulkNodes[i] = sub.ProxyNodeIR{ID: fmt.Sprintf("e-%d", i), Name: fmt.Sprintf("Ext-%d", i), Protocol: "vless", Server: "1.1.1.1", Port: 443}
	}
	bulkJSON, _ := json.Marshal(bulkNodes)
	for i := 0; i < 10; i++ {
		st.DB().Create(&store.ExternalSub{
			Name: fmt.Sprintf("ExtSub-%d", i), SourceType: "manual_uri", URLOrURI: "x",
			TagsJSON: `["bulk"]`, ParsedNodesJSON: string(bulkJSON), Enabled: true,
		})
	}
	expTrue := true
	doc, _ := json.Marshal(planNodeOverridesDoc{
		ExplicitSelection: &expTrue,
		SelectedKeys:      []string{fmt.Sprintf("inb:%d", firstInbID)},
	})
	user := &store.User{
		UUID: "uuid-bench-bo2",
		Plan: store.Plan{Name: "SingleNodePlan", NodeOverridesJSON: string(doc)},
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		nodes := BuildUserNodesIR(ctx, st, user)
		if len(nodes) != 1 {
			b.Fatalf("expected 1 node, got %d", len(nodes))
		}
	}
}
