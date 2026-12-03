package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "test-w-ui.db"))
	if err != nil {
		t.Fatalf("Open test store failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestOpenSeedsDefaultsAndTemplates(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	title := st.GetSetting(ctx, SettingProbeSiteTitle, "")
	if title != "Server Monitor" {
		t.Fatalf("expected neutral probe title 'Server Monitor', got %q", title)
	}

	var tplCount int64
	st.DB().Model(&SubTemplate{}).Count(&tplCount)
	if tplCount != 3 {
		t.Fatalf("expected 3 built-in subscription templates, got %d", tplCount)
	}

	var targetCount int64
	st.DB().Model(&ProbeTarget{}).Count(&targetCount)
	if targetCount != 6 {
		t.Fatalf("expected 6 default carrier probe targets, got %d", targetCount)
	}
}

func TestIngestTrafficIdempotencyBillingAndBlocking(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 5, 0, 0, 0, time.UTC)

	// Setup: Plan with 1000-byte limit; Node with 2.0x multiplier; 2 Users.
	plan := Plan{Name: "TestPlan", TrafficLimitBytes: 1000, SpeedLimitKbps: 50000, MaxOnlineIPs: 3}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	node := Node{Name: "hk-relay", TrafficMultiplier: 2.0, PublicVisible: true}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	inb := Inbound{NodeID: node.ID, Tag: "vless-443", Name: "HK Reality", Protocol: "vless", ListenPort: 443}
	if err := st.DB().Create(&inb).Error; err != nil {
		t.Fatal(err)
	}

	future := now.Add(24 * time.Hour)
	past := now.Add(-1 * time.Hour)
	u1 := User{Username: "alice", PasswordHash: "x", UUID: "uuid-alice", SubToken: "tok-alice", PlanID: plan.ID, ExpireAt: &future, Enabled: true}
	u2 := User{Username: "expired_bob", PasswordHash: "x", UUID: "uuid-bob", SubToken: "tok-bob", PlanID: plan.ID, ExpireAt: &past, Enabled: true}
	if err := st.DB().Create(&u1).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&u2).Error; err != nil {
		t.Fatal(err)
	}

	// Report #1: alice uses 100 up + 200 down => raw 300 * 2.0x = 600 billed bytes (under 1000 limit).
	r1 := protocol.TrafficReportPayload{
		NodeID:        node.ID,
		XrayBootID:    "boot-1",
		Seq:           1,
		BatchID:       "batch-1",
		StatDate:      "2026-11-26",
		NICDeltaBytes: 500,
		ProxyBytes:    300,
		ChainBytes:    50,
		PeakSpeedBps:  12000,
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: u1.ID, InboundID: inb.ID, UpBytes: 100, DownBytes: 200},
		},
	}
	res1, err := st.IngestTrafficReport(ctx, r1, now)
	if err != nil {
		t.Fatalf("IngestTrafficReport r1 failed: %v", err)
	}
	if res1.Duplicate {
		t.Fatal("r1 should not be duplicate")
	}
	// Only expired_bob should be blocked right now.
	if len(res1.BlockedClients) != 1 || res1.BlockedClients[0] != "uuid-bob" {
		t.Fatalf("expected only uuid-bob blocked, got %v", res1.BlockedClients)
	}

	// Replay r1 (same batch_id) AND out-of-order seq=1 from same boot-1 => MUST NOT double-count!
	resDup, err := st.IngestTrafficReport(ctx, r1, now)
	if err != nil {
		t.Fatalf("duplicate ingest failed: %v", err)
	}
	if !resDup.Duplicate {
		t.Fatal("expected duplicate=true on exact batch replay")
	}

	rStale := r1
	rStale.BatchID = "batch-stale"
	rStale.Seq = 1 // <= LastSeq (1) under same XrayBootID
	resStale, err := st.IngestTrafficReport(ctx, rStale, now)
	if err != nil {
		t.Fatalf("stale seq ingest failed: %v", err)
	}
	if !resStale.Duplicate {
		t.Fatal("expected duplicate=true on stale seq for same xray_boot_id")
	}

	// Verify alice still has exactly 600 billed bytes.
	var reloaded User
	st.DB().First(&reloaded, u1.ID)
	if reloaded.TrafficUsedBytes != 600 {
		t.Fatalf("expected 600 billed bytes after replays, got %d", reloaded.TrafficUsedBytes)
	}

	// Report #2 after Xray restart (new XrayBootID="boot-2", seq resets to 1):
	// alice uses 150 up + 100 down => 250 * 2.0x = 500 billed bytes => total 1100 >= 1000 limit!
	r2 := protocol.TrafficReportPayload{
		NodeID:        node.ID,
		XrayBootID:    "boot-2",
		Seq:           1,
		BatchID:       "batch-2",
		StatDate:      "2026-11-26",
		NICDeltaBytes: 300,
		ProxyBytes:    250,
		ChainBytes:    0,
		PeakSpeedBps:  25000,
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: u1.ID, InboundID: inb.ID, UpBytes: 150, DownBytes: 100},
		},
	}
	res2, err := st.IngestTrafficReport(ctx, r2, now)
	if err != nil {
		t.Fatalf("IngestTrafficReport r2 failed: %v", err)
	}
	if res2.Duplicate {
		t.Fatal("r2 from new boot should be accepted")
	}

	// Now BOTH alice (over quota) and expired_bob must be returned in BlockedClients!
	if len(res2.BlockedClients) != 2 {
		t.Fatalf("expected 2 blocked users (alice + bob), got %v", res2.BlockedClients)
	}

	// Verify 3-layer NodeTrafficDaily totals (NIC=800, Proxy=550, Chain=50, Peak=25000).
	var nd NodeTrafficDaily
	if err := st.DB().First(&nd, "node_id = ? AND stat_date = ?", node.ID, "2026-11-26").Error; err != nil {
		t.Fatalf("load NodeTrafficDaily: %v", err)
	}
	if nd.NICTotalBytes != 800 || nd.ProxyTotalBytes != 550 || nd.ChainTotalBytes != 50 || nd.PeakSpeedBps != 25000 {
		t.Fatalf("unexpected NodeTrafficDaily: %+v", nd)
	}
}

func TestConcurrentIngestAndHotBackup(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	plan := Plan{Name: "ConcPlan", TrafficLimitBytes: 0}
	st.DB().Create(&plan)
	node := Node{Name: "conc-node", TrafficMultiplier: 1.0}
	st.DB().Create(&node)
	inb := Inbound{NodeID: node.ID, Tag: "in-1", Name: "in-1", Protocol: "vless", ListenPort: 443}
	st.DB().Create(&inb)
	user := User{Username: "worker", PasswordHash: "x", UUID: "uuid-w", SubToken: "tok-w", PlanID: plan.ID, Enabled: true}
	st.DB().Create(&user)

	// Fire 20 concurrent sequential boot batches to ensure zero SQLITE_BUSY errors.
	var wg sync.WaitGroup
	errCh := make(chan error, 20)
	for i := 1; i <= 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
				NodeID:        node.ID,
				XrayBootID:    fmt.Sprintf("conc-boot-%d", idx),
				Seq:           1,
				BatchID:       fmt.Sprintf("conc-batch-%d", idx),
				StatDate:      "2026-11-26",
				NICDeltaBytes: 100,
				ProxyBytes:    100,
				UserDeltas:    []protocol.UserTrafficDelta{{UserID: user.ID, InboundID: inb.ID, UpBytes: 50, DownBytes: 50}},
			}, now)
			if err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent ingest error: %v", err)
	}

	var u User
	st.DB().First(&u, user.ID)
	if u.TrafficUsedBytes != 2000 {
		t.Fatalf("expected 2000 billed bytes across 20 concurrent batches, got %d", u.TrafficUsedBytes)
	}

	// Verify VACUUM INTO hot backup produces a readable valid SQLite snapshot.
	backupPath := filepath.Join(t.TempDir(), "backup.db")
	if err := st.BackupTo(ctx, backupPath); err != nil {
		t.Fatalf("BackupTo failed: %v", err)
	}
	info, err := os.Stat(backupPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty backup file, err=%v", err)
	}
}
