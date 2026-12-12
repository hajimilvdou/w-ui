package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func waitNodeOnline(t *testing.T, h *Hub, nodeID uint) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !h.IsNodeOnline(nodeID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !h.IsNodeOnline(nodeID) {
		t.Fatalf("node %d did not come online in time", nodeID)
	}
}

func TestY02QuotaBlockRevalidatedUnderLockAndDroppedAcrossRestoreAndSerialized(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "hub_y02.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node1 := store.Node{Name: "reporter-y02", Secret: "sec-rep-y02", TrafficMultiplier: 1.0, HasIPv4: true}
	node2 := store.Node{Name: "peer-y02", Secret: "sec-peer-y02", TrafficMultiplier: 1.0, HasIPv4: true}
	st.DB().Create(&node1)
	st.DB().Create(&node2)
	plan := store.Plan{Name: "TinyY02", TrafficLimitBytes: 1000, TrafficCalcMode: "both"}
	st.DB().Create(&plan)
	user := store.User{
		Username: "bob-y02", PasswordHash: "x", UUID: "uuid-y02-bob", SubToken: "tok-y02-bob",
		PlanID: plan.ID, TrafficUsedBytes: 900, Enabled: true,
	}
	st.DB().Create(&user)

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	peerConn := dialTestAgent(t, ctx, wsURL, node2.ID, node2.Secret)
	defer func() { _ = peerConn.CloseNow() }()
	waitNodeOnline(t, h, node2.ID)

	// Drain initial MsgConfigSync on peer.
	peerFrames := make(chan protocol.Envelope, 32)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, peerConn, &env); err != nil {
				return
			}
			peerFrames <- env
		}
	}()
	select {
	case env := <-peerFrames:
		if env.Type != protocol.MsgConfigSync {
			t.Fatalf("expected initial config.sync on peer, got %s", env.Type)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial config.sync on peer")
	}

	// ---- Sub-case A: Sync barrier pauses stale quota block while user's traffic is reset ----
	h.mu.RLock()
	peerAC := h.agents[node2.ID]
	h.mu.RUnlock()
	if peerAC == nil {
		t.Fatal("missing peer agentConn")
	}

	// Hold peerAC.writeGate to deterministically pause pushCurrentQuotaBlocks before sending to peer!
	peerAC.writeGate <- struct{}{}

	// Ingest over-quota report directly so user crosses quota (900 + 200 = 1100 >= 1000).
	resOver, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID:     node1.ID,
		XrayBootID: "boot-y02-a",
		Seq:        1,
		BatchID:    "batch-y02-a",
		StatDate:   time.Now().UTC().Format(time.DateOnly),
		UserDeltas: []protocol.UserTrafficDelta{{UserID: user.ID, UpBytes: 100, DownBytes: 100}},
	}, time.Now().UTC())
	if err != nil || len(resOver.NewlyBlockedUsers) != 1 {
		<-peerAC.writeGate
		t.Fatalf("expected 1 newly blocked user, got res=%+v err=%v", resOver, err)
	}

	// Launch pushCurrentQuotaBlocks; it will grab agentStoreMu.RLock() and block on peerAC.writeGate.
	blockDone := make(chan struct{})
	ledgerDB := st.DB()
	go func() {
		defer close(blockDone)
		h.pushCurrentQuotaBlocks(ledgerDB, resOver.NewlyBlockedUsers)
	}()
	// Give the goroutine a moment to queue on peerAC.writeGate.
	time.Sleep(40 * time.Millisecond)

	// Reset user's traffic while the stale block notification is paused!
	if err := st.DB().Model(&store.User{}).Where("id = ?", user.ID).Update("traffic_used_bytes", 0).Error; err != nil {
		<-peerAC.writeGate
		t.Fatal(err)
	}

	// Release barrier: pushCurrentQuotaBlocks MUST re-check IsBlockedAt -> false -> SKIP sending block!
	<-peerAC.writeGate
	select {
	case <-blockDone:
	case <-time.After(3 * time.Second):
		t.Fatal("pushCurrentQuotaBlocks did not finish after barrier release")
	}

	// Push a marker ConfigSync afterward so we deterministically know any earlier frame would have arrived first.
	if err := h.PushConfigSync(ctx, node2.ID); err != nil {
		t.Fatalf("PushConfigSync marker failed: %v", err)
	}
	select {
	case env := <-peerFrames:
		if env.Type == protocol.MsgUserDelta {
			t.Fatalf("Y02 failed: stale UserDeltaBlock was sent to peer even after quota reset!")
		}
		if env.Type != protocol.MsgConfigSync {
			t.Fatalf("expected marker MsgConfigSync, got %s", env.Type)
		}
		var cfg protocol.ConfigSyncPayload
		_ = json.Unmarshal(env.Payload, &cfg)
		if slices.Contains(cfg.BlockedUsers, user.UUID) {
			t.Fatalf("marker ConfigSync should not list reset user as blocked: %+v", cfg.BlockedUsers)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for marker MsgConfigSync")
	}

	// ---- Sub-case B: Interleaved PushConfigSync & MsgTrafficReport serialize via ac.writeGate ----
	// Put user back near quota, hold peerAC.writeGate, launch PushConfigSync AND an over-quota MsgTrafficReport
	// concurrently on peerAC, mutate user state before unlocking, and verify final frame reflects latest DB state!
	st.DB().Model(&store.User{}).Where("id = ?", user.ID).Update("traffic_used_bytes", 950)
	peerAC.writeGate <- struct{}{}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = h.PushConfigSync(ctx, node2.ID)
	}()
	go func() {
		defer wg.Done()
		trEnv, _ := protocol.NewEnvelope(protocol.MsgTrafficReport, "req-y02-b", protocol.TrafficReportPayload{
			NodeID:     node2.ID,
			XrayBootID: "boot-y02-b",
			Seq:        1,
			BatchID:    "batch-y02-b",
			StatDate:   time.Now().UTC().Format(time.DateOnly),
			UserDeltas: []protocol.UserTrafficDelta{{UserID: user.ID, UpBytes: 100, DownBytes: 0}},
		})
		_ = h.handleCurrentAgentFrame(ctx, peerAC, trEnv)
	}()
	time.Sleep(40 * time.Millisecond)
	<-peerAC.writeGate
	wg.Wait()

	// Collect both ConfigSync and TrafficAck (plus async UserDeltaBlock) on peer; verify last authoritative view blocks user.
	gotSync := false
	gotAck := false
	gotBlock := false
	deadline := time.After(3 * time.Second)
	for !(gotSync && gotAck && gotBlock) {
		select {
		case env := <-peerFrames:
			switch env.Type {
			case protocol.MsgConfigSync:
				gotSync = true
			case protocol.MsgTrafficAck:
				var ack protocol.TrafficAckPayload
				_ = json.Unmarshal(env.Payload, &ack)
				if ack.BatchID == "batch-y02-b" && ack.OK && slices.Contains(ack.BlockedClients, user.UUID) {
					gotAck = true
				}
			case protocol.MsgUserDelta:
				var dp protocol.UserDeltaPayload
				_ = json.Unmarshal(env.Payload, &dp)
				if dp.Action == protocol.UserDeltaBlock && dp.User.UUID == user.UUID {
					gotBlock = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for interleaved frames: sync=%v ack=%v block=%v", gotSync, gotAck, gotBlock)
		}
	}

	// ---- Sub-case C: Enqueued notification BEFORE hot-restore executed AFTER cutover MUST be dropped ----
	// Backup clean DB where user is blocked (TrafficUsedBytes=1050), so if old-DB check were missing,
	// pushCurrentQuotaBlocks WOULD send a block frame to the newly reconnected peer!
	bakPath := filepath.Join(tmpDir, "restore_y02.db")
	if err := st.BackupTo(ctx, bakPath); err != nil {
		t.Fatal(err)
	}
	oldDB := st.DB()

	var queuedDone chan struct{}
	_, err = st.RestoreFromFileWithCutover(ctx, bakPath, tmpDir, func() func() {
		unlock := h.PauseAgentsForRestore()
		// Enqueue old-DB notification RIGHT NOW while agentStoreMu.Lock() is held (pre-cutover queue),
		// so it will wake up and execute AFTER cutover completes and unlock() runs!
		queuedDone = make(chan struct{})
		go func() {
			defer close(queuedDone)
			h.pushCurrentQuotaBlocks(oldDB, []store.User{user})
		}()
		time.Sleep(40 * time.Millisecond)
		return unlock
	})
	if err != nil {
		t.Fatalf("RestoreFromFileWithCutover failed: %v", err)
	}
	select {
	case <-queuedDone:
	case <-time.After(3 * time.Second):
		t.Fatal("queued pre-restore pushCurrentQuotaBlocks did not terminate")
	}

	// Reconnect peer on restored DB, re-run oldDB notification directly -> MUST STILL drop because h.store.DB() != oldDB!
	peerConn2 := dialTestAgent(t, ctx, wsURL, node2.ID, node2.Secret)
	defer func() { _ = peerConn2.CloseNow() }()
	waitNodeOnline(t, h, node2.ID)
	peer2Frames := make(chan protocol.Envelope, 16)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, peerConn2, &env); err != nil {
				return
			}
			peer2Frames <- env
		}
	}()
	// Drain initial config sync.
	<-peer2Frames

	h.pushCurrentQuotaBlocks(oldDB, []store.User{user})
	if err := h.PushConfigSync(ctx, node2.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case env := <-peer2Frames:
		if env.Type == protocol.MsgUserDelta {
			t.Fatal("Y02 failed: old-DB quota block notification leaked across hot-restore cutover!")
		}
		if env.Type != protocol.MsgConfigSync {
			t.Fatalf("expected marker MsgConfigSync, got %s", env.Type)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-restore marker sync")
	}

	// ---- Sub-case D: X03 preserved even when reporter disconnects before ack write finishes ----
	st.DB().Model(&store.User{}).Where("id = ?", user.ID).Update("traffic_used_bytes", 950)
	repConn := dialTestAgent(t, ctx, wsURL, node1.ID, node1.Secret)
	waitNodeOnline(t, h, node1.ID)
	h.mu.RLock()
	repAC := h.agents[node1.ID]
	h.mu.RUnlock()
	// Simulate the real in-flight state inside handleAgentWS: the underlying WS is closed right before
	// writing MsgTrafficAck, while the session is still executing handleAgentFrame (done not closed yet).
	_ = repConn.CloseNow()
	_ = repAC.conn.CloseNow()
	inFlightRepAC := &agentConn{
		nodeID:    repAC.nodeID,
		conn:      repAC.conn,
		done:      make(chan struct{}),
		writeGate: make(chan struct{}, 1),
	}
	h.mu.Lock()
	h.agents[node1.ID] = inFlightRepAC
	h.mu.Unlock()

	// Drive handleAgentFrame directly on the closed WS so IngestTrafficReport commits
	// while ac.sendBuilt fails on wsjson.Write (ackErr != nil). Peer MUST STILL receive UserDeltaBlock!
	overEnv, _ := protocol.NewEnvelope(protocol.MsgTrafficReport, "req-y02-d", protocol.TrafficReportPayload{
		NodeID:     node1.ID,
		XrayBootID: "boot-y02-d",
		Seq:        1,
		BatchID:    "batch-y02-d",
		StatDate:   time.Now().UTC().Format(time.DateOnly),
		UserDeltas: []protocol.UserTrafficDelta{{UserID: user.ID, UpBytes: 100, DownBytes: 0}},
	})
	ackWriteErr := h.handleAgentFrame(ctx, inFlightRepAC, overEnv)
	if ackWriteErr == nil {
		t.Fatal("expected ack write error on closed reporter WS")
	}
	select {
	case env := <-peer2Frames:
		if env.Type != protocol.MsgUserDelta {
			t.Fatalf("expected UserDeltaBlock on peer when reporter disconnected mid-ack, got %s", env.Type)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("X03/Y02 failed: peer did not receive UserDeltaBlock after committed ingest with ack write failure")
	}
}

func TestY08DuplicateNamedProbeTargetsIsolatedAndRenameRetainsHistory(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_y08.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")

	// 1. Custom node with TWO targets having the EXACT SAME NAME ("同名线路") and distinct HostPorts.
	customJSON := `[
		{"name":"同名线路","host_port":"198.51.100.1:443","probe_type":"tcping","interval_sec":30},
		{"name":"同名线路","host_port":"198.51.100.2:443","probe_type":"tcping","interval_sec":30}
	]`
	nodeCustom := store.Node{
		Name: "dup-name-node", PublicVisible: true, HasIPv4: true,
		CustomTargetsJSON: customJSON,
	}
	st.DB().Create(&nodeCustom)
	specs := ResolveNodeProbeTargets(nodeCustom, nil)
	if len(specs) != 2 || specs[0].TargetID == specs[1].TargetID || specs[0].Name != specs[1].Name {
		t.Fatalf("expected 2 duplicate-named targets with distinct IDs, got %+v", specs)
	}

	h := NewHub(st)
	// Record 3 telemetry ticks with sharply different RTTs (15ms vs 220ms).
	for i := 0; i < 3; i++ {
		h.recordTelemetry(ctx, nil, protocol.TelemetryPushPayload{
			NodeID: nodeCustom.ID,
			Carriers: []protocol.CarrierSample{
				{TargetID: specs[0].TargetID, Name: "同名线路", RTTMs: float64(15 + i)},
				{TargetID: specs[1].TargetID, Name: "同名线路", RTTMs: float64(220 + i)},
			},
		})
	}

	snap := h.BuildPublicProbeSnapshot(ctx)
	if len(snap.Nodes) != 1 || len(snap.Nodes[0].Carriers) != 2 {
		t.Fatalf("expected 1 node with 2 carriers, got %+v", snap.Nodes)
	}
	c0, c1 := snap.Nodes[0].Carriers[0], snap.Nodes[0].Carriers[1]
	if c0.TargetID != specs[0].TargetID || c1.TargetID != specs[1].TargetID {
		t.Fatalf("Y08 failed: TargetID mismatch c0=%+v c1=%+v", c0, c1)
	}
	if c0.LatestMs == nil || *c0.LatestMs != 17 || len(c0.HistoryMs) != 3 {
		t.Fatalf("Y08 failed: carrier 0 history mixed/corrupted: %+v", c0)
	}
	if c1.LatestMs == nil || *c1.LatestMs != 222 || len(c1.HistoryMs) != 3 {
		t.Fatalf("Y08 failed: carrier 1 history mixed/corrupted: %+v", c1)
	}

	// 2. Simulate Master restart -> fresh Hub recovers BOTH duplicate-named histories separately!
	hRestarted := NewHub(st)
	histRec, tsRec := hRestarted.loadRecentCarrierHistory(ctx, nodeCustom)
	if len(histRec[specs[0].TargetID]) != 3 || histRec[specs[0].TargetID][2] != 17 || len(tsRec[specs[0].TargetID]) != 3 {
		t.Fatalf("Y08 restart recovery failed for target 0: hist=%v ts=%v", histRec[specs[0].TargetID], tsRec[specs[0].TargetID])
	}
	if len(histRec[specs[1].TargetID]) != 3 || histRec[specs[1].TargetID][2] != 222 || len(tsRec[specs[1].TargetID]) != 3 {
		t.Fatalf("Y08 restart recovery failed for target 1: hist=%v ts=%v", histRec[specs[1].TargetID], tsRec[specs[1].TargetID])
	}

	// 3. Global target renamed -> MUST retain history under the same TargetID even after PruneStaleCarriers!
	st.DB().Where("1 = 1").Delete(&store.ProbeTarget{})
	gTarget := store.ProbeTarget{Name: "电信-旧名称", HostPort: "198.51.100.9:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true}
	st.DB().Create(&gTarget)
	nodeGlobal := store.Node{Name: "global-rename-node", PublicVisible: true, HasIPv4: true}
	st.DB().Create(&nodeGlobal)

	h.recordTelemetry(ctx, nil, protocol.TelemetryPushPayload{
		NodeID: nodeGlobal.ID,
		Carriers: []protocol.CarrierSample{
			{TargetID: gTarget.ID, Name: "电信-旧名称", RTTMs: 42.5},
		},
	})
	// Rename global target in DB and prune stale carriers.
	st.DB().Model(&store.ProbeTarget{}).Where("id = ?", gTarget.ID).Update("name", "电信-新名称")
	h.PruneStaleCarriers(ctx)

	snap2 := h.BuildPublicProbeSnapshot(ctx)
	var found *protocol.ProbeCarrierPublic
	for _, n := range snap2.Nodes {
		if n.ID == nodeGlobal.ID && len(n.Carriers) == 1 {
			c := n.Carriers[0]
			found = &c
		}
	}
	if found == nil || found.Name != "电信-新名称" || found.TargetID != gTarget.ID || found.LatestMs == nil || *found.LatestMs != 42.5 {
		t.Fatalf("Y08 failed: renamed global target lost history: %+v", found)
	}
}

func TestY09SendCommandStopsImmediatelyOnAgentRetire(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_y09.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "agent-y09", Secret: "sec-y09", HasIPv4: true}
	st.DB().Create(&node)

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	// Case 1: Agent receives slow self_update (120s timeout) and disconnects -> returns immediately!
	c1 := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	waitNodeOnline(t, h, node.ID)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, c1, &env); err != nil {
				return
			}
			if env.Type == protocol.MsgCmdExec {
				// Simulate Agent crashing/disconnecting mid-update without sending MsgCmdResult.
				time.Sleep(30 * time.Millisecond)
				_ = c1.CloseNow()
				return
			}
		}
	}()
	start := time.Now()
	_, err = h.SendCommand(ctx, node.ID, "self_update", map[string]string{"download_url": "https://example.com/a", "sha256": strings.Repeat("a", 64)})
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "Agent 连接已结束") {
		t.Fatalf("Y09 failed: expected retire error, got %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Y09 failed: SendCommand waited %v instead of exiting immediately on disconnect", elapsed)
	}

	// Case 2: Session replacement (new agent dials same nodeID) immediately unblocks in-flight command on old session!
	cOld := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	defer func() { _ = cOld.CloseNow() }()
	waitNodeOnline(t, h, node.ID)
	cmdSeen := make(chan struct{})
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, cOld, &env); err != nil {
				return
			}
			if env.Type == protocol.MsgCmdExec {
				close(cmdSeen)
				return
			}
		}
	}()
	replaceErrCh := make(chan error, 1)
	go func() {
		_, cerr := h.SendCommand(ctx, node.ID, "detect_network", nil)
		replaceErrCh <- cerr
	}()
	<-cmdSeen
	cNew := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	defer func() { _ = cNew.CloseNow() }()
	select {
	case cerr := <-replaceErrCh:
		if cerr == nil || !strings.Contains(cerr.Error(), "Agent 连接已结束") {
			t.Fatalf("Y09 session replacement: expected retire error, got %v", cerr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Y09 failed: session replacement did not unblock SendCommand")
	}

	// Case 3: Normal reply on cNew succeeds.
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, cNew, &env); err != nil {
				return
			}
			if env.Type == protocol.MsgCmdExec {
				var cmd protocol.CmdExecPayload
				_ = json.Unmarshal(env.Payload, &cmd)
				if cmd.Action == "detect_network" {
					reply, _ := protocol.NewEnvelope(protocol.MsgCmdResult, env.ID, protocol.CmdResultPayload{
						CmdID: cmd.CmdID, OK: true, Output: json.RawMessage(`{"ok":true}`),
					})
					_ = wsjson.Write(ctx, cNew, reply)
				}
			}
		}
	}()
	res, err := h.SendCommand(ctx, node.ID, "detect_network", nil)
	if err != nil || !res.OK {
		t.Fatalf("Y09 normal reply failed: res=%+v err=%v", res, err)
	}

	// Case 4: Context cancellation unblocks SendCommand.
	cancelCtx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	_, err = h.SendCommand(cancelCtx, node.ID, "self_update", map[string]string{"download_url": "https://example.com/b", "sha256": strings.Repeat("b", 64)})
	if err != context.DeadlineExceeded {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}

	// Case 5: PauseAgentsForRestore immediately unblocks in-flight SendCommand.
	restoreErrCh := make(chan error, 1)
	go func() {
		_, cerr := h.SendCommand(ctx, node.ID, "self_update", map[string]string{"download_url": "https://example.com/c", "sha256": strings.Repeat("c", 64)})
		restoreErrCh <- cerr
	}()
	time.Sleep(40 * time.Millisecond)
	unlock := h.PauseAgentsForRestore()
	unlock()
	select {
	case cerr := <-restoreErrCh:
		if cerr == nil || !strings.Contains(cerr.Error(), "Agent 连接已结束") {
			t.Fatalf("Y09 PauseAgentsForRestore: expected retire error, got %v", cerr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Y09 failed: PauseAgentsForRestore did not unblock SendCommand")
	}
}

func TestYO1AlertSnapshotParityAndConstantAllocs(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_yo1.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	h := NewHub(st)
	offAt := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)

	h.mu.Lock()
	h.liveStates[1] = &NodeLiveState{
		Online: true,
		LastTelemetry: protocol.TelemetryPushPayload{
			CPUPercent: 82.5, Load1: 4.2, MemUsed: 6000, MemTotal: 8000, DiskUsed: 40000, DiskTotal: 50000,
		},
		CarrierHistory:   make(map[uint][]float64),
		CarrierHistoryTS: make(map[uint][]int64),
		UserSpeeds:       make(map[uint]protocol.UserLiveSpeed),
	}
	h.liveStates[2] = &NodeLiveState{
		Online:       false,
		OfflineSince: &offAt,
	}
	h.mu.Unlock()

	// 1. Parity with LiveSnapshot.
	live, _ := h.LiveSnapshot()
	alertSnap := h.AlertSnapshot()
	if len(alertSnap) != len(live) {
		t.Fatalf("node count mismatch: alert=%d live=%d", len(alertSnap), len(live))
	}
	a1 := alertSnap[1]
	if !a1.Online || !a1.OfflineSince.IsZero() || a1.CPUPercent != 82.5 || a1.Load1 != 4.2 ||
		a1.MemUsed != 6000 || a1.MemTotal != 8000 || a1.DiskUsed != 40000 || a1.DiskTotal != 50000 {
		t.Fatalf("AlertSnapshot node 1 mismatch: %+v", a1)
	}
	a2 := alertSnap[2]
	if a2.Online || !a2.OfflineSince.Equal(offAt) {
		t.Fatalf("AlertSnapshot node 2 offline mismatch: %+v", a2)
	}

	// 2. Allocations MUST remain constant even when CarrierHistory & UserSpeeds grow dramatically!
	allocsSmall := testing.AllocsPerRun(50, func() {
		_ = h.AlertSnapshot()
	})
	h.mu.Lock()
	for tid := uint(1); tid <= 50; tid++ {
		h.liveStates[1].CarrierHistory[tid] = make([]float64, 28)
		h.liveStates[1].CarrierHistoryTS[tid] = make([]int64, 28)
	}
	for uid := uint(1); uid <= 200; uid++ {
		h.liveStates[1].UserSpeeds[uid] = protocol.UserLiveSpeed{UserID: uid, UpBps: 1000, DownBps: 2000}
	}
	h.liveStates[1].SpeedHistory = make([]LiveSpeedPoint, 60)
	h.mu.Unlock()

	allocsLarge := testing.AllocsPerRun(50, func() {
		_ = h.AlertSnapshot()
	})
	if allocsLarge != allocsSmall {
		t.Fatalf("Y-O1 failed: AlertSnapshot allocations grew with history/user maps (small=%.1f large=%.1f)", allocsSmall, allocsLarge)
	}
}

func TestYO2GetNodeHistoryFiltersActiveTargetsAndUsesIndex(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_yo2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")
	_ = st.SetSetting(ctx, store.SettingProbeShowCarriers, "true")

	st.DB().Where("1 = 1").Delete(&store.ProbeTarget{})
	tA := store.ProbeTarget{Name: "ActiveA", HostPort: "198.51.100.1:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true, SortOrder: 1}
	tB := store.ProbeTarget{Name: "ActiveB", HostPort: "198.51.100.2:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true, SortOrder: 2}
	tC := store.ProbeTarget{Name: "DisabledC", HostPort: "198.51.100.3:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true, SortOrder: 3}
	st.DB().Create(&tA)
	st.DB().Create(&tB)
	st.DB().Create(&tC)
	st.DB().Model(&store.ProbeTarget{}).Where("id = ?", tC.ID).Update("enabled", false)

	node := store.Node{Name: "hist-yo2", PublicVisible: true, HasIPv4: true}
	st.DB().Create(&node)

	now := time.Now().UTC().Truncate(time.Minute)
	var logs []store.NodeLatencyLog
	for i := 0; i < 10; i++ {
		ts := now.Add(-time.Duration(20-i) * time.Minute)
		rttA := 20.0 + float64(i)
		if i == 9 {
			rttA = -1 // 10% loss on A
		}
		logs = append(logs,
			store.NodeLatencyLog{NodeID: node.ID, TargetID: tA.ID, RTTMs: rttA, SampledAt: ts},
			store.NodeLatencyLog{NodeID: node.ID, TargetID: tB.ID, RTTMs: 80.0 + float64(i*2), SampledAt: ts},
			store.NodeLatencyLog{NodeID: node.ID, TargetID: tC.ID, RTTMs: 500.0, SampledAt: ts},
			store.NodeLatencyLog{NodeID: node.ID, TargetID: 99999, RTTMs: 999.0, SampledAt: ts}, // legacy deleted target
		)
	}
	if err := st.DB().Create(&logs).Error; err != nil {
		t.Fatal(err)
	}

	h := NewHub(st)
	resp, err := h.BuildProbeHistory(ctx, node.ID, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Carriers) != 2 {
		t.Fatalf("expected exactly 2 active carrier series (A & B), got %d: %+v", len(resp.Carriers), resp.Carriers)
	}
	if resp.Carriers[0].Name != "ActiveA" || resp.Carriers[1].Name != "ActiveB" {
		t.Fatalf("unexpected carrier names: %+v", resp.Carriers)
	}
	if resp.Carriers[0].LossPctOverall != 10.0 || resp.Carriers[0].P95Ms <= 0 || resp.Carriers[0].JitterMs <= 0 {
		t.Fatalf("unexpected ActiveA stats: %+v", resp.Carriers[0])
	}
	if resp.Carriers[1].LossPctOverall != 0 || resp.Carriers[1].P95Ms < 90 {
		t.Fatalf("unexpected ActiveB stats: %+v", resp.Carriers[1])
	}

	// Verify SQLite EXPLAIN QUERY PLAN uses the composite covering index idx_latency_node_target_time_cov!
	type planRow struct {
		Detail string `gorm:"column:detail"`
	}
	var plan []planRow
	cutoff := now.Add(-1 * time.Hour)
	if err := st.ReadDB().Raw(`EXPLAIN QUERY PLAN
		SELECT target_id,
			(CAST(strftime('%s', substr(sampled_at, 1, 19)) AS INTEGER) / ?) * ? AS bucket_ts,
			COUNT(*) AS total_cnt,
			SUM(CASE WHEN rtt_ms < 0 THEN 1 ELSE 0 END) AS lost_cnt,
			AVG(CASE WHEN rtt_ms >= 0 THEN rtt_ms ELSE NULL END) AS avg_rtt
		FROM node_latency_logs
		WHERE node_id = ? AND target_id IN ? AND sampled_at >= ?
		GROUP BY target_id, bucket_ts
		ORDER BY target_id ASC, bucket_ts ASC
	`, 60, 60, node.ID, []uint{tA.ID, tB.ID}, cutoff).Scan(&plan).Error; err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
	}
	usedIdx := false
	for _, row := range plan {
		if strings.Contains(row.Detail, "idx_latency_node_target_time_cov") {
			usedIdx = true
		}
	}
	if !usedIdx {
		t.Fatalf("Y-O2 expected EXPLAIN QUERY PLAN to use idx_latency_node_target_time_cov, got %+v", plan)
	}

	// Count raw queries hitting node_latency_logs when showCarriers=false OR effectiveTargets is empty!
	var latQueries atomic.Int32
	if err := st.ReadDB().Callback().Raw().Before("gorm:raw").Register("test:count_yo2_lat", func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "node_latency_logs") {
			latQueries.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}

	// Case 1: showCarriers = false -> ZERO node_latency_logs queries.
	_ = st.SetSetting(ctx, store.SettingProbeShowCarriers, "false")
	latQueries.Store(0)
	respHidden, err := h.BuildProbeHistory(ctx, node.ID, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if len(respHidden.Carriers) != 0 || latQueries.Load() != 0 {
		t.Fatalf("Y-O2 failed: showCarriers=false executed %d latency SQL queries (carriers=%d)", latQueries.Load(), len(respHidden.Carriers))
	}

	// Case 2: showCarriers = true, but all targets disabled (effectiveTargets empty) -> ZERO node_latency_logs queries!
	_ = st.SetSetting(ctx, store.SettingProbeShowCarriers, "true")
	st.DB().Model(&store.ProbeTarget{}).Where("1 = 1").Update("enabled", false)
	latQueries.Store(0)
	respEmpty, err := h.BuildProbeHistory(ctx, node.ID, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if len(respEmpty.Carriers) != 0 || latQueries.Load() != 0 {
		t.Fatalf("Y-O2 failed: empty effectiveTargets executed %d latency SQL queries (carriers=%d)", latQueries.Load(), len(respEmpty.Carriers))
	}
}
