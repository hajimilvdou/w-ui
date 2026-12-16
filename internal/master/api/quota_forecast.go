package api

import (
	"math"
	"math/bits"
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

type quotaForecast struct {
	average                             int64
	projected, daysToExhaust, earlyDays float64
}

// --- 总字节数可能超出 int64，先保留进位，求出平均值后再限制显示范围 ---
type byteSum struct{ hi, lo uint64 }

func (s *byteSum) add(n int64) {
	lo, carry := bits.Add64(s.lo, uint64(max(0, n)), 0)
	s.lo, s.hi = lo, s.hi+carry
}

func (s byteSum) total() int64 { return s.average(1) }

func (s byteSum) average(count uint64) int64 {
	if count == 0 {
		return 0
	}
	if s.hi >= count {
		return math.MaxInt64
	}
	q, _ := bits.Div64(s.hi, s.lo, count)
	return int64(min(q, math.MaxInt64))
}

func (s byteSum) estimate() float64 {
	return float64(s.hi)*0x1p64 + float64(s.lo)
}

type weeklyNIC struct{ rx, tx byteSum }

// --- 历史筛选不能改变最近七天的预测，流量页和备用线路共用同一个窗口。 ---
func recentNIC(rows []store.NodeTrafficDaily, start, today string) map[uint]weeklyNIC {
	week := make(map[uint]weeklyNIC)
	for _, row := range rows {
		if row.StatDate >= start && row.StatDate <= today {
			v := week[row.NodeID]
			v.addDay(row)
			week[row.NodeID] = v
		}
	}
	return week
}

func (w *weeklyNIC) addDay(day store.NodeTrafficDaily) {
	rx, tx := day.NICDirections()
	w.rx.add(rx)
	w.tx.add(tx)
}

func (w weeklyNIC) usage(mode string) byteSum {
	switch mode {
	case "up_only":
		return w.tx
	case "down_only":
		return w.rx
	case "max":
		if w.rx.hi > w.tx.hi || (w.rx.hi == w.tx.hi && w.rx.lo > w.tx.lo) {
			return w.rx
		}
		return w.tx
	default:
		lo, carry := bits.Add64(w.rx.lo, w.tx.lo, 0)
		return byteSum{hi: w.rx.hi + w.tx.hi + carry, lo: lo}
	}
}

// --- 七日速率只取实际网卡增量，手动校准值已包含在当期用量中 ---
func forecastQuota(n store.Node, cycle hub.NodeCycleTraffic, week weeklyNIC, daysLeft float64) quotaForecast {
	mode := n.EffectiveTrafficMode()
	weekly := week.usage(mode)
	f := quotaForecast{average: weekly.average(7)}
	if cycle.Used >= n.MonthlyQuotaBytes || weekly == (byteSum{}) {
		return f
	}

	// --- 日账展示最低为零，未抵完的负校正仍会抵扣后续用量 ---
	baseRx, baseTx := float64(cycle.Rx), float64(cycle.Tx)
	if n.TrafficOffsetRx < 0 || n.TrafficOffsetTx < 0 {
		_, rawRx, rawTx := hub.ComputeMonthlyNodeTraffic(store.Node{}, cycle.RawTotal, cycle.RawRx, cycle.RawTx)
		if n.TrafficOffsetRx < 0 {
			baseRx = float64(rawRx + n.TrafficOffsetRx)
		}
		if n.TrafficOffsetTx < 0 {
			baseTx = float64(rawTx + n.TrafficOffsetTx)
		}
	}

	// --- 每个方向分别外推。双向合计时，单向先触顶也算耗尽 ---
	days := math.Inf(1)
	project := func(base, increment float64) {
		if increment <= 0 {
			return
		}
		days = min(days, (float64(n.MonthlyQuotaBytes)-base)*7/increment)
		add := base - float64(cycle.Used) + increment*daysLeft/7
		f.projected = max(f.projected, add)
	}
	if mode != "up_only" {
		project(baseRx, week.rx.estimate())
	}
	if mode != "down_only" {
		project(baseTx, week.tx.estimate())
	}
	if mode != "max" && mode != "up_only" && mode != "down_only" {
		// 两个方向分别扣减后再相加，等于取 0、上行、下行、两者之和的最大值。
		project(baseRx+baseTx, weekly.estimate())
	}
	f.daysToExhaust = math.Floor(days)
	f.earlyDays = max(0, math.Ceil(daysLeft-days))
	return f
}
