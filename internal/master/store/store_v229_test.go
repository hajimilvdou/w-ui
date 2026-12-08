package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/pkg/protocol"
)

func TestW05SettingsCacheMatchesSQLiteUnderConcurrentWrites(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "w05.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	const workers = 16
	const rounds = 20
	for round := range rounds {
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				val := fmt.Sprintf("r%d-w%d", round, id)
				if id%2 == 0 {
					_ = st.SetSetting(ctx, "concurrent_test_key", val)
				} else {
					_ = st.SetSettings(ctx, map[string]string{"concurrent_test_key": val})
				}
			}(w)
		}
		wg.Wait()

		var dbRow SystemSetting
		if err := st.ReadDB().First(&dbRow, "key = ?", "concurrent_test_key").Error; err != nil {
			t.Fatalf("round %d db read failed: %v", round, err)
		}
		cached := st.GetSetting(ctx, "concurrent_test_key", "")
		if cached != dbRow.Value {
			t.Fatalf("round %d settings cache drifted from SQLite: cache=%q db=%q", round, cached, dbRow.Value)
		}
	}
}

func TestW10BillingPolicyReadFailureRollsBackLedgerAndWatermarkAtomically(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "w10.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := Node{Name: "n-w10", TrafficMultiplier: 1.0, HasIPv4: true}
	st.DB().Create(&node)
	plan := Plan{Name: "P1000", TrafficLimitBytes: 1000}
	st.DB().Create(&plan)
	user := User{
		Username:     "w10-user",
		PasswordHash: "x",
		UUID:         "uuid-w10-1",
		SubToken:     "tok-w10-1",
		PlanID:       plan.ID,
		Enabled:      true,
	}
	st.DB().Create(&user)

	var failPolicyRead atomic.Bool
	failPolicyRead.Store(true)
	if err := st.DB().Callback().Query().Before("gorm:query").Register("test:fail_w10_policy", func(tx *gorm.DB) {
		if failPolicyRead.Load() && slices.Contains(tx.Statement.Selects, "traffic_limit_override") {
			_ = tx.AddError(errors.New("simulated policy query error"))
		}
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	report := protocol.TrafficReportPayload{
		NodeID:     node.ID,
		XrayBootID: "boot-w10",
		Seq:        1,
		BatchID:    "batch-w10-1",
		StatDate:   "2026-08-01",
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: user.ID, InboundID: 1, UpBytes: 600, DownBytes: 600}, // 1200 >= 1000 limit
		},
	}

	// 1. Injected policy read error MUST fail and roll back user usage, daily row, and watermark!
	resFail, err := st.IngestTrafficReport(ctx, report, now)
	if err == nil || resFail != nil {
		t.Fatalf("expected error on injected policy failure, got res=%+v err=%v", resFail, err)
	}
	var afterFail User
	st.DB().First(&afterFail, user.ID)
	if afterFail.TrafficUsedBytes != 0 {
		t.Fatalf("user usage must roll back on policy read failure, got %d", afterFail.TrafficUsedBytes)
	}
	var dailyCnt, wmCnt int64
	st.DB().Model(&TrafficDaily{}).Count(&dailyCnt)
	st.DB().Model(&AgentReportBootState{}).Count(&wmCnt)
	if dailyCnt != 0 || wmCnt != 0 {
		t.Fatalf("expected daily & watermark rolled back, got daily=%d watermark=%d", dailyCnt, wmCnt)
	}

	// 2. Clear fault and replay SAME batch: must commit once and emit NewlyBlockedUsers!
	failPolicyRead.Store(false)
	started := time.Now()
	resOK, err := st.IngestTrafficReport(ctx, report, now)
	elapsed := time.Since(started)
	if err != nil || resOK == nil {
		t.Fatalf("replay after fault cleared failed: res=%+v err=%v", resOK, err)
	}
	t.Logf("W10 single write-tx IngestTrafficReport latency: %v", elapsed)
	if resOK.Duplicate {
		t.Fatal("first successful replay must not be marked duplicate")
	}
	if len(resOK.NewlyBlockedUsers) != 1 || resOK.NewlyBlockedUsers[0].ID != user.ID {
		t.Fatalf("expected NewlyBlockedUsers=[%d], got %+v", user.ID, resOK.NewlyBlockedUsers)
	}
	if !slices.Contains(resOK.BlockedClients, user.UUID) {
		t.Fatalf("expected %s in BlockedClients, got %+v", user.UUID, resOK.BlockedClients)
	}
	var afterOK User
	st.DB().First(&afterOK, user.ID)
	if afterOK.TrafficUsedBytes != 1200 {
		t.Fatalf("expected TrafficUsedBytes=1200, got %d", afterOK.TrafficUsedBytes)
	}

	// 3. Subsequent duplicate replay returns Duplicate=true and current BlockedClients without double-billing.
	resDup, err := st.IngestTrafficReport(ctx, report, now)
	if err != nil || !resDup.Duplicate || !slices.Contains(resDup.BlockedClients, user.UUID) {
		t.Fatalf("duplicate replay mismatch: res=%+v err=%v", resDup, err)
	}
	st.DB().First(&afterOK, user.ID)
	if afterOK.TrafficUsedBytes != 1200 {
		t.Fatalf("duplicate replay double-billed user: %d", afterOK.TrafficUsedBytes)
	}
}
