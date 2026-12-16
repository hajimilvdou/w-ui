package brutal

import "testing"

func TestRetransmissionSample(t *testing.T) {
	for _, tc := range []struct {
		sent, retransmitted uint64
		percent             float64
		sampled             bool
	}{
		{0, 0, 0, false},
		{100, 0, 0, true},
		{1_000_000 + 5*1448, 20_000 + 5*1448, 2.7, true},
		{100, 125, 100, true},
	} {
		pct, ok := retransmissionSample(tc.sent, tc.retransmitted)
		if pct != tc.percent || ok != tc.sampled {
			t.Fatalf("发送 %d，重传 %d，得到 %g / %t", tc.sent, tc.retransmitted, pct, ok)
		}
	}
}
