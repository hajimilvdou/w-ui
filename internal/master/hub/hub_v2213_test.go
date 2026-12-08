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
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestA02BuildNodeConfigAndQuotaBlockPreservesCredentials(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_a02.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "edge-a02", Secret: "sec-a02", TrafficMultiplier: 1.0, HasIPv4: true}
	st.DB().Create(&node)
	inb := store.Inbound{NodeID: node.ID, Tag: "vless-a02", Name: "VLESS", Protocol: "vless", ListenPort: 20101, Enabled: true}
	st.DB().Create(&inb)
	plan := store.Plan{Name: "Plan-A02", TrafficLimitBytes: 1000}
	st.DB().Create(&plan)

	past := time.Now().UTC().Add(-time.Hour)
	uQuota := store.User{
		Username: "quota-over", PasswordHash: "x", UUID: "uuid-a02-quota", SubToken: "tok-a02-quota",
		PlanID: plan.ID, Enabled: true, TrafficUsedBytes: 1500,
	}
	uDisabled := store.User{
		Username: "disabled-u", PasswordHash: "x", UUID: "uuid-a02-disabled", SubToken: "tok-a02-disabled",
		PlanID: plan.ID, Enabled: true,
	}
	uExpired := store.User{
		Username: "expired-u", PasswordHash: "x", UUID: "uuid-a02-expired", SubToken: "tok-a02-expired",
		PlanID: plan.ID, Enabled: true, ExpireAt: &past,
	}
	st.DB().Create(&uQuota)
	st.DB().Create(&uDisabled)
	st.DB().Create(&uExpired)
	st.DB().Model(&store.User{}).Where("id = ?", uDisabled.ID).Update("enabled", false)

	cfg, err := BuildNodeConfig(ctx, st, node.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig failed: %v", err)
	}
	if !slices.Contains(cfg.BlockedUsers, uQuota.UUID) || !slices.Contains(cfg.BlockedUsers, uDisabled.UUID) || !slices.Contains(cfg.BlockedUsers, uExpired.UUID) {
		t.Fatalf("expected all 3 blocked users in BlockedUsers, got %+v", cfg.BlockedUsers)
	}

	byUID := make(map[uint]protocol.UserPolicy, len(cfg.Users))
	for _, u := range cfg.Users {
		byUID[u.UserID] = u
	}
	if !byUID[uQuota.ID].Enabled || byUID[uQuota.ID].QuotaRemainingBytes >= 0 {
		t.Fatalf("A02 failed: over-quota enabled user must keep Enabled=true & QuotaRemainingBytes<0, got %+v", byUID[uQuota.ID])
	}
	if byUID[uDisabled.ID].Enabled || byUID[uExpired.ID].Enabled {
		t.Fatalf("disabled/expired users must have Enabled=false, got disabled=%+v expired=%+v", byUID[uDisabled.ID], byUID[uExpired.ID])
	}
	if len(cfg.Inbounds) != 1 {
		t.Fatalf("expected 1 inbound, got %d", len(cfg.Inbounds))
	}
	if !slices.Contains(cfg.Inbounds[0].UserIDs, uQuota.ID) {
		t.Fatalf("A02 failed: over-quota user must remain in inbound UserIDs: %+v", cfg.Inbounds[0].UserIDs)
	}
	if slices.Contains(cfg.Inbounds[0].UserIDs, uDisabled.ID) || slices.Contains(cfg.Inbounds[0].UserIDs, uExpired.ID) {
		t.Fatalf("disabled/expired users must NOT be in inbound UserIDs: %+v", cfg.Inbounds[0].UserIDs)
	}

	// Verify pushCurrentQuotaBlocks emits QuotaOnly=true for over-quota enabled user,
	// and PushPlanScopedUserDelta emits MsgConfigSync for over-quota enabled user.
	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	conn := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	defer func() { _ = conn.CloseNow() }()
	waitNodeOnline(t, h, node.ID)

	frames := make(chan protocol.Envelope, 8)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsjson.Read(ctx, conn, &env); err != nil {
				return
			}
			frames <- env
		}
	}()
	// Drain initial ConfigSync
	<-frames

	h.pushCurrentQuotaBlocks(st.DB(), []store.User{uQuota})
	select {
	case env := <-frames:
		if env.Type != protocol.MsgUserDelta {
			t.Fatalf("expected MsgUserDelta from pushCurrentQuotaBlocks, got %s", env.Type)
		}
		var dp protocol.UserDeltaPayload
		_ = json.Unmarshal(env.Payload, &dp)
		if dp.Action != protocol.UserDeltaBlock || !dp.QuotaOnly || !dp.User.Enabled {
			t.Fatalf("A02 failed: expected QuotaOnly=true Enabled=true block delta, got %+v", dp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for QuotaOnly block delta")
	}

	h.PushPlanScopedUserDelta(ctx, &uQuota)
	select {
	case env := <-frames:
		if env.Type != protocol.MsgConfigSync {
			t.Fatalf("A02 failed: PushPlanScopedUserDelta for over-quota enabled user must emit MsgConfigSync, got %s", env.Type)
		}
		var synced protocol.ConfigSyncPayload
		_ = json.Unmarshal(env.Payload, &synced)
		if !slices.Contains(synced.BlockedUsers, uQuota.UUID) || !slices.Contains(synced.Inbounds[0].UserIDs, uQuota.ID) {
			t.Fatalf("A02 failed: ConfigSync for over-quota user missing credentials or block entry: blocked=%+v uids=%+v",
				synced.BlockedUsers, synced.Inbounds[0].UserIDs)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ConfigSync from PushPlanScopedUserDelta")
	}
}

func TestA05AndAO2BuildNodeConfigChainQueryErrorsAndProjection(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_a05.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	transit := store.Node{
		Name: "transit-a05", Secret: "sec-t", PublicHost: "t.example.com", HasIPv4: true,
		OSInfo: "Ubuntu 24.04", Remark: "heavy-remark",
	}
	landing := store.Node{
		Name: "landing-a05", Secret: "sec-l", PublicHost: "l.example.com", PublicIPv4: "198.51.100.10", HasIPv4: true,
		OSInfo: "Debian 12", Remark: "landing-heavy-remark",
	}
	st.DB().Create(&transit)
	st.DB().Create(&landing)

	tInb := store.Inbound{NodeID: transit.ID, Tag: "t-inb", Name: "T", Protocol: "vless", ListenPort: 21001, Enabled: true}
	lInb := store.Inbound{
		NodeID: landing.ID, Tag: "l-inb", Name: "L", Protocol: "vless", ListenPort: 21002,
		TLSMode: "reality", SNIOrDomain: "www.example.com", SettingsJSON: `{"publicKey":"pub123","shortId":"ab12"}`, Enabled: true,
	}
	st.DB().Create(&tInb)
	st.DB().Create(&lInb)

	ch := store.ChainRoute{
		Name: "chain-a05", ChainType: "node_to_node", DeliveryMode: "server_xray",
		TransitNodeID: transit.ID, TransitInboundID: tInb.ID,
		LandingNodeID: landing.ID, LandingInboundID: lInb.ID, Enabled: true,
	}
	st.DB().Create(&ch)

	// 1. Verify A-O2 SQL projections & complete chain output.
	var capturedSQL []string
	cbName := "test:a05_sql_inspector"
	var failMode string
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		if failMode == "incoming" && tx.Statement.Table == "chain_routes" {
			// Fail only the landing_node_id query (second chain_routes query for landing node)
			if strings.Contains(strings.Join(tx.Statement.Selects, ","), "landing_inbound_id") {
				_ = tx.AddError(errors.New("injected incoming chain error"))
				return
			}
		}
		if failMode == "lnodes" && tx.Statement.Table == "nodes" && slices.Contains(tx.Statement.Selects, "public_host") {
			_ = tx.AddError(errors.New("injected landing nodes error"))
			return
		}
		if failMode == "linbs" && tx.Statement.Table == "inbounds" && slices.Contains(tx.Statement.Selects, "sni_or_domain") {
			_ = tx.AddError(errors.New("injected landing inbounds error"))
			return
		}
		if len(tx.Statement.Selects) > 0 {
			capturedSQL = append(capturedSQL, tx.Statement.Table+":"+strings.Join(tx.Statement.Selects, ","))
		}
	}); err != nil {
		t.Fatal(err)
	}

	cfgTransit, err := BuildNodeConfig(ctx, st, transit.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig(transit) failed: %v", err)
	}
	if len(cfgTransit.ChainOutbounds) != 1 || cfgTransit.ChainOutbounds[0].TargetHost != "l.example.com" || cfgTransit.ChainOutbounds[0].TargetPort != 21002 {
		t.Fatalf("unexpected transit chain outbounds: %+v", cfgTransit.ChainOutbounds)
	}
	cfgLanding, err := BuildNodeConfig(ctx, st, landing.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig(landing) failed: %v", err)
	}
	if !slices.Contains(cfgLanding.Inbounds[0].UserIDs, 0) {
		t.Fatalf("expected landing bridge user 0 in landing inbound UserIDs: %+v", cfgLanding.Inbounds[0].UserIDs)
	}
	joined := strings.Join(capturedSQL, " | ")
	for _, want := range []string{
		"chain_routes:chain_type,delivery_mode,landing_inbound_id",
		"nodes:id,public_host,public_ipv4,public_ipv6,secret",
		"inbounds:id,node_id,enabled,protocol,listen_port,tls_mode,sni_or_domain,settings_json",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("A-O2 failed: expected projection %q in queries, got %s", want, joined)
		}
	}

	// 2. Verify A05: every injected query error returns a real error instead of degraded config.
	failMode = "incoming"
	if _, err := BuildNodeConfig(ctx, st, landing.ID); err == nil {
		t.Fatal("A05 failed: BuildNodeConfig swallowed incomingChains DB error")
	}
	failMode = "lnodes"
	if _, err := BuildNodeConfig(ctx, st, transit.ID); err == nil {
		t.Fatal("A05 failed: BuildNodeConfig swallowed landing nodes DB error")
	}
	failMode = "linbs"
	if _, err := BuildNodeConfig(ctx, st, transit.ID); err == nil {
		t.Fatal("A05 failed: BuildNodeConfig swallowed landing inbounds DB error")
	}
}

func TestA08NormalizeNodeCustomTargetsRenameAndIntegrity(t *testing.T) {
	// Seed two targets sharing the exact same (host_port, probe_type) plus one unique target.
	rawInit := `[
		{"name":"电信A","host_port":"1.1.1.1:443","probe_type":"tcping","interval_sec":15},
		{"name":"电信B","host_port":"1.1.1.1:443","probe_type":"tcping","interval_sec":45},
		{"name":"联通","host_port":"8.8.8.8:443","probe_type":"tcping","interval_sec":20}
	]`
	norm1, next1, err := NormalizeNodeCustomTargets(store.Node{}, rawInit)
	if err != nil {
		t.Fatal(err)
	}
	var list1 []NodeCustomTarget
	_ = json.Unmarshal([]byte(norm1), &list1)
	if len(list1) != 3 {
		t.Fatalf("expected 3 targets, got %d", len(list1))
	}
	idA, idB, idC := list1[0].TargetID, list1[1].TargetID, list1[2].TargetID
	node := store.Node{CustomTargetsJSON: norm1, CustomTargetNextID: next1}

	// 1. Rename duplicate-endpoint target A WITH target_id, rename unique target C WITHOUT target_id, preserve interval_sec.
	edit1, _ := json.Marshal([]NodeCustomTarget{
		{TargetID: idB, Name: "电信B", HostPort: "1.1.1.1:443", ProbeType: "tcping", IntervalSec: 45},
		{TargetID: idA, Name: "电信A-改名", HostPort: "1.1.1.1:443", ProbeType: "tcping", IntervalSec: 15},
		{Name: "联通-改名", HostPort: "8.8.8.8:443", ProbeType: "tcping", IntervalSec: 20},
	})
	norm2, next2, err := NormalizeNodeCustomTargets(node, string(edit1))
	if err != nil {
		t.Fatal(err)
	}
	var list2 []NodeCustomTarget
	_ = json.Unmarshal([]byte(norm2), &list2)
	if list2[0].TargetID != idB || list2[1].TargetID != idA || list2[2].TargetID != idC {
		t.Fatalf("A08 failed: expected preserved IDs [%d,%d,%d], got [%d,%d,%d]",
			idB, idA, idC, list2[0].TargetID, list2[1].TargetID, list2[2].TargetID)
	}
	if list2[1].IntervalSec != 15 || list2[2].IntervalSec != 20 {
		t.Fatalf("A08 failed: interval_sec lost: %+v", list2)
	}

	// 2. Changing host_port or probe_type with old target_id OR submitting a forged foreign target_id MUST allocate fresh IDs.
	node2 := store.Node{CustomTargetsJSON: norm2, CustomTargetNextID: next2}
	edit2, _ := json.Marshal([]NodeCustomTarget{
		{TargetID: idA, Name: "电信A-改地址", HostPort: "9.9.9.9:443", ProbeType: "tcping"},
		{TargetID: idB, Name: "电信B-改ICMP", HostPort: "1.1.1.1:443", ProbeType: "icmp"},
		{TargetID: 9999999, Name: "伪造ID", HostPort: "4.2.2.1:443", ProbeType: "tcping"},
	})
	norm3, _, err := NormalizeNodeCustomTargets(node2, string(edit2))
	if err != nil {
		t.Fatal(err)
	}
	var list3 []NodeCustomTarget
	_ = json.Unmarshal([]byte(norm3), &list3)
	if list3[0].TargetID == idA || list3[1].TargetID == idB || list3[2].TargetID == 9999999 {
		t.Fatalf("A08 failed: endpoint change or foreign target_id MUST allocate fresh IDs, got %+v (old idA=%d idB=%d)",
			list3, idA, idB)
	}
}

func TestAO1SlowAgentWriteGateDoesNotBlockRestoreRemoveOrPurge(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_ao1.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_ = st.SetSetting(ctx, store.SettingProbeEnabled, "true")

	n1 := store.Node{Name: "slow-n1", Secret: "sec-1", HasIPv4: true}
	n2 := store.Node{Name: "slow-n2", Secret: "sec-2", HasIPv4: true}
	st.DB().Create(&n1)
	st.DB().Create(&n2)

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	c1 := dialTestAgent(t, ctx, wsURL, n1.ID, n1.Secret)
	defer func() { _ = c1.CloseNow() }()
	waitNodeOnline(t, h, n1.ID)

	c2 := dialTestAgent(t, ctx, wsURL, n2.ID, n2.Secret)
	defer func() { _ = c2.CloseNow() }()
	waitNodeOnline(t, h, n2.ID)

	// Block n1's writeGate to simulate a slow/stalled agent WS write.
	h.mu.RLock()
	ac1 := h.agents[n1.ID]
	h.mu.RUnlock()
	ac1.writeGate <- struct{}{}
	released := false
	releaseGate := func() {
		if !released {
			released = true
			<-ac1.writeGate
		}
	}
	defer releaseGate()

	// Start PushConfigSync AND handleCurrentAgentFrame(MsgTrafficReport) queued behind ac1.writeGate.
	syncDone := make(chan error, 1)
	go func() {
		syncDone <- h.PushConfigSync(ctx, n1.ID)
	}()
	trEnv, _ := protocol.NewEnvelope(protocol.MsgTrafficReport, "tr-ao1", protocol.TrafficReportPayload{
		NodeID:     n1.ID,
		XrayBootID: "boot-ao1",
		Seq:        1,
		BatchID:    "batch-ao1",
		StatDate:   time.Now().UTC().Format(time.DateOnly),
	})
	trDone := make(chan error, 1)
	go func() {
		trDone <- h.handleCurrentAgentFrame(ctx, ac1, trEnv)
	}()
	// Give both goroutines a moment to park on ac1.writeGate.
	time.Sleep(30 * time.Millisecond)

	// 1. PurgeProbeHistory MUST acquire agentStoreMu.Lock() immediately without waiting on ac1.writeGate!
	purgeDone := make(chan error, 1)
	go func() {
		_, perr := h.PurgeProbeHistory(ctx)
		purgeDone <- perr
	}()
	select {
	case perr := <-purgeDone:
		if perr != nil {
			t.Fatalf("PurgeProbeHistory failed: %v", perr)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("A-O1 failed: PurgeProbeHistory blocked behind stalled agent writeGate")
	}

	// 2. RemoveNode(n2) MUST acquire agentStoreMu.Lock() immediately while n1's writeGate is still stalled!
	remDone := make(chan error, 1)
	go func() {
		remDone <- h.RemoveNode(n2.ID, func() error {
			return st.DB().Delete(&store.Node{}, n2.ID).Error
		})
	}()
	select {
	case rerr := <-remDone:
		if rerr != nil {
			t.Fatalf("RemoveNode failed: %v", rerr)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("A-O1 failed: RemoveNode blocked behind stalled peer agent writeGate")
	}

	// 3. PauseAgentsForRestore() MUST acquire agentStoreMu.Lock() immediately AND wake queued writers with errAgentRetired!
	pauseDone := make(chan func(), 1)
	go func() {
		pauseDone <- h.PauseAgentsForRestore()
	}()
	select {
	case resume := <-pauseDone:
		resume()
	case <-time.After(500 * time.Millisecond):
		t.Fatal("A-O1 failed: PauseAgentsForRestore blocked behind stalled agent writeGate")
	}

	select {
	case err := <-syncDone:
		if !errors.Is(err, errAgentRetired) {
			t.Fatalf("expected queued PushConfigSync to exit with errAgentRetired, got %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("queued PushConfigSync did not wake on PauseAgentsForRestore")
	}
	select {
	case err := <-trDone:
		if !errors.Is(err, errAgentRetired) {
			t.Fatalf("expected queued MsgTrafficReport to exit with errAgentRetired, got %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("queued MsgTrafficReport did not wake on PauseAgentsForRestore")
	}
}
