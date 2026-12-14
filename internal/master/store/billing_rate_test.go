package store

import (
	"errors"
	"math"
	"testing"
	"time"

	"w-ui/internal/billing"
	"w-ui/pkg/protocol"
)

func TestBillingRateQuotaThreshold(t *testing.T) {
	u := User{Enabled: true, Plan: Plan{TrafficLimitBytes: 100}}
	for mult, want := range map[float64]int64{-1: 100, 0: 0, 1: 100, 2: 50, 1e-20: math.MaxInt64} {
		if got := ComputeQuotaRemainingBytes(&u, mult, time.Now()); got != want {
			t.Errorf("倍率 %g 阈值为 %d，期望 %d", mult, got, want)
		}
	}
}

// --- 原始阈值只控制提前上报，实际余额始终是未折算的计费字节 ---
func TestBillingQuotaDecimalThreshold(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		mode          string
		mult          float64
		balance, want int64
	}{
		{"both", 0.56, 7, 13},
		{"down_only", 1.12, 14, 13},
		{"up_only", 1.36, 17, 13},
		{"double_2x", 0.56, 14, 13},
		{"double_2x", 1.5, 700, 233},
		{"both", 2, 1<<53 + 1, 1<<52 + 1},
		{"both", 0.5, math.MaxInt64 / 2, math.MaxInt64 - 1},
		{"double_2x", 1, math.MaxInt64 - 2, 1<<62 - 1},
	} {
		u := User{Enabled: true, Plan: Plan{TrafficLimitBytes: tc.balance, TrafficCalcMode: tc.mode}}
		raw := ComputeQuotaRemainingBytes(&u, tc.mult, now)
		if raw != tc.want || u.QuotaBalanceAdjustment(raw) != tc.balance {
			t.Errorf("%s 剩余 %d 字节，倍率 %g，原始阈值 %d，期望 %d", tc.mode, tc.balance, tc.mult, raw, tc.want)
		}
	}
}

func TestBillingRateDecimal(t *testing.T) {
	st, report := billingFixtureAt(t, 1, ":memory:")
	db := st.DB()
	const rules = `{"items":{"inb:1":{"multiplier":0.29},"inb:2":{"multiplier":0}}}`
	if err := db.Model(&Plan{}).Where("id = ?", 1).Update("node_overrides_json", rules).Error; err != nil {
		t.Fatal(err)
	}
	report.UserDeltas = []protocol.UserTrafficDelta{
		{UserID: 1, InboundID: 1, UpBytes: 20, DownBytes: 30},
		{UserID: 1, InboundID: 2, DownBytes: 100},
		{UserID: 1, InboundID: 3, UpBytes: 1},
	}
	now := time.Now().UTC()
	for _, dup := range []bool{false, true} {
		result, err := st.IngestTrafficReport(t.Context(), report, now)
		if err != nil || result.Duplicate != dup {
			t.Fatalf("上报去重异常 %v", err)
		}
	}
	var user User
	if err := db.First(&user, 1).Error; err != nil || user.TrafficUsedBytes != 17 {
		t.Fatalf("应扣 15 + 0 + 2 字节，实际 %d，错误 %v", user.TrafficUsedBytes, err)
	}
	var rows []TrafficDaily
	if err := db.Order("inbound_id").Find(&rows).Error; err != nil || len(rows) != 3 || rows[0].BilledBytes != 15 || rows[1].BilledBytes != 0 || rows[2].BilledBytes != 2 {
		t.Fatal("明细与套餐倍率不匹配")
	}
}

func TestBillingRateOverflowRollback(t *testing.T) {
	for _, tc := range []struct {
		name           string
		used, up, down int64
		repeat         bool
	}{
		{"单条扣量", 0, math.MaxInt64, 1, false},
		{"批内合计", 0, math.MaxInt64 / 2, 0, true},
		{"用户累计", math.MaxInt64 - 1, 1, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, report := billingFixtureAt(t, 1, ":memory:")
			db := st.DB()
			if err := db.Model(&User{}).Where("id = ?", 1).Update("traffic_used_bytes", tc.used).Error; err != nil {
				t.Fatal(err)
			}
			d := protocol.UserTrafficDelta{UserID: 1, InboundID: 1, UpBytes: tc.up, DownBytes: tc.down}
			report.UserDeltas = []protocol.UserTrafficDelta{d}
			if tc.repeat {
				d.InboundID++
				report.UserDeltas = append(report.UserDeltas, d)
			}
			now := time.Now().UTC()
			if _, err := st.IngestTrafficReport(t.Context(), report, now); err == nil {
				t.Fatal("溢出仍被确认入账")
			}
			assertBillingRolledBack(t, db)
			var user User
			if err := db.First(&user, 1).Error; err != nil || user.TrafficUsedBytes != tc.used {
				t.Fatal("异常批次改写了已用流量")
			}
		})
	}
}

func TestBillingRateDailyOverflowReplay(t *testing.T) {
	st, report := billingFixtureAt(t, 1, ":memory:")
	now := time.Now().UTC()
	db := st.DB()
	daily := TrafficDaily{StatDate: now.Format(time.DateOnly), NodeID: report.NodeID, UserID: 1, InboundID: 1, BilledBytes: math.MaxInt64 - 2}
	if err := db.Create(&daily).Error; err != nil {
		t.Fatal(err)
	}
	// --- 同一批内含一条新增和一条会溢出的旧明细，必须同时回滚 ---
	report.UserDeltas = append(report.UserDeltas, protocol.UserTrafficDelta{UserID: 1, InboundID: 2, DownBytes: 2})
	if _, err := st.IngestTrafficReport(t.Context(), report, now); err == nil {
		t.Fatal("日明细累计溢出未回滚")
	}
	var rows []TrafficDaily
	if err := db.Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].BilledBytes != daily.BilledBytes {
		t.Fatal("累计溢出写入了部分明细")
	}
	if err := db.Model(&daily).Update("billed_bytes", 0).Error; err != nil {
		t.Fatal(err)
	}
	result, err := st.IngestTrafficReport(t.Context(), report, now)
	if err != nil || result.Duplicate {
		t.Fatalf("修正后未能重放，错误 %v", err)
	}
	var user User
	if err := db.First(&user, 1).Error; err != nil || user.TrafficUsedBytes != 6 {
		t.Fatal("重放未按一次完整批次计费")
	}
}

func TestBillingNodeDailyOverflowRollback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial NodeTrafficDaily
		delta   protocol.TrafficReportPayload
	}{
		{"收发合计", NodeTrafficDaily{}, protocol.TrafficReportPayload{NICRxDeltaBytes: math.MaxInt64, NICTxDeltaBytes: 1}},
		{"网卡日累计", NodeTrafficDaily{NICTotalBytes: math.MaxInt64}, protocol.TrafficReportPayload{NICDeltaBytes: 1}},
		{"接收日累计", NodeTrafficDaily{NICRxBytes: math.MaxInt64}, protocol.TrafficReportPayload{NICRxDeltaBytes: 1}},
		{"发送日累计", NodeTrafficDaily{NICTxBytes: math.MaxInt64}, protocol.TrafficReportPayload{NICTxDeltaBytes: 1}},
		{"代理日累计", NodeTrafficDaily{ProxyTotalBytes: math.MaxInt64}, protocol.TrafficReportPayload{ProxyBytes: 1}},
		{"链式日累计", NodeTrafficDaily{ChainTotalBytes: math.MaxInt64}, protocol.TrafficReportPayload{ChainBytes: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, valid := billingFixtureAt(t, 1, ":memory:")
			db := st.DB()
			now := time.Now().UTC()
			before := tc.initial
			before.NodeID, before.StatDate = valid.NodeID, now.Format(time.DateOnly)
			before.PeakSpeedBps = 12
			if err := db.Create(&before).Error; err != nil {
				t.Fatal(err)
			}
			bad := tc.delta
			bad.NodeID, bad.XrayBootID, bad.Seq, bad.BatchID = valid.NodeID, valid.XrayBootID, valid.Seq, valid.BatchID
			bad.UserDeltas, bad.PeakSpeedBps = valid.UserDeltas, 50
			if res, err := st.IngestTrafficReport(t.Context(), bad, now); !errors.Is(err, billing.ErrOverflow) || res != nil {
				t.Fatalf("节点计数越界仍返回入账结果或错误类型不符: %v", err)
			}
			var after NodeTrafficDaily
			if err := db.First(&after, before.ID).Error; err != nil || after != before {
				t.Fatalf("写入失败后节点日账发生变化: %+v, %v", after, err)
			}
			// --- 修正同一序号后必须允许重报，随后重复到达不再扣量 ---
			for _, dup := range []bool{false, true} {
				res, err := st.IngestTrafficReport(t.Context(), valid, now)
				if err != nil || res.Duplicate != dup {
					t.Fatalf("重报水位异常: %v", err)
				}
			}
			var user User
			if err := db.First(&user, 1).Error; err != nil || user.TrafficUsedBytes != 3 {
				t.Fatalf("用户应仅扣一次，实扣 %d: %v", user.TrafficUsedBytes, err)
			}
		})
	}
}

func TestBillingNodeDailyExactLimit(t *testing.T) {
	st, report := billingFixtureAt(t, 1, ":memory:")
	now := time.Now().UTC()
	report.NICDeltaBytes, report.ProxyBytes, report.PeakSpeedBps = math.MaxInt64-2, math.MaxInt64-2, 5
	if _, err := st.IngestTrafficReport(t.Context(), report, now); err != nil {
		t.Fatal(err)
	}
	report.Seq++
	report.BatchID = "two"
	report.NICDeltaBytes, report.NICRxDeltaBytes, report.NICTxDeltaBytes = 0, 1, 1
	report.ProxyBytes, report.PeakSpeedBps = 2, 8
	for range 2 {
		if _, err := st.IngestTrafficReport(t.Context(), report, now); err != nil {
			t.Fatal(err)
		}
	}
	var got NodeTrafficDaily
	if err := st.DB().First(&got).Error; err != nil || got.NICTotalBytes != math.MaxInt64 ||
		got.NICRxBytes != math.MaxInt64/2 || got.NICTxBytes != math.MaxInt64/2+1 ||
		got.ProxyTotalBytes != math.MaxInt64 || got.PeakSpeedBps != 8 {
		t.Fatalf("恰好达到上限时应保留精确整数和峰值: %+v, %v", got, err)
	}
}

func TestBillingRateModes(t *testing.T) {
	rates := make(billing.Rates)
	for _, tc := range []struct {
		mode       string
		up, down   int64
		multiplier float64
		want       int64
	}{
		{"up_only", 50, 100, 0.29, 15},
		{"down_only", 50, 100, 0.29, 29},
		{"double_2x", 10, 15, 0.29, 15},
		{"both", math.MaxInt64, 0, 1, math.MaxInt64},
		{"both", math.MaxInt64, math.MaxInt64, 0.5, math.MaxInt64},
		{"double_2x", math.MaxInt64, math.MaxInt64, 0, 0},
	} {
		got, err := rates.Charge(tc.mode, tc.up, tc.down, tc.multiplier)
		if err != nil || got != tc.want {
			t.Errorf("%s ×%g，实际 %d，期望 %d，错误 %v", tc.mode, tc.multiplier, got, tc.want, err)
		}
	}
}
