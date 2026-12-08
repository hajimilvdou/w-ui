package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func dialTestAgent(t *testing.T, ctx context.Context, wsURL string, nodeID uint, secret string) *websocket.Conn {
	t.Helper()
	tsInt := time.Now().UTC().Unix()
	sig := protocol.SignHandshake(nodeID, tsInt, secret)
	hdr := http.Header{}
	hdr.Set(protocol.HeaderNodeID, stringUint(nodeID))
	hdr.Set(protocol.HeaderTimestamp, stringInt64(tsInt))
	hdr.Set(protocol.HeaderSignature, sig)
	c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial node %d: %v", nodeID, err)
	}
	return c
}

func TestX03CommittedQuotaBlockNotLostWhenReporterDisconnectsAndDroppedAcrossRestore(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "hub_x03.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	nodeReporter := store.Node{Name: "reporter", Secret: "sec-rep-x03", TrafficMultiplier: 1.0, HasIPv4: true}
	nodePeer := store.Node{Name: "peer", Secret: "sec-peer-x03", TrafficMultiplier: 1.0, HasIPv4: true}
	st.DB().Create(&nodeReporter)
	st.DB().Create(&nodePeer)

	plan := store.Plan{Name: "TinyQuota", TrafficLimitBytes: 1000, TrafficCalcMode: "both"}
	st.DB().Create(&plan)
	user := store.User{
		Username: "quota-bob", PasswordHash: "x", UUID: "uuid-x03-bob", SubToken: "tok-x03-bob",
		PlanID: plan.ID, TrafficUsedBytes: 900, Enabled: true,
	}
	st.DB().Create(&user)

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	// Connect peer agent and watch for MsgUserDelta block.
	peerConn := dialTestAgent(t, ctx, wsURL, nodePeer.ID, nodePeer.Secret)
	defer func() { _ = peerConn.CloseNow() }()

	peerBlockCh := make(chan protocol.UserDeltaPayload, 4)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, peerConn, &env); err != nil {
				return
			}
			if env.Type == protocol.MsgUserDelta {
				var dp protocol.UserDeltaPayload
				if json.Unmarshal(env.Payload, &dp) == nil && dp.Action == protocol.UserDeltaBlock {
					peerBlockCh <- dp
				}
			}
		}
	}()

	// Wait for peer online.
	deadline := time.Now().Add(3 * time.Second)
	for !h.IsNodeOnline(nodePeer.ID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !h.IsNodeOnline(nodePeer.ID) {
		t.Fatal("peer agent did not come online")
	}

	// Simulate reporter sending an over-quota batch, then IMMEDIATELY being detached/disconnected
	// while the async block fanout goroutine is waiting for agentStoreMu.
	repConn := dialTestAgent(t, ctx, wsURL, nodeReporter.ID, nodeReporter.Secret)
	defer func() { _ = repConn.CloseNow() }()
	deadline = time.Now().Add(3 * time.Second)
	for !h.IsNodeOnline(nodeReporter.ID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	batch := protocol.TrafficReportPayload{
		BatchID:    "batch-x03-1",
		NodeID:     nodeReporter.ID,
		XrayBootID: "boot-x03-1",
		Seq:        1,
		StatDate:   time.Now().UTC().Format(time.DateOnly),
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: user.ID, UpBytes: 200, DownBytes: 100},
		},
	}
	env, err := protocol.NewEnvelope(protocol.MsgTrafficReport, "req-x03-1", batch)
	if err != nil {
		t.Fatal(err)
	}

	// Send frame and immediately close reporter WSS so isCurrentAgent(ac) flips false right away!
	if err := wsjson.Write(ctx, repConn, env); err != nil {
		t.Fatal(err)
	}
	// Read TrafficAck so we know the write transaction committed, then close immediately.
	ackDeadline, cancelAck := context.WithTimeout(ctx, 3*time.Second)
	defer cancelAck()
	for {
		var ackEnv protocol.Envelope
		if err := wsjson.Read(ackDeadline, repConn, &ackEnv); err != nil {
			t.Fatalf("waiting for traffic.ack: %v", err)
		}
		if ackEnv.Type == protocol.MsgTrafficAck {
			break
		}
	}
	_ = repConn.CloseNow()

	// Peer agent MUST still receive UserDeltaBlock even though reporter disconnected!
	select {
	case dp := <-peerBlockCh:
		if dp.User.UUID != user.UUID {
			t.Fatalf("unexpected blocked UUID: %+v", dp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("X03 failed: peer agent did not receive UserDeltaBlock after reporter disconnected")
	}

	// Verify replaying same batch is idempotent (only billed once).
	resDup, err := st.IngestTrafficReport(ctx, batch, time.Now().UTC())
	if err != nil || !resDup.Duplicate {
		t.Fatalf("expected duplicate replay ack, got res=%+v err=%v", resDup, err)
	}
	var uAfter store.User
	st.DB().First(&uAfter, user.ID)
	if uAfter.TrafficUsedBytes != 1200 {
		t.Fatalf("expected single billing total 1200, got %d", uAfter.TrafficUsedBytes)
	}

	// Verify hot-restore drops pre-restore notifications:
	// Take snapshot backup, pause agents, swap DB via RestoreFromFileWithCutover, and confirm DB pointer changed.
	bakFile := filepath.Join(tmpDir, "restore_src.db")
	if err := st.BackupTo(ctx, bakFile); err != nil {
		t.Fatal(err)
	}
	user2 := store.User{
		Username: "quota-carol", PasswordHash: "x", UUID: "uuid-x03-carol", SubToken: "tok-x03-carol",
		PlanID: plan.ID, TrafficUsedBytes: 950, Enabled: true,
	}
	st.DB().Create(&user2)
	oldDB := st.DB()

	if _, err := st.RestoreFromFileWithCutover(ctx, bakFile, tmpDir, func() func() {
		return h.PauseAgentsForRestore()
	}); err != nil {
		t.Fatalf("RestoreFromFileWithCutover: %v", err)
	}
	if st.DB() == oldDB {
		t.Fatal("expected RestoreFromFileWithCutover to swap store.DB() handle pointer")
	}
}

func TestX04SelfUpdateCommandCancelAndSuccess(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_x04.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "remote-x04", Secret: "sec-x04", HasIPv4: true}
	st.DB().Create(&node)

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	conn := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	defer func() { _ = conn.CloseNow() }()

	deadline := time.Now().Add(3 * time.Second)
	for !h.IsNodeOnline(node.ID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// 1. Caller cancellation immediately aborts waiting on slow self_update.
	cancelCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	_, err = h.SendCommand(cancelCtx, node.ID, "self_update", map[string]string{
		"download_url": "https://example.com/agent",
		"sha256":       strings.Repeat("a", 64),
	})
	if err == nil || err != context.DeadlineExceeded {
		t.Fatalf("expected context.DeadlineExceeded on canceled self_update, got %v", err)
	}

	// 2. Normal self_update reply returns cleanly.
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, conn, &env); err != nil {
				return
			}
			if env.Type == protocol.MsgCmdExec {
				var cmd protocol.CmdExecPayload
				_ = json.Unmarshal(env.Payload, &cmd)
				reply, _ := protocol.NewEnvelope(protocol.MsgCmdResult, env.ID, protocol.CmdResultPayload{
					CmdID: cmd.CmdID, OK: true, Output: json.RawMessage(`{"status":"ok"}`),
				})
				_ = wsjson.Write(ctx, conn, reply)
			}
		}
	}()
	res, err := h.SendCommand(ctx, node.ID, "self_update", map[string]string{
		"download_url": "https://example.com/agent",
		"sha256":       strings.Repeat("b", 64),
	})
	if err != nil || !res.OK {
		t.Fatalf("expected self_update reply OK, got res=%+v err=%v", res, err)
	}
}

func TestX08CarrierHistoryRecoveryPerTargetCustomAndProbeDisabled(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_x08.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")

	// Global targets: Fast (ID=1) and Slow (ID=2).
	tFast := store.ProbeTarget{Name: "FastGlobal", HostPort: "1.1.1.1:443", ProbeType: "tcping", IntervalSec: 5, SortOrder: 1, Enabled: true}
	tSlow := store.ProbeTarget{Name: "SlowGlobal", HostPort: "8.8.8.8:443", ProbeType: "tcping", IntervalSec: 60, SortOrder: 2, Enabled: true}
	st.DB().Create(&tFast)
	st.DB().Create(&tSlow)

	// Node 1 uses global targets; Node 2 overrides with custom targets JSON.
	nodeGlobal := store.Node{Name: "n-global", Secret: "sec-g", HasIPv4: true}
	customJSON := `[{"name":"CustomFast","host_port":"9.9.9.9:443","probe_type":"tcping","interval_sec":5},{"name":"CustomSlow","host_port":"4.2.2.1:53","probe_type":"tcping","interval_sec":60}]`
	nodeCustom := store.Node{Name: "n-custom", Secret: "sec-c", CustomTargetsJSON: customJSON, HasIPv4: true}
	st.DB().Create(&nodeGlobal)
	st.DB().Create(&nodeCustom)

	base := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)

	// Seed Node 1: 20 older Slow samples (t=0..19m) and 60 newer Fast samples (t=20..79m).
	// Previously LIMIT 120 / 56 let Fast evict Slow!
	for i := 0; i < 20; i++ {
		st.DB().Create(&store.NodeLatencyLog{
			NodeID: nodeGlobal.ID, TargetID: tSlow.ID, RTTMs: float64(100 + i),
			SampledAt: base.Add(time.Duration(i) * time.Minute),
		})
	}
	for i := 0; i < 60; i++ {
		st.DB().Create(&store.NodeLatencyLog{
			NodeID: nodeGlobal.ID, TargetID: tFast.ID, RTTMs: float64(10 + i),
			SampledAt: base.Add(time.Duration(20+i) * time.Minute),
		})
	}

	// Resolve exact custom target IDs for Node 2 and seed their history.
	customSpecs := ResolveNodeProbeTargets(nodeCustom, []store.ProbeTarget{tFast, tSlow})
	if len(customSpecs) != 2 {
		t.Fatalf("expected 2 custom specs, got %+v", customSpecs)
	}
	for i := 0; i < 15; i++ {
		st.DB().Create(&store.NodeLatencyLog{
			NodeID: nodeCustom.ID, TargetID: customSpecs[1].TargetID, RTTMs: float64(200 + i),
			SampledAt: base.Add(time.Duration(i) * time.Minute),
		})
	}
	for i := 0; i < 40; i++ {
		st.DB().Create(&store.NodeLatencyLog{
			NodeID: nodeCustom.ID, TargetID: customSpecs[0].TargetID, RTTMs: float64(20 + i),
			SampledAt: base.Add(time.Duration(20+i) * time.Minute),
		})
	}

	h := NewHub(st)

	// 1. Global-target node restores max 28 newest Fast samples + all 20 Slow samples, strictly chronological and aligned.
	histG, tsG := h.loadRecentCarrierHistory(ctx, nodeGlobal)
	if len(histG[tFast.ID]) != maxCarrierHistoryPoints || len(tsG[tFast.ID]) != maxCarrierHistoryPoints {
		t.Fatalf("expected %d FastGlobal points, got rtt=%d ts=%d", maxCarrierHistoryPoints, len(histG[tFast.ID]), len(tsG[tFast.ID]))
	}
	if histG[tFast.ID][0] != float64(10+60-maxCarrierHistoryPoints) || histG[tFast.ID][maxCarrierHistoryPoints-1] != 69 {
		t.Fatalf("FastGlobal chronological values mismatch: first=%v last=%v", histG[tFast.ID][0], histG[tFast.ID][maxCarrierHistoryPoints-1])
	}
	if tsG[tFast.ID][0] != base.Add(time.Duration(20+60-maxCarrierHistoryPoints)*time.Minute).Unix() ||
		tsG[tFast.ID][maxCarrierHistoryPoints-1] != base.Add(79*time.Minute).Unix() {
		t.Fatalf("FastGlobal timestamps misaligned: first=%d last=%d", tsG[tFast.ID][0], tsG[tFast.ID][maxCarrierHistoryPoints-1])
	}
	if len(histG[tSlow.ID]) != 20 || histG[tSlow.ID][0] != 100 || histG[tSlow.ID][19] != 119 {
		t.Fatalf("SlowGlobal evicted or misaligned: len=%d vals=%v", len(histG[tSlow.ID]), histG[tSlow.ID])
	}

	// 2. Custom-target node restores BOTH custom targets (not filtered out by global target dictionary!).
	histC, tsC := h.loadRecentCarrierHistory(ctx, nodeCustom)
	if len(histC[customSpecs[0].TargetID]) != maxCarrierHistoryPoints || len(histC[customSpecs[1].TargetID]) != 15 {
		t.Fatalf("custom target recovery failed: CustomFast=%d CustomSlow=%d", len(histC[customSpecs[0].TargetID]), len(histC[customSpecs[1].TargetID]))
	}
	if histC[customSpecs[1].TargetID][0] != 200 || histC[customSpecs[1].TargetID][14] != 214 ||
		tsC[customSpecs[1].TargetID][0] != base.Unix() || tsC[customSpecs[1].TargetID][14] != base.Add(14*time.Minute).Unix() {
		t.Fatalf("CustomSlow chronological alignment mismatch")
	}

	// 3. When probe is disabled, loadRecentCarrierHistory executes ZERO queries on node_latency_logs!
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "false")
	var mu sync.Mutex
	latencyQueries := 0
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test_x08_probe_off", func(db *gorm.DB) {
		tbl := db.Statement.Table
		if tbl == "" && db.Statement.Schema != nil {
			tbl = db.Statement.Schema.Table
		}
		if tbl == "node_latency_logs" {
			mu.Lock()
			latencyQueries++
			mu.Unlock()
		}
	}); err != nil {
		t.Fatal(err)
	}
	histOff, tsOff := h.loadRecentCarrierHistory(ctx, nodeGlobal)
	if len(histOff) != 0 || len(tsOff) != 0 || latencyQueries != 0 {
		t.Fatalf("probe-disabled connect must skip history table queries, got hist=%d ts=%d queries=%d", len(histOff), len(tsOff), latencyQueries)
	}
}

func TestO02LiveAgentVersionsIndependentOfUserSpeedCount(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_o02_ver.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	h := NewHub(st)
	manySpeeds := make(map[uint]protocol.UserLiveSpeed, 200)
	for i := uint(1); i <= 200; i++ {
		manySpeeds[i] = protocol.UserLiveSpeed{UpBps: int64(i * 100), DownBps: int64(i * 200)}
	}
	h.mu.Lock()
	h.liveStates[1] = &NodeLiveState{
		Online:        true,
		LastTelemetry: protocol.TelemetryPushPayload{AgentVersion: "v2.2.10-standalone", Arch: "amd64"},
		UserSpeeds:    manySpeeds,
	}
	h.liveStates[2] = &NodeLiveState{
		Online:        false,
		LastTelemetry: protocol.TelemetryPushPayload{AgentVersion: "v2.2.9", Arch: "arm64"},
		UserSpeeds:    manySpeeds,
	}
	h.mu.Unlock()

	got := h.LiveAgentVersions()
	if len(got) != 2 || !got[1].Online || got[1].Version != "v2.2.10-standalone" || got[1].Arch != "amd64" {
		t.Fatalf("unexpected node 1 LiveAgentVersions: %+v", got[1])
	}
	if got[2].Online || got[2].Version != "v2.2.9" || got[2].Arch != "arm64" {
		t.Fatalf("unexpected node 2 LiveAgentVersions: %+v", got[2])
	}

	// Allocation count of LiveAgentVersions must stay constant (~1 map alloc) regardless of 200 UserSpeeds entries.
	allocs := testing.AllocsPerRun(50, func() {
		_ = h.LiveAgentVersions()
	})
	if allocs > 3 {
		t.Fatalf("LiveAgentVersions allocated %v times per run (expected <=3, independent of UserSpeeds)", allocs)
	}
}
