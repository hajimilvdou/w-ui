package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"gorm.io/gorm"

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

// TrafficCycleStart 返回当前配额周期起点，按 UTC 零点和每月 1 到 28 日结算。
func TrafficCycleStart(now time.Time, resetDay int) time.Time {
	year, month, day := now.UTC().Date()
	resetDay = min(28, max(1, resetDay))
	if day < resetDay {
		month--
	}
	return time.Date(year, month, resetDay, 0, 0, 0, 0, time.UTC)
}

// TrafficCycleStartDate 返回日账查询所用的周期首日，包含当天。
func TrafficCycleStartDate(now time.Time, resetDay int) string {
	return TrafficCycleStart(now, resetDay).Format(time.DateOnly)
}

// AdjustTrafficBytes 用于只读汇总和手动校准，结果限制在非负整数范围，避免超大用量回绕为零。
func AdjustTrafficBytes(base, delta int64) int64 {
	base = max(0, base)
	if delta > math.MaxInt64-base {
		return math.MaxInt64
	}
	return max(0, base+delta)
}

type nicTotals struct{ total, rx, tx int64 }

// --- 先补齐当天缺失的方向，再跨天累加，保留每天的奇数字节归属 ---
func (v *nicTotals) addDay(d store.NodeTrafficDaily) {
	rx, tx := d.NICDirections()
	v.total = AdjustTrafficBytes(v.total, max(0, d.NICTotalBytes))
	v.rx = AdjustTrafficBytes(v.rx, rx)
	v.tx = AdjustTrafficBytes(v.tx, tx)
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

// LoadNodeUsage 在同一快照读取节点和配额。日账失败时保留节点，供非流量监控继续使用。
func LoadNodeUsage(db *gorm.DB, now time.Time, withTraffic bool) ([]store.Node, map[uint]NodeCycleTraffic, error) {
	var nodes []store.Node
	var traffic map[uint]NodeCycleTraffic
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Omit("Secret", "SecretHash", "InstallTokenHash").Find(&nodes).Error; err != nil {
			nodes = nil
			return err
		}
		if !withTraffic || len(nodes) == 0 {
			return nil
		}
		// --- 保留事务连接，清除仅适用于节点表的筛选和排序 ---
		var err error
		traffic, err = QueryNodesCycleTraffic(tx.Session(&gorm.Session{NewDB: true}), nodes, now)
		return err
	})
	if err != nil {
		return nodes, nil, err
	}
	return nodes, traffic, nil
}

// QueryNodesCycleTraffic 从调用方的读事务中查询指定节点的本周期用量。
func QueryNodesCycleTraffic(tx *gorm.DB, nodes []store.Node, now time.Time) (map[uint]NodeCycleTraffic, error) {
	if len(nodes) == 0 {
		return map[uint]NodeCycleTraffic{}, nil
	}

	today := now.UTC().Format(time.DateOnly)
	earliestStart := today
	nodeIDs := make([]uint, 0, len(nodes))
	for _, n := range nodes {
		earliestStart = min(earliestStart, TrafficCycleStartDate(now, n.QuotaResetDay))
		nodeIDs = append(nodeIDs, n.ID)
	}

	var rows []store.NodeTrafficDaily
	err := tx.
		Select("node_id, stat_date, nic_total_bytes, nic_rx_bytes, nic_tx_bytes").
		Where("node_id IN ? AND stat_date BETWEEN ? AND ?", nodeIDs, earliestStart, today).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return ComputeNodesCycleTrafficFromRows(nodes, rows, now), nil
}

// ComputeNodesCycleTrafficFromRows computes cycle-accurate traffic totals from already-fetched
// NodeTrafficDaily rows (covering each node's QuotaResetDay cycle start), avoiding redundant SQLite queries.
func ComputeNodesCycleTrafficFromRows(nodes []store.Node, dailyRows []store.NodeTrafficDaily, now time.Time) map[uint]NodeCycleTraffic {
	out := make(map[uint]NodeCycleTraffic, len(nodes))
	if len(nodes) == 0 {
		return out
	}

	today := now.UTC().Format(time.DateOnly)
	startByNode := make(map[uint]string, len(nodes))
	for _, n := range nodes {
		startByNode[n.ID] = TrafficCycleStartDate(now, n.QuotaResetDay)
	}

	accByNode := make(map[uint]nicTotals, len(nodes))
	for _, r := range dailyRows {
		sd, ok := startByNode[r.NodeID]
		if !ok || r.StatDate < sd || r.StatDate > today {
			continue
		}
		a := accByNode[r.NodeID]
		a.addDay(r)
		accByNode[r.NodeID] = a
	}

	for _, n := range nodes {
		a := accByNode[n.ID]
		used, rx, tx := ComputeMonthlyNodeTraffic(n, a.total, a.rx, a.tx)
		out[n.ID] = NodeCycleTraffic{
			CycleStartDate: startByNode[n.ID],
			RawTotal:       a.total,
			RawRx:          a.rx,
			RawTx:          a.tx,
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
