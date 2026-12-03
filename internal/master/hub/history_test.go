package hub

import (
	"context"
	"math"
	"testing"
	"time"

	"w-ui/internal/master/store"
)

func TestBuildProbeHistorySQLDownsamplingAndSLAP95Jitter(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Minute)
	node := store.Node{
		Name:          "sla-test-node",
		RegionCode:    "JP",
		PublicVisible: true,
		CreatedAt:     now.Add(-10 * time.Minute),
	}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	var tgt store.ProbeTarget
	if err := st.DB().Where("enabled = ?", true).Order("id asc").First(&tgt).Error; err != nil {
		t.Fatalf("find default target: %v", err)
	}

	// Insert 8 minute metrics rows over last 10 minutes (~80-90% SLA).
	for i := 1; i <= 8; i++ {
		ts := now.Add(-time.Duration(i) * time.Minute)
		rec := store.NodeMetricsHistory{
			NodeID:     node.ID,
			SampledAt:  ts,
			CPUPct:     float64(10 + i*2),
			MemPct:     40.0,
			DiskPct:    25.0,
			NetUpBps:   1000 * int64(i),
			NetDownBps: 2000 * int64(i),
		}
		if err := st.DB().Create(&rec).Error; err != nil {
			t.Fatalf("insert metrics: %v", err)
		}
	}

	// Insert deterministic latency samples: [20, 24, 22, 26, 100] + 1 lost (-1)
	// Diffs: |24-20|=4, |22-24|=2, |26-22|=4, |100-26|=74 -> jitter = (4+2+4+74)/4 = 21.0
	// P95 of 5 sorted [20, 22, 24, 26, 100]: ceil(0.95*5)-1 = 4 -> 100.0
	rtts := []float64{20, 24, 22, 26, 100, -1}
	for i, rtt := range rtts {
		rec := store.NodeLatencyLog{
			NodeID:    node.ID,
			TargetID:  tgt.ID,
			RTTMs:     rtt,
			LossRate:  0,
			SampledAt: now.Add(-time.Duration(len(rtts)-i) * 20 * time.Second),
		}
		if err := st.DB().Create(&rec).Error; err != nil {
			t.Fatalf("insert latency: %v", err)
		}
	}

	h := NewHub(st)
	resp, err := h.BuildProbeHistory(ctx, node.ID, "1h")
	if err != nil {
		t.Fatalf("BuildProbeHistory: %v", err)
	}
	if len(resp.Points) == 0 {
		t.Fatalf("expected SQL-downsampled hardware points, got 0")
	}
	if resp.SLA == nil {
		t.Fatalf("expected SLA summary")
	}
	if resp.SLA.Uptime24hPct <= 50 || resp.SLA.Uptime24hPct > 100 {
		t.Fatalf("unexpected 24h SLA uptime: %.2f", resp.SLA.Uptime24hPct)
	}
	if len(resp.Carriers) == 0 {
		t.Fatalf("expected carrier series, got 0")
	}
	c0 := resp.Carriers[0]
	if math.Abs(c0.P95Ms-100.0) > 0.2 {
		t.Fatalf("expected P95Ms=100.0, got %.1f", c0.P95Ms)
	}
	if math.Abs(c0.JitterMs-21.0) > 0.2 {
		t.Fatalf("expected JitterMs=21.0, got %.1f", c0.JitterMs)
	}
	if c0.LossPctOverall < 15.0 || c0.LossPctOverall > 18.0 {
		t.Fatalf("expected ~16.7%% loss, got %.1f%%", c0.LossPctOverall)
	}
}
