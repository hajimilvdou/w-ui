package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func newTestSettingsHandler(deps AdminDeps) http.Handler {
	r := chi.NewRouter()
	registerAdminSettingsRoutes(r, deps)
	return r
}

func setupV2210API(t *testing.T, onRestart func(string)) (*store.Store, *hub.Hub, *AuthService, *gateway.Gateway, *httptest.Server, *http.Client, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "v2210.db"))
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
	gw.SetHandlers(gateway.Handlers{
		AdminAPI: adminAPI,
		AgentWS: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ws/agent/update-bin" {
				ServeHostedAgentBinary(w, r)
				return
			}
			h.ServeAgentHTTP(w, r)
		}),
	})
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	resp, err := client.Post(srv.URL+adminPath+"/api/auth/setup", "application/json",
		strings.NewReader(`{"username":"admin","password":"Password123!"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("admin setup failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()
	return st, h, auth, gw, srv, client, adminPath
}

func TestX01AdminPathChangeMigratesOriginalJWTWithoutMintingNewEpoch(t *testing.T) {
	ctx := context.Background()
	st, _, auth, gw, srv, _, oldPath := setupV2210API(t, nil)

	// Mint a short-lived admin JWT (~120s) at epoch 0 so we verify exact token string + remaining TTL preservation.
	origTok, err := auth.issueToken(1, "admin", "admin", 0, 120*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	newPath := "/w-rotated-x01"
	req, _ := http.NewRequest(http.MethodPut, srv.URL+oldPath+"/api/settings",
		strings.NewReader(fmt.Sprintf(`{"admin_path":%q}`, newPath)))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: AdminCookieName, Value: origTok})
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate admin_path failed: err=%v resp=%v", err, resp)
	}
	setCookies := resp.Cookies()
	_ = resp.Body.Close()

	var clearedOld, migratedNew *http.Cookie
	for _, ck := range setCookies {
		if ck.Name != AdminCookieName {
			continue
		}
		if ck.Path == oldPath || ck.Path == oldPath+"/" {
			clearedOld = ck
		}
		if ck.Path == newPath || ck.Path == newPath+"/" {
			migratedNew = ck
		}
	}
	if clearedOld == nil || clearedOld.MaxAge >= 0 {
		t.Fatalf("expected old path cookie cleared (MaxAge<0), got %+v", clearedOld)
	}
	if migratedNew == nil {
		t.Fatalf("expected migrated cookie for new path %s, got %+v", newPath, setCookies)
	}
	if migratedNew.Value != origTok {
		t.Fatalf("X01 failed: path migration minted a new JWT instead of migrating original token!")
	}
	if migratedNew.MaxAge <= 0 || migratedNew.MaxAge > 120 {
		t.Fatalf("X01 failed: migrated cookie MaxAge=%d should preserve original remaining TTL (<=120s)", migratedNew.MaxAge)
	}

	// Verify migrated original JWT works on the new path.
	reqNew, _ := http.NewRequest(http.MethodGet, srv.URL+newPath+"/api/auth/status", nil)
	reqNew.AddCookie(&http.Cookie{Name: AdminCookieName, Value: migratedNew.Value})
	resNew, err := http.DefaultClient.Do(reqNew)
	if err != nil {
		t.Fatal(err)
	}
	var stBody struct {
		Authed bool `json:"authed"`
	}
	_ = json.NewDecoder(resNew.Body).Decode(&stBody)
	_ = resNew.Body.Close()
	if !stBody.Authed {
		t.Fatal("migrated original JWT should authenticate on new admin path")
	}

	// Simulate in-flight handler whose claims passed middleware BEFORE epoch revocation (and expired claims):
	// Directly drive registerAdminSettingsRoutes with pre-verified AuthClaims AFTER bumping admin epoch ->
	// 1. Revoked JWT is migrated verbatim (NOT re-minted at new epoch) and FAILS ParseToken on newPath2!
	// 2. Expired JWT produces NO migrated cookie at all (remaining <= 0)!
	preRevokedClaims, err := auth.ParseToken(origTok, "admin")
	if err != nil {
		t.Fatalf("parse origTok before bump: %v", err)
	}
	if _, err := auth.BumpAdminSessionEpoch(ctx); err != nil {
		t.Fatal(err)
	}

	directRouter := NewAdminRouter(AdminDeps{Store: st, Auth: auth, Gateway: gw})
	_ = directRouter
	// Mount only settings handler without auth middleware to simulate an already-authorized request in flight when epoch bumped.
	mux := http.NewServeMux()
	_ = mux
	// Use a dedicated httptest.ResponseRecorder calling a chi router with registerAdminSettingsRoutes directly:
	testPath2 := "/w-rotated-x01-inflight"
	rDirect := newTestSettingsHandler(AdminDeps{Store: st, Auth: auth, Gateway: gw})
	reqInflight := httptest.NewRequest(http.MethodPut, "/api/settings",
		strings.NewReader(fmt.Sprintf(`{"admin_path":%q}`, testPath2)))
	reqInflight.Header.Set("Content-Type", "application/json")
	reqInflight.AddCookie(&http.Cookie{Name: AdminCookieName, Value: origTok})
	reqInflight = reqInflight.WithContext(context.WithValue(reqInflight.Context(), adminCtxKey{}, preRevokedClaims))
	rec := httptest.NewRecorder()
	rDirect.ServeHTTP(rec, reqInflight)
	if rec.Code != http.StatusOK {
		t.Fatalf("direct path rotation failed: %d %s", rec.Code, rec.Body.String())
	}
	var inflightMigrated *http.Cookie
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == AdminCookieName && (ck.Path == testPath2 || ck.Path == testPath2+"/") {
			inflightMigrated = ck
		}
	}
	if inflightMigrated == nil || inflightMigrated.Value != origTok {
		t.Fatalf("X01 failed: in-flight migration MUST keep original revoked JWT verbatim, got %+v", inflightMigrated)
	}
	if _, err := auth.ParseToken(inflightMigrated.Value, "admin"); err == nil {
		t.Fatal("X01 failed: migrated revoked JWT must STILL be rejected by ParseToken on new path")
	}

	// Expired claims must NOT emit any migrated cookie on the new path.
	expiredTok, err := auth.issueToken(1, "admin", "admin", 1, -10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	expiredClaims := *preRevokedClaims
	expiredClaims.ExpiresAt.Time = time.Now().UTC().Add(-5 * time.Second)
	testPath3 := "/w-rotated-x01-expired"
	reqExp := httptest.NewRequest(http.MethodPut, "/api/settings",
		strings.NewReader(fmt.Sprintf(`{"admin_path":%q}`, testPath3)))
	reqExp.Header.Set("Content-Type", "application/json")
	reqExp.AddCookie(&http.Cookie{Name: AdminCookieName, Value: expiredTok})
	reqExp = reqExp.WithContext(context.WithValue(reqExp.Context(), adminCtxKey{}, &expiredClaims))
	recExp := httptest.NewRecorder()
	rDirect.ServeHTTP(recExp, reqExp)
	for _, ck := range recExp.Result().Cookies() {
		if ck.Name == AdminCookieName && (ck.Path == testPath3 || ck.Path == testPath3+"/") && ck.MaxAge > 0 {
			t.Fatalf("X01 failed: expired claims must NOT emit migrated cookie on new path, got %+v", ck)
		}
	}
}

func TestX05CustomManifestMultiArchAndStrictArchMatching(t *testing.T) {
	ctx := context.Background()
	st, h, _, _, srv, client, adminPath := setupV2210API(t, nil)

	armSHA := strings.Repeat("1", 64)
	amdSHA := strings.Repeat("2", 64)
	armURL := "https://mirror.example.com/w-ui-agent-linux-arm64"
	amdURL := "https://mirror.example.com/w-ui-agent-linux-amd64"

	// 1. Custom manifest with BOTH amd64 and arm64 agent assets.
	manifestBody := fmt.Sprintf(`{
		"version": "v9.9.9",
		"changelog": "dual arch manifest",
		"assets": {
			"linux-amd64": {"url": "https://mirror.example.com/w-ui-master-linux-amd64", "sha256": %q},
			"agent-linux-amd64": {"url": %q, "sha256": %q},
			"agent-linux-arm64": {"url": %q, "sha256": %q}
		}
	}`, strings.Repeat("3", 64), amdURL, amdSHA, armURL, armSHA)
	manifestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(manifestBody))
	}))
	defer manifestSrv.Close()

	resp, err := client.Post(srv.URL+adminPath+"/api/system/update/check", "application/json",
		strings.NewReader(fmt.Sprintf(`{"manifest_url":%q}`, manifestSrv.URL)))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("manifest update/check failed: err=%v resp=%v", err, resp)
	}
	var chk struct {
		AgentAssets map[string]struct {
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"agent_assets"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&chk)
	_ = resp.Body.Close()
	if chk.AgentAssets["amd64"].URL != amdURL || chk.AgentAssets["amd64"].SHA256 != amdSHA ||
		chk.AgentAssets["arm64"].URL != armURL || chk.AgentAssets["arm64"].SHA256 != armSHA {
		t.Fatalf("X05 failed: manifest agent_assets incomplete: %+v", chk.AgentAssets)
	}

	// 2. Connect mock amd64 and arm64 remote agents.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"
	nARM := store.Node{Name: "arm-x05", Secret: "sec-arm-x05", Arch: "arm64", HasIPv4: true}
	nAMD := store.Node{Name: "amd-x05", Secret: "sec-amd-x05", Arch: "amd64", HasIPv4: true}
	st.DB().Create(&nARM)
	st.DB().Create(&nAMD)

	received := make(map[uint]string)
	var recMu sync.Mutex
	startMock := func(n store.Node) {
		ts := time.Now().UTC().Unix()
		hdr := http.Header{}
		hdr.Set(protocol.HeaderNodeID, fmt.Sprintf("%d", n.ID))
		hdr.Set(protocol.HeaderTimestamp, fmt.Sprintf("%d", ts))
		hdr.Set(protocol.HeaderSignature, protocol.SignHandshake(n.ID, ts, n.Secret))
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
		if err != nil {
			t.Fatalf("dial %s: %v", n.Name, err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		go func() {
			for {
				var env protocol.Envelope
				if err := wsjson.Read(ctx, conn, &env); err != nil {
					return
				}
				if env.Type == protocol.MsgCmdExec {
					var cmd protocol.CmdExecPayload
					_ = json.Unmarshal(env.Payload, &cmd)
					var args struct {
						DownloadURL string `json:"download_url"`
					}
					_ = json.Unmarshal(cmd.Payload, &args)
					recMu.Lock()
					received[n.ID] = args.DownloadURL
					recMu.Unlock()
					reply, _ := protocol.NewEnvelope(protocol.MsgCmdResult, env.ID, protocol.CmdResultPayload{
						CmdID: cmd.CmdID, OK: true, Output: json.RawMessage(`{"ok":true}`),
					})
					_ = wsjson.Write(ctx, conn, reply)
				}
			}
		}()
	}
	startMock(nARM)
	startMock(nAMD)
	deadline := time.Now().Add(3 * time.Second)
	for (!h.IsNodeOnline(nARM.ID) || !h.IsNodeOnline(nAMD.ID)) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}

	// 3. Partial manifest (ONLY arm64 in agent_assets, PLUS a default download_url pointing to arm64):
	//    amd64 node MUST fail with "未匹配到该节点架构的更新包" and NEVER receive the wrong-arch URL!
	partialReq := fmt.Sprintf(`{
		"download_url": %q,
		"sha256": %q,
		"agent_assets": {
			"arm64": {"url": %q, "sha256": %q}
		}
	}`, armURL, armSHA, armURL, armSHA)
	upResp, err := client.Post(srv.URL+adminPath+"/api/system/update/agents", "application/json", strings.NewReader(partialReq))
	if err != nil || upResp.StatusCode != http.StatusOK {
		t.Fatalf("partial agent update failed: err=%v resp=%v", err, upResp)
	}
	var upOut struct {
		Results []struct {
			NodeID uint   `json:"node_id"`
			OK     bool   `json:"ok"`
			Error  string `json:"error"`
		} `json:"results"`
	}
	_ = json.NewDecoder(upResp.Body).Decode(&upOut)
	_ = upResp.Body.Close()

	byID := make(map[uint]struct {
		ok  bool
		err string
	})
	for _, r := range upOut.Results {
		byID[r.NodeID] = struct {
			ok  bool
			err string
		}{r.OK, r.Error}
	}
	if !byID[nARM.ID].ok {
		t.Fatalf("arm64 node should succeed, got %+v", byID[nARM.ID])
	}
	if byID[nAMD.ID].ok || !strings.Contains(byID[nAMD.ID].err, "未匹配到该节点架构的更新包") {
		t.Fatalf("X05 failed: amd64 node must reject missing arch instead of falling back to download_url, got %+v", byID[nAMD.ID])
	}
	recMu.Lock()
	if received[nAMD.ID] != "" {
		t.Fatalf("X05 failed: amd64 node received wrong-arch update command: %q", received[nAMD.ID])
	}
	if received[nARM.ID] != armURL {
		t.Fatalf("arm64 node expected %q, got %q", armURL, received[nARM.ID])
	}
	recMu.Unlock()

	// 4. Direct-link fallback (NO agent_assets) still works for explicit single-URL upgrades.
	directReq := fmt.Sprintf(`{"node_ids":[%d],"download_url":%q,"sha256":%q}`, nAMD.ID, amdURL, amdSHA)
	dirResp, err := client.Post(srv.URL+adminPath+"/api/system/update/agents", "application/json", strings.NewReader(directReq))
	if err != nil || dirResp.StatusCode != http.StatusOK {
		t.Fatalf("direct-link update failed: err=%v resp=%v", err, dirResp)
	}
	_ = dirResp.Body.Close()
	recMu.Lock()
	gotAMD := received[nAMD.ID]
	recMu.Unlock()
	if gotAMD != amdURL {
		t.Fatalf("direct-link mode broken: expected %q, got %q", amdURL, gotAMD)
	}
}

func TestX10RestartPendingLocksUpdateAndRollbackUntilProcessExit(t *testing.T) {
	binDir := t.TempDir()
	srcFile := filepath.Join(binDir, "stub_master.go")
	if err := os.WriteFile(srcFile, []byte("package main\nimport \"fmt\"\nfunc main(){fmt.Println(\"w-ui-master v2.2.10\")}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	baseBin := filepath.Join(binDir, "base-master")
	cmd := exec.Command("go", "build", "-o", baseBin, srcFile)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build ELF stub failed: %v (%s)", err, string(out))
	}
	baseELF, err := os.ReadFile(baseBin)
	if err != nil {
		t.Fatal(err)
	}

	fakeExec := filepath.Join(binDir, "w-ui-master")
	v1Script := append(append([]byte(nil), baseELF...), []byte("WUI-V1")...)
	v2Script := append(append([]byte(nil), baseELF...), []byte("WUI-V2")...)
	v3Script := append(append([]byte(nil), baseELF...), []byte("WUI-V3")...)
	if err := os.WriteFile(fakeExec, v1Script, 0o755); err != nil {
		t.Fatal(err)
	}

	origResolve := resolveExecutablePathFn
	resolveExecutablePathFn = func() (string, error) { return fakeExec, nil }
	t.Cleanup(func() { resolveExecutablePathFn = origResolve })

	sumHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2":
			_, _ = w.Write(v2Script)
		case "/v3":
			_, _ = w.Write(v3Script)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer dlSrv.Close()

	// 1. With RequestHotRestart set (paused callback), first apply succeeds and locks further apply/rollback/agents with 409!
	restartCalled := make(chan string, 2)
	_, _, _, _, srv, client, adminPath := setupV2210API(t, func(p string) {
		restartCalled <- p
	})

	// Failed download first must NOT lock restartPending (retry succeeds).
	badResp, err := client.Post(srv.URL+adminPath+"/api/system/update/apply", "application/json",
		strings.NewReader(fmt.Sprintf(`{"download_url":"%s/missing","sha256":%q}`, dlSrv.URL, sumHex(v2Script))))
	if err != nil || badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on failed download, got err=%v resp=%v", err, badResp)
	}
	_ = badResp.Body.Close()

	// Successful apply swaps v1 -> v2, writes v1 to .bak, sets restartPending = true.
	okResp, err := client.Post(srv.URL+adminPath+"/api/system/update/apply", "application/json",
		strings.NewReader(fmt.Sprintf(`{"download_url":"%s/v2","sha256":%q}`, dlSrv.URL, sumHex(v2Script))))
	if err != nil || okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on first apply, got err=%v resp=%v", err, okResp)
	}
	_ = okResp.Body.Close()

	// Second apply, rollback, and agents MUST ALL return 409 Conflict ("Master 正在重启") without modifying disk!
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/system/update/apply", fmt.Sprintf(`{"download_url":"%s/v3","sha256":%q}`, dlSrv.URL, sumHex(v3Script))},
		{"/api/system/update/rollback", `{}`},
		{"/api/system/update/agents", fmt.Sprintf(`{"download_url":"%s/v3","sha256":%q}`, dlSrv.URL, sumHex(v3Script))},
	} {
		r2, err := client.Post(srv.URL+adminPath+tc.path, "application/json", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(r2.Body)
		_ = r2.Body.Close()
		if r2.StatusCode != http.StatusConflict || !strings.Contains(string(raw), "Master 正在重启") {
			t.Fatalf("X10 failed on %s: expected 409 Master 正在重启, got %d %s", tc.path, r2.StatusCode, string(raw))
		}
	}

	// Disk executable and .bak hashes MUST still match the first swap (v2 and v1 respectively).
	gotExec, _ := os.ReadFile(fakeExec)
	gotBak, _ := os.ReadFile(fakeExec + ".bak")
	if sumHex(gotExec) != sumHex(v2Script) || sumHex(gotBak) != sumHex(v1Script) {
		t.Fatalf("X10 disk files altered during restartPending lock!")
	}
	select {
	case <-restartCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected RequestHotRestart callback invoked")
	}

	// 2. When RequestHotRestart == nil (manual deployment), subsequent rollback/apply is NOT blocked.
	_, _, _, _, srvManual, clientManual, adminPathManual := setupV2210API(t, nil)
	rbResp, err := clientManual.Post(srvManual.URL+adminPathManual+"/api/system/update/rollback", "application/json", strings.NewReader(`{}`))
	if err != nil || rbResp.StatusCode != http.StatusOK {
		t.Fatalf("expected rollback to succeed on fresh/manual instance, got err=%v resp=%v", err, rbResp)
	}
	_ = rbResp.Body.Close()
	apResp2, err := clientManual.Post(srvManual.URL+adminPathManual+"/api/system/update/apply", "application/json",
		strings.NewReader(fmt.Sprintf(`{"download_url":"%s/v3","sha256":%q}`, dlSrv.URL, sumHex(v3Script))))
	if err != nil || apResp2.StatusCode != http.StatusOK {
		t.Fatalf("expected second apply allowed when RequestHotRestart==nil, got err=%v resp=%v", err, apResp2)
	}
	_ = apResp2.Body.Close()
}

func TestO01AgentUploadSinglePassSHA256AndO02SystemVersionFields(t *testing.T) {
	ctx := context.Background()
	st, h, _, _, srv, client, adminPath := setupV2210API(t, nil)

	// O01: Upload Agent binary with matching SHA-256 and mismatching SHA-256.
	payload := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("-AGENT-PAYLOAD-O01-SINGLE-PASS-DIGEST")...)
	sumBytes := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sumBytes[:])

	upload := func(shaField string) (*http.Response, []byte) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, _ := mw.CreateFormFile("file", "w-ui-agent")
		_, _ = fw.Write(payload)
		if shaField != "" {
			_ = mw.WriteField("sha256", shaField)
		}
		_ = mw.Close()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+adminPath+"/api/system/update/agents", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, raw
	}

	// Mismatch SHA rejected cleanly with 400.
	badRes, _ := upload(strings.Repeat("f", 64))
	if badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on SHA mismatch upload, got %d", badRes.StatusCode)
	}

	// Valid upload succeeds, stages binary, and stores exact single-pass SHA-256.
	okRes, _ := upload(wantSHA)
	if okRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid agent upload, got %d", okRes.StatusCode)
	}
	hostedAgentBin.mu.RLock()
	stagedSHA := hostedAgentBin.sha256
	stagedTok := hostedAgentBin.token
	hostedAgentBin.mu.RUnlock()
	if stagedSHA != wantSHA || stagedTok == "" {
		t.Fatalf("O01 failed: expected staged sha=%s, got %s (tok=%q)", wantSHA, stagedSHA, stagedTok)
	}
	// Verify hosted binary endpoint serves exact uploaded payload.
	dlRes, err := http.Get(srv.URL + "/ws/agent/update-bin?token=" + stagedTok)
	if err != nil || dlRes.StatusCode != http.StatusOK {
		t.Fatalf("hosted agent bin download failed: err=%v resp=%v", err, dlRes)
	}
	dlBytes, _ := io.ReadAll(dlRes.Body)
	_ = dlRes.Body.Close()
	if !bytes.Equal(dlBytes, payload) {
		t.Fatalf("hosted agent bin payload mismatch")
	}

	// O02: Verify GET /api/system/version returns exact sorted node fields across standalone, online, offline, and unreported nodes.
	nStandalone := store.Node{Name: "s1-local", Secret: "s1", Arch: "amd64", IsStandalone: true, HasIPv4: true}
	nOnline := store.Node{Name: "s2-live", Secret: "s2", Arch: "amd64", IsStandalone: false, HasIPv4: true}
	nUnreported := store.Node{Name: "s3-unseen", Secret: "s3", Arch: "arm64", IsStandalone: false, HasIPv4: true}
	st.DB().Create(&nStandalone)
	st.DB().Create(&nOnline)
	st.DB().Create(&nUnreported)

	// Connect nOnline via WSS and report live telemetry arch="aarch64" + agent_version="v2.2.10".
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"
	ts := time.Now().UTC().Unix()
	hdr := http.Header{}
	hdr.Set(protocol.HeaderNodeID, fmt.Sprintf("%d", nOnline.ID))
	hdr.Set(protocol.HeaderTimestamp, fmt.Sprintf("%d", ts))
	hdr.Set(protocol.HeaderSignature, protocol.SignHandshake(nOnline.ID, ts, nOnline.Secret))
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	env, _ := protocol.NewEnvelope(protocol.MsgTelemetryPush, "", protocol.TelemetryPushPayload{
		Arch: "aarch64", AgentVersion: "v2.2.10",
	})
	_ = wsjson.Write(ctx, conn, env)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h.LiveAgentVersions()[nOnline.ID].Version == "v2.2.10" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	verRes, err := client.Get(srv.URL + adminPath + "/api/system/version")
	if err != nil || verRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/system/version failed: err=%v resp=%v", err, verRes)
	}
	var verOut struct {
		Agents []struct {
			ID           uint   `json:"id"`
			Name         string `json:"name"`
			Online       bool   `json:"online"`
			IsStandalone bool   `json:"is_standalone"`
			AgentVersion string `json:"agent_version"`
			Arch         string `json:"arch"`
		} `json:"agents"`
	}
	_ = json.NewDecoder(verRes.Body).Decode(&verOut)
	_ = verRes.Body.Close()

	if len(verOut.Agents) != 3 {
		t.Fatalf("expected 3 agents sorted by ID, got %+v", verOut.Agents)
	}
	if verOut.Agents[0].ID != nStandalone.ID || !verOut.Agents[0].IsStandalone || verOut.Agents[0].Online || verOut.Agents[0].Arch != "amd64" {
		t.Fatalf("agent[0] mismatch: %+v", verOut.Agents[0])
	}
	if verOut.Agents[1].ID != nOnline.ID || !verOut.Agents[1].Online || verOut.Agents[1].AgentVersion != "v2.2.10" || verOut.Agents[1].Arch != "aarch64" {
		t.Fatalf("agent[1] mismatch: %+v", verOut.Agents[1])
	}
	if verOut.Agents[2].ID != nUnreported.ID || verOut.Agents[2].Online || verOut.Agents[2].AgentVersion != "" || verOut.Agents[2].Arch != "arm64" {
		t.Fatalf("agent[2] mismatch: %+v", verOut.Agents[2])
	}
}
