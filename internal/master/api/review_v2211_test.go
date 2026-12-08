package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"gorm.io/gorm"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func setupFreshV2211API(t *testing.T, onRestart func(string)) (*store.Store, *hub.Hub, *AuthService, *gateway.Gateway, *httptest.Server, string, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "v2211.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	adminPath := st.GetSetting(ctx, store.SettingAdminPath, "/w-admin")
	userPath := st.GetSetting(ctx, store.SettingUserPath, "/u-box")
	h := hub.NewHub(st)
	auth, err := NewAuthService(st)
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
	gw := gateway.NewGateway(&gateway.DomainConfig{
		AdminPath: adminPath,
		UserPath:  userPath,
	}, gateway.Handlers{})
	adminAPI := NewAdminRouter(AdminDeps{
		Store:             st,
		Hub:               h,
		Auth:              auth,
		Gateway:           gw,
		TLS:               tlsMgr,
		Skins:             skinMgr,
		DataDir:           dir,
		RequestHotRestart: onRestart,
	})
	userAPI := NewUserRouter(st, h, auth)
	gw.SetHandlers(gateway.Handlers{
		AdminAPI: adminAPI,
		UserAPI:  userAPI,
		AgentWS:  http.HandlerFunc(h.ServeAgentHTTP),
	})
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)
	return st, h, auth, gw, srv, adminPath, userPath
}

func TestY03AdminSetupAtomicStatusErrorAndUserSigningAcrossRestore(t *testing.T) {
	ctx := context.Background()
	st, h, auth, _, srv, adminPath, userPath := setupFreshV2211API(t, nil)

	// 1. Inject DB count error -> GET /api/auth/status returns 503 and POST /api/auth/setup returns 500 without creating admin!
	var failAdminCount atomic.Bool
	failAdminCount.Store(true)
	cbFn := func(tx *gorm.DB) {
		if failAdminCount.Load() && tx.Statement != nil && tx.Statement.Table == "admin_users" {
			_ = tx.AddError(errors.New("simulated admin count failure"))
		}
	}
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test:y03_fail_read_cnt", cbFn); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Callback().Query().Before("gorm:query").Register("test:y03_fail_write_cnt", cbFn); err != nil {
		t.Fatal(err)
	}

	respStatus, err := http.Get(srv.URL + adminPath + "/api/auth/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = respStatus.Body.Close()
	if respStatus.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("Y03 failed: expected 503 on admin count DB error, got %d", respStatus.StatusCode)
	}

	respSetupFail, err := http.Post(srv.URL+adminPath+"/api/auth/setup", "application/json",
		strings.NewReader(`{"username":"rootadmin","password":"Password123!"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = respSetupFail.Body.Close()
	if respSetupFail.StatusCode != http.StatusInternalServerError {
		t.Fatalf("Y03 failed: expected 500 on setup count DB error, got %d", respSetupFail.StatusCode)
	}
	if len(respSetupFail.Cookies()) != 0 {
		t.Fatalf("Y03 failed: failed setup must not emit session cookie, got %+v", respSetupFail.Cookies())
	}

	// Clear injected error and verify 0 admins exist.
	failAdminCount.Store(false)
	var adminCnt int64
	st.DB().Model(&store.AdminUser{}).Count(&adminCnt)
	if adminCnt != 0 {
		t.Fatalf("expected 0 admins after failed setup, got %d", adminCnt)
	}

	// 2. Concurrent POST /api/auth/setup: exactly ONE succeeds (200 + valid cookie), all others return 409!
	const workers = 10
	var okCnt, conflictCnt atomic.Int32
	var validCookie *http.Cookie
	var cookieMu sync.Mutex
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"username":"admin%d","password":"Password123!"}`, idx)
			resp, err := http.Post(srv.URL+adminPath+"/api/auth/setup", "application/json", strings.NewReader(body))
			if err != nil {
				t.Errorf("setup worker %d: %v", idx, err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			switch resp.StatusCode {
			case http.StatusOK:
				okCnt.Add(1)
				for _, ck := range resp.Cookies() {
					if ck.Name == AdminCookieName {
						cookieMu.Lock()
						validCookie = ck
						cookieMu.Unlock()
					}
				}
			case http.StatusConflict:
				conflictCnt.Add(1)
			default:
				t.Errorf("unexpected setup status %d", resp.StatusCode)
			}
		}(i)
	}
	wg.Wait()
	if okCnt.Load() != 1 || conflictCnt.Load() != workers-1 {
		t.Fatalf("Y03 concurrent setup mismatch: ok=%d conflict=%d", okCnt.Load(), conflictCnt.Load())
	}
	if validCookie == nil {
		t.Fatal("Y03 setup succeeded without emitting admin session cookie")
	}
	if _, err := auth.ParseToken(validCookie.Value, "admin"); err != nil {
		t.Fatalf("Y03 setup emitted invalid admin cookie: %v", err)
	}

	// 3. User login & password change across hot-restore JWT key rotation:
	// Capture signing key BEFORE reading user so a DB swap + key rotation mid-flight cannot mint a current-DB token!
	passHash, err := HashPassword("OldPass123!")
	if err != nil {
		t.Fatal(err)
	}
	plan := store.Plan{Name: "Y03Plan", TrafficLimitBytes: 1024 * 1024}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{
		Username: "alice-y03", PasswordHash: passHash, UUID: "uuid-y03-alice", SubToken: "tok-y03-alice",
		PlanID: plan.ID, Enabled: true, SessionEpoch: 0,
	}
	if err := st.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}

	// Prepare backup DB with rotated JWT secret so restoring swaps the DB handle AND rotates key.
	bakDir := t.TempDir()
	bakPath := filepath.Join(bakDir, "restore_y03.db")
	if err := st.BackupTo(ctx, bakPath); err != nil {
		t.Fatal(err)
	}
	// Mutate backup's JWT secret directly so after restore the active DB uses a brand-new key.
	bakStore, err := store.Open(bakPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := bakStore.SetSetting(ctx, store.SettingJWTSecret, "rotated-jwt-secret-after-restore-y03"); err != nil {
		t.Fatal(err)
	}
	_ = bakStore.Close()

	// Hook ReadDB() query on `users` to launch hot-restore mid-login (async so it queues on
	// HoldUserPortalState instead of self-deadlocking the in-flight login goroutine).
	var hookArmed atomic.Bool
	hookArmed.Store(true)
	restoreStarted := make(chan struct{})
	restoreErrCh := make(chan error, 1)
	if err := st.ReadDB().Callback().Query().After("gorm:query").Register("test:y03_swap_mid_login", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "users" && hookArmed.CompareAndSwap(true, false) {
			go func() {
				close(restoreStarted)
				_, rerr := st.RestoreFromFileWithCutover(context.Background(), bakPath, bakDir, func() func() {
					return h.PauseAgentsForRestore()
				})
				restoreErrCh <- rerr
			}()
			<-restoreStarted
			time.Sleep(25 * time.Millisecond)
		}
	}); err != nil {
		t.Fatal(err)
	}

	respLogin, err := http.Post(srv.URL+userPath+"/api/auth/login", "application/json",
		strings.NewReader(`{"username":"alice-y03","password":"OldPass123!"}`))
	if err != nil {
		t.Fatal(err)
	}
	if rerr := <-restoreErrCh; rerr != nil {
		t.Fatalf("mid-login restore failed: %v", rerr)
	}
	var staleCookie *http.Cookie
	for _, ck := range respLogin.Cookies() {
		if ck.Name == UserCookieName {
			staleCookie = ck
		}
	}
	loginBodyBytes, _ := os.ReadFile("/dev/null")
	_ = loginBodyBytes
	var loginBuf strings.Builder
	buf := make([]byte, 1024)
	if n, _ := respLogin.Body.Read(buf); n > 0 {
		loginBuf.Write(buf[:n])
	}
	_ = respLogin.Body.Close()
	if staleCookie == nil {
		t.Fatalf("expected login response cookie (status=%d body=%s)", respLogin.StatusCode, loginBuf.String())
	}
	// That cookie was signed with the PRE-RESTORE key captured before reading the old-DB user;
	// therefore it MUST BE REJECTED by the restored current DB!
	reqMe, _ := http.NewRequest(http.MethodGet, srv.URL+userPath+"/api/me", nil)
	reqMe.AddCookie(staleCookie)
	resMe, err := http.DefaultClient.Do(reqMe)
	if err != nil {
		t.Fatal(err)
	}
	_ = resMe.Body.Close()
	if resMe.StatusCode != http.StatusUnauthorized {
		t.Fatalf("Y03 failed: token issued across hot-restore boundary MUST be rejected (401), got %d", resMe.StatusCode)
	}

	// 4. Normal user login on restored DB succeeds, and POST /api/me/password rotates SessionEpoch invalidating old cookie!
	jar, _ := cookiejar.New(nil)
	userClient := &http.Client{Jar: jar}
	respOK, err := userClient.Post(srv.URL+userPath+"/api/auth/login", "application/json",
		strings.NewReader(`{"username":"alice-y03","password":"OldPass123!"}`))
	if err != nil || respOK.StatusCode != http.StatusOK {
		t.Fatalf("normal user login failed: err=%v resp=%v", err, respOK)
	}
	var oldUserCookie *http.Cookie
	for _, ck := range respOK.Cookies() {
		if ck.Name == UserCookieName {
			oldUserCookie = ck
		}
	}
	_ = respOK.Body.Close()
	if oldUserCookie == nil {
		t.Fatal("normal login missing user cookie")
	}

	respPW, err := userClient.Post(srv.URL+userPath+"/api/me/password", "application/json",
		strings.NewReader(`{"current_password":"OldPass123!","new_password":"NewPass456!"}`))
	if err != nil || respPW.StatusCode != http.StatusOK {
		t.Fatalf("normal password change failed: err=%v resp=%v", err, respPW)
	}
	var newUserCookie *http.Cookie
	for _, ck := range respPW.Cookies() {
		if ck.Name == UserCookieName {
			newUserCookie = ck
		}
	}
	_ = respPW.Body.Close()
	if newUserCookie == nil {
		t.Fatal("password change did not issue fresh cookie")
	}

	// Old cookie MUST fail (SessionEpoch incremented), new cookie MUST succeed!
	reqOld, _ := http.NewRequest(http.MethodGet, srv.URL+userPath+"/api/me", nil)
	reqOld.AddCookie(oldUserCookie)
	resOld, _ := http.DefaultClient.Do(reqOld)
	_ = resOld.Body.Close()
	if resOld.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old user cookie should be rejected after password change, got %d", resOld.StatusCode)
	}

	reqNew, _ := http.NewRequest(http.MethodGet, srv.URL+userPath+"/api/me", nil)
	reqNew.AddCookie(newUserCookie)
	resNew, _ := http.DefaultClient.Do(reqNew)
	_ = resNew.Body.Close()
	if resNew.StatusCode != http.StatusOK {
		t.Fatalf("new user cookie should succeed after password change, got %d", resNew.StatusCode)
	}

	// 5. Controlled timing test on POST /api/me/password across hot-restore key rotation!
	bakPath2 := filepath.Join(bakDir, "restore_y03_pw.db")
	if err := st.BackupTo(ctx, bakPath2); err != nil {
		t.Fatal(err)
	}
	bakStore2, err := store.Open(bakPath2)
	if err != nil {
		t.Fatal(err)
	}
	_ = bakStore2.SetSetting(ctx, store.SettingJWTSecret, "rotated-jwt-secret-pw-y03")
	_ = bakStore2.Close()

	var pwHookArmed atomic.Bool
	pwHookArmed.Store(true)
	restoreDone := make(chan error, 1)
	if err := st.DB().Callback().Update().After("gorm:update").Register("test:y03_swap_mid_pw", func(tx *gorm.DB) {
		if pwHookArmed.CompareAndSwap(true, false) && tx.Statement != nil && tx.Statement.Table == "users" {
			go func() {
				_, rerr := st.RestoreFromFileWithCutover(context.Background(), bakPath2, bakDir, func() func() {
					return h.PauseAgentsForRestore()
				})
				restoreDone <- rerr
			}()
			time.Sleep(40 * time.Millisecond)
		}
	}); err != nil {
		t.Fatal(err)
	}

	reqPW2, _ := http.NewRequest(http.MethodPost, srv.URL+userPath+"/api/me/password",
		strings.NewReader(`{"current_password":"NewPass456!","new_password":"ThirdPass789!"}`))
	reqPW2.Header.Set("Content-Type", "application/json")
	reqPW2.AddCookie(newUserCookie)
	resPW2, err := http.DefaultClient.Do(reqPW2)
	if err != nil {
		t.Fatal(err)
	}
	var stalePWCookie *http.Cookie
	for _, ck := range resPW2.Cookies() {
		if ck.Name == UserCookieName {
			stalePWCookie = ck
		}
	}
	_ = resPW2.Body.Close()
	select {
	case rerr := <-restoreDone:
		if rerr != nil {
			t.Fatalf("mid-password restore failed: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for restore after password change released userPortalMu")
	}
	if stalePWCookie != nil {
		reqCheck, _ := http.NewRequest(http.MethodGet, srv.URL+userPath+"/api/me", nil)
		reqCheck.AddCookie(stalePWCookie)
		resCheck, _ := http.DefaultClient.Do(reqCheck)
		_ = resCheck.Body.Close()
		if resCheck.StatusCode != http.StatusUnauthorized {
			t.Fatalf("Y03 failed: password-change cookie minted across hot-restore MUST be rejected (401), got %d", resCheck.StatusCode)
		}
	}
}

func TestY04DeleteNodeAtomicRollbackAndAgentRetirement(t *testing.T) {
	ctx := context.Background()
	st, h, _, _, srv, client, adminPath := setupV2210API(t, nil)
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")

	n1 := store.Node{Name: "del-node-1", Secret: "sec-y04-1", PublicVisible: true, HasIPv4: true}
	n2 := store.Node{Name: "peer-node-2", Secret: "sec-y04-2", PublicVisible: true, HasIPv4: true}
	st.DB().Create(&n1)
	st.DB().Create(&n2)

	inb := store.Inbound{NodeID: n1.ID, Tag: "inb-y04", Protocol: "vless", ListenPort: 24443, Enabled: true}
	inbLand := store.Inbound{NodeID: n2.ID, Tag: "inb-y04-land", Protocol: "vless", ListenPort: 24444, Enabled: true}
	st.DB().Create(&inb)
	st.DB().Create(&inbLand)
	chain := store.ChainRoute{Name: "ch-y04", ChainType: "node_to_node", TransitNodeID: n1.ID, TransitInboundID: inb.ID, LandingNodeID: n2.ID, LandingInboundID: inbLand.ID, Enabled: true}
	st.DB().Create(&chain)
	st.DB().Create(&store.AgentReportState{NodeID: n1.ID, LastSeq: 5})
	st.DB().Create(&store.AgentReportBootState{NodeID: n1.ID, XrayBootID: "boot-y04", LastSeq: 5})
	st.DB().Create(&store.NodeMetricsHistory{NodeID: n1.ID, SampledAt: time.Now().UTC(), CPUPct: 25})
	st.DB().Create(&store.NodeLatencyLog{NodeID: n1.ID, TargetID: 1, RTTMs: 33.3, SampledAt: time.Now().UTC()})
	st.DB().Create(&store.TrafficDaily{UserID: 1, NodeID: n1.ID, InboundID: inb.ID, StatDate: "2026-08-15", RawUpBytes: 100, RawDownBytes: 200, BilledBytes: 300})
	st.DB().Create(&store.NodeTrafficDaily{NodeID: n1.ID, StatDate: "2026-08-15", NICRxBytes: 200, NICTxBytes: 100, NICTotalBytes: 300})

	// Connect live Agent for n1.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"
	tsInt := time.Now().UTC().Unix()
	hdr := http.Header{}
	hdr.Set(protocol.HeaderNodeID, fmt.Sprintf("%d", n1.ID))
	hdr.Set(protocol.HeaderTimestamp, fmt.Sprintf("%d", tsInt))
	hdr.Set(protocol.HeaderSignature, protocol.SignHandshake(n1.ID, tsInt, n1.Secret))
	agentConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial agent n1: %v", err)
	}
	defer func() { _ = agentConn.CloseNow() }()

	deadline := time.Now().Add(3 * time.Second)
	for !h.IsNodeOnline(n1.ID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !h.IsNodeOnline(n1.ID) {
		t.Fatal("agent n1 did not come online")
	}

	// 1. Inject SQLite trigger causing the VERY LAST step (DELETE FROM nodes) to abort!
	if err := st.DB().Exec(`CREATE TRIGGER fail_node_delete BEFORE DELETE ON nodes BEGIN SELECT RAISE(ABORT, 'simulated nodes delete fail'); END;`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	reqFail, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s%s/api/nodes/%d", srv.URL, adminPath, n1.ID), nil)
	respFail, err := client.Do(reqFail)
	if err != nil {
		t.Fatal(err)
	}
	_ = respFail.Body.Close()
	if respFail.StatusCode != http.StatusInternalServerError {
		t.Fatalf("Y04 failed: expected 500 when DELETE FROM nodes fails, got %d", respFail.StatusCode)
	}

	// Verify ALL dependent rows and node row rolled back intact AND Agent is still online!
	assertCount := func(model any, where string, arg any, want int64, label string) {
		t.Helper()
		var got int64
		st.DB().Model(model).Where(where, arg).Count(&got)
		if got != want {
			t.Fatalf("Y04 %s count mismatch: got=%d want=%d", label, got, want)
		}
	}
	assertCount(&store.Node{}, "id = ?", n1.ID, 1, "nodes (post-rollback)")
	assertCount(&store.Inbound{}, "node_id = ?", n1.ID, 1, "inbounds (post-rollback)")
	assertCount(&store.ChainRoute{}, "transit_node_id = ?", n1.ID, 1, "chain_routes (post-rollback)")
	assertCount(&store.AgentReportState{}, "node_id = ?", n1.ID, 1, "report_states (post-rollback)")
	assertCount(&store.AgentReportBootState{}, "node_id = ?", n1.ID, 1, "boot_states (post-rollback)")
	assertCount(&store.NodeMetricsHistory{}, "node_id = ?", n1.ID, 1, "metrics_history (post-rollback)")
	assertCount(&store.NodeLatencyLog{}, "node_id = ?", n1.ID, 1, "latency_logs (post-rollback)")
	if !h.IsNodeOnline(n1.ID) {
		t.Fatal("Y04 failed: Agent was disconnected even though DB transaction rolled back!")
	}

	// 2. Drop fault trigger -> DELETE succeeds atomically, retires Agent, and preserves historical traffic dailies!
	if err := st.DB().Exec(`DROP TRIGGER fail_node_delete;`).Error; err != nil {
		t.Fatal(err)
	}
	reqOK, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s%s/api/nodes/%d", srv.URL, adminPath, n1.ID), nil)
	respOK, err := client.Do(reqOK)
	if err != nil {
		t.Fatal(err)
	}
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("Y04 delete after clearing fault failed: %d", respOK.StatusCode)
	}

	assertCount(&store.Node{}, "id = ?", n1.ID, 0, "nodes (deleted)")
	assertCount(&store.Inbound{}, "node_id = ?", n1.ID, 0, "inbounds (deleted)")
	assertCount(&store.ChainRoute{}, "transit_node_id = ?", n1.ID, 0, "chain_routes (deleted)")
	assertCount(&store.AgentReportState{}, "node_id = ?", n1.ID, 0, "report_states (deleted)")
	assertCount(&store.AgentReportBootState{}, "node_id = ?", n1.ID, 0, "boot_states (deleted)")
	assertCount(&store.NodeMetricsHistory{}, "node_id = ?", n1.ID, 0, "metrics_history (deleted)")
	assertCount(&store.NodeLatencyLog{}, "node_id = ?", n1.ID, 0, "latency_logs (deleted)")
	// Historical daily billing rows MUST be preserved!
	assertCount(&store.TrafficDaily{}, "node_id = ?", n1.ID, 1, "traffic_dailies (retained)")
	assertCount(&store.NodeTrafficDaily{}, "node_id = ?", n1.ID, 1, "node_traffic_dailies (retained)")
	if h.IsNodeOnline(n1.ID) {
		t.Fatal("Y04 failed: deleted node Agent is still marked online")
	}

	// Attempt to send telemetry over the old connection -> must fail or be ignored without writing back history!
	tpEnv, _ := protocol.NewEnvelope(protocol.MsgTelemetryPush, "late-tp", protocol.TelemetryPushPayload{
		NodeID:   n1.ID,
		Carriers: []protocol.CarrierSample{{TargetID: 1, Name: "late", RTTMs: 11.1}},
	})
	_ = wsjson.Write(ctx, agentConn, tpEnv)
	time.Sleep(80 * time.Millisecond)
	assertCount(&store.NodeLatencyLog{}, "node_id = ?", n1.ID, 0, "latency_logs (post-delete old frame)")

	// 3. Deleting non-existent node returns 404.
	req404, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s%s/api/nodes/99999", srv.URL, adminPath), nil)
	resp404, err := client.Do(req404)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 deleting missing node, got %d", resp404.StatusCode)
	}
}

func TestY05SystemVersionInstanceIDAndApplyRollbackPreviousInstanceID(t *testing.T) {
	// Router 1: verify GET /api/system/version emits stable instance_id, and apply emits matching previous_instance_id.
	_, _, _, _, srv1, client1, adminPath1 := setupV2210API(t, func(string) {})

	fetchInstanceID := func(c *http.Client, baseURL, path string) string {
		t.Helper()
		resp, err := c.Get(baseURL + path + "/api/system/version")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/system/version failed: err=%v resp=%v", err, resp)
		}
		defer func() { _ = resp.Body.Close() }()
		var body struct {
			InstanceID string `json:"instance_id"`
			Master     struct {
				Version string `json:"version"`
			} `json:"master"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.InstanceID == "" || body.Master.Version == "" {
			t.Fatalf("missing instance_id or master.version: %+v", body)
		}
		return body.InstanceID
	}

	id1a := fetchInstanceID(client1, srv1.URL, adminPath1)
	id1b := fetchInstanceID(client1, srv1.URL, adminPath1)
	if id1a != id1b {
		t.Fatalf("instance_id should stay stable within same process instance: %q != %q", id1a, id1b)
	}

	// Router 2 (simulated restarted instance) MUST have a distinct instance_id!
	_, _, _, _, srv2, client2, adminPath2 := setupV2210API(t, func(string) {})
	id2 := fetchInstanceID(client2, srv2.URL, adminPath2)
	if id2 == id1a {
		t.Fatalf("Y05 failed: fresh router instance reused instance_id %q", id2)
	}

	// Build a minimal valid ELF stub supporting --version so apply & rollback self-checks pass.
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "stub_master.go")
	if err := os.WriteFile(srcFile, []byte("package main\nimport \"fmt\"\nfunc main(){fmt.Println(\"w-ui-master v2.2.11\")}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	baseBin := filepath.Join(tmpDir, "base-master")
	cmd := exec.Command("go", "build", "-o", baseBin, srcFile)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build ELF stub failed: %v (%s)", err, string(out))
	}
	baseELF, err := os.ReadFile(baseBin)
	if err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(tmpDir, "w-ui-master")
	v1ELF := append(append([]byte(nil), baseELF...), []byte("Y05-V1")...)
	v2ELF := append(append([]byte(nil), baseELF...), []byte("Y05-V2")...)
	if err := os.WriteFile(fakeBin, v1ELF, 0o755); err != nil {
		t.Fatal(err)
	}
	origResolve := resolveExecutablePathFn
	resolveExecutablePathFn = func() (string, error) { return fakeBin, nil }
	t.Cleanup(func() { resolveExecutablePathFn = origResolve })

	sum := sha256.Sum256(v2ELF)
	v2SHA := hex.EncodeToString(sum[:])
	binSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(v2ELF)
	}))
	defer binSrv.Close()

	// POST /api/system/update/apply on srv1 -> previous_instance_id MUST equal id1a!
	applyBody := fmt.Sprintf(`{"download_url":%q,"sha256":%q}`, binSrv.URL+"/w-ui-master", v2SHA)
	respApply, err := client1.Post(srv1.URL+adminPath1+"/api/system/update/apply", "application/json", strings.NewReader(applyBody))
	if err != nil {
		t.Fatal(err)
	}
	var applyRes struct {
		OK                 bool   `json:"ok"`
		PreviousInstanceID string `json:"previous_instance_id"`
		Error              string `json:"error"`
	}
	_ = json.NewDecoder(respApply.Body).Decode(&applyRes)
	_ = respApply.Body.Close()
	if respApply.StatusCode != http.StatusOK || !applyRes.OK {
		t.Fatalf("apply failed: status=%d body=%+v", respApply.StatusCode, applyRes)
	}
	if applyRes.PreviousInstanceID != id1a {
		t.Fatalf("Y05 failed: apply previous_instance_id=%q != version instance_id=%q", applyRes.PreviousInstanceID, id1a)
	}

	// POST /api/system/update/rollback on srv2 (now fakeBin.bak exists!) -> previous_instance_id MUST equal id2!
	respRollback, err := client2.Post(srv2.URL+adminPath2+"/api/system/update/rollback", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var rbRes struct {
		OK                 bool   `json:"ok"`
		PreviousInstanceID string `json:"previous_instance_id"`
		Error              string `json:"error"`
	}
	_ = json.NewDecoder(respRollback.Body).Decode(&rbRes)
	_ = respRollback.Body.Close()
	if respRollback.StatusCode != http.StatusOK || !rbRes.OK {
		t.Fatalf("rollback failed: status=%d body=%+v", respRollback.StatusCode, rbRes)
	}
	if rbRes.PreviousInstanceID != id2 {
		t.Fatalf("Y05 failed: rollback previous_instance_id=%q != version instance_id=%q", rbRes.PreviousInstanceID, id2)
	}
}
