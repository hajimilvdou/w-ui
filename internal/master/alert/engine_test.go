package alert

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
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
