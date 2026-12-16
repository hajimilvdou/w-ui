package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func TestZ02UserPortalAuthAndReadWritePinnedAcrossHotRestore(t *testing.T) {
	ctx := context.Background()
	st, h, _, _, srv, _, userPath := setupFreshV2211API(t, nil)

	// Setup DB A: alice with template 1 and sub_token "tok-db-a".
	passHash, err := HashPassword("UserPassA!")
	if err != nil {
		t.Fatal(err)
	}
	planA := store.Plan{Name: "Plan-A", TrafficLimitBytes: 100 << 20}
	st.DB().Create(&planA)
	tplA := store.SubTemplate{Name: "Tpl-A", ClientFamily: "clash", UserVisible: true}
	st.DB().Create(&tplA)
	userA := store.User{PortalAccess: store.PortalTemplate,
		Username: "alice-z02", PasswordHash: passHash, UUID: "uuid-z02-a", SubToken: "tok-db-a",
		PlanID: planA.ID, Enabled: true, SessionEpoch: 0,
	}
	st.DB().Create(&userA)

	// Create distinct backup DB B: alice has nickname "From-DB-B", sub_token "tok-db-b", preferred_template_id=0!
	bakDir := t.TempDir()
	dbBPath := filepath.Join(bakDir, "db_b.db")
	if err := st.BackupTo(ctx, dbBPath); err != nil {
		t.Fatal(err)
	}
	stB, err := store.Open(dbBPath)
	if err != nil {
		t.Fatal(err)
	}
	stB.DB().Model(&store.User{}).Where("id = ?", userA.ID).Updates(map[string]any{
		"nickname":              "From-DB-B",
		"sub_token":             "tok-db-b",
		"preferred_template_id": 0,
	})
	_ = stB.Close()

	// Log in on DB A.
	jar, _ := cookiejar.New(nil)
	userClient := &http.Client{Jar: jar}
	respLogin, err := userClient.Post(srv.URL+userPath+"/api/auth/login", "application/json",
		strings.NewReader(`{"username":"alice-z02","password":"UserPassA!"}`))
	if err != nil || respLogin.StatusCode != http.StatusOK {
		t.Fatalf("login failed: err=%v resp=%v", err, respLogin)
	}
	_ = respLogin.Body.Close()

	// Arm a barrier inside PUT /api/me/template right before the DB update so hot-restore starts mid-handler.
	// With Z02, RestoreFromFileWithCutover MUST block until PUT /api/me/template completes on DB A,
	// so DB B is NEVER touched by the DB-A authenticated request!
	enteredUpdate := make(chan struct{})
	releaseUpdate := make(chan struct{})
	var armed atomic.Bool
	armed.Store(true)
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:z02_pause_tpl", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "users" && armed.CompareAndSwap(true, false) {
			close(enteredUpdate)
			<-releaseUpdate
		}
	}); err != nil {
		t.Fatal(err)
	}

	putErrCh := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPut, srv.URL+userPath+"/api/me/template",
			strings.NewReader(fmt.Sprintf(`{"template_id":%d}`, tplA.ID)))
		req.Header.Set("Content-Type", "application/json")
		resp, err := userClient.Do(req)
		if err != nil {
			putErrCh <- -1
			return
		}
		_ = resp.Body.Close()
		putErrCh <- resp.StatusCode
	}()

	<-enteredUpdate

	// Start hot-restore to DB B concurrently; it MUST NOT complete while PUT /api/me/template is still inside HoldUserPortalState!
	restoreDone := make(chan error, 1)
	go func() {
		_, rerr := st.RestoreFromFileWithCutover(context.Background(), dbBPath, bakDir, func() func() {
			return h.PauseAgentsForRestore()
		})
		restoreDone <- rerr
	}()

	select {
	case rerr := <-restoreDone:
		close(releaseUpdate)
		t.Fatalf("Z02 failed: RestoreFromFileWithCutover cut over while PUT /api/me/template was in-flight (err=%v)", rerr)
	case <-time.After(120 * time.Millisecond):
	}

	// Now let PUT /api/me/template finish on DB A -> restore proceeds and swaps to DB B!
	close(releaseUpdate)
	if code := <-putErrCh; code != http.StatusOK {
		t.Fatalf("PUT /api/me/template on DB A failed: status=%d", code)
	}
	if rerr := <-restoreDone; rerr != nil {
		t.Fatalf("RestoreFromFileWithCutover failed: %v", rerr)
	}

	// Verify DB B kept its own preferred_template_id=0 and nickname="From-DB-B" (untouched by DB-A request!).
	var afterUser store.User
	st.ReadDB().First(&afterUser, userA.ID)
	if afterUser.PreferredTemplateID != 0 || afterUser.Nickname != "From-DB-B" || afterUser.SubToken != "tok-db-b" {
		t.Fatalf("Z02 failed: DB-A request polluted restored DB-B user: %+v", afterUser)
	}

	// Old DB-A cookie MUST now return 401 on ALL protected endpoints, even with invalid/empty bodies!
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/me", ""},
		{http.MethodPut, "/api/me/template", `{invalid`},
		{http.MethodPost, "/api/me/password", `{"current_password":"a","new_password":"1"}`},
		{http.MethodPost, "/api/me/reset-token", ""},
	} {
		req, _ := http.NewRequest(tc.method, srv.URL+userPath+tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := userClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("Z02 failed: post-restore old cookie on %s %s expected 401, got %d", tc.method, tc.path, resp.StatusCode)
		}
	}

	// Fresh login on DB B succeeds and reads DB B's nickname & sub_token.
	respReLogin, err := userClient.Post(srv.URL+userPath+"/api/auth/login", "application/json",
		strings.NewReader(`{"username":"alice-z02","password":"UserPassA!"}`))
	if err != nil || respReLogin.StatusCode != http.StatusOK {
		t.Fatalf("re-login on DB B failed: err=%v resp=%v", err, respReLogin)
	}
	_ = respReLogin.Body.Close()

	respMe, err := userClient.Get(srv.URL + userPath + "/api/me")
	if err != nil || respMe.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/me after DB B login failed: err=%v resp=%v", err, respMe)
	}
	var me map[string]any
	_ = json.NewDecoder(respMe.Body).Decode(&me)
	_ = respMe.Body.Close()
	if me["nickname"] != "From-DB-B" || !strings.HasSuffix(fmt.Sprint(me["sub_url"]), "/s/tok-db-b") {
		t.Fatalf("unexpected DB B profile: %+v", me)
	}
}

func TestZ04DeleteInboundAtomicRollbackAndChainSync(t *testing.T) {
	st, _, _, _, srv, client, adminPath := setupV2210API(t, nil)

	nTransit := store.Node{Name: "transit-z04", Secret: "s1", ConfigVersion: 1, HasIPv4: true}
	nLanding := store.Node{Name: "landing-z04", Secret: "s2", ConfigVersion: 1, HasIPv4: true}
	st.DB().Create(&nTransit)
	st.DB().Create(&nLanding)

	inbT := store.Inbound{NodeID: nTransit.ID, Tag: "inb-t", Name: "TransitInb", Protocol: "vless", ListenPort: 24001, Enabled: true}
	inbL := store.Inbound{NodeID: nLanding.ID, Tag: "inb-l", Name: "LandingInb", Protocol: "vless", ListenPort: 24002, Enabled: true}
	st.DB().Create(&inbT)
	st.DB().Create(&inbL)

	chain := store.ChainRoute{
		Name: "ch-z04", ChainType: "node_to_node",
		TransitNodeID: nTransit.ID, TransitInboundID: inbT.ID,
		LandingNodeID: nLanding.ID, LandingInboundID: inbL.ID, Enabled: true,
	}
	st.DB().Create(&chain)
	st.DB().Create(&store.TrafficDaily{UserID: 1, NodeID: nTransit.ID, InboundID: inbT.ID, StatDate: "2026-12-08", BilledBytes: 999})

	// 1. Fail on last step (DELETE FROM inbounds) -> BOTH chain and inbound roll back intact, 500 returned, NO audit!
	if err := st.DB().Exec(`CREATE TRIGGER fail_inb_del BEFORE DELETE ON inbounds BEGIN SELECT RAISE(ABORT, 'sim inbound delete fail'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	reqFail, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s%s/api/inbounds/%d", srv.URL, adminPath, inbT.ID), nil)
	respFail, err := client.Do(reqFail)
	if err != nil {
		t.Fatal(err)
	}
	_ = respFail.Body.Close()
	if respFail.StatusCode != http.StatusInternalServerError {
		t.Fatalf("Z04 failed: expected 500 on inbound delete DB error, got %d", respFail.StatusCode)
	}

	var inbCnt, chainCnt, auditCnt int64
	st.ReadDB().Model(&store.Inbound{}).Where("id = ?", inbT.ID).Count(&inbCnt)
	st.ReadDB().Model(&store.ChainRoute{}).Where("id = ?", chain.ID).Count(&chainCnt)
	st.ReadDB().Model(&store.AuditLog{}).Where("action = ?", "inbound.delete").Count(&auditCnt)
	if inbCnt != 1 || chainCnt != 1 || auditCnt != 0 {
		t.Fatalf("Z04 rollback failed: inb=%d chain=%d audit=%d", inbCnt, chainCnt, auditCnt)
	}

	// 2. Drop fault -> DELETE succeeds atomically, bumps both affected nodes once, preserves TrafficDaily, logs audit!
	if err := st.DB().Exec(`DROP TRIGGER fail_inb_del;`).Error; err != nil {
		t.Fatal(err)
	}
	reqOK, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s%s/api/inbounds/%d", srv.URL, adminPath, inbT.ID), nil)
	respOK, err := client.Do(reqOK)
	if err != nil {
		t.Fatal(err)
	}
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("Z04 delete after clearing fault failed: %d", respOK.StatusCode)
	}

	st.ReadDB().Model(&store.Inbound{}).Where("id = ?", inbT.ID).Count(&inbCnt)
	st.ReadDB().Model(&store.ChainRoute{}).Where("id = ?", chain.ID).Count(&chainCnt)
	st.ReadDB().Model(&store.AuditLog{}).Where("action = ?", "inbound.delete").Count(&auditCnt)
	var tdCnt int64
	st.ReadDB().Model(&store.TrafficDaily{}).Where("inbound_id = ?", inbT.ID).Count(&tdCnt)
	if inbCnt != 0 || chainCnt != 0 || auditCnt != 1 || tdCnt != 1 {
		t.Fatalf("Z04 post-delete state mismatch: inb=%d chain=%d audit=%d traffic_daily=%d", inbCnt, chainCnt, auditCnt, tdCnt)
	}

	var gotT, gotL store.Node
	st.ReadDB().First(&gotT, nTransit.ID)
	st.ReadDB().First(&gotL, nLanding.ID)
	if gotT.ConfigVersion != 2 || gotL.ConfigVersion != 2 {
		t.Fatalf("Z04 expected both affected nodes bumped once (v2), got transit=%d landing=%d", gotT.ConfigVersion, gotL.ConfigVersion)
	}

	// 3. Repeated DELETE is idempotent 200 (no extra audit); id=0 returns 404.
	reqDup, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s%s/api/inbounds/%d", srv.URL, adminPath, inbT.ID), nil)
	respDup, _ := client.Do(reqDup)
	_ = respDup.Body.Close()
	if respDup.StatusCode != http.StatusOK {
		t.Fatalf("Z04 repeated delete expected 200, got %d", respDup.StatusCode)
	}
	reqZero, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s%s/api/inbounds/0", srv.URL, adminPath), nil)
	respZero, _ := client.Do(reqZero)
	_ = respZero.Body.Close()
	if respZero.StatusCode != http.StatusNotFound {
		t.Fatalf("Z04 delete id=0 expected 404, got %d", respZero.StatusCode)
	}
}

type blockingFlushRecorder struct {
	*httptest.ResponseRecorder
	flushed      chan struct{}
	releaseFlush chan struct{}
	flushOnce    sync.Once
}

func (b *blockingFlushRecorder) Flush() {
	b.ResponseRecorder.Flush()
	b.flushOnce.Do(func() {
		close(b.flushed)
		<-b.releaseFlush
	})
}

func TestZ05MasterUpdateAndRollbackScheduleRestartBeforeSlowFlush(t *testing.T) {
	// Build a minimal valid ELF binary stub supporting --version.
	tmpDir := t.TempDir()
	baseBin := filepath.Join(tmpDir, "base-z05")
	if os.PathSeparator == '\\' {
		baseBin += ".exe"
	}
	if _, err := exec.LookPath("go"); err == nil {
		srcFile := filepath.Join(tmpDir, "stub_z05.go")
		if err := os.WriteFile(srcFile, []byte("package main\nimport \"fmt\"\nfunc main(){fmt.Println(\"w-ui-master v2.2.12\")}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("go", "build", "-o", baseBin, srcFile)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build stub failed: %v (%s)", err, string(out))
		}
	} else if _, err := exec.LookPath("gcc"); err == nil {
		cFile := filepath.Join(tmpDir, "stub_z05.c")
		if err := os.WriteFile(cFile, []byte("#include <stdio.h>\nint main(void){puts(\"w-ui-master v2.2.12\");return 0;}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("gcc", "-o", baseBin, cFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build C stub failed: %v (%s)", err, string(out))
		}
	} else {
		t.Skip("neither go nor gcc available to compile ELF version stub")
	}
	baseBytes, err := os.ReadFile(baseBin)
	if err != nil {
		t.Fatal(err)
	}

	runCase := func(t *testing.T, mode string) {
		t.Helper()
		fakeBin := filepath.Join(t.TempDir(), "w-ui-master")
		if os.PathSeparator == '\\' {
			fakeBin += ".exe"
		}
		if err := os.WriteFile(fakeBin, baseBytes, 0o755); err != nil {
			t.Fatal(err)
		}
		if mode == "rollback" {
			if err := os.WriteFile(fakeBin+".bak", baseBytes, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		origResolve := resolveExecutablePathFn
		resolveExecutablePathFn = func() (string, error) { return fakeBin, nil }
		defer func() { resolveExecutablePathFn = origResolve }()

		restarted := make(chan string, 1)
		st, h, auth, gw, _, adminPath, _ := setupFreshV2211API(t, func(p string) {
			restarted <- p
		})
		_ = h
		// Create admin + valid cookie.
		hash, _ := HashPassword("AdminPass123!")
		adm := store.AdminUser{Username: "admin-z05", PasswordHash: hash}
		st.DB().Create(&adm)
		tok, err := auth.IssueToken(adm.ID, adm.Username, "admin", time.Hour)
		if err != nil {
			t.Fatal(err)
		}

		var bodyStr string
		endpoint := adminPath + "/api/system/update/apply"
		if mode == "apply" {
			sum := sha256.Sum256(baseBytes)
			binSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(baseBytes)
			}))
			defer binSrv.Close()
			bodyStr = fmt.Sprintf(`{"download_url":%q,"sha256":%q}`, binSrv.URL+"/bin", hex.EncodeToString(sum[:]))
		} else {
			endpoint = adminPath + "/api/system/update/rollback"
			bodyStr = `{}`
		}

		rec := &blockingFlushRecorder{
			ResponseRecorder: httptest.NewRecorder(),
			flushed:          make(chan struct{}),
			releaseFlush:     make(chan struct{}),
		}
		req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(bodyStr))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: AdminCookieName, Value: tok})

		done := make(chan struct{})
		go func() {
			defer close(done)
			gw.ServeHTTP(rec, req)
		}()

		select {
		case <-rec.flushed:
		case <-time.After(5 * time.Second):
			t.Fatalf("Z05 %s: handler never reached Flush (status=%d body=%s)", mode, rec.Code, rec.Body.String())
		}

		// While Flush is STILL BLOCKED:
		// 1) RequestHotRestart MUST fire after 350ms!
		select {
		case gotPath := <-restarted:
			if gotPath != fakeBin {
				close(rec.releaseFlush)
				t.Fatalf("Z05 %s: unexpected restart path %q != %q", mode, gotPath, fakeBin)
			}
		case <-time.After(2 * time.Second):
			close(rec.releaseFlush)
			t.Fatalf("Z05 %s failed: RequestHotRestart waited for blocked Flush!", mode)
		}

		// 2) A second concurrent update/rollback MUST be rejected with 409 Conflict!
		rec2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodPost, adminPath+"/api/system/update/rollback", strings.NewReader(`{}`))
		req2.Header.Set("Content-Type", "application/json")
		req2.AddCookie(&http.Cookie{Name: AdminCookieName, Value: tok})
		gw.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusConflict {
			close(rec.releaseFlush)
			t.Fatalf("Z05 %s failed: second switch during restartPending expected 409, got %d", mode, rec2.Code)
		}

		close(rec.releaseFlush)
		<-done

		var respBody map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &respBody)
		if rec.Code != http.StatusOK || respBody["ok"] != true || respBody["restarting"] != true || respBody["previous_instance_id"] == "" {
			t.Fatalf("Z05 %s unexpected response: code=%d body=%+v", mode, rec.Code, respBody)
		}
	}

	t.Run("apply", func(t *testing.T) { runCase(t, "apply") })
	t.Run("rollback", func(t *testing.T) { runCase(t, "rollback") })
}

func TestZ07AdminNodesCustomTargetsAPIAndProtection(t *testing.T) {
	st, _, _, _, srv, client, adminPath := setupV2210API(t, nil)

	// 1. POST with invalid custom_targets_json -> 400.
	respBad, err := client.Post(srv.URL+adminPath+"/api/nodes", "application/json",
		strings.NewReader(`{"name":"bad-z07","custom_targets_json":"not-json"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = respBad.Body.Close()
	if respBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("Z07 POST invalid JSON expected 400, got %d", respBad.StatusCode)
	}

	// 2. POST with valid custom targets -> assigns monotonic IDs >= 1<<31.
	respOK, err := client.Post(srv.URL+adminPath+"/api/nodes", "application/json",
		strings.NewReader(`{"name":"ok-z07","custom_targets_json":"[{\"name\":\"A\",\"host_port\":\"1.1.1.1:443\"},{\"name\":\"B\",\"host_port\":\"2.2.2.2:443\",\"probe_type\":\"icmp\"}]"}`))
	if err != nil || respOK.StatusCode != http.StatusCreated {
		t.Fatalf("Z07 POST valid targets failed: err=%v resp=%v", err, respOK)
	}
	var createRes struct {
		Node store.Node `json:"node"`
	}
	_ = json.NewDecoder(respOK.Body).Decode(&createRes)
	_ = respOK.Body.Close()
	nodeID := createRes.Node.ID

	var dbNode store.Node
	st.ReadDB().First(&dbNode, nodeID)
	specs1 := hub.ResolveNodeProbeTargets(dbNode, nil)
	if len(specs1) != 2 || specs1[0].TargetID == specs1[1].TargetID || specs1[0].TargetID < (1<<31) {
		t.Fatalf("Z07 POST unexpected assigned IDs: %+v next=%d", specs1, dbNode.CustomTargetNextID)
	}
	idA, idB := specs1[0].TargetID, specs1[1].TargetID
	origNext := dbNode.CustomTargetNextID

	// 3. PUT duplicate spelling (custom_targets_json + CustomTargetsJSON) -> 400.
	reqDup, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s%s/api/nodes/%d", srv.URL, adminPath, nodeID),
		strings.NewReader(`{"custom_targets_json":"[]","CustomTargetsJSON":"[]"}`))
	reqDup.Header.Set("Content-Type", "application/json")
	respDup, _ := client.Do(reqDup)
	_ = respDup.Body.Close()
	if respDup.StatusCode != http.StatusBadRequest {
		t.Fatalf("Z07 PUT duplicate key expected 400, got %d", respDup.StatusCode)
	}

	// 4. PUT non-string custom_targets_json -> 400.
	reqType, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s%s/api/nodes/%d", srv.URL, adminPath, nodeID),
		strings.NewReader(`{"custom_targets_json":123}`))
	reqType.Header.Set("Content-Type", "application/json")
	respType, _ := client.Do(reqType)
	_ = respType.Body.Close()
	if respType.StatusCode != http.StatusBadRequest {
		t.Fatalf("Z07 PUT non-string expected 400, got %d", respType.StatusCode)
	}

	// 5. PUT via CamelCase CustomTargetsJSON swapping [B, A] AND attempting to forge custom_target_next_id=1 ->
	//    swap preserves IDs (B->idB, A->idA) and custom_target_next_id is protected!
	reqSwap, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s%s/api/nodes/%d", srv.URL, adminPath, nodeID),
		strings.NewReader(`{"CustomTargetsJSON":"[{\"name\":\"B\",\"host_port\":\"2.2.2.2:443\",\"probe_type\":\"icmp\"},{\"name\":\"A\",\"host_port\":\"1.1.1.1:443\"}]","custom_target_next_id":1}`))
	reqSwap.Header.Set("Content-Type", "application/json")
	respSwap, _ := client.Do(reqSwap)
	_ = respSwap.Body.Close()
	if respSwap.StatusCode != http.StatusOK {
		t.Fatalf("Z07 PUT swap failed: %d", respSwap.StatusCode)
	}

	st.ReadDB().First(&dbNode, nodeID)
	specs2 := hub.ResolveNodeProbeTargets(dbNode, nil)
	if len(specs2) != 2 || specs2[0].Name != "B" || specs2[0].TargetID != idB ||
		specs2[1].Name != "A" || specs2[1].TargetID != idA || dbNode.CustomTargetNextID != origNext {
		t.Fatalf("Z07 PUT swap/protection mismatch: specs=%+v next=%d (want %d)", specs2, dbNode.CustomTargetNextID, origNext)
	}
}

func TestZ08ProbePurgeAPIAndPartialSkinCleanup(t *testing.T) {
	ctx := context.Background()
	st, _, _, _, srv, client, adminPath := setupV2210API(t, nil)

	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")
	now := time.Now().UTC()
	st.DB().Create(&store.NodeLatencyLog{NodeID: 1, TargetID: 1, RTTMs: 20, SampledAt: now})
	st.DB().Create(&store.NodeMetricsHistory{NodeID: 1, SampledAt: now, CPUPct: 15})
	// Insert a skin with an invalid ID so skinMgr.Remove fails, simulating a partial filesystem cleanup failure!
	badSkin := store.ProbeSkin{ID: "invalid-skin-id", Name: "BrokenSkin", Kind: "css", DirPath: "/tmp/x", SizeBytes: 10}
	st.DB().Create(&badSkin)

	resp, err := client.Post(srv.URL+adminPath+"/api/probe/purge", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		OK                    bool  `json:"ok"`
		ProbeEnabled          bool  `json:"probe_enabled"`
		DeletedLatency        int64 `json:"deleted_latency"`
		DeletedMetrics        int64 `json:"deleted_metrics"`
		DeletedSkins          int   `json:"deleted_skins"`
		SkinCleanupIncomplete bool  `json:"skin_cleanup_incomplete"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK || !body.OK || body.ProbeEnabled ||
		body.DeletedLatency != 1 || body.DeletedMetrics != 1 || body.DeletedSkins != 0 || !body.SkinCleanupIncomplete {
		t.Fatalf("Z08 partial skin purge response mismatch: status=%d body=%+v", resp.StatusCode, body)
	}
	// Broken skin DB record MUST remain for retry!
	var skinCnt int64
	st.ReadDB().Model(&store.ProbeSkin{}).Count(&skinCnt)
	if skinCnt != 1 {
		t.Fatalf("Z08 failed: unremovable skin record was deleted instead of preserved for retry (cnt=%d)", skinCnt)
	}

	// Replace with a valid removable skin record -> second purge completes cleanly with skin_cleanup_incomplete=false!
	st.DB().Where("1=1").Delete(&store.ProbeSkin{})
	validSkin := store.ProbeSkin{ID: "0123456789abcdef", Name: "ValidSkin", Kind: "css", DirPath: "/tmp/ok", SizeBytes: 10}
	st.DB().Create(&validSkin)

	resp2, err := client.Post(srv.URL+adminPath+"/api/probe/purge", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var body2 struct {
		OK                    bool `json:"ok"`
		DeletedSkins          int  `json:"deleted_skins"`
		SkinCleanupIncomplete bool `json:"skin_cleanup_incomplete"`
	}
	_ = json.NewDecoder(resp2.Body).Decode(&body2)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || !body2.OK || body2.DeletedSkins != 1 || body2.SkinCleanupIncomplete {
		t.Fatalf("Z08 clean retry response mismatch: status=%d body=%+v", resp2.StatusCode, body2)
	}
	st.ReadDB().Model(&store.ProbeSkin{}).Count(&skinCnt)
	if skinCnt != 0 {
		t.Fatalf("expected 0 skins after clean purge, got %d", skinCnt)
	}
}
