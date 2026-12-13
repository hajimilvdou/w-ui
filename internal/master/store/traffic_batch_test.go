package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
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
