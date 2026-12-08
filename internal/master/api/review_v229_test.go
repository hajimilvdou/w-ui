package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestW03AdminPasswordChangeAtomicRollbackAndSessionRevocation(t *testing.T) {
	ctx := context.Background()
	st, _, auth, _, _, srv, adminA, adminPath, _ := setupV228Env(t)

	// Open second admin browser session (adminB) and verify both are authenticated.
	loginAdmin := func(password string) (*http.Client, int) {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		resp, err := c.Post(srv.URL+adminPath+"/api/auth/login", "application/json",
			strings.NewReader(fmt.Sprintf(`{"username":"admin","password":%q}`, password)))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return c, resp.StatusCode
	}
	checkAdminAuthed := func(c *http.Client) (bool, int) {
		r1, err := c.Get(srv.URL + adminPath + "/api/auth/status")
		if err != nil {
			t.Fatal(err)
		}
		var stBody struct {
			Authed bool `json:"authed"`
		}
		_ = json.NewDecoder(r1.Body).Decode(&stBody)
		_ = r1.Body.Close()
		r2, err := c.Get(srv.URL + adminPath + "/api/nodes")
		if err != nil {
			t.Fatal(err)
		}
		_ = r2.Body.Close()
		return stBody.Authed, r2.StatusCode
	}

	adminB, code := loginAdmin("Password123!")
	if code != http.StatusOK {
		t.Fatalf("adminB login failed: %d", code)
	}

	// 1. Block epoch writes in SQLite via triggers -> change-password must fail AND roll back password change!
	if err := st.DB().Exec(`
		CREATE TRIGGER block_admin_epoch_ins BEFORE INSERT ON system_settings
		WHEN NEW.key = 'security_admin_session_epoch'
		BEGIN SELECT RAISE(ABORT, 'injected epoch write failure'); END;
		CREATE TRIGGER block_admin_epoch_upd BEFORE UPDATE ON system_settings
		WHEN NEW.key = 'security_admin_session_epoch'
		BEGIN SELECT RAISE(ABORT, 'injected epoch write failure'); END;
	`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	failResp, err := adminA.Post(srv.URL+adminPath+"/api/auth/change-password", "application/json",
		strings.NewReader(`{"current_password":"Password123!","new_password":"NewPassword456!"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = failResp.Body.Close()
	if failResp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected 500 when epoch persistence fails, got %d", failResp.StatusCode)
	}

	// Verify password was NOT committed (old password still works, new password fails, epoch still 0).
	if ep := auth.AdminSessionEpoch(ctx); ep != 0 {
		t.Fatalf("expected epoch unchanged at 0 after rollback, got %d", ep)
	}
	if _, c := loginAdmin("NewPassword456!"); c != http.StatusUnauthorized {
		t.Fatalf("rolled-back new password must NOT log in, got %d", c)
	}
	if _, c := loginAdmin("Password123!"); c != http.StatusOK {
		t.Fatalf("old password must still work after rollback, got %d", c)
	}

	// Drop triggers so normal change-password can proceed.
	if err := st.DB().Exec(`DROP TRIGGER block_admin_epoch_ins; DROP TRIGGER block_admin_epoch_upd;`).Error; err != nil {
		t.Fatal(err)
	}

	// Capture a pre-change token representing an in-flight login that read epoch=0 before password change.
	staleLoginTok, err := auth.IssueToken(1, "admin", "admin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Successful password change atomically updates password + bumps epoch to 1 + refreshes adminA cookie.
	okResp, err := adminA.Post(srv.URL+adminPath+"/api/auth/change-password", "application/json",
		strings.NewReader(`{"current_password":"Password123!","new_password":"NewPassword456!"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on change-password, got %d", okResp.StatusCode)
	}
	if ep := auth.AdminSessionEpoch(ctx); ep != 1 {
		t.Fatalf("expected epoch=1 after password change, got %d", ep)
	}
	if authed, c := checkAdminAuthed(adminA); !authed || c != http.StatusOK {
		t.Fatalf("adminA must stay authenticated after self password change: authed=%v code=%d", authed, c)
	}
	if authed, c := checkAdminAuthed(adminB); authed || c != http.StatusUnauthorized {
		t.Fatalf("adminB must be revoked after password change: authed=%v code=%d", authed, c)
	}
	if _, err := auth.ParseToken(staleLoginTok, "admin"); err == nil {
		t.Fatal("stale pre-change login token (epoch=0) must be rejected after change-password (epoch=1)")
	}

	// 3. PUT /api/settings must strip security_admin_session_epoch so admins cannot downgrade epoch.
	putReq, _ := http.NewRequest(http.MethodPut, srv.URL+adminPath+"/api/settings",
		strings.NewReader(`{"security_admin_session_epoch":"0","site_title":"W-UI Test"}`))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := adminA.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/settings failed: err=%v resp=%v", err, putResp)
	}
	_ = putResp.Body.Close()
	if ep := auth.AdminSessionEpoch(ctx); ep != 1 {
		t.Fatalf("PUT /api/settings must NOT alter admin session epoch, got %d", ep)
	}
	if got := st.GetSetting(ctx, "site_title", ""); got != "W-UI Test" {
		t.Fatalf("expected normal setting updated, got %q", got)
	}
	// Verify adminB is STILL revoked (cannot be revived via PUT /api/settings).
	if authed, c := checkAdminAuthed(adminB); authed || c != http.StatusUnauthorized {
		t.Fatalf("adminB must remain revoked after PUT /api/settings attempt: authed=%v code=%d", authed, c)
	}

	// 4. Concurrent revoke-sessions must commit strictly distinct monotonic epochs.
	const workers = 6
	var wg sync.WaitGroup
	epochs := make(chan int64, workers)
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ep, berr := auth.BumpAdminSessionEpoch(ctx)
			if berr != nil {
				errs <- berr
				return
			}
			epochs <- ep
		}()
	}
	wg.Wait()
	close(epochs)
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent BumpAdminSessionEpoch failed: %v", e)
	}
	seen := make(map[int64]bool, workers)
	for ep := range epochs {
		if seen[ep] {
			t.Fatalf("duplicate epoch committed concurrently: %d", ep)
		}
		seen[ep] = true
	}
	if len(seen) != workers {
		t.Fatalf("expected %d distinct epochs, got %d (%v)", workers, len(seen), seen)
	}
	if cur := auth.AdminSessionEpoch(ctx); cur != 1+workers {
		t.Fatalf("expected final epoch %d, got %d", 1+workers, cur)
	}

	// 5. Token from a FUTURE epoch (simulated by lowering epoch below issued token) must be rejected by != check.
	tokHigh, err := auth.IssueToken(1, "admin", "admin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, store.SettingAdminSessionEpoch, "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.ParseToken(tokHigh, "admin"); err == nil {
		t.Fatal("ParseToken must reject admin token whose epoch != current epoch (including future epoch)")
	}
}

func TestO02MultiArchAgentUpgradeUsesLiveArchAndDBFallback(t *testing.T) {
	ctx := context.Background()
	st, h, _, _, _, srv, adminClient, adminPath, _ := setupV228Env(t)

	// Start dedicated Hub WebSocket server for mock remote agents.
	hubSrv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer hubSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(hubSrv.URL, "http") + "/ws/agent"

	nodeARM := store.Node{Name: "arm-live", Secret: "sec-arm-live", Arch: "amd64", HasIPv4: true}
	nodeAMD := store.Node{Name: "amd-fallback", Secret: "sec-amd-db", Arch: "x86_64", HasIPv4: true}
	st.DB().Create(&nodeARM)
	st.DB().Create(&nodeAMD)

	receivedURL := make(map[uint]string)
	var recMu sync.Mutex

	startMockAgent := func(node store.Node, sendLiveArch string) {
		tsInt := time.Now().UTC().Unix()
		sig := protocol.SignHandshake(node.ID, tsInt, node.Secret)
		hdr := http.Header{}
		hdr.Set(protocol.HeaderNodeID, fmt.Sprintf("%d", node.ID))
		hdr.Set(protocol.HeaderTimestamp, fmt.Sprintf("%d", tsInt))
		hdr.Set(protocol.HeaderSignature, sig)
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
		if err != nil {
			t.Fatalf("dial mock agent %s: %v", node.Name, err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })

		if sendLiveArch != "" {
			env, _ := protocol.NewEnvelope(protocol.MsgTelemetryPush, "", protocol.TelemetryPushPayload{
				Arch:         sendLiveArch,
				AgentVersion: "v2.2.8",
			})
			if err := wsjson.Write(ctx, conn, env); err != nil {
				t.Fatalf("write telemetry: %v", err)
			}
		}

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
					receivedURL[node.ID] = args.DownloadURL
					recMu.Unlock()
					reply, _ := protocol.NewEnvelope(protocol.MsgCmdResult, env.ID, protocol.CmdResultPayload{
						CmdID:  cmd.CmdID,
						OK:     true,
						Output: json.RawMessage(`{"status":"updating"}`),
					})
					_ = wsjson.Write(ctx, conn, reply)
				}
			}
		}()
	}

	// nodeARM reports live telemetry Arch="aarch64" (overrides stale DB "amd64").
	// nodeAMD reports NO live telemetry Arch (falls back to DB "x86_64" -> "amd64").
	startMockAgent(nodeARM, "aarch64")
	startMockAgent(nodeAMD, "")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		archs := h.LiveArchitectures()
		if h.IsNodeOnline(nodeARM.ID) && h.IsNodeOnline(nodeAMD.ID) && archs[nodeARM.ID] == "aarch64" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !h.IsNodeOnline(nodeARM.ID) || !h.IsNodeOnline(nodeAMD.ID) {
		t.Fatal("mock agents did not come online in time")
	}

	armURL := "https://github.com/hajimilvdou/w-ui/releases/download/v2.2.9/w-ui-agent-linux-arm64"
	amdURL := "https://github.com/hajimilvdou/w-ui/releases/download/v2.2.9/w-ui-agent-linux-amd64"
	body := fmt.Sprintf(`{
		"node_ids": [%d, %d],
		"agent_assets": {
			"arm64": {"url": %q, "sha256": %q},
			"amd64": {"url": %q, "sha256": %q}
		}
	}`, nodeARM.ID, nodeAMD.ID, armURL, strings.Repeat("1", 64), amdURL, strings.Repeat("2", 64))

	resp, err := adminClient.Post(srv.URL+adminPath+"/api/system/update/agents", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		OK      bool `json:"ok"`
		Results []struct {
			NodeID uint   `json:"node_id"`
			OK     bool   `json:"ok"`
			Error  string `json:"error"`
		} `json:"results"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK || !out.OK || len(out.Results) != 2 {
		t.Fatalf("unexpected upgrade response: status=%d body=%+v", resp.StatusCode, out)
	}
	for _, r := range out.Results {
		if !r.OK {
			t.Fatalf("node %d upgrade failed: %s", r.NodeID, r.Error)
		}
	}

	recMu.Lock()
	defer recMu.Unlock()
	if receivedURL[nodeARM.ID] != armURL {
		t.Fatalf("nodeARM expected arm64 URL %q (from live aarch64), got %q", armURL, receivedURL[nodeARM.ID])
	}
	if receivedURL[nodeAMD.ID] != amdURL {
		t.Fatalf("nodeAMD expected amd64 URL %q (from DB x86_64 fallback), got %q", amdURL, receivedURL[nodeAMD.ID])
	}
}
