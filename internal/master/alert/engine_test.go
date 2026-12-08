package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestAlertEngineWebhookTestAndExpiry(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var mu sync.Mutex
	var received []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		received = append(received, m)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	h := hub.NewHub(st)
	eng := NewEngine(st, h)

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Channels.Webhook = WebhookChannel{
		Enabled: true,
		URL:     srv.URL,
		Method:  "POST",
	}
	if err := SaveConfig(context.Background(), st, cfg); err != nil {
		t.Fatal(err)
	}

	// 1. Verify SendTest dispatches cleanly and logs AlertEvent.
	res := eng.SendTest(context.Background(), "webhook", cfg)
	if len(res) != 1 || !res[0].OK {
		t.Fatalf("expected webhook test OK, got %+v", res)
	}

	// 2. Verify VPS Expiry alert triggers once per day and deduplicates on second pass.
	exp := time.Now().UTC().Add(48 * time.Hour)
	node := store.Node{
		Name:            "jp-tokyo-01",
		RegionCode:      "JP",
		BillingExpireAt: &exp,
		PublicVisible:   true,
	}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	eng.EvaluateOnce(context.Background(), now)
	eng.EvaluateOnce(context.Background(), now.Add(30*time.Second))

	mu.Lock()
	gotCount := len(received)
	mu.Unlock()
	if gotCount != 2 { // 1 test + 1 deduped expiry alert
		t.Fatalf("expected 2 total webhook deliveries (1 test + 1 expiry), got %d", gotCount)
	}

	var evCount int64
	st.DB().Model(&store.AlertEvent{}).Count(&evCount)
	if evCount != 2 {
		t.Fatalf("expected 2 AlertEvent rows persisted, got %d", evCount)
	}
}

func TestYO1AlertEngineOfflineRecoveryAndResourceParity(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var events []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		events = append(events, m)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	h := hub.NewHub(st)
	eng := NewEngine(st, h)

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Channels.Webhook = WebhookChannel{Enabled: true, URL: srv.URL, Method: "POST"}
	cfg.Rules.OfflineEnabled = true
	cfg.Rules.OfflineGraceSec = 30
	cfg.Rules.NotifyRecovery = true
	cfg.Rules.ResourceEnabled = true
	cfg.Rules.CPUThreshold = 80
	cfg.Rules.SustainSec = 30
	cfg.Rules.CooldownMin = 5
	cfg.Rules.TrafficEnabled = true
	cfg.Rules.TrafficWarnPct = 80
	if err := SaveConfig(ctx, st, cfg); err != nil {
		t.Fatal(err)
	}

	node := store.Node{
		Name:              "yo1-alert-node",
		Secret:            "sec-yo1-alert",
		RegionCode:        "US",
		PublicVisible:     true,
		HasIPv4:           true,
		MonthlyQuotaBytes: 1000,
		TrafficCalcMode:   "both",
		QuotaResetDay:     1,
	}
	st.DB().Create(&node)
	// Seed 900 bytes traffic today (>= 80% warning threshold).
	now := time.Now().UTC().Truncate(time.Second)
	st.DB().Create(&store.NodeTrafficDaily{
		NodeID:        node.ID,
		StatDate:      now.Format("2006-01-02"),
		NICRxBytes:    450,
		NICTxBytes:    450,
		NICTotalBytes: 900,
	})

	// Connect real WS agent and push high CPU (92%) so AlertSnapshot sees Online=true + CPUPercent=92.
	hubSrv := httptest.NewServer(http.HandlerFunc(h.ServeAgentHTTP))
	defer hubSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(hubSrv.URL, "http") + "/ws/agent"
	dialAgent := func() *websocket.Conn {
		ts := time.Now().UTC().Unix()
		hdr := http.Header{}
		hdr.Set(protocol.HeaderNodeID, fmt.Sprintf("%d", node.ID))
		hdr.Set(protocol.HeaderTimestamp, fmt.Sprintf("%d", ts))
		hdr.Set(protocol.HeaderSignature, protocol.SignHandshake(node.ID, ts, node.Secret))
		c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
		if err != nil {
			t.Fatalf("dial agent: %v", err)
		}
		return c
	}

	c1 := dialAgent()
	tpEnv, _ := protocol.NewEnvelope(protocol.MsgTelemetryPush, "", protocol.TelemetryPushPayload{
		CPUPercent: 92.0, Load1: 1.5, MemUsed: 1000, MemTotal: 8000, DiskUsed: 1000, DiskTotal: 8000,
	})
	_ = wsjson.Write(ctx, c1, tpEnv)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if snap := h.AlertSnapshot()[node.ID]; snap.Online && snap.CPUPercent >= 90 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 1. Online + high CPU sustained + traffic 90%: fires traffic + resource alerts.
	eng.EvaluateOnce(ctx, now)
	eng.EvaluateOnce(ctx, now.Add(40*time.Second))

	// 2. Disconnect agent -> wait offline -> fires offline alert after grace window.
	_ = c1.CloseNow()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && h.IsNodeOnline(node.ID) {
		time.Sleep(15 * time.Millisecond)
	}
	tOff := time.Now().UTC().Add(5 * time.Second)
	eng.EvaluateOnce(ctx, tOff)
	eng.EvaluateOnce(ctx, tOff.Add(40*time.Second))

	// 3. Reconnect agent -> fires recovery alert.
	c2 := dialAgent()
	defer func() { _ = c2.CloseNow() }()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !h.IsNodeOnline(node.ID) {
		time.Sleep(15 * time.Millisecond)
	}
	eng.EvaluateOnce(ctx, tOff.Add(50*time.Second))

	mu.Lock()
	gotRules := make(map[string]int)
	for _, ev := range events {
		if rule, ok := ev["rule"].(string); ok {
			gotRules[rule]++
		}
	}
	mu.Unlock()
	for _, wantRule := range []string{"traffic", "resource", "offline", "recovery"} {
		if gotRules[wantRule] < 1 {
			t.Fatalf("Y-O1 alert parity missing %q rule; got=%+v", wantRule, gotRules)
		}
	}
}

