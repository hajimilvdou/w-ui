package store

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/pkg/protocol"
)

func TestZ08StorePurgeProbeHistoryAtomicRollback(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "z08_purge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.SetSettings(ctx, map[string]string{
		SettingProbeEnabled:    "true",
		SettingActiveProbeSkin: "skin-abc",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.DB().Create(&NodeLatencyLog{NodeID: 1, TargetID: 1, RTTMs: 25.5, SampledAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&NodeMetricsHistory{NodeID: 1, SampledAt: now, CPUPct: 42}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. Fail on deleting second table (node_metrics_histories) -> EVERYTHING must roll back!
	if err := st.DB().Exec(`CREATE TRIGGER fail_metrics_del BEFORE DELETE ON node_metrics_histories BEGIN SELECT RAISE(ABORT, 'sim metrics delete fail'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := st.PurgeProbeHistory(ctx); err == nil {
		t.Fatal("expected PurgeProbeHistory error when metrics delete fails")
	}

	var latCnt, metCnt int64
	st.ReadDB().Model(&NodeLatencyLog{}).Count(&latCnt)
	st.ReadDB().Model(&NodeMetricsHistory{}).Count(&metCnt)
	if latCnt != 1 || metCnt != 1 {
		t.Fatalf("Z08 rollback failed: expected latency=1 metrics=1, got latency=%d metrics=%d", latCnt, metCnt)
	}
	if !st.IsProbeEnabled(ctx) || st.GetSetting(ctx, SettingActiveProbeSkin, "") != "skin-abc" {
		t.Fatalf("Z08 rollback failed: settings changed on failed purge (enabled=%v skin=%q)",
			st.IsProbeEnabled(ctx), st.GetSetting(ctx, SettingActiveProbeSkin, ""))
	}

	// 2. Fail on writing settings -> BOTH tables must still roll back!
	if err := st.DB().Exec(`DROP TRIGGER fail_metrics_del;`).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Exec(`CREATE TRIGGER fail_settings_upd BEFORE UPDATE ON system_settings BEGIN SELECT RAISE(ABORT, 'sim settings update fail'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := st.PurgeProbeHistory(ctx); err == nil {
		t.Fatal("expected PurgeProbeHistory error when settings update fails")
	}
	st.ReadDB().Model(&NodeLatencyLog{}).Count(&latCnt)
	st.ReadDB().Model(&NodeMetricsHistory{}).Count(&metCnt)
	if latCnt != 1 || metCnt != 1 || !st.IsProbeEnabled(ctx) {
		t.Fatalf("Z08 settings-failure rollback failed: lat=%d met=%d enabled=%v", latCnt, metCnt, st.IsProbeEnabled(ctx))
	}

	// 3. Clear trigger -> atomic commit succeeds with exact counts and updated cache.
	if err := st.DB().Exec(`DROP TRIGGER fail_settings_upd;`).Error; err != nil {
		t.Fatal(err)
	}
	counts, err := st.PurgeProbeHistory(ctx)
	if err != nil {
		t.Fatalf("PurgeProbeHistory failed: %v", err)
	}
	if counts.Latency != 1 || counts.Metrics != 1 {
		t.Fatalf("unexpected purge counts: %+v", counts)
	}
	st.ReadDB().Model(&NodeLatencyLog{}).Count(&latCnt)
	st.ReadDB().Model(&NodeMetricsHistory{}).Count(&metCnt)
	if latCnt != 0 || metCnt != 0 || st.IsProbeEnabled(ctx) || st.GetSetting(ctx, SettingActiveProbeSkin, "x") != "" {
		t.Fatalf("Z08 post-purge state mismatch: lat=%d met=%d enabled=%v skin=%q",
			latCnt, metCnt, st.IsProbeEnabled(ctx), st.GetSetting(ctx, SettingActiveProbeSkin, ""))
	}
}

func TestZO2IngestTrafficReportProjectionParity(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "zo2_ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	node := Node{
		Name: "zo2-node", Secret: "sec-zo2", TrafficMultiplier: 1.5, HasIPv4: true,
		BrutalConfigJSON: `{"enabled":true,"note":"` + strings.Repeat("B", 1024) + `"}`,
	}
	st.DB().Create(&node)
	freeNode := Node{Name: "zo2-free", Secret: "sec-zo2-free", TrafficMultiplier: 0, HasIPv4: true}
	st.DB().Create(&freeNode)
	st.DB().Model(&freeNode).Update("traffic_multiplier", 0)

	// Plans covering down_only, double_2x, and per-inbound multiplier override + large unused JSON fields.
	bigUnused := `{"blob":"` + strings.Repeat("X", 4096) + `"}`
	planDown := Plan{
		Name: "DownOnly", TrafficLimitBytes: 500, TrafficCalcMode: "down_only",
		ClientTemplatesJSON: bigUnused, AutoThrottleRulesJSON: `[{"x":"` + strings.Repeat("Y", 2048) + `"}]`,
	}
	planDoubleOverride := Plan{
		Name: "DoubleOverride", TrafficLimitBytes: 1000, TrafficCalcMode: "double_2x",
		NodeOverridesJSON:   `{"items":{"inb:11":{"multiplier":0.5},"inb:12":{"multiplier":0}}}`,
		ClientTemplatesJSON: bigUnused,
	}
	st.DB().Create(&planDown)
	st.DB().Create(&planDoubleOverride)

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	uDown := User{
		Username: "u-down", PasswordHash: "secret-hash-1", UUID: "uuid-zo2-down", SubToken: "sub-zo2-down",
		PlanID: planDown.ID, Enabled: true,
	}
	uDouble := User{
		Username: "u-double", PasswordHash: "secret-hash-2", UUID: "uuid-zo2-double", SubToken: "sub-zo2-double",
		PlanID: planDoubleOverride.ID, Enabled: true, QuotaResetUTCDate: "2026-12-08",
	}
	st.DB().Create(&uDown)
	st.DB().Create(&uDouble)

	// Capture SQL queries during IngestTrafficReport to verify Z-O2 column projections.
	var capturedSQL []string
	recordSQL := func(tx *gorm.DB) {
		if tx.Statement != nil {
			capturedSQL = append(capturedSQL, tx.Statement.SQL.String())
		}
	}
	if err := st.DB().Callback().Query().After("gorm:query").Register("test:zo2_sql", recordSQL); err != nil {
		t.Fatal(err)
	}
	// --- 流式回执走 Row 回调，也要检查字段范围 ---
	if err := st.DB().Callback().Row().After("gorm:row").Register("test:zo2_ack_sql", recordSQL); err != nil {
		t.Fatal(err)
	}

	// 1. Batch with down_only (up=1000, down=400 -> 400*1.5=600 >= 500 -> newly blocked!),
	//    double_2x + inb:11 override 0.5 ((100+200)*2*0.5 = 300),
	//    double_2x + inb:12 override 0 ((500+500)*2*0 = 0).
	res, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "boot-zo2", Seq: 1, BatchID: "b-zo2-1", StatDate: "2026-12-08",
		NICRxDeltaBytes: 1000, NICTxDeltaBytes: 500, ProxyBytes: 1500,
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: uDown.ID, InboundID: 10, UpBytes: 1000, DownBytes: 400},
			{UserID: uDouble.ID, InboundID: 11, UpBytes: 100, DownBytes: 200},
			{UserID: uDouble.ID, InboundID: 12, UpBytes: 500, DownBytes: 500},
		},
	}, now)
	if err != nil {
		t.Fatalf("IngestTrafficReport failed: %v", err)
	}
	if res.Duplicate {
		t.Fatal("first batch must not be duplicate")
	}
	if !slices.Contains(res.BlockedClients, uDown.UUID) || len(res.NewlyBlockedUsers) != 1 || res.NewlyBlockedUsers[0].ID != uDown.ID {
		t.Fatalf("expected uDown newly blocked, got blocked=%v newly=%+v", res.BlockedClients, res.NewlyBlockedUsers)
	}
	if slices.Contains(res.BlockedClients, uDouble.UUID) {
		t.Fatalf("uDouble should not be blocked: %v", res.BlockedClients)
	}

	var gotDown, gotDouble User
	st.ReadDB().First(&gotDown, uDown.ID)
	st.ReadDB().First(&gotDouble, uDouble.ID)
	if gotDown.TrafficUsedBytes != 600 {
		t.Fatalf("down_only billed mismatch: got=%d want=600", gotDown.TrafficUsedBytes)
	}
	if gotDouble.TrafficUsedBytes != 300 {
		t.Fatalf("double_2x override billed mismatch: got=%d want=300", gotDouble.TrafficUsedBytes)
	}
	// Remaining for uDouble on nodeMult=1.5 with double_2x: round((1000-300)/(1.5*2)) = round(700/3) = 233.
	if gotRem := res.QuotaRemaining[uDouble.ID]; gotRem != 233 {
		t.Fatalf("expected uDouble QuotaRemaining=233, got %d", gotRem)
	}
	if gotRem := res.QuotaRemaining[uDown.ID]; gotRem != -1 {
		t.Fatalf("expected uDown QuotaRemaining=-1, got %d", gotRem)
	}

	// Verify Z-O2 column projections never fetched excluded columns!
	ackReads := 0
	for _, sql := range capturedSQL {
		low := strings.ToLower(sql)
		if strings.Contains(low, "left join plans") {
			ackReads++
		}
		for _, forbidden := range []string{"password_hash", "sub_token", "client_templates_json", "auto_throttle_rules_json", "brutal_config_json"} {
			if strings.Contains(low, forbidden) {
				t.Fatalf("Z-O2 failed: IngestTrafficReport SQL still selected %q: %s", forbidden, sql)
			}
		}
	}

	if ackReads != 1 {
		t.Fatalf("预期一次回执策略查询，实际 %d", ackReads)
	}

	// 2. Backdated batch BEFORE uDouble.QuotaResetUTCDate ("2026-12-07" < "2026-12-08"):
	//    records TrafficDaily for 2026-12-07, but MUST NOT increment uDouble.TrafficUsedBytes!
	_, err = st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "boot-zo2", Seq: 2, BatchID: "b-zo2-2", StatDate: "2026-12-07",
		UserDeltas: []protocol.UserTrafficDelta{{UserID: uDouble.ID, InboundID: 11, UpBytes: 100, DownBytes: 100}},
	}, now)
	if err != nil {
		t.Fatalf("backdated ingest failed: %v", err)
	}
	st.ReadDB().First(&gotDouble, uDouble.ID)
	if gotDouble.TrafficUsedBytes != 300 {
		t.Fatalf("backdated pre-reset report mutated TrafficUsedBytes: got=%d want=300", gotDouble.TrafficUsedBytes)
	}

	// 3. Duplicate batch replay is idempotent (does not double-count or emit NewlyBlockedUsers).
	dupRes, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID: node.ID, XrayBootID: "boot-zo2", Seq: 1, BatchID: "b-zo2-1", StatDate: "2026-12-08",
		UserDeltas: []protocol.UserTrafficDelta{{UserID: uDouble.ID, InboundID: 11, UpBytes: 100, DownBytes: 200}},
	}, now)
	if err != nil || !dupRes.Duplicate || len(dupRes.NewlyBlockedUsers) != 0 {
		t.Fatalf("duplicate replay mismatch: res=%+v err=%v", dupRes, err)
	}
	st.ReadDB().First(&gotDouble, uDouble.ID)
	if gotDouble.TrafficUsedBytes != 300 {
		t.Fatalf("duplicate replay double-counted TrafficUsedBytes: got=%d want=300", gotDouble.TrafficUsedBytes)
	}

	// 4. 0x free node charges 0 and omits positive QuotaRemaining for non-blocked users.
	freeRes, err := st.IngestTrafficReport(ctx, protocol.TrafficReportPayload{
		NodeID: freeNode.ID, XrayBootID: "boot-free", Seq: 1, BatchID: "b-free-1", StatDate: "2026-12-08",
		UserDeltas: []protocol.UserTrafficDelta{{UserID: uDouble.ID, InboundID: 99, UpBytes: 5000, DownBytes: 5000}},
	}, now)
	if err != nil {
		t.Fatalf("0x free node ingest failed: %v", err)
	}
	st.ReadDB().First(&gotDouble, uDouble.ID)
	if gotDouble.TrafficUsedBytes != 300 {
		t.Fatalf("0x node billed traffic: got=%d want=300", gotDouble.TrafficUsedBytes)
	}
	if _, has := freeRes.QuotaRemaining[uDouble.ID]; has {
		t.Fatalf("0x node should omit 0 quota remaining for uDouble, got %+v", freeRes.QuotaRemaining)
	}
}
