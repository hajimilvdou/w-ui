package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestY07FutureAndMalformedStatDateClampedToMasterUTCToday(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "y07.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := Node{Name: "clock-skew-node", TrafficMultiplier: 1.0, HasIPv4: true}
	st.DB().Create(&node)
	plan := Plan{Name: "P10K", TrafficLimitBytes: 10_000, TrafficCalcMode: "both"}
	st.DB().Create(&plan)
	user := User{
		Username:          "alice-y07",
		PasswordHash:      "x",
		UUID:              "uuid-y07-alice",
		SubToken:          "tok-y07-alice",
		PlanID:            plan.ID,
		Enabled:           true,
		QuotaResetUTCDate: "2026-08-10",
	}
	st.DB().Create(&user)

	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
	today := now.Format(time.DateOnly) // "2026-08-15"

	ingest := func(seq int64, batchID, statDate string, bytes int64) *IngestTrafficResult {
		t.Helper()
		res, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
			NodeID:         node.ID,
			XrayBootID:     "boot-y07",
			Seq:            seq,
			BatchID:        batchID,
			StatDate:   statDate,
			ProxyBytes: bytes,
			UserDeltas: []protocol.UserTrafficDelta{
				{UserID: user.ID, InboundID: 1, UpBytes: bytes / 2, DownBytes: bytes - bytes/2},
			},
		}, now)
		if err != nil {
			t.Fatalf("ingest %s (%s) failed: %v", batchID, statDate, err)
		}
		return res
	}

	// 1. Valid past date BEFORE user's quota_reset_utc_date -> stays on 2026-08-05, does NOT bill current cycle.
	ingest(1, "b-past-pre-reset", "2026-08-05", 200)
	// 2. Valid past date AFTER user's quota_reset_utc_date -> stays on 2026-08-12, DOES bill current cycle (+300).
	ingest(2, "b-past-in-cycle", "2026-08-12", 300)
	// 3. Today -> stays on 2026-08-15 (+400).
	ingest(3, "b-today", today, 400)
	// 4. Future date (Agent clock ahead of Master!) -> MUST clamp to Master UTC today (+500).
	ingest(4, "b-future", "2026-08-16", 500)
	// 5. Malformed date -> MUST clamp to Master UTC today (+600).
	ingest(5, "b-malformed", "not-a-date", 600)

	// Verify user.TrafficUsedBytes = 300 + 400 + 500 + 600 = 1800 (pre-reset 200 excluded).
	var refreshed User
	st.DB().First(&refreshed, user.ID)
	if refreshed.TrafficUsedBytes != 1800 {
		t.Fatalf("expected TrafficUsedBytes=1800, got %d", refreshed.TrafficUsedBytes)
	}

	// Verify ZERO future-date rows exist in either traffic_dailies or node_traffic_dailies!
	var futureUserRows, futureNodeRows int64
	st.DB().Model(&TrafficDaily{}).Where("stat_date > ?", today).Count(&futureUserRows)
	st.DB().Model(&NodeTrafficDaily{}).Where("stat_date > ?", today).Count(&futureNodeRows)
	if futureUserRows != 0 || futureNodeRows != 0 {
		t.Fatalf("Y07 failed: future date rows leaked (user=%d node=%d)", futureUserRows, futureNodeRows)
	}

	// Verify exact per-date buckets in traffic_dailies.
	var rows []TrafficDaily
	st.DB().Where("user_id = ?", user.ID).Order("stat_date asc").Find(&rows)
	byDate := map[string]int64{}
	for _, r := range rows {
		byDate[r.StatDate] += r.BilledBytes
	}
	if byDate["2026-08-05"] != 200 {
		t.Fatalf("expected 2026-08-05=200, got %+v", byDate)
	}
	if byDate["2026-08-12"] != 300 {
		t.Fatalf("expected 2026-08-12=300, got %+v", byDate)
	}
	if byDate[today] != 1500 { // 400 (today) + 500 (future clamped) + 600 (malformed clamped)
		t.Fatalf("expected %s=1500, got %+v", today, byDate)
	}

	// Verify current-cycle sum (stat_date >= quota_reset_utc_date AND stat_date <= today) matches TrafficUsedBytes 1:1!
	var cycleSum int64
	st.DB().Model(&TrafficDaily{}).
		Select("COALESCE(SUM(billed_bytes), 0)").
		Where("user_id = ? AND stat_date >= ? AND stat_date <= ?", user.ID, user.QuotaResetUTCDate, today).
		Scan(&cycleSum)
	if cycleSum != refreshed.TrafficUsedBytes {
		t.Fatalf("Y07 parity mismatch: cycle daily sum=%d != TrafficUsedBytes=%d", cycleSum, refreshed.TrafficUsedBytes)
	}

	// Verify NodeTrafficDaily clamped the future & malformed batches to today as well.
	var nodeToday NodeTrafficDaily
	if err := st.DB().Where("node_id = ? AND stat_date = ?", node.ID, today).First(&nodeToday).Error; err != nil {
		t.Fatalf("query node today row: %v", err)
	}
	if nodeToday.ProxyTotalBytes != 1500 {
		t.Fatalf("expected node today ProxyTotalBytes=1500, got %d", nodeToday.ProxyTotalBytes)
	}

	// 6. Duplicate replay of future batch remains idempotent (billed once, no new rows).
	resDup := ingest(4, "b-future", "2026-08-16", 500)
	if !resDup.Duplicate {
		t.Fatal("expected duplicate replay to return Duplicate=true")
	}
	st.DB().First(&refreshed, user.ID)
	if refreshed.TrafficUsedBytes != 1800 {
		t.Fatalf("duplicate replay double-billed user: %d", refreshed.TrafficUsedBytes)
	}
}
