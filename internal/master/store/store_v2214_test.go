package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/pkg/protocol"
)

func TestB10SameDayManualResetIgnoresPreResetBatchWhileKeepingHistory(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "b10.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := Node{Name: "n-b10", Secret: "sec-b10", TrafficMultiplier: 1.0}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	plan := Plan{Name: "p-b10", TrafficLimitBytes: 10000}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	u := User{
		Username: "alice-b10", PasswordHash: "x", UUID: "uuid-b10-1", SubToken: "tok-b10-1",
		PlanID: plan.ID, Enabled: true, TrafficUsedBytes: 5000,
	}
	if err := st.DB().Create(&u).Error; err != nil {
		t.Fatal(err)
	}

	day := "2026-12-08"
	morning := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	noon := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	evening := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)

	// Simulate manual traffic reset at noon UTC.
	patch := QuotaResetStamp(noon)
	patch["traffic_used_bytes"] = 0
	if err := st.DB().Model(&User{}).Where("id = ?", u.ID).Updates(patch).Error; err != nil {
		t.Fatal(err)
	}

	// 1. Late batch captured at morning (same UTC date, BEFORE noon reset) arrives at 12:05 UTC.
	morningBatch := protocol.TrafficReportPayload{
		NodeID:           node.ID,
		XrayBootID:       "boot-b10",
		Seq:              1,
		BatchID:          "b10-morning",
		StatDate:         day,
		CapturedAtUnixMS: morning.UnixMilli(),
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: u.ID, InboundID: 1, UpBytes: 300, DownBytes: 700},
		},
	}
	res1, err := st.IngestTrafficReport(ctx, morningBatch, noon.Add(5*time.Minute))
	if err != nil || res1.Duplicate {
		t.Fatalf("ingest morning batch failed: err=%v res=%+v", err, res1)
	}

	var gotUser User
	st.ReadDB().First(&gotUser, u.ID)
	if gotUser.TrafficUsedBytes != 0 {
		t.Fatalf("B10 failed: pre-reset morning batch must NOT add to post-reset quota, got used=%d", gotUser.TrafficUsedBytes)
	}
	var daily TrafficDaily
	if err := st.ReadDB().Where("stat_date = ? AND user_id = ?", day, u.ID).First(&daily).Error; err != nil {
		t.Fatalf("B10 failed: pre-reset morning batch must still persist in TrafficDaily history: %v", err)
	}
	if daily.BilledBytes != 1000 {
		t.Fatalf("expected TrafficDaily billed=1000, got %d", daily.BilledBytes)
	}

	// 2. Replaying the morning batch is idempotent.
	resReplay, err := st.IngestTrafficReport(ctx, morningBatch, noon.Add(6*time.Minute))
	if err != nil || !resReplay.Duplicate {
		t.Fatalf("expected duplicate on replay, err=%v res=%+v", err, resReplay)
	}
	st.ReadDB().Where("stat_date = ? AND user_id = ?", day, u.ID).First(&daily)
	if daily.BilledBytes != 1000 {
		t.Fatalf("replay must not double-count TrafficDaily, got %d", daily.BilledBytes)
	}

	// 3. Evening batch captured AFTER noon reset MUST count toward quota and history.
	eveningBatch := protocol.TrafficReportPayload{
		NodeID:           node.ID,
		XrayBootID:       "boot-b10",
		Seq:              2,
		BatchID:          "b10-evening",
		StatDate:         day,
		CapturedAtUnixMS: evening.UnixMilli(),
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: u.ID, InboundID: 1, UpBytes: 100, DownBytes: 400},
		},
	}
	if _, err := st.IngestTrafficReport(ctx, eveningBatch, evening.Add(time.Minute)); err != nil {
		t.Fatalf("ingest evening batch failed: %v", err)
	}
	st.ReadDB().First(&gotUser, u.ID)
	if gotUser.TrafficUsedBytes != 500 {
		t.Fatalf("B10 failed: evening batch should bill 500 bytes, got %d", gotUser.TrafficUsedBytes)
	}
	st.ReadDB().Where("stat_date = ? AND user_id = ?", day, u.ID).First(&daily)
	if daily.BilledBytes != 1500 {
		t.Fatalf("expected cumulative TrafficDaily=1500, got %d", daily.BilledBytes)
	}

	// 4. Legacy batch without CapturedAtUnixMS on same date falls back to date rule (bills).
	legacyBatch := protocol.TrafficReportPayload{
		NodeID:     node.ID,
		XrayBootID: "boot-b10",
		Seq:        3,
		BatchID:    "b10-legacy-same-day",
		StatDate:   day,
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: u.ID, InboundID: 1, UpBytes: 50, DownBytes: 50},
		},
	}
	if _, err := st.IngestTrafficReport(ctx, legacyBatch, evening.Add(2*time.Minute)); err != nil {
		t.Fatalf("ingest legacy batch failed: %v", err)
	}
	st.ReadDB().First(&gotUser, u.ID)
	if gotUser.TrafficUsedBytes != 600 {
		t.Fatalf("legacy same-day batch without timestamp should bill +100 -> 600, got %d", gotUser.TrafficUsedBytes)
	}

	// 5. Previous-day offline batch does NOT count toward today's reset quota even without timestamp.
	prevDayBatch := protocol.TrafficReportPayload{
		NodeID:     node.ID,
		XrayBootID: "boot-b10",
		Seq:        4,
		BatchID:    "b10-prev-day",
		StatDate:   "2026-12-07",
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: u.ID, InboundID: 1, UpBytes: 900, DownBytes: 100},
		},
	}
	if _, err := st.IngestTrafficReport(ctx, prevDayBatch, evening.Add(3*time.Minute)); err != nil {
		t.Fatalf("ingest prev-day batch failed: %v", err)
	}
	st.ReadDB().First(&gotUser, u.ID)
	if gotUser.TrafficUsedBytes != 600 {
		t.Fatalf("previous-day batch must not bill after today's reset, got %d", gotUser.TrafficUsedBytes)
	}
}

func TestB07PurgeProbeHistoryClearsActiveSkinRowFlag(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "b07_store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.SetSettings(ctx, map[string]string{
		SettingProbeEnabled:    "true",
		SettingActiveProbeSkin: "skin-b07",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&ProbeSkin{
		ID: "skin-b07", Name: "skin", Kind: "css", DirPath: "/tmp/s", SizeBytes: 12, Active: true,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := st.PurgeProbeHistory(ctx); err != nil {
		t.Fatalf("PurgeProbeHistory failed: %v", err)
	}
	var sk ProbeSkin
	if err := st.ReadDB().First(&sk, "id = ?", "skin-b07").Error; err != nil {
		t.Fatal(err)
	}
	if sk.Active {
		t.Fatal("B07 failed: PurgeProbeHistory must clear ProbeSkin.Active=false in the same transaction")
	}
}

func TestB03ResetUserSubscriptionTokenForSession(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "b03_store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	plan := Plan{Name: "p-b03"}
	st.DB().Create(&plan)
	u := User{
		Username: "bob-b03", PasswordHash: "x", UUID: "uuid-b03", SubToken: "orig-tok-b03",
		PlanID: plan.ID, Enabled: true, SessionEpoch: 3,
	}
	st.DB().Create(&u)

	if _, err := st.ResetUserSubscriptionTokenForSession(ctx, u.ID, 2); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("stale epoch should fail with ErrRecordNotFound, got %v", err)
	}
	tok, err := st.ResetUserSubscriptionTokenForSession(ctx, u.ID, 3)
	if err != nil || tok == "" || tok == "orig-tok-b03" {
		t.Fatalf("matching epoch should rotate token, err=%v tok=%q", err, tok)
	}
	st.DB().Model(&User{}).Where("id = ?", u.ID).Update("enabled", false)
	if _, err := st.ResetUserSubscriptionTokenForSession(ctx, u.ID, 3); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("disabled user should fail with ErrRecordNotFound, got %v", err)
	}
}
