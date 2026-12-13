package api

import (
	"math"
	"strings"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// --- 周期起点与日账共用，月底和跨年都按真实的 UTC 时长计算 ---
func computeCycleElapsedPct(now time.Time, resetDay int) float64 {
	start := hub.TrafficCycleStart(now, resetDay)
	return 100 * float64(now.Sub(start)) / float64(start.AddDate(0, 1, 0).Sub(start))
}

func daysUntilResetDay(now time.Time, resetDay int) float64 {
	next := hub.TrafficCycleStart(now, resetDay).AddDate(0, 1, 0)
	return next.Sub(now).Hours() / 24
}

func quotaPace(usedPct, elapsedPct float64, exhausted bool) string {
	switch {
	case exhausted:
		return "exhausted"
	case elapsedPct > 5 && usedPct > elapsedPct:
		return "exhaust_early"
	case usedPct > elapsedPct*1.2 && usedPct > 15:
		return "fast"
	default:
		return "normal"
	}
}

type weeklyNIC struct{ total, rx, tx int64 }

type quotaForecast struct {
	average                             int64
	projected, daysToExhaust, earlyDays float64
}

// --- 七日速率只取实际网卡增量，手动校准值已包含在当期用量中 ---
func forecastQuota(n store.Node, cycle hub.NodeCycleTraffic, week weeklyNIC, daysLeft float64) quotaForecast {
	weekly, rx, tx := hub.ComputeMonthlyNodeTraffic(store.Node{TrafficCalcMode: n.TrafficCalcMode}, week.total, week.rx, week.tx)
	f := quotaForecast{average: weekly / 7}
	if cycle.Used >= n.MonthlyQuotaBytes || weekly == 0 {
		return f
	}

	// --- 日账展示最低为零，未抵完的负校正仍会抵扣后续用量 ---
	baseRx, baseTx := float64(cycle.Rx), float64(cycle.Tx)
	if n.TrafficOffsetRx < 0 || n.TrafficOffsetTx < 0 {
		_, rawRx, rawTx := hub.ComputeMonthlyNodeTraffic(store.Node{}, cycle.RawTotal, cycle.RawRx, cycle.RawTx)
		baseRx = float64(rawRx + n.TrafficOffsetRx)
		baseTx = float64(rawTx + n.TrafficOffsetTx)
	}

	// --- 每个方向分别外推。双向合计时，单向先触顶也算耗尽 ---
	days := math.Inf(1)
	project := func(base float64, increment int64) {
		if increment <= 0 {
			return
		}
		days = min(days, (float64(n.MonthlyQuotaBytes)-base)*7/float64(increment))
		add := base - float64(cycle.Used) + float64(increment)*daysLeft/7
		f.projected = max(f.projected, add)
	}
	mode := strings.ToLower(strings.TrimSpace(n.TrafficCalcMode))
	if mode != "up_only" {
		project(baseRx, rx)
	}
	if mode != "down_only" {
		project(baseTx, tx)
	}
	if mode != "max" && mode != "up_only" && mode != "down_only" {
		// 两个方向分别扣减后再相加，等于取 0、上行、下行、两者之和的最大值。
		project(baseRx+baseTx, weekly)
	}
	f.daysToExhaust = math.Floor(days)
	f.earlyDays = max(0, math.Ceil(daysLeft-days))
	return f
}
