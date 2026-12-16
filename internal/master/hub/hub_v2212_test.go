package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestZ01PushPlanScopedUserDeltaReadsCurrentPolicyAtomically(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_z01.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "edge-z01", Secret: "sec-z01", TrafficMultiplier: 1.0, HasIPv4: true}
	monNode := store.Node{Name: "mon-z01", Secret: "sec-mon-z01", MonitorOnly: true, HasIPv4: true}
	st.DB().Create(&node)
	st.DB().Create(&monNode)

	inbA := store.Inbound{NodeID: node.ID, Tag: "inb-a", Name: "A", Protocol: "vless", ListenPort: 20001, TagsJSON: `["plan-a"]`, Enabled: true}
	inbB := store.Inbound{NodeID: node.ID, Tag: "inb-b", Name: "B", Protocol: "vless", ListenPort: 20002, TagsJSON: `["plan-b"]`, Enabled: true}
	st.DB().Create(&inbA)
	st.DB().Create(&inbB)

	planA := store.Plan{Name: "PlanA", TrafficLimitBytes: 10000, NodeTagsJSON: `["plan-a"]`, MaxConnections: 10}
	planB := store.Plan{Name: "PlanB", TrafficLimitBytes: 10000, NodeTagsJSON: `["plan-b"]`, MaxConnections: 20}
	st.DB().Create(&planA)
	st.DB().Create(&planB)

	user := store.User{
		Username: "alice-z01", PasswordHash: "x", UUID: "uuid-z01-alice", SubToken: "tok-z01-alice",
		PlanID: planA.ID, Enabled: true,
	}
	st.DB().Create(&user)

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	edgeConn := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	defer func() { _ = edgeConn.CloseNow() }()
	waitNodeOnline(t, h, node.ID)

	monConn := dialTestAgent(t, ctx, wsURL, monNode.ID, monNode.Secret)
	defer func() { _ = monConn.CloseNow() }()
	waitNodeOnline(t, h, monNode.ID)

	edgeFrames := make(chan protocol.Envelope, 32)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, edgeConn, &env); err != nil {
				return
			}
			edgeFrames <- env
		}
	}()
	monFrames := make(chan protocol.Envelope, 32)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, monConn, &env); err != nil {
				return
			}
			monFrames <- env
		}
	}()
	// Drain initial MsgConfigSync on both connections.
	<-edgeFrames
	<-monFrames

	h.mu.RLock()
	edgeAC := h.agents[node.ID]
	monAC := h.agents[monNode.ID]
	h.mu.RUnlock()

	// ---- Case 1: Delayed renew/plan-A delta paused until AFTER user is disabled -> MUST emit UserDeltaBlock, never Upsert! ----
	staleSnapshot := user
	staleSnapshot.Plan = planA
	edgeAC.writeGate <- struct{}{}
	monAC.writeGate <- struct{}{}
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		h.PushPlanScopedUserDelta(ctx, &staleSnapshot)
	}()
	time.Sleep(40 * time.Millisecond)

	// Disable user in DB while stale delta is blocked on both writeGates.
	if err := st.DB().Model(&store.User{}).Where("id = ?", user.ID).Update("enabled", false).Error; err != nil {
		<-edgeAC.writeGate
		<-monAC.writeGate
		t.Fatal(err)
	}
	<-edgeAC.writeGate
	<-monAC.writeGate
	<-done1

	select {
	case env := <-edgeFrames:
		if env.Type != protocol.MsgUserDelta {
			t.Fatalf("expected MsgUserDelta, got %s", env.Type)
		}
		var dp protocol.UserDeltaPayload
		_ = json.Unmarshal(env.Payload, &dp)
		if dp.Action != protocol.UserDeltaBlock || dp.User.Enabled {
			t.Fatalf("Z01 failed: delayed delta re-enabled disabled user! got %+v", dp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for block delta")
	}
	// Drain monitor-only block frame too (both writeGates were released after disable).
	select {
	case env := <-monFrames:
		if env.Type != protocol.MsgUserDelta {
			t.Fatalf("expected block MsgUserDelta on monFrames, got %s", env.Type)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for monitor-only block delta")
	}

	// ---- Case 2: Re-enable + switch to PlanB while stale PlanA snapshot is queued; interleave MsgTrafficReport! ----
	// Verify: (a) final allow/deny reflects PlanB (remove inb-a, upsert inb-b),
	//         (b) TrafficAck CANNOT interleave between paired remove & upsert frames,
	//         (c) monitor-only node receives NO non-blocked user delta!
	if err := st.DB().Model(&store.User{}).Where("id = ?", user.ID).Updates(map[string]any{
		"enabled": true,
		"plan_id": planB.ID,
	}).Error; err != nil {
		t.Fatal(err)
	}

	edgeAC.writeGate <- struct{}{}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		h.PushPlanScopedUserDelta(ctx, &staleSnapshot)
	}()
	go func() {
		defer wg.Done()
		trEnv, _ := protocol.NewEnvelope(protocol.MsgTrafficReport, "req-z01-tr", protocol.TrafficReportPayload{
			NodeID: node.ID, XrayBootID: "boot-z01", Seq: 1, BatchID: "b-z01-1",
			StatDate: time.Now().UTC().Format(time.DateOnly),
		})
		_ = h.handleCurrentAgentFrame(ctx, edgeAC, trEnv)
	}()
	time.Sleep(40 * time.Millisecond)
	<-edgeAC.writeGate
	wg.Wait()

	// Collect the 3 frames: TrafficAck + paired (Remove inb-a, Upsert inb-b).
	var got []protocol.Envelope
	for range 3 {
		select {
		case env := <-edgeFrames:
			got = append(got, env)
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out collecting 3 frames, got %d", len(got))
		}
	}
	// Find indices of remove & upsert -> MUST be adjacent (deltaIdx+1) with NO TrafficAck in between!
	var removeIdx, upsertIdx int = -1, -1
	for i, env := range got {
		if env.Type != protocol.MsgUserDelta {
			continue
		}
		var dp protocol.UserDeltaPayload
		_ = json.Unmarshal(env.Payload, &dp)
		switch dp.Action {
		case protocol.UserDeltaRemove:
			removeIdx = i
			if !slices.Equal(dp.InboundTags, []string{"inb-a"}) {
				t.Fatalf("Z01 failed: expected deny=[inb-a] for PlanB, got %v", dp.InboundTags)
			}
		case protocol.UserDeltaUpsert:
			upsertIdx = i
			if !slices.Equal(dp.InboundTags, []string{"inb-b"}) || dp.User.MaxConnections != 20 {
				t.Fatalf("Z01 failed: expected allow=[inb-b] MaxConnections=20 for PlanB, got tags=%v pol=%+v", dp.InboundTags, dp.User)
			}
		}
	}
	if removeIdx == -1 || upsertIdx != removeIdx+1 {
		t.Fatalf("Z01 failed: paired remove/upsert were split or missing (removeIdx=%d upsertIdx=%d types=%v)",
			removeIdx, upsertIdx, []protocol.MessageType{got[0].Type, got[1].Type, got[2].Type})
	}

	// Monitor-only node must NOT receive non-blocked user deltas; verify via marker ConfigSync.
	if err := h.PushConfigSync(ctx, monNode.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case env := <-monFrames:
		if env.Type != protocol.MsgConfigSync {
			t.Fatalf("Z01 failed: monitor-only node received unexpected %s before marker sync", env.Type)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for monitor-only marker sync")
	}

	// ---- Case 3: Deleted user during queued delta -> emits nothing ----
	edgeAC.writeGate <- struct{}{}
	done3 := make(chan struct{})
	go func() {
		defer close(done3)
		h.PushPlanScopedUserDelta(ctx, &staleSnapshot)
	}()
	time.Sleep(40 * time.Millisecond)
	st.DB().Delete(&store.User{}, user.ID)
	<-edgeAC.writeGate
	<-done3

	if err := h.PushConfigSync(ctx, node.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case env := <-edgeFrames:
		if env.Type != protocol.MsgConfigSync {
			t.Fatalf("Z01 failed: deleted user emitted %s instead of skipping", env.Type)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for marker sync after delete")
	}
}

func TestZ06WriteGateRetireCancelAndCmdResultDelivery(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_z06.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "node-z06", Secret: "sec-z06", HasIPv4: true}
	st.DB().Create(&node)

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	c1 := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	defer func() { _ = c1.CloseNow() }()
	waitNodeOnline(t, h, node.ID)

	h.mu.RLock()
	ac1 := h.agents[node.ID]
	h.mu.RUnlock()

	// 1. Occupy ac1.writeGate -> queued SendCommand MUST exit immediately on ctx cancel BEFORE gate releases!
	ac1.writeGate <- struct{}{}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancelErrCh := make(chan error, 1)
	go func() {
		_, cerr := h.SendCommand(cancelCtx, node.ID, "detect_network", nil)
		cancelErrCh <- cerr
	}()
	time.Sleep(35 * time.Millisecond)
	cancel()
	select {
	case cerr := <-cancelErrCh:
		if !errors.Is(cerr, context.Canceled) {
			<-ac1.writeGate
			t.Fatalf("Z06 cancel: expected context.Canceled while queued on writeGate, got %v", cerr)
		}
	case <-time.After(2 * time.Second):
		<-ac1.writeGate
		t.Fatal("Z06 failed: queued SendCommand did not respond to ctx cancel while writeGate held")
	}

	// 2. While ac1.writeGate is STILL held -> queue another SendCommand, then retire ac1 -> MUST exit immediately!
	retireErrCh := make(chan error, 1)
	go func() {
		_, rerr := h.SendCommand(ctx, node.ID, "detect_network", nil)
		retireErrCh <- rerr
	}()
	time.Sleep(35 * time.Millisecond)

	// Retire ac1 directly (e.g. session disconnect/replacement) BEFORE releasing writeGate!
	h.mu.Lock()
	h.detachAgentLocked(ac1, time.Now().UTC())
	h.mu.Unlock()
	select {
	case rerr := <-retireErrCh:
		if !errors.Is(rerr, errAgentRetired) {
			<-ac1.writeGate
			t.Fatalf("Z06 retire: expected errAgentRetired while queued on writeGate, got %v", rerr)
		}
	case <-time.After(2 * time.Second):
		<-ac1.writeGate
		t.Fatal("Z06 failed: queued SendCommand did not respond to agent retirement while writeGate held")
	}
	<-ac1.writeGate

	// 3. Reconnect c2, test CmdResult delivered right before immediate retirement STILL returns the result,
	//    and wrong-owner CmdResult from stale ac1 CANNOT complete c2's command!
	c2 := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	defer func() { _ = c2.CloseNow() }()
	waitNodeOnline(t, h, node.ID)

	h.mu.RLock()
	ac2 := h.agents[node.ID]
	h.mu.RUnlock()

	cmdIDCh := make(chan string, 1)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, c2, &env); err != nil {
				return
			}
			if env.Type == protocol.MsgCmdExec {
				var cmd protocol.CmdExecPayload
				_ = json.Unmarshal(env.Payload, &cmd)
				cmdIDCh <- cmd.CmdID
				return
			}
		}
	}()

	type cmdOut struct {
		res *protocol.CmdResultPayload
		err error
	}
	outCh := make(chan cmdOut, 1)
	go func() {
		res, cerr := h.SendCommand(ctx, node.ID, "detect_network", nil)
		outCh <- cmdOut{res: res, err: cerr}
	}()

	cmdID := <-cmdIDCh

	// Forge a MsgCmdResult from stale ac1 -> MUST be ignored!
	spoofEnv, _ := protocol.NewEnvelope(protocol.MsgCmdResult, cmdID, protocol.CmdResultPayload{
		CmdID: cmdID, OK: false, Error: "spoofed from old session",
	})
	_ = h.handleAgentFrame(ctx, ac1, spoofEnv)
	select {
	case out := <-outCh:
		t.Fatalf("Z06 failed: stale session ac1 completed active command on ac2: %+v", out)
	case <-time.After(50 * time.Millisecond):
	}

	// Now deliver genuine MsgCmdResult on ac2 and IMMEDIATELY retire ac2 -> SendCommand MUST receive genuine OK result!
	realEnv, _ := protocol.NewEnvelope(protocol.MsgCmdResult, cmdID, protocol.CmdResultPayload{
		CmdID: cmdID, OK: true, Output: json.RawMessage(`{"delivered":true}`),
	})
	_ = h.handleAgentFrame(ctx, ac2, realEnv)
	h.mu.Lock()
	h.detachAgentLocked(ac2, time.Now().UTC())
	h.mu.Unlock()

	select {
	case out := <-outCh:
		if out.err != nil || out.res == nil || !out.res.OK {
			t.Fatalf("Z06 failed: delivered CmdResult lost to immediate retirement: res=%+v err=%v", out.res, out.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for delivered CmdResult")
	}

	// Verify pendingCmds map is clean after completion.
	h.mu.RLock()
	leftover := len(h.pendingCmds)
	h.mu.RUnlock()
	if leftover != 0 {
		t.Fatalf("expected 0 leftover pendingCmds, got %d", leftover)
	}
}

func TestZ07CustomTargetStableIDsAndLegacyMigration(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_z07.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")

	st.DB().Where("1=1").Delete(&store.ProbeTarget{})
	globalTgt := store.ProbeTarget{Name: "Global-1", HostPort: "1.1.1.1:443", ProbeType: "tcping", IntervalSec: 30, Enabled: true}
	st.DB().Create(&globalTgt)

	// Legacy node (CustomTargetNextID == 0) with 2 custom targets -> positional 100001 (A) and 100002 (B).
	legacyJSON := `[
		{"name":"TargetA","host_port":"198.51.100.1:443","probe_type":"tcping","interval_sec":30},
		{"name":"TargetB","host_port":"198.51.100.2:443","probe_type":"icmp","interval_sec":30}
	]`
	node := store.Node{
		Name: "legacy-z07", PublicVisible: true, HasIPv4: true,
		CustomTargetsJSON: legacyJSON, CustomTargetNextID: 0,
	}
	st.DB().Create(&node)

	legacySpecs := ResolveNodeProbeTargets(node, []store.ProbeTarget{globalTgt})
	if len(legacySpecs) != 2 || legacySpecs[0].TargetID != 100001 || legacySpecs[1].TargetID != 100002 {
		t.Fatalf("unexpected legacy specs: %+v", legacySpecs)
	}

	h := NewHub(st)
	// Record distinct histories for A (15ms) and B (240ms).
	for i := range 3 {
		h.recordTelemetry(ctx, nil, protocol.TelemetryPushPayload{
			NodeID: node.ID,
			Carriers: []protocol.CarrierSample{
				{TargetID: 100001, Name: "TargetA", RTTMs: float64(15 + i)},
				{TargetID: 100002, Name: "TargetB", RTTMs: float64(240 + i)},
			},
		})
	}

	// 1. Swap [B, A] -> B MUST keep 100002, A MUST keep 100001!
	swappedReq := `[
		{"name":"TargetB","host_port":"198.51.100.2:443","probe_type":"icmp","interval_sec":60},
		{"name":"TargetA","host_port":"198.51.100.1:443","probe_type":"tcping","interval_sec":30}
	]`
	encoded, nextID, err := NormalizeNodeCustomTargets(node, swappedReq)
	if err != nil {
		t.Fatalf("NormalizeNodeCustomTargets swap failed: %v", err)
	}
	if nextID < firstAllocatedCustomTargetID {
		t.Fatalf("expected nextID >= %d, got %d", firstAllocatedCustomTargetID, nextID)
	}
	node.CustomTargetsJSON, node.CustomTargetNextID = encoded, nextID
	st.DB().Model(&node).Updates(map[string]any{"custom_targets_json": encoded, "custom_target_next_id": nextID})

	swappedSpecs := ResolveNodeProbeTargets(node, []store.ProbeTarget{globalTgt})
	if len(swappedSpecs) != 2 || swappedSpecs[0].Name != "TargetB" || swappedSpecs[0].TargetID != 100002 ||
		swappedSpecs[1].Name != "TargetA" || swappedSpecs[1].TargetID != 100001 {
		t.Fatalf("Z07 failed: swap did not preserve TargetIDs: %+v", swappedSpecs)
	}

	// Verify live snapshot, SQLite detail history, and restart recovery all keep A=17ms and B=242ms separated!
	snap := h.BuildPublicProbeSnapshot(ctx)
	if len(snap.Nodes) != 1 || len(snap.Nodes[0].Carriers) != 2 {
		t.Fatalf("unexpected snapshot: %+v", snap.Nodes)
	}
	if snap.Nodes[0].Carriers[0].TargetID != 100002 || *snap.Nodes[0].Carriers[0].LatestMs != 242 ||
		snap.Nodes[0].Carriers[1].TargetID != 100001 || *snap.Nodes[0].Carriers[1].LatestMs != 17 {
		t.Fatalf("Z07 failed: snapshot mixed swapped histories: %+v", snap.Nodes[0].Carriers)
	}
	histResp, err := h.BuildProbeHistory(ctx, node.ID, "1h")
	if err != nil || len(histResp.Carriers) != 2 || histResp.Carriers[0].Name != "TargetB" || histResp.Carriers[0].AvgMsOverall < 200 ||
		histResp.Carriers[1].Name != "TargetA" || histResp.Carriers[1].AvgMsOverall > 50 {
		t.Fatalf("Z07 failed: BuildProbeHistory mixed swapped histories: %+v err=%v", histResp, err)
	}

	// 2. Delete first item (TargetB) and change TargetA's address to a new host -> TargetA gets NEW allocated ID!
	replacedReq := `[{"name":"TargetA","host_port":"198.51.100.99:443","probe_type":"tcping"}]`
	encoded2, nextID2, err := NormalizeNodeCustomTargets(node, replacedReq)
	if err != nil {
		t.Fatal(err)
	}
	node.CustomTargetsJSON, node.CustomTargetNextID = encoded2, nextID2
	st.DB().Model(&node).Updates(map[string]any{"custom_targets_json": encoded2, "custom_target_next_id": nextID2})

	specs2 := ResolveNodeProbeTargets(node, []store.ProbeTarget{globalTgt})
	if len(specs2) != 1 || specs2[0].TargetID != firstAllocatedCustomTargetID || nextID2 != firstAllocatedCustomTargetID+1 {
		t.Fatalf("Z07 failed: new address did not receive fresh monotonic ID: specs=%+v nextID=%d", specs2, nextID2)
	}
	h.PruneStaleCarriers(ctx)
	histResp2, err := h.BuildProbeHistory(ctx, node.ID, "1h")
	if err != nil || len(histResp2.Carriers) != 0 {
		t.Fatalf("Z07 failed: changed target inherited old history: %+v", histResp2.Carriers)
	}

	// 3. Clear all custom targets -> falls back to global target, while preserving CustomTargetNextID!
	encoded3, nextID3, err := NormalizeNodeCustomTargets(node, "")
	if err != nil {
		t.Fatal(err)
	}
	if encoded3 != "" || nextID3 != nextID2 {
		t.Fatalf("Z07 clear should preserve CustomTargetNextID=%d, got encoded=%q next=%d", nextID2, encoded3, nextID3)
	}
	node.CustomTargetsJSON, node.CustomTargetNextID = encoded3, nextID3
	fallbackSpecs := ResolveNodeProbeTargets(node, []store.ProbeTarget{globalTgt})
	if len(fallbackSpecs) != 1 || fallbackSpecs[0].TargetID != globalTgt.ID {
		t.Fatalf("Z07 failed: clearing custom targets did not fall back to global targets: %+v", fallbackSpecs)
	}

	// 4. Re-add the exact same target -> MUST NOT reuse firstAllocatedCustomTargetID!
	encoded4, nextID4, err := NormalizeNodeCustomTargets(node, replacedReq)
	if err != nil {
		t.Fatal(err)
	}
	node.CustomTargetsJSON, node.CustomTargetNextID = encoded4, nextID4
	specs4 := ResolveNodeProbeTargets(node, []store.ProbeTarget{globalTgt})
	if len(specs4) != 1 || specs4[0].TargetID != firstAllocatedCustomTargetID+1 || nextID4 != firstAllocatedCustomTargetID+2 {
		t.Fatalf("Z07 failed: re-adding target reused previously issued ID: specs=%+v next=%d", specs4, nextID4)
	}
}

func TestZ08PurgeProbeHistoryAtomicityAndTelemetryFence(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_z08.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")

	node := store.Node{Name: "node-z08", Secret: "sec-z08", PublicVisible: true, HasIPv4: true}
	st.DB().Create(&node)
	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	conn := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	defer func() { _ = conn.CloseNow() }()
	waitNodeOnline(t, h, node.ID)

	h.mu.RLock()
	ac := h.agents[node.ID]
	h.mu.RUnlock()

	// Seed pre-purge telemetry and latency/metrics rows.
	tpEnv, _ := protocol.NewEnvelope(protocol.MsgTelemetryPush, "tp-pre", protocol.TelemetryPushPayload{
		NodeID:     node.ID,
		CPUPercent: 33,
		NetUpBps:   1000,
		Carriers:   []protocol.CarrierSample{{TargetID: 1, Name: "CT", RTTMs: 22.5}},
	})
	if err := h.handleCurrentAgentFrame(ctx, ac, tpEnv); err != nil {
		t.Fatal(err)
	}
	st.DB().Create(&store.NodeMetricsHistory{NodeID: node.ID, SampledAt: time.Now().UTC(), CPUPct: 33})

	// Interleave concurrent telemetry frames with Hub.PurgeProbeHistory!
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 20 {
			_ = h.handleCurrentAgentFrame(ctx, ac, tpEnv)
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(5 * time.Millisecond)
	counts, err := h.PurgeProbeHistory(ctx)
	if err != nil {
		t.Fatalf("Hub.PurgeProbeHistory failed: %v", err)
	}
	wg.Wait()

	if counts.Latency == 0 || counts.Metrics == 0 {
		t.Fatalf("expected non-zero purged counts, got %+v", counts)
	}
	if st.IsProbeEnabled(ctx) {
		t.Fatal("probe_enabled must be false after purge")
	}

	// Send post-purge telemetry -> Online/CPU/Speed MUST still update, while latency/metrics/CarrierHistory stay EMPTY!
	postEnv, _ := protocol.NewEnvelope(protocol.MsgTelemetryPush, "tp-post", protocol.TelemetryPushPayload{
		NodeID:     node.ID,
		CPUPercent: 77,
		NetUpBps:   9999,
		Carriers:   []protocol.CarrierSample{{TargetID: 1, Name: "CT", RTTMs: 11.1}},
	})
	if err := h.handleCurrentAgentFrame(ctx, ac, postEnv); err != nil {
		t.Fatal(err)
	}

	var latCnt, metCnt int64
	st.ReadDB().Model(&store.NodeLatencyLog{}).Count(&latCnt)
	st.ReadDB().Model(&store.NodeMetricsHistory{}).Count(&metCnt)
	if latCnt != 0 || metCnt != 0 {
		t.Fatalf("Z08 failed: telemetry leaked back into history tables after purge (lat=%d met=%d)", latCnt, metCnt)
	}

	live, _ := h.LiveSnapshot()
	state := live[node.ID]
	if state == nil || !state.Online || state.LastTelemetry.CPUPercent != 77 || state.LastTelemetry.NetUpBps != 9999 {
		t.Fatalf("Z08 failed: node online/resource state stopped updating after purge: %+v", state)
	}
	if len(state.CarrierHistory) != 0 || len(state.CarrierHistoryTS) != 0 {
		t.Fatalf("Z08 failed: CarrierHistory memory ring populated while probe disabled: %+v", state.CarrierHistory)
	}
}

func TestZO1BuildNodeConfigAuthorizedProjectionParityAndSQL(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_zo1.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "jp-zo1", Secret: "sec-zo1", TrafficMultiplier: 2.0, HasIPv4: true}
	st.DB().Create(&node)
	inb1 := store.Inbound{NodeID: node.ID, Tag: "inb-1", Name: "I1", Protocol: "vless", ListenPort: 30001, TagsJSON: `["vip"]`, Enabled: true}
	inb2 := store.Inbound{NodeID: node.ID, Tag: "inb-2", Name: "I2", Protocol: "vless", ListenPort: 30002, TagsJSON: `["std"]`, Enabled: true}
	st.DB().Create(&inb1)
	st.DB().Create(&inb2)

	bigTemplate := `{"clash":"` + strings.Repeat("T", 8192) + `"}`
	planExplicit := store.Plan{
		Name: "ExplicitPlan", TrafficLimitBytes: 10000, TrafficCalcMode: "double_2x",
		SpeedLimitKbps: 5000, MaxConnections: 15, MaxOnlineIPs: 3, OverLimitAction: "kick_oldest",
		NodeOverridesJSON:   `{"explicit_selection":true,"selected_keys":["inb:1"]}`,
		ClientTemplatesJSON: bigTemplate, AutoThrottleRulesJSON: `[{"x":"` + strings.Repeat("A", 4096) + `"}]`,
	}
	planTag := store.Plan{
		Name: "TagPlan", TrafficLimitBytes: 20000, TrafficCalcMode: "both",
		SpeedLimitKbps: 2000, MaxConnections: 8, MaxOnlineIPs: 2, OverLimitAction: "reject_new",
		NodeTagsJSON: `["std"]`, ClientTemplatesJSON: bigTemplate,
	}
	st.DB().Create(&planExplicit)
	st.DB().Create(&planTag)

	limOv := int64(4000)
	spdOv := 9000
	past := time.Now().UTC().Add(-time.Hour)
	u1 := store.User{
		Username: "u1", PasswordHash: "bcrypt-secret-1", UUID: "uuid-zo1-1", SubToken: "sub-secret-1",
		PlanID: planExplicit.ID, TrafficUsedBytes: 1000, TrafficLimitOverride: &limOv, SpeedLimitOverride: &spdOv, Enabled: true,
	}
	u2 := store.User{
		Username: "u2", PasswordHash: "bcrypt-secret-2", UUID: "uuid-zo1-2", SubToken: "sub-secret-2",
		PlanID: planTag.ID, TrafficUsedBytes: 500, Enabled: true,
	}
	uDisabled := store.User{
		Username: "u3", PasswordHash: "bcrypt-secret-3", UUID: "uuid-zo1-3", SubToken: "sub-secret-3",
		PlanID: planTag.ID, Enabled: true, ExpireAt: &past,
	}
	st.DB().Create(&u1)
	st.DB().Create(&u2)
	st.DB().Create(&uDisabled)

	var sqls []string
	if err := st.ReadDB().Callback().Query().After("gorm:query").Register("test:zo1_sql", func(tx *gorm.DB) {
		if tx.Statement != nil {
			sqls = append(sqls, tx.Statement.SQL.String())
		}
	}); err != nil {
		t.Fatal(err)
	}

	cfg, err := BuildNodeConfig(ctx, st, node.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig failed: %v", err)
	}

	// Verify authorization, overrides, quota calculation, and blocked list parity.
	if len(cfg.Users) != 3 {
		t.Fatalf("expected 3 users, got %d", len(cfg.Users))
	}
	if !slices.Equal(cfg.BlockedUsers, []string{"uuid-zo1-3"}) {
		t.Fatalf("unexpected blocked users: %v", cfg.BlockedUsers)
	}
	byID := map[uint]protocol.UserPolicy{}
	for _, up := range cfg.Users {
		byID[up.UserID] = up
	}
	// u1: limitOverride=4000, used=1000, nodeMult=2.0, double_2x -> round(3000 / 4.0) = 750; speedOverride=9000.
	if byID[u1.ID].SpeedLimitKbps != 9000 || byID[u1.ID].QuotaRemainingBytes != 750 ||
		byID[u1.ID].MaxConnections != 15 || byID[u1.ID].MaxOnlineIPs != 3 || byID[u1.ID].OverLimitAction != "kick_oldest" ||
		!byID[u1.ID].Enabled {
		t.Fatalf("Z-O1 u1 policy mismatch: %+v", byID[u1.ID])
	}
	if byID[u2.ID].SpeedLimitKbps != 2000 || byID[u2.ID].QuotaRemainingBytes != 9750 || !byID[u2.ID].Enabled {
		t.Fatalf("Z-O1 u2 policy mismatch: %+v", byID[u2.ID])
	}
	if byID[uDisabled.ID].Enabled || byID[uDisabled.ID].QuotaRemainingBytes != -1 {
		t.Fatalf("Z-O1 uDisabled policy mismatch: %+v", byID[uDisabled.ID])
	}

	// Verify per-inbound ACLs: inb-1 allows [u1], inb-2 allows [u2].
	if len(cfg.Inbounds) != 2 || !slices.Equal(cfg.Inbounds[0].UserIDs, []uint{u1.ID}) || !slices.Equal(cfg.Inbounds[1].UserIDs, []uint{u2.ID}) {
		t.Fatalf("Z-O1 inbound ACL mismatch: %+v", cfg.Inbounds)
	}

	// --- 只读取鉴权和实际执行的规则，不读取密码、订阅令牌或模板 ---
	projection := strings.ToLower(strings.Join(sqls, " "))
	for _, required := range []string{"enforce_rules", "auto_throttle_rules_json", "forward_quota_json"} {
		if !strings.Contains(projection, required) {
			t.Fatalf("缺少套餐执行字段 %q", required)
		}
	}
	for _, sql := range sqls {
		low := strings.ToLower(sql)
		for _, forbidden := range []string{"password_hash", "sub_token", "client_templates_json", "preferred_template_id"} {
			if strings.Contains(low, forbidden) {
				t.Fatalf("Z-O1 failed: BuildNodeConfig SQL still selected %q: %s", forbidden, sql)
			}
		}
	}
}
