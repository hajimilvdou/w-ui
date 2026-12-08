package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

func TestB02PerNodePushTimeoutPreventsSlowAgentStarvation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_b02.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	plan := store.Plan{Name: "Plan-B02"}
	st.DB().Create(&plan)
	user := store.User{
		Username: "alice-b02", PasswordHash: "x", UUID: "uuid-b02-u1", SubToken: "tok-b02-u1",
		PlanID: plan.ID, Enabled: true,
	}
	st.DB().Create(&user)

	h := NewHub(st)
	h.pushTimeout = 150 * time.Millisecond

	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	const totalNodes = 18 // >16 forEachAgent wave AND >8 BroadcastConfigSync wave
	nodes := make([]store.Node, totalNodes)
	frameChs := make([]chan protocol.Envelope, totalNodes)

	for i := 0; i < totalNodes; i++ {
		nodes[i] = store.Node{
			Name: fmt.Sprintf("node-b02-%02d", i+1), Secret: fmt.Sprintf("sec-b02-%02d", i+1), HasIPv4: true,
		}
		st.DB().Create(&nodes[i])
		inb := store.Inbound{
			NodeID: nodes[i].ID, Tag: fmt.Sprintf("vless-b02-%02d", i+1), Name: "V", Protocol: "vless",
			ListenPort: 22000 + i, Enabled: true,
		}
		st.DB().Create(&inb)

		conn := dialTestAgent(t, ctx, wsURL, nodes[i].ID, nodes[i].Secret)
		ch := make(chan protocol.Envelope, 16)
		frameChs[i] = ch
		go func(out chan protocol.Envelope) {
			for {
				var env protocol.Envelope
				if err := wsjson.Read(ctx, conn, &env); err != nil {
					return
				}
				out <- env
			}
		}(ch)
		// Drain initial ConfigSync.
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("node %d timed out waiting for initial ConfigSync", nodes[i].ID)
		}
	}

	// Block node 0's writeGate past its per-node timeout (150ms) so wave 1 encounters a slow agent.
	h.mu.RLock()
	slowAC := h.agents[nodes[0].ID]
	h.mu.RUnlock()
	slowAC.writeGate <- struct{}{}
	defer func() {
		select {
		case <-slowAC.writeGate:
		default:
		}
	}()

	// 1. PushPlanScopedUserDelta: all remaining 17 nodes (including wave 2!) MUST still receive their delta.
	h.PushPlanScopedUserDelta(context.Background(), &user)
	for i := 1; i < totalNodes; i++ {
		select {
		case env := <-frameChs[i]:
			if env.Type != protocol.MsgUserDelta {
				t.Fatalf("node %d expected MsgUserDelta, got %s", nodes[i].ID, env.Type)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("B02 failed: node %d starved behind slow agent during PushPlanScopedUserDelta", nodes[i].ID)
		}
	}

	// 2. BroadcastConfigSync: all remaining 17 nodes (across 3 waves of 8!) MUST still receive MsgConfigSync.
	h.BroadcastConfigSync(context.Background())
	for i := 1; i < totalNodes; i++ {
		select {
		case env := <-frameChs[i]:
			if env.Type != protocol.MsgConfigSync {
				t.Fatalf("node %d expected MsgConfigSync, got %s", nodes[i].ID, env.Type)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("B02 failed: node %d starved behind slow agent during BroadcastConfigSync", nodes[i].ID)
		}
	}
}

func TestB04BuildNodeConfigFailsClosedOnInvalidChain(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_b04.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	n1 := store.Node{Name: "transit-b04", Secret: "s1", HasIPv4: true}
	n2 := store.Node{Name: "landing-b04", Secret: "s2", PublicIPv4: "203.0.113.20", HasIPv4: true}
	n3 := store.Node{Name: "other-b04", Secret: "s3", PublicIPv4: "203.0.113.30", HasIPv4: true}
	st.DB().Create(&n1)
	st.DB().Create(&n2)
	st.DB().Create(&n3)

	inbT := store.Inbound{NodeID: n1.ID, Tag: "t-b04", Name: "T", Protocol: "vless", ListenPort: 23001, Enabled: true}
	inbL := store.Inbound{NodeID: n2.ID, Tag: "l-b04", Name: "L", Protocol: "vless", ListenPort: 23002, Enabled: true}
	st.DB().Create(&inbT)
	st.DB().Create(&inbL)

	ch := store.ChainRoute{
		Name: "ch-b04", ChainType: "node_to_node", DeliveryMode: "server_xray",
		TransitNodeID: n1.ID, TransitInboundID: inbT.ID,
		LandingNodeID: n2.ID, LandingInboundID: inbL.ID, Enabled: true,
	}
	st.DB().Create(&ch)

	// Valid chain builds cleanly.
	if cfg, err := BuildNodeConfig(ctx, st, n1.ID); err != nil || len(cfg.ChainOutbounds) != 1 {
		t.Fatalf("valid chain should build cleanly, err=%v chains=%d", err, len(cfg.ChainOutbounds))
	}

	// 1. Disabled landing inbound -> MUST fail closed with chain ID in error!
	st.DB().Model(&store.Inbound{}).Where("id = ?", inbL.ID).Update("enabled", false)
	if _, err := BuildNodeConfig(ctx, st, n1.ID); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d", ch.ID)) {
		t.Fatalf("B04 failed: disabled landing inbound must return error with chain ID, got %v", err)
	}

	// 2. Re-enable landing inbound, mismatch landing_node_id -> MUST fail closed!
	st.DB().Model(&store.Inbound{}).Where("id = ?", inbL.ID).Update("enabled", true)
	st.DB().Model(&store.ChainRoute{}).Where("id = ?", ch.ID).Update("landing_node_id", n3.ID)
	if _, err := BuildNodeConfig(ctx, st, n1.ID); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d", ch.ID)) {
		t.Fatalf("B04 failed: mismatched landing node must fail closed, got %v", err)
	}

	// 3. Invalid external socks5 chain -> MUST fail closed!
	st.DB().Model(&store.ChainRoute{}).Where("id = ?", ch.ID).Updates(map[string]any{
		"chain_type": "node_to_socks5", "exit_host": "", "exit_port": 0,
	})
	if _, err := BuildNodeConfig(ctx, st, n1.ID); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d", ch.ID)) {
		t.Fatalf("B04 failed: invalid external chain must fail closed, got %v", err)
	}

	// 4. Unsupported chain type -> MUST fail closed!
	st.DB().Model(&store.ChainRoute{}).Where("id = ?", ch.ID).Update("chain_type", "bogus_type")
	if _, err := BuildNodeConfig(ctx, st, n1.ID); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d", ch.ID)) {
		t.Fatalf("B04 failed: unsupported chain type must fail closed, got %v", err)
	}

	// 5. Explicitly disabling the broken chain restores sync!
	st.DB().Model(&store.ChainRoute{}).Where("id = ?", ch.ID).Update("enabled", false)
	if cfg, err := BuildNodeConfig(ctx, st, n1.ID); err != nil || len(cfg.ChainOutbounds) != 0 {
		t.Fatalf("B04 failed: disabling broken chain should restore sync, err=%v", err)
	}

	// 6. Re-enable broken chain, disable transit inbound -> listener offlined safely!
	st.DB().Model(&store.ChainRoute{}).Where("id = ?", ch.ID).Update("enabled", true)
	st.DB().Model(&store.Inbound{}).Where("id = ?", inbT.ID).Update("enabled", false)
	if cfg, err := BuildNodeConfig(ctx, st, n1.ID); err != nil || len(cfg.Inbounds) != 0 {
		t.Fatalf("B04 failed: disabling transit inbound should still succeed cleanly, err=%v", err)
	}
}

func TestB06EnsurePersistedInboundTLSCAS(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_b06.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "node-b06", Secret: "sec-b06", HasIPv4: true}
	st.DB().Create(&node)
	inb := store.Inbound{
		NodeID: node.ID, Tag: "reality-b06", Name: "R", Protocol: "vless",
		ListenPort: 24001, TLSMode: "reality", SNIOrDomain: "aws.amazon.com",
		SettingsJSON: "{}", Enabled: true,
	}
	st.DB().Create(&inb)

	// 1. Inject DB error during TLS persistence -> BuildNodeConfig MUST fail (never emit unpersisted keys).
	var failWrite atomic.Bool
	failWrite.Store(true)
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:b06_fail_tls", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "inbounds" && failWrite.Load() {
			_ = tx.AddError(errors.New("disk full during tls save"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildNodeConfig(ctx, st, node.ID); err == nil {
		t.Fatal("B06 failed: BuildNodeConfig must return error when auto-TLS DB persistence fails")
	}
	failWrite.Store(false)

	// 2. Concurrent conflict: pause build #1 right before its CAS Update while build #2 commits keys first.
	enteredUpdate := make(chan struct{})
	releaseUpdate := make(chan struct{})
	var pauseFirst atomic.Bool
	pauseFirst.Store(true)
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:b06_pause_first", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "inbounds" && pauseFirst.CompareAndSwap(true, false) {
			close(enteredUpdate)
			<-releaseUpdate
		}
	}); err != nil {
		t.Fatal(err)
	}

	var err1 error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err1 = BuildNodeConfig(ctx, st, node.ID)
	}()
	<-enteredUpdate

	// Build #2 runs and commits its generated REALITY keypair cleanly.
	cfg2, err2 := BuildNodeConfig(ctx, st, node.ID)
	if err2 != nil {
		t.Fatalf("second concurrent BuildNodeConfig failed: %v", err2)
	}
	close(releaseUpdate)
	wg.Wait()

	if err1 == nil {
		t.Fatal("B06 failed: conflicting first BuildNodeConfig must fail CAS instead of overwriting persisted keys")
	}
	var persisted store.Inbound
	st.ReadDB().First(&persisted, inb.ID)
	if string(cfg2.Inbounds[0].SettingsJSON) != persisted.SettingsJSON {
		t.Fatalf("B06 failed: published SettingsJSON mismatch with SQLite: published=%s db=%s",
			string(cfg2.Inbounds[0].SettingsJSON), persisted.SettingsJSON)
	}

	// Retry BuildNodeConfig after conflict succeeds with the exact persisted keypair.
	cfg3, err3 := BuildNodeConfig(ctx, st, node.ID)
	if err3 != nil || string(cfg3.Inbounds[0].SettingsJSON) != persisted.SettingsJSON {
		t.Fatalf("retry BuildNodeConfig mismatch: err=%v settings=%s", err3, string(cfg3.Inbounds[0].SettingsJSON))
	}
}

func TestB11InitialPushFailureClosesSessionAndRetiresOldConn(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_b11.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := store.Node{Name: "node-b11", Secret: "sec-b11", HasIPv4: true}
	st.DB().Create(&node)
	inb := store.Inbound{
		NodeID: node.ID, Tag: "vless-b11", Name: "V", Protocol: "vless", ListenPort: 25001, Enabled: true,
	}
	st.DB().Create(&inb)

	// Fail ONLY the first inbounds query during initial handshake config build.
	var failFirst atomic.Bool
	failFirst.Store(true)
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test:b11_fail_first_sync", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "inbounds" && failFirst.CompareAndSwap(true, false) {
			_ = tx.AddError(errors.New("transient read failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	// 1. First connection MUST be closed by Master instead of hanging online without config!
	conn1 := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	var env protocol.Envelope
	readErr := wsjson.Read(readCtx, conn1, &env)
	cancel()
	if readErr == nil {
		t.Fatalf("B11 failed: expected first session to close on initial BuildNodeConfig failure, got frame %+v", env)
	}
	_ = conn1.CloseNow()

	// 2. Second connection (reconnect) succeeds and immediately receives MsgConfigSync.
	conn2 := dialTestAgent(t, ctx, wsURL, node.ID, node.Secret)
	defer func() { _ = conn2.CloseNow() }()
	readCtx2, cancel2 := context.WithTimeout(ctx, 2*time.Second)
	defer cancel2()
	if err := wsjson.Read(readCtx2, conn2, &env); err != nil || env.Type != protocol.MsgConfigSync {
		t.Fatalf("B11 failed: reconnect should receive MsgConfigSync, err=%v type=%s", err, env.Type)
	}

	// 3. A retired/replaced agentConn calling pushConfigToAgent MUST return errAgentRetired
	//    and NEVER write a frame to conn2!
	retiredAC := &agentConn{
		nodeID:    node.ID,
		conn:      conn2,
		done:      make(chan struct{}),
		writeGate: make(chan struct{}, 1),
	}
	retiredAC.markRetired()
	if err := h.pushConfigToAgent(ctx, retiredAC); !errors.Is(err, errAgentRetired) {
		t.Fatalf("B11 failed: retired agentConn must fail with errAgentRetired, got %v", err)
	}
}

func TestBO1BatchedQuotaBlocksQueryCountAndStatuses(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_bo1.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	plan := store.Plan{Name: "Plan-BO1", TrafficLimitBytes: 1000}
	st.DB().Create(&plan)

	uOver := store.User{Username: "u-over", PasswordHash: "x", UUID: "uuid-bo1-over", SubToken: "tok-bo1-1", PlanID: plan.ID, Enabled: true, TrafficUsedBytes: 1500}
	uDisabled := store.User{Username: "u-dis", PasswordHash: "x", UUID: "uuid-bo1-dis", SubToken: "tok-bo1-2", PlanID: plan.ID, Enabled: true, TrafficUsedBytes: 1500}
	uRecovered := store.User{Username: "u-rec", PasswordHash: "x", UUID: "uuid-bo1-rec", SubToken: "tok-bo1-3", PlanID: plan.ID, Enabled: true, TrafficUsedBytes: 200}
	uMismatch := store.User{Username: "u-mis", PasswordHash: "x", UUID: "uuid-bo1-newuuid", SubToken: "tok-bo1-4", PlanID: plan.ID, Enabled: true, TrafficUsedBytes: 1500}
	st.DB().Create(&uOver)
	st.DB().Create(&uDisabled)
	st.DB().Model(&store.User{}).Where("id = ?", uDisabled.ID).Update("enabled", false)
	st.DB().Create(&uRecovered)
	st.DB().Create(&uMismatch)

	n1 := store.Node{Name: "n1-bo1", Secret: "s1-bo1", HasIPv4: true}
	n2 := store.Node{Name: "n2-bo1", Secret: "s2-bo1", HasIPv4: true}
	st.DB().Create(&n1)
	st.DB().Create(&n2)

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"

	c1 := dialTestAgent(t, ctx, wsURL, n1.ID, n1.Secret)
	defer func() { _ = c1.CloseNow() }()
	c2 := dialTestAgent(t, ctx, wsURL, n2.ID, n2.Secret)
	defer func() { _ = c2.CloseNow() }()

	// Drain initial ConfigSync from both agents.
	var initEnv protocol.Envelope
	if err := wsjson.Read(ctx, c1, &initEnv); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Read(ctx, c2, &initEnv); err != nil {
		t.Fatal(err)
	}

	var userQueries atomic.Int64
	if err := st.ReadDB().Callback().Query().Before("gorm:query").Register("test:bo1_count_user_queries", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "users" {
			userQueries.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}

	batch := []store.User{
		uOver,
		uDisabled,
		uRecovered,
		{ID: 99999, UUID: "uuid-deleted"},
		{ID: uMismatch.ID, UUID: "uuid-old-mismatch"},
	}
	h.pushCurrentQuotaBlocks(st.DB(), batch)

	// 2 Agents x 1 chunk (5 users <= 128) = exactly 2 user queries (NOT 10!).
	if got := userQueries.Load(); got != 2 {
		t.Fatalf("B-O1 failed: expected exactly 2 batched user queries across 2 agents, got %d", got)
	}

	checkAgentFrames := func(connName string, read func(*protocol.Envelope) error) {
		t.Helper()
		got := map[string]protocol.UserDeltaPayload{}
		for i := 0; i < 2; i++ {
			var env protocol.Envelope
			if err := read(&env); err != nil {
				t.Fatalf("%s frame %d read failed: %v", connName, i, err)
			}
			if env.Type != protocol.MsgUserDelta {
				t.Fatalf("%s expected MsgUserDelta, got %s", connName, env.Type)
			}
			var dp protocol.UserDeltaPayload
			_ = json.Unmarshal(env.Payload, &dp)
			got[dp.User.UUID] = dp
		}
		if d, ok := got[uOver.UUID]; !ok || d.Action != protocol.UserDeltaBlock || !d.QuotaOnly || !d.User.Enabled {
			t.Fatalf("%s expected quota-only block for uOver, got %+v", connName, got[uOver.UUID])
		}
		if d, ok := got[uDisabled.UUID]; !ok || d.Action != protocol.UserDeltaBlock || d.QuotaOnly || d.User.Enabled {
			t.Fatalf("%s expected hard block for uDisabled, got %+v", connName, got[uDisabled.UUID])
		}
	}

	checkAgentFrames("agent1", func(env *protocol.Envelope) error {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return wsjson.Read(rctx, c1, env)
	})
	checkAgentFrames("agent2", func(env *protocol.Envelope) error {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return wsjson.Read(rctx, c2, env)
	})

	// Swapped DB pointer must send 0 frames!
	h.pushCurrentQuotaBlocks(new(gorm.DB), batch)
	rctx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	var unexpected protocol.Envelope
	err = wsjson.Read(rctx, c1, &unexpected)
	cancel()
	if err == nil {
		t.Fatalf("B-O1 failed: mismatched ledgerDB must emit zero frames, got %+v", unexpected)
	}
}
