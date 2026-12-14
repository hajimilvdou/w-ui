package billing

import (
	"math"
	"math/big"
	"strconv"
	"testing"
)

// --- 对照独立的有理数算法，覆盖普通小数、双倍计费进位和超出机器字长的倍率 ---
func TestChargeDecimalParity(t *testing.T) {
	rates := make(Rates)
	for _, mult := range []float64{0.29, 0.1, 0.05, 0.3333333333333333, 0.5, 1, 1.5, 2, 9.99, 1e-24, 1e24, math.SmallestNonzeroFloat64, math.MaxFloat64} {
		rate, ok := new(big.Rat).SetString(strconv.FormatFloat(mult, 'g', -1, 64))
		if !ok {
			t.Fatal(mult)
		}
		for _, mode := range []string{"both", "double_2x", "up_only", "down_only"} {
			for _, pair := range [][2]int64{{0, 0}, {1, 0}, {25, 25}, {50, 1}, {1001, 17}, {1 << 53, 7}, {math.MaxInt64 / 2, 1}, {math.MaxInt64, 0}, {math.MaxInt64, 1}, {math.MaxInt64, math.MaxInt64}} {
				up, down := pair[0], pair[1]
				base := big.NewInt(up)
				if mode == "down_only" {
					base.SetInt64(down)
				} else if mode != "up_only" {
					base.Add(base, big.NewInt(down))
				}
				if mode == "double_2x" {
					base.Mul(base, big.NewInt(2))
				}
				amount := new(big.Rat).Mul(new(big.Rat).SetInt(base), rate)
				amount.Add(amount, big.NewRat(1, 2))
				want := new(big.Int).Quo(amount.Num(), amount.Denom())
				got, err := rates.Charge(mode, up, down, mult)
				if want.IsInt64() {
					if err != nil || got != want.Int64() {
						t.Fatalf("%s %v ×%g，实际 %d %v，期望 %v", mode, pair, mult, got, err, want)
					}
				} else if err != ErrOverflow {
					t.Fatalf("%s %v ×%g 应报告溢出，实际 %d %v", mode, pair, mult, got, err)
				}
			}
		}
	}
}

// --- 反算保持旧协议的四舍五入约定，覆盖非二进制小数和超过浮点精度的整数 ---
func TestQuotaScaleDecimalParity(t *testing.T) {
	for _, mult := range []float64{0.29, 0.56, 1, 1.12, 1.5, 2, 1e-24, 1e24, math.SmallestNonzeroFloat64, math.MaxFloat64} {
		scale := NewQuotaScale(mult)
		rate, ok := new(big.Rat).SetString(strconv.FormatFloat(mult, 'g', -1, 64))
		if !ok {
			t.Fatal(mult)
		}
		for _, mode := range []string{"both", "double_2x", "up_only", "down_only"} {
			for _, balance := range []int64{1, 7, 14, 17, 101, 1<<53 + 1, math.MaxInt64} {
				raw := new(big.Rat).Quo(big.NewRat(balance, 1), rate)
				if mode == "double_2x" {
					raw.Quo(raw, big.NewRat(2, 1))
				}
				raw.Add(raw, big.NewRat(1, 2))
				rounded := new(big.Int).Quo(raw.Num(), raw.Denom())
				want := int64(math.MaxInt64)
				if rounded.IsInt64() {
					want = max(1, rounded.Int64())
				}
				if got := scale.RawBytes(balance, mode); got != want {
					t.Fatalf("%s 余额 %d 倍率 %g，实际 %d，期望 %d", mode, balance, mult, got, want)
				}
			}
		}
	}
}

func BenchmarkChargeDecimal(b *testing.B) {
	rates := make(Rates)
	b.ReportAllocs()
	for b.Loop() {
		if got, err := rates.Charge("both", 25, 25, 0.29); err != nil || got != 15 {
			b.Fatal(got, err)
		}
	}
}
