// Package billing 提供主控入账和节点预估共用的流量计费计算。
package billing

import (
	"errors"
	"math"
	"math/big"
	"math/bits"
	"strconv"
)

// ErrOverflow 表示计算结果超出了账本的存储范围。
var ErrOverflow = errors.New("流量计数超过可存储范围，未入账")

// NodeMultiplier 保留零倍率的免费语义，历史负值沿用账本的一倍计费。
func NodeMultiplier(mult float64) float64 {
	if mult < 0 {
		return 1
	}
	return mult
}

// Rates 在单次计算中缓存十进制倍率，避免 50 * 0.29 向下误舍入。
type Rates map[float64]*big.Rat

// Charge 对同一用户和入站的非负上下行增量计算一次扣量。
func (rates Rates) Charge(mode string, up, down int64, multiplier float64) (int64, error) {
	// --- 调用方已将两个方向各自限制为非负 int64，合计可安全放入 uint64 ---
	base := uint64(up) + uint64(down)
	switch mode {
	case "up_only":
		base = uint64(up)
	case "down_only":
		base = uint64(down)
	}
	if base == 0 || multiplier == 0 {
		return 0, nil
	}
	if multiplier == 1 {
		if base > math.MaxInt64 || (mode == "double_2x" && base > math.MaxInt64/2) {
			return 0, ErrOverflow
		}
		if mode == "double_2x" {
			base *= 2
		}
		return int64(base), nil
	}

	rate := rates[multiplier]
	if rate == nil {
		var ok bool
		rate, ok = new(big.Rat).SetString(strconv.FormatFloat(multiplier, 'g', -1, 64))
		if !ok || rate.Sign() < 0 {
			return 0, errors.New("无效的流量倍率")
		}
		rates[multiplier] = rate
	}
	// --- 常见十进制倍率用完整的 128 位乘积计算，避免逐条分配大整数 ---
	num, den := rate.Num(), rate.Denom()
	if num.IsUint64() && den.IsUint64() && (mode != "double_2x" || base <= math.MaxUint64/2) {
		if mode == "double_2x" {
			base *= 2
		}
		hi, lo := bits.Mul64(base, num.Uint64())
		divisor := den.Uint64()
		if hi >= divisor {
			return 0, ErrOverflow
		}
		q, r := bits.Div64(hi, lo, divisor)
		// 用减法判断余数是否达到一半，避免直接翻倍造成溢出。
		roundUp := r >= divisor-r
		if q > math.MaxInt64 || (q == math.MaxInt64 && roundUp) {
			return 0, ErrOverflow
		}
		if roundUp {
			q++
		}
		return int64(q), nil
	}
	// --- 极端倍率或双倍流量超出单字范围时，仍按有理数精确舍入 ---
	var amount, remainder big.Int
	amount.SetUint64(base)
	if mode == "double_2x" {
		amount.Lsh(&amount, 1)
	}
	amount.Mul(&amount, num)
	amount.QuoRem(&amount, den, &remainder)
	if remainder.Lsh(&remainder, 1).Cmp(den) >= 0 {
		amount.Add(&amount, big.NewInt(1))
	}
	if !amount.IsInt64() {
		return 0, ErrOverflow
	}
	return amount.Int64(), nil
}
