package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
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
	for _, table := range []any{&TrafficDaily{}, &NodeTrafficDaily{}, &AgentReportBootState{}} {
		var count int64
		if err := st.DB().Model(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("%T 未回滚: %d, %v", table, count, err)
		}
	}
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
