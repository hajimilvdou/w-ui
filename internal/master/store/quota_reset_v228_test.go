package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestLateCrossUTCDayReplayRespectsQuotaResetUTCDate(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "quota_v228.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := Node{Name: "n1", TrafficMultiplier: 1.0, HasIPv4: true}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	plan := Plan{Name: "P100", TrafficLimitBytes: 1000, MonthlyResetEnabled: true, ResetDay: 1}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	u := User{
		Username:     "alice",
		PasswordHash: "x",
		UUID:         "u-quota-v228",
		SubToken:     "sub-quota-v228",
		PlanID:       plan.ID,
		Enabled:      true,
	}
	if err := st.DB().Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	legacyUser := User{
		Username:     "legacy",
		PasswordHash: "x",
		UUID:         "u-legacy-v228",
		SubToken:     "sub-legacy-v228",
		PlanID:       plan.ID,
		Enabled:      true,
	}
	if err := st.DB().Create(&legacyUser).Error; err != nil {
		t.Fatal(err)
	}

	day1 := time.Date(2026, 6, 30, 23, 50, 0, 0, time.UTC)
	day2 := time.Date(2026, 7, 1, 0, 5, 0, 0, time.UTC)

	// 1. Pre-reset batch on 2026-06-30 charges 800 bytes.
	res1, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID:     node.ID,
		XrayBootID: "boot-1",
		Seq:        1,
		BatchID:    "b1",
		StatDate:   "2026-06-30",
		UserDeltas: []protocol.UserTrafficDelta{{UserID: u.ID, InboundID: 1, UpBytes: 300, DownBytes: 500}},
	}, day1)
	if err != nil || res1.Duplicate {
		t.Fatalf("batch 1 failed: res=%+v err=%v", res1, err)
	}

	// 2. Simulate quota reset on 2026-07-01.
	if err := st.DB().Model(&User{}).Where("id = ?", u.ID).Updates(map[string]any{
		"traffic_used_bytes":   0,
		"quota_reset_utc_date": "2026-07-01",
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 3. Replay a late batch from 2026-06-30 (1500 bytes, exceeding limit 1000!) arriving on 2026-07-01.
	resLate, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID:     node.ID,
		XrayBootID: "boot-1",
		Seq:        2,
		BatchID:    "b2-late",
		StatDate:   "2026-06-30",
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: u.ID, InboundID: 1, UpBytes: 500, DownBytes: 1000},
			{UserID: legacyUser.ID, InboundID: 1, UpBytes: 100, DownBytes: 100},
		},
	}, day2)
	if err != nil || resLate.Duplicate {
		t.Fatalf("late batch failed: res=%+v err=%v", resLate, err)
	}
	if len(resLate.NewlyBlockedUsers) != 0 {
		t.Fatalf("late pre-reset batch must NOT re-block reset user, got %+v", resLate.NewlyBlockedUsers)
	}

	var uAfterLate User
	st.DB().First(&uAfterLate, u.ID)
	if uAfterLate.TrafficUsedBytes != 0 {
		t.Fatalf("expected reset user TrafficUsedBytes=0 after late replay, got %d", uAfterLate.TrafficUsedBytes)
	}
	var legacyAfterLate User
	st.DB().First(&legacyAfterLate, legacyUser.ID)
	if legacyAfterLate.TrafficUsedBytes != 200 {
		t.Fatalf("expected legacy user without reset date to accrue 200 bytes, got %d", legacyAfterLate.TrafficUsedBytes)
	}

	// Historical TrafficDaily MUST still record the 2026-06-30 traffic (800 + 1500 = 2300).
	var histDay1 TrafficDaily
	if err := st.DB().Where("stat_date = ? AND user_id = ?", "2026-06-30", u.ID).First(&histDay1).Error; err != nil {
		t.Fatalf("expected historical 2026-06-30 TrafficDaily row: %v", err)
	}
	if histDay1.BilledBytes != 2300 {
		t.Fatalf("expected 2026-06-30 historical billed=2300, got %d", histDay1.BilledBytes)
	}

	// Replaying the same late batch must still be deduplicated.
	resDup, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID:     node.ID,
		XrayBootID: "boot-1",
		Seq:        2,
		BatchID:    "b2-late",
		StatDate:   "2026-06-30",
		UserDeltas: []protocol.UserTrafficDelta{{UserID: u.ID, InboundID: 1, UpBytes: 500, DownBytes: 1000}},
	}, day2)
	if err != nil || !resDup.Duplicate {
		t.Fatalf("expected duplicate late replay detected, got res=%+v err=%v", resDup, err)
	}

	// 4. Current-cycle batch on 2026-07-01 DOES charge current quota.
	resCur, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID:     node.ID,
		XrayBootID: "boot-1",
		Seq:        3,
		BatchID:    "b3-current",
		StatDate:   "2026-07-01",
		UserDeltas: []protocol.UserTrafficDelta{{UserID: u.ID, InboundID: 1, UpBytes: 120, DownBytes: 180}},
	}, day2)
	if err != nil || resCur.Duplicate {
		t.Fatalf("current cycle batch failed: res=%+v err=%v", resCur, err)
	}
	var uAfterCur User
	st.DB().First(&uAfterCur, u.ID)
	if uAfterCur.TrafficUsedBytes != 300 {
		t.Fatalf("expected current cycle TrafficUsedBytes=300, got %d", uAfterCur.TrafficUsedBytes)
	}

	// 5. Malformed StatDate from legacy/broken client falls back to arrival UTC date (2026-07-01).
	resBadDate, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID:     node.ID,
		XrayBootID: "boot-1",
		Seq:        4,
		BatchID:    "b4-baddate",
		StatDate:   "2026-99-99",
		UserDeltas: []protocol.UserTrafficDelta{{UserID: u.ID, InboundID: 1, UpBytes: 50, DownBytes: 50}},
	}, day2)
	if err != nil || resBadDate.Duplicate {
		t.Fatalf("fallback date batch failed: res=%+v err=%v", resBadDate, err)
	}
	var uAfterBad User
	st.DB().First(&uAfterBad, u.ID)
	if uAfterBad.TrafficUsedBytes != 400 {
		t.Fatalf("expected fallback arrival date to charge +100 => 400, got %d", uAfterBad.TrafficUsedBytes)
	}
}
