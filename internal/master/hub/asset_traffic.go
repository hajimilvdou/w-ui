package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"w-ui/internal/master/store"
)

// DefaultFXRates returns baseline currency-to-CNY conversion rates for all 10 supported billing currencies.
func DefaultFXRates() map[string]float64 {
	return map[string]float64{
		"CNY": 1.0,
		"USD": 7.25,
		"EUR": 7.85,
		"GBP": 9.20,
		"HKD": 0.93,
		"JPY": 0.048,
		"TWD": 0.225,
		"SGD": 5.40,
		"AUD": 4.75,
		"CAD": 5.20,
	}
}

// LoadFXRates reads custom admin FX rates from SystemSetting merged on top of DefaultFXRates.
func LoadFXRates(ctx context.Context, st *store.Store) map[string]float64 {
	rates := DefaultFXRates()
	if st == nil {
		return rates
	}
	raw := strings.TrimSpace(st.GetSetting(ctx, store.SettingFXRatesJSON, ""))
	if raw == "" {
		return rates
	}
	var custom map[string]float64
	if err := json.Unmarshal([]byte(raw), &custom); err == nil {
		for k, v := range custom {
			ck := strings.ToUpper(strings.TrimSpace(k))
			if ck != "" && v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
				rates[ck] = v
			}
		}
	}
	rates["CNY"] = 1.0
	return rates
}

// CurrencySymbol returns the concise display symbol for a 3-letter ISO currency code.
func CurrencySymbol(code string) string {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "CNY", "RMB":
		return "¥"
	case "USD":
		return "$"
	case "EUR":
		return "€"
	case "GBP":
		return "£"
	case "HKD":
		return "HK$"
	case "JPY":
		return "JP¥"
	case "TWD":
		return "NT$"
	case "SGD":
		return "S$"
	case "AUD":
		return "A$"
	case "CAD":
		return "C$"
	default:
		return "$"
	}
}

// TrafficCycleStartDate computes the YYYY-MM-DD inclusive start date of a node's active monthly
// traffic cycle given its QuotaResetDay (1..28).
func TrafficCycleStartDate(now time.Time, resetDay int) string {
	utc := now.UTC()
	if resetDay < 1 {
		resetDay = 1
	}
	if resetDay > 28 {
		resetDay = 28
	}
	year, month, day := utc.Date()
	if day >= resetDay {
		return fmt.Sprintf("%04d-%02d-%02d", year, int(month), resetDay)
	}
	prev := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	py, pm, _ := prev.Date()
	return fmt.Sprintf("%04d-%02d-%02d", py, int(pm), resetDay)
}

// NodeCycleTraffic holds raw and calibrated traffic totals for one node's active billing traffic cycle.
type NodeCycleTraffic struct {
	CycleStartDate string
	RawTotal       int64
	RawRx          int64
	RawTx          int64
	Used           int64
	Rx             int64
	Tx             int64
}

// QueryNodesCycleTraffic queries NodeTrafficDaily once for the past ~62 days and aggregates each node's
// current cycle strictly from its configured QuotaResetDay, then applies TrafficOffsetRx/Tx & TrafficCalcMode.
func QueryNodesCycleTraffic(ctx context.Context, st *store.Store, nodes []store.Node, now time.Time) map[uint]NodeCycleTraffic {
	out := make(map[uint]NodeCycleTraffic, len(nodes))
	if st == nil || len(nodes) == 0 {
		return out
	}

	startByNode := make(map[uint]string, len(nodes))
	earliestStart := ""
	nodeIDs := make([]uint, 0, len(nodes))
	for _, n := range nodes {
		sd := TrafficCycleStartDate(now, n.QuotaResetDay)
		startByNode[n.ID] = sd
		nodeIDs = append(nodeIDs, n.ID)
		if earliestStart == "" || sd < earliestStart {
			earliestStart = sd
		}
	}

	type dailyRow struct {
		NodeID   uint
		StatDate string
		Total    int64
		Rx       int64
		Tx       int64
	}
	var rows []dailyRow
	_ = st.ReadDB().WithContext(ctx).
		Model(&store.NodeTrafficDaily{}).
		Select("node_id, stat_date, nic_total_bytes as total, nic_rx_bytes as rx, nic_tx_bytes as tx").
		Where("node_id IN ? AND stat_date >= ?", nodeIDs, earliestStart).
		Scan(&rows).Error

	type rawAcc struct {
		total, rx, tx int64
	}
	accByNode := make(map[uint]*rawAcc, len(nodes))
	for _, r := range rows {
		if r.StatDate < startByNode[r.NodeID] {
			continue
		}
		a := accByNode[r.NodeID]
		if a == nil {
			a = &rawAcc{}
			accByNode[r.NodeID] = a
		}
		a.total += r.Total
		a.rx += r.Rx
		a.tx += r.Tx
	}

	for _, n := range nodes {
		var rt, rrx, rtx int64
		if a := accByNode[n.ID]; a != nil {
			rt, rrx, rtx = a.total, a.rx, a.tx
		}
		used, rx, tx := ComputeMonthlyNodeTraffic(n, rt, rrx, rtx)
		out[n.ID] = NodeCycleTraffic{
			CycleStartDate: startByNode[n.ID],
			RawTotal:       rt,
			RawRx:          rrx,
			RawTx:          rtx,
			Used:           used,
			Rx:             rx,
			Tx:             tx,
		}
	}
	return out
}

// ComputeNodesCycleTrafficFromRows computes cycle-accurate traffic totals from already-fetched
// NodeTrafficDaily rows (covering each node's QuotaResetDay cycle start), avoiding redundant SQLite queries.
func ComputeNodesCycleTrafficFromRows(nodes []store.Node, dailyRows []store.NodeTrafficDaily, now time.Time) map[uint]NodeCycleTraffic {
	out := make(map[uint]NodeCycleTraffic, len(nodes))
	if len(nodes) == 0 {
		return out
	}

	startByNode := make(map[uint]string, len(nodes))
	for _, n := range nodes {
		startByNode[n.ID] = TrafficCycleStartDate(now, n.QuotaResetDay)
	}

	type rawAcc struct {
		total, rx, tx int64
	}
	accByNode := make(map[uint]*rawAcc, len(nodes))
	for _, r := range dailyRows {
		sd, ok := startByNode[r.NodeID]
		if !ok || r.StatDate < sd {
			continue
		}
		a := accByNode[r.NodeID]
		if a == nil {
			a = &rawAcc{}
			accByNode[r.NodeID] = a
		}
		a.total += r.NICTotalBytes
		a.rx += r.NICRxBytes
		a.tx += r.NICTxBytes
	}

	for _, n := range nodes {
		var rt, rrx, rtx int64
		if a := accByNode[n.ID]; a != nil {
			rt, rrx, rtx = a.total, a.rx, a.tx
		}
		used, rx, tx := ComputeMonthlyNodeTraffic(n, rt, rrx, rtx)
		out[n.ID] = NodeCycleTraffic{
			CycleStartDate: startByNode[n.ID],
			RawTotal:       rt,
			RawRx:          rrx,
			RawTx:          rtx,
			Used:           used,
			Rx:             rx,
			Tx:             tx,
		}
	}
	return out
}

// CycleDurationSpec returns (months, nominalDays) for any supported billing cycle.
func CycleDurationSpec(cycle string) (months int, days float64) {
	switch strings.ToLower(strings.TrimSpace(cycle)) {
	case "quarterly":
		return 3, 91.25
	case "semiannual":
		return 6, 182.5
	case "yearly":
		return 12, 365.0
	case "biennial":
		return 24, 730.0
	case "triennial":
		return 36, 1095.0
	case "onetime":
		return 0, 0
	case "free":
		return 0, 0
	default: // monthly
		return 1, 30.0
	}
}

// NodeAssetValuation holds normalized CNY costs, effective expiry (respecting auto-renew), and remaining value.
type NodeAssetValuation struct {
	MonthlyCNY        float64
	YearlyCNY         float64
	RemainingCNY      float64
	EffectiveExpireAt *time.Time
	ExpireDays        *int
	ExpireDate        string
}

// ComputeNodeAssetValuation computes recurring cost and real-time remaining value (剩余价值) for one server.
func ComputeNodeAssetValuation(node store.Node, fxRates map[string]float64, now time.Time) NodeAssetValuation {
	var res NodeAssetValuation
	cycle := strings.ToLower(strings.TrimSpace(node.BillingCycle))
	if cycle == "" {
		cycle = "monthly"
	}

	rate := fxRates[strings.ToUpper(strings.TrimSpace(node.BillingCurrency))]
	if rate <= 0 {
		rate = 1.0
	}
	priceCNY := node.BillingAmount * rate
	if priceCNY < 0 {
		priceCNY = 0
	}

	if cycle == "onetime" {
		res.ExpireDate = "永久"
		res.RemainingCNY = priceCNY
		return res
	}
	if cycle == "free" {
		if node.BillingExpireAt != nil {
			eff := rollAutoRenewExpiry(*node.BillingExpireAt, 1, node.BillingAutoRenew, now)
			res.EffectiveExpireAt = &eff
			res.ExpireDate = eff.UTC().Format("2006-01-02")
			days := calcExpireDays(eff, now)
			res.ExpireDays = &days
		}
		return res
	}

	months, cycleDays := CycleDurationSpec(cycle)
	if months <= 0 {
		months = 1
		cycleDays = 30.0
	}

	res.MonthlyCNY = priceCNY / float64(months)
	res.YearlyCNY = res.MonthlyCNY * 12.0

	if node.BillingExpireAt != nil {
		eff := rollAutoRenewExpiry(*node.BillingExpireAt, months, node.BillingAutoRenew, now)
		res.EffectiveExpireAt = &eff
		res.ExpireDate = eff.UTC().Format("2006-01-02")
		days := calcExpireDays(eff, now)
		res.ExpireDays = &days

		remHours := eff.Sub(now).Hours()
		if remHours > 0 && priceCNY > 0 && cycleDays > 0 {
			ratio := (remHours / 24.0) / cycleDays
			if ratio > 1.0 {
				ratio = 1.0
			}
			res.RemainingCNY = priceCNY * ratio
		}
	}
	return res
}

func rollAutoRenewExpiry(exp time.Time, cycleMonths int, autoRenew bool, now time.Time) time.Time {
	eff := exp.UTC()
	if !autoRenew || cycleMonths <= 0 {
		return eff
	}
	// Roll forward whole billing periods until expiry is in the future (guard max 120 iterations).
	for i := 0; i < 120 && !eff.After(now); i++ {
		eff = eff.AddDate(0, cycleMonths, 0)
	}
	return eff
}

func calcExpireDays(exp time.Time, now time.Time) int {
	days := int(math.Ceil(exp.Sub(now).Hours() / 24.0))
	if days < 0 {
		days = 0
	}
	return days
}

// ConvertFromCNY converts a CNY value into targetCurrency (CNY | USD | EUR | HKD) rounded to 2 decimals.
func ConvertFromCNY(cny float64, targetCurrency string, fxRates map[string]float64) float64 {
	tc := strings.ToUpper(strings.TrimSpace(targetCurrency))
	if tc == "" || tc == "CNY" {
		return math.Round(cny*100) / 100
	}
	rate := fxRates[tc]
	if rate <= 0 {
		return math.Round(cny*100) / 100
	}
	return math.Round((cny/rate)*100) / 100
}

// FormatBillingBadge produces a compact badge string e.g. "$3.99/月", "¥99.00/年", "$29.00/永久", "免费".
func FormatBillingBadge(currency string, amount float64, cycle string) string {
	c := strings.ToLower(strings.TrimSpace(cycle))
	if c == "free" || amount <= 0 {
		return "免费"
	}
	sym := CurrencySymbol(currency)
	switch c {
	case "quarterly":
		return fmt.Sprintf("%s%.2f/季", sym, amount)
	case "semiannual":
		return fmt.Sprintf("%s%.2f/半年", sym, amount)
	case "yearly":
		return fmt.Sprintf("%s%.2f/年", sym, amount)
	case "biennial":
		return fmt.Sprintf("%s%.2f/2年", sym, amount)
	case "triennial":
		return fmt.Sprintf("%s%.2f/3年", sym, amount)
	case "onetime":
		return fmt.Sprintf("%s%.2f/永久", sym, amount)
	default:
		return fmt.Sprintf("%s%.2f/月", sym, amount)
	}
}
