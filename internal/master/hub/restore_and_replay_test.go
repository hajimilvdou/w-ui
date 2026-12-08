package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func dialTestAgentWS(t *testing.T, srvURL string, nodeID uint, secret string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	now := time.Now().UTC().Unix()
	headers := http.Header{}
	headers.Set(protocol.HeaderNodeID, strconv.FormatUint(uint64(nodeID), 10))
	headers.Set(protocol.HeaderTimestamp, strconv.FormatInt(now, 10))
	headers.Set(protocol.HeaderSignature, protocol.SignHandshake(nodeID, now, secret))
	wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws/agent"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
}

func TestBillingReplayStopsSessionOnTransientFailure(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "r01.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	plan := store.Plan{Name: "p1", TrafficLimitBytes: 100 << 30}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{Username: "u1", PasswordHash: "x", UUID: "11111111-1111-1111-1111-111111111111", SubToken: "tok1", PlanID: plan.ID, Enabled: true}
	if err := st.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	node := store.Node{Name: "n1", Secret: "sec-r01-secret", SecretHash: protocol.HashToken("sec-r01-secret"), TrafficMultiplier: 1}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}

	h := NewHub(st)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/agent", h.ServeAgentHTTP)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Inject a transient SQLite failure strictly on batch #1 (raw_up_bytes=1000); batch #2 (raw_up_bytes=2000) would succeed if not aborted!
	if err := st.DB().Exec(`
		CREATE TRIGGER fail_batch1_once BEFORE INSERT ON traffic_dailies
		WHEN NEW.raw_up_bytes = 1000
		BEGIN
			SELECT RAISE(ABORT, 'simulated transient write failure');
		END;
	`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	conn, _, err := dialTestAgentWS(t, srv.URL, node.ID, node.Secret)
	if err != nil {
		t.Fatalf("dial ws #1: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	// Drain initial config.sync frame.
	var initEnv protocol.Envelope
	readCtx, readCancel := context.WithTimeout(ctx, 5*time.Second)
	if err := wsjson.Read(readCtx, conn, &initEnv); err != nil {
		readCancel()
		t.Fatalf("read initial config.sync: %v", err)
	}
	readCancel()

	b1 := protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "boot-r01", Seq: 1, BatchID: "b1", StatDate: "2026-12-08",
		UserDeltas: []protocol.UserTrafficDelta{{UserID: user.ID, InboundID: 1, UpBytes: 1000, DownBytes: 500}},
	}
	b2 := protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "boot-r01", Seq: 2, BatchID: "b2", StatDate: "2026-12-08",
		UserDeltas: []protocol.UserTrafficDelta{{UserID: user.ID, InboundID: 1, UpBytes: 2000, DownBytes: 500}},
	}
	env1, _ := protocol.NewEnvelope(protocol.MsgTrafficReport, b1.BatchID, b1)
	env2, _ := protocol.NewEnvelope(protocol.MsgTrafficReport, b2.BatchID, b2)

	// Send batch #1 and batch #2 back-to-back on the same WS session.
	if err := wsjson.Write(ctx, conn, env1); err != nil {
		t.Fatalf("write b1: %v", err)
	}
	_ = wsjson.Write(ctx, conn, env2)

	// Read frames until Master sends OK=false ACK for b1 and terminates the session without committing b2.
	gotFailAck := false
	disconnected := false
	for i := 0; i < 6; i++ {
		rc, cancel := context.WithTimeout(ctx, 3*time.Second)
		var resp protocol.Envelope
		rerr := wsjson.Read(rc, conn, &resp)
		cancel()
		if rerr != nil {
			disconnected = true
			break
		}
		if resp.Type == protocol.MsgTrafficAck {
			var ack protocol.TrafficAckPayload
			_ = json.Unmarshal(resp.Payload, &ack)
			if ack.BatchID == "b1" && !ack.OK {
				gotFailAck = true
			}
			if ack.BatchID == "b2" && ack.OK {
				t.Fatalf("R01 violation: Master committed b2 after b1 failed on same session! ack=%+v", ack)
			}
		}
	}
	if !gotFailAck {
		t.Fatal("expected failed TrafficAck (OK=false) for b1")
	}
	if !disconnected {
		t.Fatal("expected Master to close WS session after b1 billing error")
	}

	// Verify watermark did NOT advance past failed b1!
	var bs store.AgentReportBootState
	if err := st.ReadDB().Where("node_id = ? AND xray_boot_id = ?", node.ID, "boot-r01").First(&bs).Error; err == nil && bs.LastSeq > 0 {
		t.Fatalf("R01 violation: watermark advanced to %d despite b1 failing", bs.LastSeq)
	}

	// Clear transient error, reconnect, and replay b1 then b2 -> BOTH must commit cleanly!
	if err := st.DB().Exec(`DROP TRIGGER fail_batch1_once`).Error; err != nil {
		t.Fatal(err)
	}
	conn2, _, err := dialTestAgentWS(t, srv.URL, node.ID, node.Secret)
	if err != nil {
		t.Fatalf("dial ws #2: %v", err)
	}
	defer func() { _ = conn2.CloseNow() }()

	// Drain initial config.sync.
	rc2, cancel2 := context.WithTimeout(ctx, 5*time.Second)
	if err := wsjson.Read(rc2, conn2, &initEnv); err != nil {
		cancel2()
		t.Fatalf("read initial config.sync #2: %v", err)
	}
	cancel2()

	for _, env := range []*protocol.Envelope{env1, env2} {
		if err := wsjson.Write(ctx, conn2, env); err != nil {
			t.Fatalf("replay write: %v", err)
		}
		var ack protocol.TrafficAckPayload
		for {
			rc, cancel := context.WithTimeout(ctx, 5*time.Second)
			var resp protocol.Envelope
			rerr := wsjson.Read(rc, conn2, &resp)
			cancel()
			if rerr != nil {
				t.Fatalf("read replay ack: %v", rerr)
			}
			if resp.Type == protocol.MsgTrafficAck {
				_ = json.Unmarshal(resp.Payload, &ack)
				break
			}
		}
		if !ack.OK {
			t.Fatalf("expected OK=true on replay for %+v", ack)
		}
	}

	var refreshed store.User
	if err := st.ReadDB().First(&refreshed, user.ID).Error; err != nil {
		t.Fatal(err)
	}
	// b1 = 1000+500 = 1500, b2 = 2000+500 = 2500 -> total 4000 (zero dropped billing!)
	if refreshed.TrafficUsedBytes != 4000 {
		t.Fatalf("expected total TrafficUsedBytes=4000 after ordered replay, got %d", refreshed.TrafficUsedBytes)
	}
}

func TestPauseAgentsForRestoreDisconnectsAndBlocksStaleSession(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	activeDBPath := filepath.Join(tmpDir, "active.db")
	st, err := store.Open(activeDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	oldSecret := "old-agent-secret-111"
	node := store.Node{Name: "edge-1", Secret: oldSecret, SecretHash: protocol.HashToken(oldSecret)}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}

	// Prepare a backup DB where node #1 has a DIFFERENT secret!
	backupPath := filepath.Join(tmpDir, "other-instance.db")
	otherSt, err := store.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	newSecret := "new-agent-secret-222"
	if err := otherSt.DB().Create(&store.Node{Name: "edge-1-restored", Secret: newSecret, SecretHash: protocol.HashToken(newSecret)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := otherSt.Close(); err != nil {
		t.Fatal(err)
	}

	h := NewHub(st)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/agent", h.ServeAgentHTTP)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Connect agent using oldSecret and drain initial config.sync so registerAgent is guaranteed finished.
	oldConn, _, err := dialTestAgentWS(t, srv.URL, node.ID, oldSecret)
	if err != nil {
		t.Fatalf("dial old agent: %v", err)
	}
	defer func() { _ = oldConn.CloseNow() }()

	var initEnv protocol.Envelope
	initCtx, initCancel := context.WithTimeout(ctx, 5*time.Second)
	if err := wsjson.Read(initCtx, oldConn, &initEnv); err != nil {
		initCancel()
		t.Fatalf("read initial config.sync before restore: %v", err)
	}
	initCancel()

	if !h.IsNodeOnline(node.ID) {
		t.Fatal("expected node online before restore")
	}

	// Execute live restore with PauseAgentsForRestore cutover hook.
	if _, err := st.RestoreFromFileWithCutover(ctx, backupPath, filepath.Join(tmpDir, "backups"), h.PauseAgentsForRestore); err != nil {
		t.Fatalf("RestoreFromFileWithCutover: %v", err)
	}

	// Old WS connection MUST be closed immediately!
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var env protocol.Envelope
	if err := wsjson.Read(readCtx, oldConn, &env); err == nil {
		t.Fatal("expected pre-restore agent WS session to be closed")
	}

	// Reconnecting with oldSecret MUST fail with 404.
	if _, resp, err := dialTestAgentWS(t, srv.URL, node.ID, oldSecret); err == nil || (resp != nil && resp.StatusCode != http.StatusNotFound) {
		t.Fatalf("expected oldSecret reconnect rejected with 404, err=%v resp=%v", err, resp)
	}

	// Connecting with newSecret from restored DB MUST succeed and receive initial config.sync.
	newConn, _, err := dialTestAgentWS(t, srv.URL, node.ID, newSecret)
	if err != nil {
		t.Fatalf("expected newSecret reconnect to succeed: %v", err)
	}
	postCtx, postCancel := context.WithTimeout(ctx, 5*time.Second)
	if err := wsjson.Read(postCtx, newConn, &env); err != nil {
		postCancel()
		t.Fatalf("expected initial config.sync on post-restore agent: %v", err)
	}
	postCancel()
	_ = newConn.CloseNow()
}
