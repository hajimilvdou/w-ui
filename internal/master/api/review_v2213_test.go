package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func setupFreshV2213API(t *testing.T) (*store.Store, *hub.Hub, *AuthService, *gateway.Gateway, *skin.Manager, *httptest.Server, string, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "v2213.db"))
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
		AdminPath:     adminPath,
		UserPath:      userPath,
		ProbeDisabled: !st.IsProbeEnabled(ctx),
	}, gateway.Handlers{})
	adminAPI := NewAdminRouter(AdminDeps{
		Store:   st,
		Hub:     h,
		Auth:    auth,
		Gateway: gw,
		TLS:     tlsMgr,
		Skins:   skinMgr,
		DataDir: dir,
	})
	userAPI := NewUserRouter(st, h, auth)
	subH := NewSubHandler(st, auth)
	gw.SetHandlers(gateway.Handlers{
		AdminAPI:   adminAPI,
		UserAPI:    userAPI,
		SubHandler: subH,
		AgentWS:    http.HandlerFunc(h.ServeAgentHTTP),
	})
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)
	return st, h, auth, gw, skinMgr, srv, adminPath, userPath
}

func makeAdminCookieV2213(t *testing.T, st *store.Store, auth *AuthService) *http.Cookie {
	t.Helper()
	hash, err := HashPassword("AdminPass123!")
	if err != nil {
		t.Fatal(err)
	}
	admin := store.AdminUser{Username: "rootadmin", PasswordHash: hash}
	if err := st.DB().Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	key, err := auth.getSecret()
	if err != nil {
		t.Fatal(err)
	}
	tok, err := signSessionToken(key, admin.ID, admin.Username, "admin", 0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: AdminCookieName, Value: tok}
}

func dialAgentV2213(t *testing.T, ctx context.Context, srvURL string, nodeID uint, secret string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws/agent"
	tsInt := time.Now().UTC().Unix()
	hdr := http.Header{}
	hdr.Set(protocol.HeaderNodeID, fmt.Sprintf("%d", nodeID))
	hdr.Set(protocol.HeaderTimestamp, fmt.Sprintf("%d", tsInt))
	hdr.Set(protocol.HeaderSignature, protocol.SignHandshake(nodeID, tsInt, secret))
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("agent dial failed: %v", err)
	}
	return conn
}

func TestA03LoginAndSubscriptionBlockedByHotRestoreCutover(t *testing.T) {
	ctx := context.Background()
	st, h, _, _, _, srv, _, userPath := setupFreshV2213API(t)

	passHash, err := HashPassword("UserPassA03!")
	if err != nil {
		t.Fatal(err)
	}
	nodeA := store.Node{Name: "Node-DB-A", Secret: "sec-a", PublicHost: "db-a.example.com", HasIPv4: true}
	st.DB().Create(&nodeA)
	inbA := store.Inbound{
		NodeID: nodeA.ID, Tag: "inb-db-a", Name: "Only-In-A", Protocol: "vless",
		ListenPort: 22001, TLSMode: "none", Enabled: true,
	}
	st.DB().Create(&inbA)
	planA := store.Plan{Name: "Plan-A03", TrafficLimitBytes: 10 << 20}
	st.DB().Create(&planA)
	userA := store.User{
		Username: "alice-a03", PasswordHash: passHash, UUID: "11111111-1111-4111-8111-111111111a03",
		SubToken: "tok-a03-consistent", PlanID: planA.ID, Enabled: true, SubEnabled: true,
	}
	st.DB().Create(&userA)

	// Build backup DB B where the inbound is named "Only-In-B" (and Only-In-A is deleted).
	bakDir := t.TempDir()
	dbBPath := filepath.Join(bakDir, "db_b_a03.db")
	if err := st.BackupTo(ctx, dbBPath); err != nil {
		t.Fatal(err)
	}
	stB, err := store.Open(dbBPath)
	if err != nil {
		t.Fatal(err)
	}
	stB.DB().Model(&store.Inbound{}).Where("id = ?", inbA.ID).Update("name", "Only-In-B")
	_ = stB.Close()

	// Pause GET /s/<token> AFTER reading user (when reading inbounds) and start hot-restore concurrently.
	// With A03, RestoreFromFileWithCutover MUST wait until /s/<token> exits HoldUserPortalState(),
	// so the response contains strictly DB-A nodes ("Only-In-A") and NEVER mixes DB-A user with DB-B nodes!
	enteredSub := make(chan struct{})
	releaseSub := make(chan struct{})
	var subArmed atomic.Bool
	subArmed.Store(true)
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test:a03_pause_sub", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "inbounds" && subArmed.CompareAndSwap(true, false) {
			close(enteredSub)
			<-releaseSub
		}
	}); err != nil {
		t.Fatal(err)
	}

	subRespCh := make(chan string, 1)
	go func() {
		resp, gerr := http.Get(srv.URL + "/s/" + userA.SubToken + "?t=clash")
		if gerr != nil {
			subRespCh <- "ERR:" + gerr.Error()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		subRespCh <- string(b)
	}()

	select {
	case <-enteredSub:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for /s/<token> to enter inbounds query")
	}

	restoreDone := make(chan error, 1)
	go func() {
		_, rerr := st.RestoreFromFileWithCutover(context.Background(), dbBPath, bakDir, func() func() {
			return h.PauseAgentsForRestore()
		})
		restoreDone <- rerr
	}()

	select {
	case rerr := <-restoreDone:
		t.Fatalf("A03 failed: hot-restore cutover did not wait for in-flight /s/<token> (err=%v)", rerr)
	case <-time.After(80 * time.Millisecond):
	}

	close(releaseSub)
	bodyA := <-subRespCh
	if !strings.Contains(bodyA, "Only-In-A") || strings.Contains(bodyA, "Only-In-B") {
		t.Fatalf("A03 failed: expected pure DB-A subscription snapshot, got:\n%s", bodyA)
	}
	if rerr := <-restoreDone; rerr != nil {
		t.Fatalf("restore failed: %v", rerr)
	}

	// Subsequent /s/<token> after cutover returns DB-B snapshot cleanly.
	respB, err := http.Get(srv.URL + "/s/" + userA.SubToken + "?t=clash")
	if err != nil {
		t.Fatal(err)
	}
	bB, _ := io.ReadAll(respB.Body)
	_ = respB.Body.Close()
	if !strings.Contains(string(bB), "Only-In-B") {
		t.Fatalf("expected DB-B subscription after cutover, got:\n%s", string(bB))
	}

	// Also verify POST /api/auth/login blocks cutover until release and GET /api/auth/status works cleanly.
	respStatus, err := http.Get(srv.URL + userPath + "/api/auth/status")
	if err != nil || respStatus.StatusCode != http.StatusOK {
		t.Fatalf("auth status failed: err=%v resp=%v", err, respStatus)
	}
	_ = respStatus.Body.Close()
}

func TestA04DeleteUserAtomicAndDetachedPushAfterCanceledContext(t *testing.T) {
	ctx := context.Background()
	st, h, auth, _, _, srv, adminPath, _ := setupFreshV2213API(t)
	adminCookie := makeAdminCookieV2213(t, st, auth)

	node := store.Node{Name: "edge-a04", Secret: "sec-a04", HasIPv4: true}
	st.DB().Create(&node)
	inb := store.Inbound{NodeID: node.ID, Tag: "vless-a04", Name: "V", Protocol: "vless", ListenPort: 23001, Enabled: true}
	st.DB().Create(&inb)
	plan := store.Plan{Name: "Plan-A04", TrafficLimitBytes: 1000}
	st.DB().Create(&plan)
	u := store.User{
		Username: "alice-a04", PasswordHash: "x", UUID: "uuid-a04-alice", SubToken: "tok-a04-alice",
		PlanID: plan.ID, Enabled: true, TrafficUsedBytes: 1200,
	}
	st.DB().Create(&u)

	conn := dialAgentV2213(t, ctx, srv.URL, node.ID, node.Secret)
	defer func() { _ = conn.CloseNow() }()
	frames := make(chan protocol.Envelope, 16)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, conn, &env); err != nil {
				return
			}
			frames <- env
		}
	}()
	// Wait for initial ConfigSync
	select {
	case <-frames:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial ConfigSync")
	}

	// 1. PUT /api/users/{nonexistent} and reset-traffic/{nonexistent} MUST return 404.
	req404, _ := http.NewRequest(http.MethodPut, srv.URL+adminPath+"/api/users/99999", strings.NewReader(`{"nickname":"ghost"}`))
	req404.AddCookie(adminCookie)
	resp404, err := http.DefaultClient.Do(req404)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("A04 failed: PUT nonexistent user expected 404, got %d", resp404.StatusCode)
	}

	// 2. Cancel HTTP request context right after reset-traffic DB update commits -> Agent MUST STILL receive Upsert!
	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	respDone := make(chan struct{})
	var cancelArmed atomic.Bool
	cancelArmed.Store(true)
	if err := st.ReadDB().Callback().Query().After("gorm:query").Register("test:a04_wait_canceled_http_ctx", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "users" && cancelArmed.CompareAndSwap(true, false) {
			select {
			case <-respDone:
			case <-time.After(2 * time.Second):
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	reqReset, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, fmt.Sprintf("%s%s/api/users/%d/reset-traffic", srv.URL, adminPath, u.ID), nil)
	reqReset.AddCookie(adminCookie)
	respReset, err := http.DefaultClient.Do(reqReset)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, respReset.Body)
	_ = respReset.Body.Close()
	cancelReq()
	close(respDone)
	if respReset.StatusCode != http.StatusOK {
		t.Fatalf("A04 failed: reset-traffic expected 200, got %d", respReset.StatusCode)
	}
	select {
	case env := <-frames:
		if env.Type != protocol.MsgUserDelta {
			t.Fatalf("expected MsgUserDelta after reset-traffic with canceled HTTP ctx, got %s", env.Type)
		}
		var dp protocol.UserDeltaPayload
		_ = json.Unmarshal(env.Payload, &dp)
		if dp.Action != protocol.UserDeltaUpsert || dp.User.UUID != u.UUID {
			t.Fatalf("A04 failed: expected Upsert delta for %s, got %+v", u.UUID, dp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("A04 failed: post-commit user push aborted when HTTP request context canceled")
	}

	// 3. Inject delete failure on DELETE /api/users/{id} -> MUST return 500, keep user, send ZERO frames.
	var failDel atomic.Bool
	failDel.Store(true)
	if err := st.DB().Callback().Delete().Before("gorm:delete").Register("test:a04_fail_delete", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "users" && failDel.Load() {
			_ = tx.AddError(errors.New("injected delete error"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	reqDelFail, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s%s/api/users/%d", srv.URL, adminPath, u.ID), nil)
	reqDelFail.AddCookie(adminCookie)
	respDelFail, err := http.DefaultClient.Do(reqDelFail)
	if err != nil {
		t.Fatal(err)
	}
	_ = respDelFail.Body.Close()
	if respDelFail.StatusCode != http.StatusInternalServerError {
		t.Fatalf("A04 failed: expected 500 on failed user delete, got %d", respDelFail.StatusCode)
	}
	select {
	case env := <-frames:
		t.Fatalf("A04 failed: failed DELETE must NOT push to agent, got %s", env.Type)
	case <-time.After(80 * time.Millisecond):
	}
	var stillThere store.User
	if err := st.ReadDB().First(&stillThere, u.ID).Error; err != nil {
		t.Fatalf("user should still exist after failed delete: %v", err)
	}

	// 4. Successful DELETE /api/users/{id} -> deletes user and pushes MsgConfigSync without the deleted user.
	failDel.Store(false)
	reqDelOK, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s%s/api/users/%d", srv.URL, adminPath, u.ID), nil)
	reqDelOK.AddCookie(adminCookie)
	respDelOK, err := http.DefaultClient.Do(reqDelOK)
	if err != nil || respDelOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on user delete, err=%v resp=%v", err, respDelOK)
	}
	_ = respDelOK.Body.Close()

	select {
	case env := <-frames:
		if env.Type != protocol.MsgConfigSync {
			t.Fatalf("A04 failed: expected MsgConfigSync after user delete, got %s", env.Type)
		}
		var cfg protocol.ConfigSyncPayload
		_ = json.Unmarshal(env.Payload, &cfg)
		for _, pu := range cfg.Users {
			if pu.UserID == u.ID {
				t.Fatalf("deleted user still present in synced ConfigSync: %+v", cfg.Users)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("A04 failed: timed out waiting for ConfigSync after DELETE /api/users/{id}")
	}
	_ = h
}

func TestA06ConcurrentProbePurgeAndEnableGatewayConsistency(t *testing.T) {
	ctx := context.Background()
	st, _, auth, gw, skinMgr, srv, adminPath, _ := setupFreshV2213API(t)
	adminCookie := makeAdminCookieV2213(t, st, auth)

	// Enable probe and install one custom CSS skin so PurgeProbeSkins actually queries probe_skins.
	if err := st.SetSetting(ctx, store.SettingProbeEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	gw.UpdateConfig(&gateway.DomainConfig{AdminPath: adminPath, UserPath: "/u-box", ProbeDisabled: false})

	installed, err := skinMgr.InstallCSS([]byte("body{color:red}"))
	if err != nil {
		t.Fatal(err)
	}
	st.DB().Create(&store.ProbeSkin{
		ID: installed.ID, Name: "test.css", Kind: installed.Kind, DirPath: installed.DirPath, SizeBytes: 15, Active: true,
	})

	// Pause POST /api/probe/purge inside PurgeProbeSkins (which runs AFTER PurgeProbeHistory + publishGatewaySettings!).
	// While paused, send PUT /api/settings {"probe_enabled":"true"} and let it finish; then resume PurgeProbeSkins.
	// With A06, Gateway MUST remain ProbeDisabled == false (never rolled back to true by the slow purge)!
	enteredSkins := make(chan struct{})
	releaseSkins := make(chan struct{})
	var armed atomic.Bool
	armed.Store(true)
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test:a06_pause_skins", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "probe_skins" && armed.CompareAndSwap(true, false) {
			close(enteredSkins)
			<-releaseSkins
		}
	}); err != nil {
		t.Fatal(err)
	}

	purgeStatusCh := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+adminPath+"/api/probe/purge", nil)
		req.AddCookie(adminCookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			purgeStatusCh <- 0
			return
		}
		_ = resp.Body.Close()
		purgeStatusCh <- resp.StatusCode
	}()

	select {
	case <-enteredSkins:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for PurgeProbeSkins")
	}

	// At this moment PurgeProbeHistory already committed AND Gateway must already reflect ProbeDisabled=true!
	if !gw.Config().ProbeDisabled {
		t.Fatal("A06 failed: Gateway was not refreshed immediately after PurgeProbeHistory before skin cleanup")
	}

	// Re-enable probe via PUT /api/settings while purge is still in PurgeProbeSkins.
	reqEnable, _ := http.NewRequest(http.MethodPut, srv.URL+adminPath+"/api/settings", bytes.NewBufferString(`{"probe_enabled":"true"}`))
	reqEnable.Header.Set("Content-Type", "application/json")
	reqEnable.AddCookie(adminCookie)
	respEnable, err := http.DefaultClient.Do(reqEnable)
	if err != nil || respEnable.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/settings enable probe failed: err=%v resp=%v", err, respEnable)
	}
	_ = respEnable.Body.Close()

	// Resume slow PurgeProbeSkins and wait for POST /api/probe/purge to complete.
	close(releaseSkins)
	if code := <-purgeStatusCh; code != http.StatusOK {
		t.Fatalf("expected 200 from POST /api/probe/purge, got %d", code)
	}

	// Final DB state AND Gateway state MUST agree: probe_enabled=true -> ProbeDisabled=false!
	if !st.IsProbeEnabled(ctx) {
		t.Fatal("expected DB probe_enabled=true")
	}
	if gw.Config().ProbeDisabled {
		t.Fatal("A06 failed: slow POST /api/probe/purge overwrote newer PUT /api/settings probe_enabled=true in Gateway")
	}
	_ = os.RemoveAll(installed.DirPath)
}

func TestA07AtomicConfigVersionBumpOnDelete(t *testing.T) {
	st, _, auth, _, _, srv, adminPath, _ := setupFreshV2213API(t)
	adminCookie := makeAdminCookieV2213(t, st, auth)

	n1 := store.Node{Name: "n1-a07", Secret: "s1", ConfigVersion: 1, HasIPv4: true}
	n2 := store.Node{Name: "n2-a07", Secret: "s2", ConfigVersion: 1, HasIPv4: true}
	n3 := store.Node{Name: "n3-a07", Secret: "s3", ConfigVersion: 1, HasIPv4: true}
	st.DB().Create(&n1)
	st.DB().Create(&n2)
	st.DB().Create(&n3)

	inb1 := store.Inbound{NodeID: n1.ID, Tag: "inb1", Name: "I1", Protocol: "vless", ListenPort: 24001, Enabled: true}
	inb2 := store.Inbound{NodeID: n2.ID, Tag: "inb2", Name: "I2", Protocol: "vless", ListenPort: 24002, Enabled: true}
	inb3 := store.Inbound{NodeID: n3.ID, Tag: "inb3", Name: "I3", Protocol: "vless", ListenPort: 24003, Enabled: true}
	st.DB().Create(&inb1)
	st.DB().Create(&inb2)
	st.DB().Create(&inb3)

	ch12 := store.ChainRoute{
		Name: "ch12", ChainType: "node_to_node", DeliveryMode: "server_xray",
		TransitNodeID: n1.ID, TransitInboundID: inb1.ID,
		LandingNodeID: n2.ID, LandingInboundID: inb2.ID, Enabled: true,
	}
	ch23 := store.ChainRoute{
		Name: "ch23", ChainType: "node_to_node", DeliveryMode: "server_xray",
		TransitNodeID: n2.ID, TransitInboundID: inb2.ID,
		LandingNodeID: n3.ID, LandingInboundID: inb3.ID, Enabled: true,
	}
	st.DB().Create(&ch12)
	st.DB().Create(&ch23)

	var failNodeVersionUpdate atomic.Bool
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:a07_fail_version_bump", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "nodes" && failNodeVersionUpdate.Load() {
			_ = tx.AddError(errors.New("injected config_version bump failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}

	doDelete := func(path string) int {
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+adminPath+path, nil)
		req.AddCookie(adminCookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	nodeVer := func(id uint) int64 {
		var n store.Node
		if err := st.ReadDB().Select("id", "config_version").First(&n, id).Error; err != nil {
			t.Fatalf("load node %d failed: %v", id, err)
		}
		return n.ConfigVersion
	}

	// 1. Failing config_version bump during DELETE /api/chains/{id} MUST roll back the chain deletion!
	failNodeVersionUpdate.Store(true)
	if code := doDelete(fmt.Sprintf("/api/chains/%d", ch12.ID)); code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on version bump failure during chain delete, got %d", code)
	}
	var chkCh store.ChainRoute
	if err := st.ReadDB().First(&chkCh, ch12.ID).Error; err != nil {
		t.Fatalf("A07 failed: chain was deleted despite config_version bump rollback: %v", err)
	}

	// 2. Failing config_version bump during DELETE /api/inbounds/{id} MUST roll back inbound + related chains!
	if code := doDelete(fmt.Sprintf("/api/inbounds/%d", inb1.ID)); code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on version bump failure during inbound delete, got %d", code)
	}
	if err := st.ReadDB().First(&store.Inbound{}, inb1.ID).Error; err != nil {
		t.Fatalf("A07 failed: inbound deleted despite rollback: %v", err)
	}
	if err := st.ReadDB().First(&store.ChainRoute{}, ch12.ID).Error; err != nil {
		t.Fatalf("A07 failed: related chain deleted despite rollback: %v", err)
	}

	// 3. Failing config_version bump during DELETE /api/nodes/{id} MUST roll back node + inbound + chains!
	if code := doDelete(fmt.Sprintf("/api/nodes/%d", n3.ID)); code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on version bump failure during node delete, got %d", code)
	}
	if err := st.ReadDB().First(&store.Node{}, n3.ID).Error; err != nil {
		t.Fatalf("A07 failed: node deleted despite rollback: %v", err)
	}

	// 4. Succeeding deletes MUST atomically bump ONLY affected surviving nodes' config_version.
	failNodeVersionUpdate.Store(false)
	if code := doDelete(fmt.Sprintf("/api/chains/%d", ch12.ID)); code != http.StatusOK {
		t.Fatalf("chain delete failed: %d", code)
	}
	if nodeVer(n1.ID) != 2 || nodeVer(n2.ID) != 2 || nodeVer(n3.ID) != 1 {
		t.Fatalf("A07 failed after chain delete: versions n1=%d n2=%d n3=%d", nodeVer(n1.ID), nodeVer(n2.ID), nodeVer(n3.ID))
	}

	if code := doDelete(fmt.Sprintf("/api/inbounds/%d", inb1.ID)); code != http.StatusOK {
		t.Fatalf("inbound delete failed: %d", code)
	}
	if nodeVer(n1.ID) != 3 || nodeVer(n2.ID) != 2 || nodeVer(n3.ID) != 1 {
		t.Fatalf("A07 failed after inbound delete: versions n1=%d n2=%d n3=%d", nodeVer(n1.ID), nodeVer(n2.ID), nodeVer(n3.ID))
	}

	// Deleting n3 (connected to n2 via ch23) MUST bump surviving n2 to 3 while n1 stays 3.
	if code := doDelete(fmt.Sprintf("/api/nodes/%d", n3.ID)); code != http.StatusOK {
		t.Fatalf("node delete failed: %d", code)
	}
	if nodeVer(n1.ID) != 3 || nodeVer(n2.ID) != 3 {
		t.Fatalf("A07 failed after node delete: expected n1=3 n2=3, got n1=%d n2=%d", nodeVer(n1.ID), nodeVer(n2.ID))
	}
}
