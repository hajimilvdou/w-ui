package hub

import (
	"context"
	"math"
	"testing"
	"time"

	"w-ui/internal/master/store"
)

func TestTrafficCycleStartDate(t *testing.T) {
	now := time.Date(2026, 5, 15, 12, 0, 0, 0, time.UTC)
	if got := TrafficCycleStartDate(now, 1); got != "2026-05-01" {
		t.Fatalf("resetDay=1 expected 2026-05-01, got %s", got)
	}
	if got := TrafficCycleStartDate(now, 15); got != "2026-05-15" {
		t.Fatalf("resetDay=15 expected 2026-05-15, got %s", got)
	}
	if got := TrafficCycleStartDate(now, 20); got != "2026-04-20" {
		t.Fatalf("resetDay=20 expected 2026-04-20, got %s", got)
	}
	jan := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	if got := TrafficCycleStartDate(jan, 10); got != "2025-12-10" {
		t.Fatalf("year rollover expected 2025-12-10, got %s", got)
	}
}

func TestComputeNodeAssetValuationAndAutoRenew(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	fx := DefaultFXRates()

	// 1. Yearly USD node with 182.5 days remaining -> ~50% remaining value
	expHalfYear := now.Add(time.Duration(182.5 * 24 * float64(time.Hour)))
	n1 := store.Node{
		BillingCurrency: "USD",
		BillingAmount:   120.0,
		BillingCycle:    "yearly",
		BillingExpireAt: &expHalfYear,
	}
	v1 := ComputeNodeAssetValuation(n1, fx, now)
	if math.Abs(v1.MonthlyCNY-72.5) > 0.01 {
		t.Fatalf("yearly $120 monthlyCNY expected 72.5, got %.2f", v1.MonthlyCNY)
	}
	if math.Abs(v1.RemainingCNY-(120.0*7.25*0.5)) > 1.0 {
		t.Fatalf("half-year remaining value expected ~435 CNY, got %.2f", v1.RemainingCNY)
	}

	// 2. Auto-renewing monthly node whose original expiry was 2 months ago rolls forward cleanly!
	pastExp := time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	n2 := store.Node{
		BillingCurrency:  "EUR",
		BillingAmount:    10.0,
		BillingCycle:     "monthly",
		BillingExpireAt:  &pastExp,
		BillingAutoRenew: true,
	}
	v2 := ComputeNodeAssetValuation(n2, fx, now)
	if v2.ExpireDate != "2026-06-15" {
		t.Fatalf("auto-renew monthly rollover expected 2026-06-15, got %s", v2.ExpireDate)
	}
	if v2.ExpireDays == nil || *v2.ExpireDays != 14 {
		t.Fatalf("auto-renew days left expected 14, got %v", v2.ExpireDays)
	}
	if v2.RemainingCNY <= 0 {
		t.Fatalf("auto-renew remaining value should be positive, got %.2f", v2.RemainingCNY)
	}

	// 3. One-time permanent server has 0 monthly cost, full remaining value, and "永久" label
	n3 := store.Node{
		BillingCurrency: "CNY",
		BillingAmount:   199.0,
		BillingCycle:    "onetime",
	}
	v3 := ComputeNodeAssetValuation(n3, fx, now)
	if v3.MonthlyCNY != 0 || v3.RemainingCNY != 199.0 || v3.ExpireDate != "永久" {
		t.Fatalf("onetime valuation unexpected: %+v", v3)
	}
	if FormatBillingBadge("CNY", 199, "onetime") != "¥199.00/永久" {
		t.Fatalf("unexpected onetime badge: %s", FormatBillingBadge("CNY", 199, "onetime"))
	}

	// 4. Semiannual / Biennial / Triennial cycles
	nSemi := store.Node{BillingCurrency: "CNY", BillingAmount: 60, BillingCycle: "semiannual"}
	if v := ComputeNodeAssetValuation(nSemi, fx, now); math.Abs(v.MonthlyCNY-10.0) > 0.01 {
		t.Fatalf("semiannual expected 10/mo, got %.2f", v.MonthlyCNY)
	}
	nBien := store.Node{BillingCurrency: "CNY", BillingAmount: 240, BillingCycle: "biennial"}
	if v := ComputeNodeAssetValuation(nBien, fx, now); math.Abs(v.MonthlyCNY-10.0) > 0.01 {
		t.Fatalf("biennial expected 10/mo, got %.2f", v.MonthlyCNY)
	}
	nTri := store.Node{BillingCurrency: "CNY", BillingAmount: 360, BillingCycle: "triennial"}
	if v := ComputeNodeAssetValuation(nTri, fx, now); math.Abs(v.MonthlyCNY-10.0) > 0.01 {
		t.Fatalf("triennial expected 10/mo, got %.2f", v.MonthlyCNY)
	}
}

func TestSnapshotTrafficCycleAndAssetSettings(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	h := NewHub(st)
	now := time.Now().UTC()
	exp := now.Add(180 * 24 * time.Hour)
	node := store.Node{
		Name:              "asset-node",
		RegionCode:        "JP",
		PublicVisible:     true,
		MonthlyQuotaBytes: 1000 * 1073741824,
		TrafficCalcMode:   "max",
		TrafficOffsetRx:   50 * 1073741824,
		TrafficOffsetTx:   120 * 1073741824,
		QuotaResetDay:     10,
		BillingCurrency:   "USD",
		BillingAmount:     100.0,
		BillingCycle:      "yearly",
		BillingExpireAt:   &exp,
		BillingAutoRenew:  true,
	}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}

	_ = st.SetSetting(ctx, store.SettingProbeShowBilling, "true")
	_ = st.SetSetting(ctx, store.SettingProbeAssetCurrency, "USD")
	_ = st.SetSetting(ctx, store.SettingProbeAssetPeriod, "remaining")
	_ = st.SetSetting(ctx, store.SettingProbeShowTraffic, "true")
	_ = st.SetSetting(ctx, store.SettingProbeShowExpire, "true")
	_ = st.SetSetting(ctx, store.SettingProbeShowCarriers, "false")

	snap := h.BuildPublicProbeSnapshot(ctx)
	if !snap.ShowTraffic || snap.ShowCarriers || !snap.ShowExpire || !snap.BillingVisible {
		t.Fatalf("unexpected visibility flags: %+v", snap)
	}
	if snap.AssetCurrency != "USD" || snap.AssetSymbol != "$" || snap.AssetPeriod != "remaining" {
		t.Fatalf("unexpected asset display settings: %s %s %s", snap.AssetCurrency, snap.AssetSymbol, snap.AssetPeriod)
	}
	if snap.TotalRemainingValue == nil || *snap.TotalRemainingValue < 40 || *snap.TotalRemainingValue > 60 {
		t.Fatalf("expected ~49.3 USD remaining value, got %v", snap.TotalRemainingValue)
	}
	if len(snap.Nodes) != 1 || snap.Nodes[0].TrafficResetDay != 10 {
		t.Fatalf("expected traffic_reset_day=10, got %+v", snap.Nodes)
	}
	// Max(50GB rx, 120GB tx) = 120GB
	if snap.Nodes[0].MonthlyUsedBytes != 120*1073741824 {
		t.Fatalf("expected max(50,120)=120GB used, got %d", snap.Nodes[0].MonthlyUsedBytes)
	}
	if snap.Nodes[0].Billing == nil || !snap.Nodes[0].Billing.AutoRenew || snap.Nodes[0].Billing.RemainingLabel == "" {
		t.Fatalf("expected populated billing with auto_renew & remaining_label, got %+v", snap.Nodes[0].Billing)
	}

	// Verify server-side privacy stripping when show_traffic=false
	_ = st.SetSetting(ctx, store.SettingProbeShowTraffic, "false")
	snapHidden := h.BuildPublicProbeSnapshot(ctx)
	if snapHidden.ShowTraffic {
		t.Fatalf("expected ShowTraffic=false")
	}
	if snapHidden.Nodes[0].MonthlyUsedBytes != 0 || snapHidden.Nodes[0].MonthlyQuotaBytes != 0 || snapHidden.Nodes[0].TrafficResetDay != 0 {
		t.Fatalf("expected monthly traffic fields stripped when show_traffic=false, got %+v", snapHidden.Nodes[0])
	}
}
