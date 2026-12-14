package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/pkg/protocol"
)

func billingFixture(t testing.TB, count int) (*Store, protocol.TrafficReportPayload) {
	t.Helper()
	return billingFixtureAt(t, count, filepath.Join(t.TempDir(), "billing.db"))
}

// --- 算术用例使用内存库，批量写入与性能测试保留原文件库 ---
func billingFixtureAt(t testing.TB, count int, path string) (*Store, protocol.TrafficReportPayload) {
	t.Helper()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node := Node{Name: "batch", TrafficMultiplier: 1.5}
	plan := Plan{Name: "batch", TrafficLimitBytes: 300}
	for _, row := range []any{&node, &plan} {
		if err := st.DB().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	users := make([]User, count)
	for i := range users {
		name := fmt.Sprintf("test-%d", i)
		users[i] = User{Username: name, UUID: name, SubToken: name, PlanID: plan.ID, Enabled: true}
	}
	if err := st.DB().CreateInBatches(&users, 30).Error; err != nil {
		t.Fatal(err)
	}
	report := protocol.TrafficReportPayload{NodeID: node.ID, XrayBootID: "test", BatchID: "one", Seq: 1}
	for _, user := range users {
		report.UserDeltas = append(report.UserDeltas, protocol.UserTrafficDelta{
			UserID: user.ID, InboundID: 1, DownBytes: 2 * int64(user.ID),
		})
	}
	return st, report
}

func TestBillingReplayCaptureDate(t *testing.T) {
	reset := time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC)
	now := reset.Add(2 * time.Hour)
	before := reset.Add(-time.Millisecond).UnixMilli()
	for _, tc := range []struct {
		name, date    string
		captured      int64
		wantDate      string
		wantRemaining int64
	}{
		{"missing", "", before, "2028-02-29", 200},
		{"malformed", "invalid", before, "2028-02-29", 200},
		{"futureDay", "2028-03-02", before, "2028-02-29", 200},
		{"boundary", "", reset.UnixMilli(), "2028-03-01", 198},
		{"futureCapture", "", now.Add(time.Hour).UnixMilli(), "2028-03-01", 198},
		{"explicitDay", "2028-02-28", reset.UnixMilli(), "2028-02-28", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, report := billingFixtureAt(t, 1, ":memory:")
			id := report.UserDeltas[0].UserID
			if err := st.DB().Model(&User{}).Where("id = ?", id).Updates(QuotaResetStamp(reset)).Error; err != nil {
				t.Fatal(err)
			}
			report.StatDate, report.CapturedAtUnixMS = tc.date, tc.captured
			report.ProxyBytes = report.UserDeltas[0].DownBytes
			// --- 旧批次保留日账，重复送达不再扣量。回执按节点倍率折算剩余额度 ---
			for _, replay := range []bool{false, true} {
				got, err := st.IngestTrafficReport(t.Context(), report, now)
				if err != nil {
					t.Fatal(err)
				}
				if got.Duplicate != replay || got.QuotaRemaining[id] != tc.wantRemaining {
					t.Errorf("重复批次=%t，剩余额度=%d，预期 %t 和 %d", got.Duplicate, got.QuotaRemaining[id], replay, tc.wantRemaining)
				}
			}
			var usage TrafficDaily
			var node NodeTrafficDaily
			for _, row := range []any{&usage, &node} {
				if err := st.DB().First(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			if usage.StatDate != tc.wantDate || node.StatDate != tc.wantDate || usage.BilledBytes != 3 || node.ProxyTotalBytes != 2 {
				t.Errorf("用户日账 %s/%d，节点日账 %s/%d，预期日期 %s", usage.StatDate, usage.BilledBytes, node.StatDate, node.ProxyTotalBytes, tc.wantDate)
			}
		})
	}
}

func TestBillingLargeUserLookup(t *testing.T) {
	st, report := billingFixture(t, 1)
	// --- 重放时用户可能已删除，历史明细仍需入账 ---
	for id := uint(2); id <= 32768; id++ {
		report.UserDeltas = append(report.UserDeltas, protocol.UserTrafficDelta{UserID: id, InboundID: 1, UpBytes: 1})
	}
	frame, err := protocol.NewEnvelope(protocol.MsgTrafficReport, report.BatchID, report)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(frame)
	if err != nil || len(data) >= 4<<20 {
		t.Fatalf("计费消息不在正常范围内: %d, %v", len(data), err)
	}
	t.Logf("消息大小 %d 字节", len(data))
	if _, err := st.IngestTrafficReport(t.Context(), report, time.Now()); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := st.DB().Model(&TrafficDaily{}).Count(&count).Error; err != nil || count != int64(len(report.UserDeltas)) {
		t.Fatalf("历史明细数=%d, %v", count, err)
	}
}

func TestBillingPolicyAcrossBatches(t *testing.T) {
	const count = 1001
	st, report := billingFixture(t, count)
	now := time.Now().UTC()
	for _, replay := range []bool{false, true} {
		got, err := st.IngestTrafficReport(t.Context(), report, now)
		if err != nil {
			t.Fatal(err)
		}
		if got.Duplicate != replay || len(got.QuotaRemaining) != count || len(got.BlockedClients) != count-99 {
			t.Fatalf("重复=%v, 收到 %d 个额度、%d 个停用标记", got.Duplicate, len(got.QuotaRemaining), len(got.BlockedClients))
		}
		if got.QuotaRemaining[1] != 198 || got.QuotaRemaining[99] != 2 || got.QuotaRemaining[count] != -1 {
			t.Fatal("跨批回执的剩余额度错误")
		}
		if replay {
			if len(got.NewlyBlockedUsers) != 0 {
				t.Fatal("重复上报不应再次通知停用")
			}
		} else if len(got.NewlyBlockedUsers) != count-99 || got.NewlyBlockedUsers[0].ID != 100 || got.NewlyBlockedUsers[count-100].ID != count {
			t.Fatal("跨批回执的新增停用名单错误")
		}
	}
}

func assertBillingRolledBack(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, table := range []any{&TrafficDaily{}, &NodeTrafficDaily{}, &AgentReportBootState{}} {
		var count int64
		if err := db.Model(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("%T 未回滚: %d, %v", table, count, err)
		}
	}
}

// --- SQLite 触发器可以静默跳过写入。首次上报和后续推进都不能在缺少水位时确认扣量 ---
func TestBillingWatermarkCommit(t *testing.T) {
	for _, event := range []string{"INSERT", "UPDATE"} {
		t.Run(event, func(t *testing.T) {
			st, report := billingFixtureAt(t, 1, ":memory:")
			db, ctx, now := st.DB(), t.Context(), time.Now().UTC()
			report.ProxyBytes = 2
			if event == "UPDATE" {
				first := report
				first.UserDeltas, first.ProxyBytes = nil, 0
				if _, err := st.IngestTrafficReport(ctx, first, now); err != nil {
					t.Fatal(err)
				}
				report.Seq, report.BatchID = 2, "two"
			}
			if err := db.Exec("CREATE TRIGGER skip_progress BEFORE " + event + " ON agent_report_boot_states BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
				t.Fatal(err)
			}
			if got, err := st.IngestTrafficReport(ctx, report, now); err == nil || got != nil {
				t.Fatal("未保存批次水位却返回了成功回执")
			}
			if event == "INSERT" {
				assertBillingRolledBack(t, db)
			} else {
				var previous AgentReportBootState
				if err := db.Take(&previous).Error; err != nil || previous.LastSeq != 1 || previous.LastBatchID != "one" {
					t.Fatal("写入失败后旧批次水位丢失")
				}
			}
			if err := db.Exec("DROP TRIGGER skip_progress").Error; err != nil {
				t.Fatal(err)
			}
			// --- 失败后按当前倍率重试，成功后再改倍率，重复批次只刷新余额 ---
			for i, multiplier := range []float64{2, 4} {
				if err := db.Model(&Node{}).Where("id = ?", report.NodeID).Update("traffic_multiplier", multiplier).Error; err != nil {
					t.Fatal(err)
				}
				got, err := st.IngestTrafficReport(ctx, report, now)
				if err != nil || got.Duplicate != (i > 0) || got.QuotaBilled[1] != 296 || got.QuotaRemaining[1] != int64(296/multiplier) {
					t.Fatalf("第 %d 次重放扣量或余额错误 %v", i+1, err)
				}
			}
			var user User
			var daily TrafficDaily
			var node NodeTrafficDaily
			if err := db.Take(&user).Error; err != nil || user.TrafficUsedBytes != 4 {
				t.Fatal("用户扣量没有严格执行一次")
			}
			if err := db.Take(&daily).Error; err != nil || daily.RawDownBytes != 2 || daily.BilledBytes != 4 {
				t.Fatal("用户日账没有严格执行一次")
			}
			if err := db.Take(&node).Error; err != nil || node.ProxyTotalBytes != 2 {
				t.Fatal("节点日账没有严格执行一次")
			}
		})
	}
}

func TestBillingWatermarkIsolation(t *testing.T) {
	st, report := billingFixtureAt(t, 1, ":memory:")
	db, now := st.DB(), time.Now().UTC()
	peer := Node{Name: "peer", TrafficMultiplier: 2}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatal(err)
	}
	first := report.NodeID
	ingest := func(nodeID uint, seq int64, batch string, duplicate bool, used int64) {
		t.Helper()
		report.NodeID, report.Seq, report.BatchID = nodeID, seq, batch
		got, err := st.IngestTrafficReport(t.Context(), report, now)
		if err != nil || got.Duplicate != duplicate || got.QuotaBilled[1] != 300-used {
			t.Fatalf("节点 %d 序号 %d 重放判断或余额错误 %v", nodeID, seq, err)
		}
	}
	// --- 同一启动编号在不同节点互不干扰。重复批次即使序号更大，也不能占用下一批的序号 ---
	ingest(first, 1, "one", false, 3)
	ingest(peer.ID, 1, "one", false, 7)
	ingest(first, 2, "one", true, 7)
	ingest(first, 2, "two", false, 10)
	ingest(first, 1, "older", true, 10)
	ingest(peer.ID, 2, "two", false, 14)
	report.NodeID = peer.ID + 1
	if got, err := st.IngestTrafficReport(t.Context(), report, now); err == nil || got != nil {
		t.Fatal("节点不存在时不应确认批次")
	}
}

func TestBillingBatchRollbackAndReplay(t *testing.T) {
	st, report := billingFixture(t, 215)
	ctx, now := t.Context(), time.Now().UTC()
	writes, failAt := 0, 2
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:batch_update", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			writes++
			if writes == failAt {
				tx.AddError(fmt.Errorf("模拟第 %d 次更新失败", failAt))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.IngestTrafficReport(ctx, report, now); err == nil {
		t.Fatal("未返回中途写入错误")
	}
	assertBillingRolledBack(t, st.DB())
	writes, failAt = 0, 0
	first, err := st.IngestTrafficReport(ctx, report, now)
	if err != nil || first.Duplicate || len(first.NewlyBlockedUsers) != 116 {
		t.Fatalf("重试后额度状态错误: %v", err)
	}
	again, err := st.IngestTrafficReport(ctx, report, now)
	if err != nil || !again.Duplicate || len(again.NewlyBlockedUsers) != 0 {
		t.Fatalf("重复上报未去重: %v", err)
	}
	var incorrect int64
	if err := st.DB().Model(&User{}).Where("traffic_used_bytes <> id * 3").Count(&incorrect).Error; err != nil || incorrect != 0 {
		t.Fatalf("错误计费用户=%d, %v", incorrect, err)
	}
	if writes > 3 {
		t.Fatalf("215 名用户执行了 %d 次用量更新", writes)
	}
}

// --- 回执要覆盖本批未上报的用户。用完整名单独立核对筛选、排序、空值和余额 ---
func TestBillingAckPolicyParity(t *testing.T) {
	st, report := billingFixtureAt(t, 12, ":memory:")
	now := time.Date(2026, 6, 1, 0, 0, 0, 123000000, time.UTC)
	unlimited := Plan{Name: "unlimited"}
	if err := st.DB().Create(&unlimited).Error; err != nil {
		t.Fatal(err)
	}
	update := func(id uint, values map[string]any) {
		t.Helper()
		if err := st.DB().Model(&User{}).Where("id = ?", id).Updates(values).Error; err != nil {
			t.Fatal(err)
		}
	}
	update(1, map[string]any{"traffic_limit_override": 3, "expire_at": now.Add(time.Hour)})
	update(2, map[string]any{"traffic_limit_override": 0})
	update(3, map[string]any{"plan_id": unlimited.ID})
	update(4, map[string]any{"plan_id": unlimited.ID, "enabled": false})
	update(5, map[string]any{"plan_id": unlimited.ID, "expire_at": now})
	update(6, map[string]any{"plan_id": unlimited.ID, "expire_at": now.Add(time.Second)})
	update(7, map[string]any{"plan_id": unlimited.ID, "traffic_limit_override": 500, "traffic_used_bytes": 50})
	update(8, map[string]any{"traffic_limit_override": 0, "expire_at": now.Add(-time.Millisecond)})
	update(9, map[string]any{"traffic_used_bytes": 300})
	update(10, map[string]any{"expire_at": now.Add(time.Millisecond)})
	update(11, map[string]any{"enabled": false})
	update(12, map[string]any{"traffic_used_bytes": 270})
	report.UserDeltas = []protocol.UserTrafficDelta{{UserID: 1, InboundID: 1, UpBytes: 2}, {UserID: 12, InboundID: 1, DownBytes: 20}}
	for i, scale := range []float64{1.5, 0, 1} {
		if i == 1 {
			// --- 同一批次重放期间，管理员已经变更用户和套餐 ---
			update(4, map[string]any{"enabled": true})
			update(9, map[string]any{"traffic_used_bytes": 20})
			if err := st.DB().Model(&Plan{}).Where("id <> ?", unlimited.ID).Update("traffic_calc_mode", "double_2x").Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := st.DB().Model(&Node{}).Where("id = ?", report.NodeID).Update("traffic_multiplier", scale).Error; err != nil {
			t.Fatal(err)
		}
		got, err := st.IngestTrafficReport(t.Context(), report, now)
		if err != nil {
			t.Fatal(err)
		}
		var users []User
		if err := st.DB().Preload("Plan").Order("id").Find(&users).Error; err != nil {
			t.Fatal(err)
		}
		want := IngestTrafficResult{Duplicate: i != 0, BlockedClients: []string{}, QuotaRemaining: map[uint]int64{}}
		for j := range users {
			u := &users[j]
			if u.IsBlockedAt(now) {
				want.BlockedClients = append(want.BlockedClients, u.UUID)
			}
			raw := ComputeQuotaRemainingBytes(u, scale, now)
			if raw != 0 {
				want.QuotaRemaining[u.ID] = raw
			}
			if billed := u.QuotaBalanceAdjustment(raw); billed > 0 {
				if want.QuotaBilled == nil {
					want.QuotaBilled = make(map[uint]int64)
				}
				want.QuotaBilled[u.ID] = billed
			}
		}
		if i == 0 {
			for _, u := range []User{users[0], users[11]} {
				want.NewlyBlockedUsers = append(want.NewlyBlockedUsers, User{
					ID: u.ID, Username: u.Username, UUID: u.UUID, Enabled: u.Enabled, ExpireAt: u.ExpireAt,
					PlanID: u.PlanID, TrafficUsedBytes: u.TrafficUsedBytes, TrafficLimitOverride: u.TrafficLimitOverride,
					Plan: Plan{ID: u.Plan.ID, TrafficLimitBytes: u.Plan.TrafficLimitBytes, TrafficCalcMode: u.Plan.TrafficCalcMode},
				})
			}
		}
		if !reflect.DeepEqual(got, &want) {
			t.Fatalf("第 %d 次回执与完整名单不符: 阻断 %v，原始余额 %v，计费余额 %v，新增阻断 %d", i+1, got.BlockedClients, got.QuotaRemaining, got.QuotaBilled, len(got.NewlyBlockedUsers))
		}
	}
}

// --- 破坏未上报用户的用量，确保在日账和水位写入之后、扫描回执途中才触发错误 ---
func TestBillingAckScanRollback(t *testing.T) {
	st, report := billingFixtureAt(t, 2, ":memory:")
	db, now := st.DB(), time.Now().UTC()
	report.UserDeltas = report.UserDeltas[:1]
	if err := db.Model(&User{}).Where("id = ?", 2).Update("traffic_used_bytes", "invalid").Error; err != nil {
		t.Fatal(err)
	}
	if result, err := st.IngestTrafficReport(t.Context(), report, now); err == nil || result != nil {
		t.Fatal("回执数据损坏时不应提交或返回部分名单")
	}
	assertBillingRolledBack(t, db)
	if err := db.Model(&User{}).Where("id = ?", 2).Update("traffic_used_bytes", 0).Error; err != nil {
		t.Fatal(err)
	}
	got, err := st.IngestTrafficReport(t.Context(), report, now)
	if err != nil || got.Duplicate || got.QuotaBilled[1] != 297 || got.QuotaBilled[2] != 300 {
		t.Fatalf("修复后重放没有按原始用量结算一次: %v", err)
	}
	if err := db.Model(&Plan{}).Where("name = ?", "batch").Update("traffic_limit_bytes", 0).Error; err != nil {
		t.Fatal(err)
	}
	got, err = st.IngestTrafficReport(t.Context(), report, now)
	if err != nil || !got.Duplicate || got.BlockedClients == nil || len(got.BlockedClients) != 0 || got.QuotaRemaining != nil || got.QuotaBilled != nil {
		t.Fatalf("全员不限流量时，回执未清空原策略: %v", err)
	}
}

// BenchmarkBillingAck 在同一份五千用户账本上测量单用户上报与重复回执，不含初始化开销。
func BenchmarkBillingAck(b *testing.B) {
	st, report := billingFixtureAt(b, 5000, ":memory:")
	report.UserDeltas = report.UserDeltas[:1]
	now := time.Now().UTC()
	if _, err := st.IngestTrafficReport(b.Context(), report, now); err != nil {
		b.Fatal(err)
	}
	for _, cfg := range []struct {
		name  string
		limit int64
	}{{"limited", 300}, {"unlimited", 0}} {
		if err := st.DB().Model(&Plan{}).Where("name = ?", "batch").Update("traffic_limit_bytes", cfg.limit).Error; err != nil {
			b.Fatal(err)
		}
		for _, op := range []string{"single", "duplicate"} {
			b.Run(cfg.name+"/"+op, func(b *testing.B) {
				b.ReportAllocs()
				want := 0
				if cfg.limit > 0 {
					want = 5000
				}
				for b.Loop() {
					if op == "single" {
						report.Seq++
						report.BatchID = fmt.Sprint(report.Seq)
					}
					got, err := st.IngestTrafficReport(b.Context(), report, now)
					if err != nil || got.Duplicate != (op == "duplicate") || len(got.QuotaRemaining) != want {
						b.Fatalf("计费回执错误: %v", err)
					}
				}
			})
		}
	}
}

func BenchmarkBillingBatch(b *testing.B) {
	st, report := billingFixture(b, 500)
	ctx, now := b.Context(), time.Now().UTC()
	b.ReportAllocs()
	for b.Loop() {
		report.Seq++
		report.BatchID = fmt.Sprint(report.Seq)
		if _, err := st.IngestTrafficReport(ctx, report, now); err != nil {
			b.Fatal(err)
		}
	}
}

func TestBillingPlanInboundOverrideParity(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	node := Node{Name: "override-node", TrafficMultiplier: 2.0}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	// 覆盖：正倍率(inb:1=0.5)、零倍率免费(inb:2=0)、负倍率忽略(inb:3=-1 -> 回退节点2.0)、
	// 缺multiplier(inb:4 -> 回退节点2.0)、非规范前导零键(inb:05 -> 忽略，回退节点2.0)、无关节点键(5 -> 忽略)。
	planValid := Plan{
		Name:              "ov-valid",
		TrafficLimitBytes: 10000,
		NodeOverridesJSON: `{"items":{"inb:1":{"multiplier":0.5},"inb:2":{"multiplier":0},"inb:3":{"multiplier":-1},"inb:4":{},"inb:05":{"multiplier":9},"5":{"multiplier":9}}}`,
	}
	planBroken := Plan{
		Name:              "ov-broken",
		TrafficLimitBytes: 10000,
		NodeOverridesJSON: `{broken`,
	}
	if err := st.DB().Create(&planValid).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&planBroken).Error; err != nil {
		t.Fatal(err)
	}
	uValid := User{Username: "u-valid", UUID: "u-valid", SubToken: "u-valid", PlanID: planValid.ID, Enabled: true}
	uBroken := User{Username: "u-broken", UUID: "u-broken", SubToken: "u-broken", PlanID: planBroken.ID, Enabled: true}
	if err := st.DB().Create(&uValid).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&uBroken).Error; err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	report := protocol.TrafficReportPayload{
		NodeID:     node.ID,
		XrayBootID: "ov-boot",
		BatchID:    "ov-1",
		Seq:        1,
		UserDeltas: []protocol.UserTrafficDelta{
			{UserID: uValid.ID, InboundID: 1, UpBytes: 100},  // 100 * 0.5 = 50
			{UserID: uValid.ID, InboundID: 2, UpBytes: 100},  // 100 * 0   = 0
			{UserID: uValid.ID, InboundID: 3, UpBytes: 100},  // 负值忽略 -> 节点 2.0 -> 200
			{UserID: uValid.ID, InboundID: 4, UpBytes: 100},  // nil 忽略 -> 节点 2.0 -> 200
			{UserID: uValid.ID, InboundID: 5, UpBytes: 100},  // "inb:05"/"5" 均不匹配 inb:5 -> 节点 2.0 -> 200
			{UserID: uBroken.ID, InboundID: 1, UpBytes: 100}, // 损坏 JSON 忽略 -> 节点 2.0 -> 200
		},
	}
	if _, err := st.IngestTrafficReport(t.Context(), report, now); err != nil {
		t.Fatal(err)
	}
	var gotValid, gotBroken User
	if err := st.DB().First(&gotValid, uValid.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().First(&gotBroken, uBroken.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotValid.TrafficUsedBytes != 650 {
		t.Fatalf("uValid billed=%d, want 650 (50+0+200+200+200)", gotValid.TrafficUsedBytes)
	}
	if gotBroken.TrafficUsedBytes != 200 {
		t.Fatalf("uBroken billed=%d, want 200", gotBroken.TrafficUsedBytes)
	}
}

func BenchmarkOfflineC4PlanOverrideLedger(b *testing.B) {
	var ovBuilder strings.Builder
	ovBuilder.WriteString(`{"items":{`)
	for i := 1; i <= 200; i++ {
		if i > 1 {
			ovBuilder.WriteByte(',')
		}
		fmt.Fprintf(&ovBuilder, `"inb:%d":{"multiplier":%.2f}`, i, float64(i%4)*0.5)
	}
	ovBuilder.WriteString(`}}`)
	overridesJSON := ovBuilder.String()

	for _, tc := range []struct {
		name     string
		distinct bool
	}{
		{"same_inbound_500", false},
		{"distinct_inbounds_500", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			st, err := Open(":memory:")
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = st.Close() })
			node := Node{Name: tc.name, TrafficMultiplier: 1.0}
			plan := Plan{Name: tc.name, TrafficLimitBytes: 1 << 50, NodeOverridesJSON: overridesJSON}
			if err := st.DB().Create(&node).Error; err != nil {
				b.Fatal(err)
			}
			if err := st.DB().Create(&plan).Error; err != nil {
				b.Fatal(err)
			}
			users := make([]User, 100)
			for i := range users {
				name := fmt.Sprintf("u-%s-%d", tc.name, i)
				users[i] = User{Username: name, UUID: name, SubToken: name, PlanID: plan.ID, Enabled: true}
			}
			if err := st.DB().CreateInBatches(&users, 50).Error; err != nil {
				b.Fatal(err)
			}
			deltas := make([]protocol.UserTrafficDelta, 500)
			for i := range deltas {
				inbID := uint(1)
				if tc.distinct {
					inbID = uint(i%200 + 1)
				}
				deltas[i] = protocol.UserTrafficDelta{
					UserID:    users[i%len(users)].ID,
					InboundID: inbID,
					UpBytes:   1024,
					DownBytes: 4096,
				}
			}
			now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
			var seq int64
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				seq++
				report := protocol.TrafficReportPayload{
					NodeID:     node.ID,
					XrayBootID: "bench",
					BatchID:    fmt.Sprintf("b-%d", seq),
					Seq:        seq,
					UserDeltas: deltas,
				}
				if _, err := st.IngestTrafficReport(b.Context(), report, now); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
