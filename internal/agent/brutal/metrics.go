package brutal

import "math"

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

// --- 先汇总字节再计算比例。没有发送样本与采到 0% 重传是两种状态 ---
func retransmissionSample(sent, retransmitted uint64) (float64, bool) {
	if sent == 0 {
		return 0, false
	}
	return round1(math.Min(100, 100*float64(retransmitted)/float64(sent))), true
}
