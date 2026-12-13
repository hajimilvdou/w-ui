package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"w-ui/internal/testutil"
	"w-ui/pkg/protocol"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dir := testutil.TempDir(t)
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
	backupPath := filepath.Join(testutil.TempDir(t), "backup.db")
	if err := st.BackupTo(ctx, backupPath); err != nil {
		t.Fatalf("BackupTo failed: %v", err)
	}
	info, err := os.Stat(backupPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty backup file, err=%v", err)
	}
}

func TestCrossBootReplayDedupAndBatchedTrafficUpsert(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	plan := Plan{Name: "BatchPlan", TrafficLimitBytes: 0, TrafficCalcMode: "both"}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	node := Node{Name: "batch-node", TrafficMultiplier: 1.5, PublicVisible: true}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	user := User{Username: "u1", PasswordHash: "x", UUID: "uuid-batch-1", SubToken: "tok-batch-1", PlanID: plan.ID, Enabled: true}
	if err := st.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}

	// 1. Cross-boot replay test (B03): boot-A seq 1 -> boot-B seq 1 -> replay boot-A seq 1 must be duplicate!
	rA := protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "boot-A", Seq: 1, BatchID: "batch-A-1", StatDate: "2026-12-07",
		NICDeltaBytes: 1000, ProxyBytes: 1000,
		UserDeltas: []protocol.UserTrafficDelta{{UserID: user.ID, InboundID: 1, UpBytes: 400, DownBytes: 600}},
	}
	rB := protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "boot-B", Seq: 1, BatchID: "batch-B-1", StatDate: "2026-12-07",
		NICDeltaBytes: 2000, ProxyBytes: 2000,
		UserDeltas: []protocol.UserTrafficDelta{{UserID: user.ID, InboundID: 1, UpBytes: 1000, DownBytes: 1000}},
	}
	if res, err := st.IngestTrafficReport(ctx, rA, now); err != nil || res.Duplicate {
		t.Fatalf("boot-A ingest failed: res=%+v err=%v", res, err)
	}
	if res, err := st.IngestTrafficReport(ctx, rB, now); err != nil || res.Duplicate {
		t.Fatalf("boot-B ingest failed: res=%+v err=%v", res, err)
	}
	if res, err := st.IngestTrafficReport(ctx, rA, now); err != nil || !res.Duplicate {
		t.Fatalf("expected boot-A replay after boot-B to be duplicate, got res=%+v err=%v", res, err)
	}
	rAStale := rA
	rAStale.BatchID = "batch-A-stale-new-id"
	if res, err := st.IngestTrafficReport(ctx, rAStale, now); err != nil || !res.Duplicate {
		t.Fatalf("expected boot-A seq<=LastSeq after boot-B to be duplicate, got res=%+v err=%v", res, err)
	}

	var u User
	st.DB().First(&u, user.ID)
	// Expected billed: 1000*1.5 + 2000*1.5 = 4500.
	if u.TrafficUsedBytes != 4500 {
		t.Fatalf("expected 4500 billed bytes after cross-boot replay, got %d", u.TrafficUsedBytes)
	}

	// 2. O02: >100 deltas across 100-row batch boundary + duplicate (user_id, inbound_id) keys with fractional rounding.
	deltas := make([]protocol.UserTrafficDelta, 0, 135)
	var expectedBilled int64
	// 125 distinct inbound IDs (crosses 100-row boundary)
	for i := uint(10); i < 135; i++ {
		deltas = append(deltas, protocol.UserTrafficDelta{
			UserID: user.ID, InboundID: i, UpBytes: 1, DownBytes: 0, // round(1 * 1.5) = 2 each
		})
		expectedBilled += 2
	}
	// Plus 10 duplicate entries for InboundID=10 (each round(1 * 1.5) = 2 => +20 billed, +10 raw_up)
	for i := 0; i < 10; i++ {
		deltas = append(deltas, protocol.UserTrafficDelta{
			UserID: user.ID, InboundID: 10, UpBytes: 1, DownBytes: 0,
		})
		expectedBilled += 2
	}
	rBig := protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "boot-C", Seq: 1, BatchID: "batch-C-big", StatDate: "2026-12-07",
		NICDeltaBytes: 135, ProxyBytes: 135, UserDeltas: deltas,
	}
	if res, err := st.IngestTrafficReport(ctx, rBig, now); err != nil || res.Duplicate {
		t.Fatalf("big batch ingest failed: res=%+v err=%v", res, err)
	}
	st.DB().First(&u, user.ID)
	if u.TrafficUsedBytes != 4500+expectedBilled {
		t.Fatalf("expected %d billed bytes after 135-delta batch, got %d", 4500+expectedBilled, u.TrafficUsedBytes)
	}
	var td10 TrafficDaily
	if err := st.DB().Where("stat_date = ? AND user_id = ? AND node_id = ? AND inbound_id = ?", "2026-12-07", user.ID, node.ID, 10).First(&td10).Error; err != nil {
		t.Fatalf("load merged TrafficDaily inbound 10: %v", err)
	}
	if td10.RawUpBytes != 11 || td10.BilledBytes != 22 {
		t.Fatalf("expected merged inbound 10 raw_up=11 billed=22, got %+v", td10)
	}

	// 3. Plan/user lookup failure inside transaction must roll back all writes (B03).
	// Drop plans table temporarily in a dedicated temp store to simulate query error.
	errSt := openTestStore(t)
	errPlan := Plan{Name: "P", TrafficLimitBytes: 0}
	errSt.DB().Create(&errPlan)
	errNode := Node{Name: "N", TrafficMultiplier: 1.0}
	errSt.DB().Create(&errNode)
	errUser := User{Username: "uerr", PasswordHash: "x", UUID: "uuid-err", SubToken: "tok-err", PlanID: errPlan.ID, Enabled: true}
	errSt.DB().Create(&errUser)
	if err := errSt.DB().Exec("PRAGMA foreign_keys = OFF; DROP TABLE plans; PRAGMA foreign_keys = ON;").Error; err != nil {
		t.Fatal(err)
	}
	_, err := errSt.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID: errNode.ID, XrayBootID: "boot-err", Seq: 1, BatchID: "batch-err-1", StatDate: "2026-12-07",
		NICDeltaBytes: 500, ProxyBytes: 500,
		UserDeltas: []protocol.UserTrafficDelta{{UserID: errUser.ID, InboundID: 1, UpBytes: 500}},
	}, now)
	if err == nil {
		t.Fatal("expected IngestTrafficReport error when plans table query fails")
	}
	var ndCnt, bootCnt int64
	errSt.DB().Model(&NodeTrafficDaily{}).Count(&ndCnt)
	errSt.DB().Model(&AgentReportBootState{}).Count(&bootCnt)
	if ndCnt != 0 || bootCnt != 0 {
		t.Fatalf("expected full rollback on plan lookup failure, got ndCnt=%d bootCnt=%d", ndCnt, bootCnt)
	}
}
