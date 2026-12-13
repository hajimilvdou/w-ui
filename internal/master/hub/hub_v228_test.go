package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"w-ui/internal/master/store"
	"w-ui/internal/testutil"
	"w-ui/pkg/protocol"
)

func TestAgentRegisterSlowBodyDoesNotBlockPauseAgentsForRestore(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_v228.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	oldTok := "install-token-before-restore"
	newTok := "install-token-after-restore"
	node := store.Node{
		Name:             "slow-reg-node",
		InstallTokenHash: protocol.HashToken(oldTok),
		HasIPv4:          true,
	}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}

	h := NewHub(st)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer srv.Close()

	// Start a slow POST /ws/agent/register whose body pauses mid-stream.
	pr, pw := io.Pipe()
	reqStarted := make(chan struct{})
	regDone := make(chan int, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/ws/agent/register", pr)
		req.Header.Set("Content-Type", "application/json")
		close(reqStarted)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			regDone <- -1
			return
		}
		_ = resp.Body.Close()
		regDone <- resp.StatusCode
	}()

	<-reqStarted
	// Write partial JSON so the HTTP handler has entered handleAgentRegister and is waiting on Decode().
	_, _ = pw.Write([]byte(`{"install_token":`))
	time.Sleep(40 * time.Millisecond)

	// PauseAgentsForRestore MUST acquire the write lock immediately without waiting for the slow body!
	paused := make(chan func(), 1)
	go func() {
		paused <- h.PauseAgentsForRestore()
	}()
	var unlock func()
	select {
	case unlock = <-paused:
	case <-time.After(1 * time.Second):
		_ = pw.Close()
		t.Fatal("PauseAgentsForRestore blocked on slow register request body!")
	}

	// Simulate DB cutover changing the node's install token while paused.
	if err := st.DB().Model(&store.Node{}).Where("id = ?", node.ID).
		Update("install_token_hash", protocol.HashToken(newTok)).Error; err != nil {
		unlock()
		_ = pw.Close()
		t.Fatal(err)
	}

	// Finish the slow body using the OLD token while still paused; it should wait for unlock, then get 404.
	_, _ = pw.Write([]byte(`"` + oldTok + `"}`))
	_ = pw.Close()

	select {
	case code := <-regDone:
		unlock()
		t.Fatalf("register should wait until restore unlock finishes, got early status %d", code)
	case <-time.After(60 * time.Millisecond):
	}
	unlock()

	if code := <-regDone; code != http.StatusNotFound {
		t.Fatalf("expected old token rejected with 404 after restore, got %d", code)
	}

	// Concurrent registrations with the NEW one-time token must succeed at most once.
	var wg sync.WaitGroup
	var okCount, failCount int
	var mu sync.Mutex
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			payload, _ := json.Marshal(protocol.RegisterRequest{InstallToken: newTok, HasIPv4: true})
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/ws/agent/register", io.NopCloser(
				func() io.Reader { r, w := io.Pipe(); go func() { _, _ = w.Write(payload); _ = w.Close() }(); return r }(),
			))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			_ = resp.Body.Close()
			mu.Lock()
			if resp.StatusCode == http.StatusOK {
				okCount++
			} else if resp.StatusCode == http.StatusNotFound {
				failCount++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if okCount != 1 || failCount != 3 {
		t.Fatalf("expected one-time token consumed once (ok=1, 404=3), got ok=%d 404=%d", okCount, failCount)
	}
}

func TestHandleUserDeltaAckLoggedCleanly(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "hub_ack.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	h := NewHub(st)
	ac := &agentConn{nodeID: 7}
	env, err := protocol.NewEnvelope(protocol.MsgUserDeltaAck, "d-ack-1", protocol.UserDeltaAckPayload{
		UserID: 42,
		OK:     false,
		Error:  "disk full",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.handleAgentFrame(context.Background(), ac, env); err != nil {
		t.Fatalf("expected MsgUserDeltaAck handled without disconnecting agent, got %v", err)
	}
}

func TestBuildNodeConfigPerInboundPlanACLCachingParity(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(testutil.TempDir(t), "hub_o02.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	nTransit := store.Node{Name: "hk-transit", Secret: "sec-1", HasIPv4: true}
	nLanding := store.Node{Name: "jp-landing", Secret: "sec-2", HasIPv4: true}
	st.DB().Create(&nTransit)
	st.DB().Create(&nLanding)

	inbA := store.Inbound{NodeID: nLanding.ID, Tag: "inb-a", Name: "A", Protocol: "vless", ListenPort: 10001, TagsJSON: `["vip"]`, Enabled: true}
	inbB := store.Inbound{NodeID: nLanding.ID, Tag: "inb-b", Name: "B", Protocol: "vless", ListenPort: 10002, TagsJSON: `["free"]`, Enabled: true}
	inbC := store.Inbound{NodeID: nLanding.ID, Tag: "inb-c", Name: "C", Protocol: "vless", ListenPort: 10003, TagsJSON: `["none"]`, Enabled: true}
	inbTransit := store.Inbound{NodeID: nTransit.ID, Tag: "inb-t", Name: "T", Protocol: "vless", ListenPort: 10004, Enabled: true}
	st.DB().Create(&inbA)
	st.DB().Create(&inbB)
	st.DB().Create(&inbC)
	st.DB().Create(&inbTransit)

	// Server-side chain route targeting inbB as landing inbound => bridge user 0 must be appended to inbB only.
	st.DB().Create(&store.ChainRoute{
		Name:             "bridge-1",
		ChainType:        "node_to_node",
		DeliveryMode:     "server_xray",
		TransitNodeID:    nTransit.ID,
		TransitInboundID: inbTransit.ID,
		LandingNodeID:    nLanding.ID,
		LandingInboundID: inbB.ID,
		Enabled:          true,
	})

	pVIP := store.Plan{Name: "VIP", NodeTagsJSON: `["vip"]`}
	pFree := store.Plan{Name: "Free", NodeTagsJSON: `["free"]`}
	st.DB().Create(&pVIP)
	st.DB().Create(&pFree)

	u1 := store.User{Username: "vip1", PasswordHash: "x", UUID: "u1", SubToken: "s1", PlanID: pVIP.ID, Enabled: true}
	u2 := store.User{Username: "vip2-blocked", PasswordHash: "x", UUID: "u2", SubToken: "s2", PlanID: pVIP.ID, Enabled: false}
	u3 := store.User{Username: "vip3", PasswordHash: "x", UUID: "u3", SubToken: "s3", PlanID: pVIP.ID, Enabled: true}
	u4 := store.User{Username: "free1", PasswordHash: "x", UUID: "u4", SubToken: "s4", PlanID: pFree.ID, Enabled: true}
	st.DB().Create(&u1)
	st.DB().Create(&u2)
	st.DB().Model(&store.User{}).Where("id = ?", u2.ID).Update("enabled", false)
	st.DB().Create(&u3)
	st.DB().Create(&u4)

	// --- 同一授权组合应复用列表，但只有实际落地入站可以包含桥接用户 ---
	for _, src := range []store.Inbound{inbA, inbB} {
		entry := store.Inbound{NodeID: nLanding.ID, Tag: src.Tag + "-copy", Name: src.Name + "-copy",
			Protocol: "offline", TLSMode: "none", TagsJSON: src.TagsJSON, ListenPort: src.ListenPort + 10, Enabled: true}
		if err := st.DB().Create(&entry).Error; err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := BuildNodeConfig(ctx, st, nLanding.ID)
	if err != nil {
		t.Fatalf("BuildNodeConfig: %v", err)
	}
	byTag := make(map[string][]uint, len(cfg.Inbounds))
	for _, inb := range cfg.Inbounds {
		byTag[inb.Tag] = inb.UserIDs
	}

	if !slices.Equal(byTag["inb-a"], []uint{u1.ID, u3.ID}) {
		t.Fatalf("expected inb-a=[%d %d], got %#v", u1.ID, u3.ID, byTag["inb-a"])
	}
	if !slices.Equal(byTag["inb-b"], []uint{u4.ID, 0}) {
		t.Fatalf("expected inb-b=[%d 0], got %#v", u4.ID, byTag["inb-b"])
	}
	if byTag["inb-c"] == nil || len(byTag["inb-c"]) != 0 {
		t.Fatalf("expected non-nil empty slice on inb-c, got %#v", byTag["inb-c"])
	}
	if !slices.Equal(byTag["inb-a-copy"], byTag["inb-a"]) || !slices.Equal(byTag["inb-b-copy"], []uint{u4.ID}) {
		t.Fatal("同套餐授权或桥接用户范围错误")
	}
	for _, quota := range []bool{false, true} {
		for _, shared := range []bool{false, true} {
			ac := &agentConn{quotaGroups: quota, inboundGroups: shared}
			h := &Hub{agents: map[uint]*agentConn{ac.nodeID: ac}}
			env, err := h.configFrame(ac, "offline", cfg)
			if err != nil || bytes.Contains(env.Payload, []byte(`"inbound_user_groups"`)) != shared {
				t.Fatalf("节点能力与下发格式不一致 %v", err)
			}
			var decoded protocol.ConfigSyncPayload
			if err := json.Unmarshal(env.Payload, &decoded); err != nil || len(decoded.Inbounds) != len(byTag) {
				t.Fatalf("配置解码失败 %v", err)
			}
			for _, inb := range decoded.Inbounds {
				if inb.UserIDs == nil || !slices.Equal(inb.UserIDs, byTag[inb.Tag]) {
					t.Fatalf("入站 %s 授权范围变化", inb.Tag)
				}
			}
		}
	}
}
