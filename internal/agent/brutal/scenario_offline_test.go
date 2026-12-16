package brutal

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// --- 真实调度决策 + 虚拟链路。这里没有监听器、内核加载或真实时钟等待。 ---
type loadCase struct {
	name                                string
	sources, foregroundFlows, peerFlows int
	capMbps                             float64
}

type packetTrace struct {
	bytes, extra int
	dup          []bool
}

func replayBurst(t *testing.T, cfg firstPacketRuntimeConfig, flows, segments int, v6 bool) []packetTrace {
	t.Helper()
	vm := newSimBPFVM(t, cfg, 39443)
	burst := make([]packetTrace, flows)
	// 一批同时握手，随后轮流发送数据，按真实字节码争用同一秒预算。
	var extra uint64
	for j := 0; j <= segments; j++ {
		seq, flags, size := uint32(1000), byte(0x12), 0
		if j > 0 {
			seq, flags, size = uint32(1001+(j-1)*1448), 0x18, 1448
		}
		for i := range burst {
			port := uint16(40000 + i)
			var pkt *simSKB
			if v6 {
				pkt = makeIPv6TCPPacket("2001:db8::1", "2001:db8::2", 39443, port, seq, flags, size)
			} else {
				pkt = makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, port, seq, flags, size, 0)
			}
			before := len(vm.clones)
			if vm.run(t, pkt) != tcActUnspec || pkt.Mark != 0 || pkt.Tstamp != 0 {
				t.Fatal("原包被改写")
			}
			cloned := len(vm.clones) > before
			burst[i].bytes += int(pkt.Len)
			burst[i].dup = append(burst[i].dup, cloned)
			if cloned {
				ev := vm.clones[before]
				if ev.Tstamp != vm.nowNs+uint64(cfg.DelayNs) || ev.SkbLen != pkt.Len || (j > 0 && cfg.DataEnabled == 0) || j*size > int(cfg.MaxWindowBytes) {
					t.Fatalf("副本越界：第 %d 段 %+v", j, ev)
				}
				burst[i].extra += int(ev.SkbLen)
				extra += uint64(ev.SkbLen)
			}
		}
	}
	stats := decodeFirstPacketCounters(vm.stats)
	if extra == 0 || extra != stats.ClonedBytes || uint64(len(vm.clones)) != stats.ClonedPkts || extra != vm.budgetUsed(uint32(vm.nowNs/1e9)) || extra > cfg.BudgetBytesPerSec || stats.CloneErrors != 0 {
		t.Fatalf("预算或计数不一致：%d %+v %+v", extra, cfg, stats)
	}
	return burst
}

// --- 参照组按连接均分。S13 使用实际组目标，超订时按比例压回物理容量。 ---
func (w loadCase) rates(t *testing.T, pool, loss float64) [2]float64 {
	groups := make([]*smartClientAgg, w.sources)
	for i := range groups {
		groups[i] = &smartClientAgg{groupID: uint64(i + 1), active: true, notsentBytes: 65536, newestConnAge: time.Second}
	}
	grants, heavy, _ := allocateSmartAutoRates(pool, w.capMbps, loss, groups)
	if heavy != w.sources {
		t.Fatal("遗漏活跃来源")
	}
	var total float64
	for _, g := range groups {
		v := grants[g.groupID]
		if v <= 0 || v != grants[1] || (w.capMbps > 0 && v > w.capMbps) {
			t.Fatalf("%s 分配异常 %v", w.name, grants)
		}
		total += v
	}
	baseline := pool / float64(w.flowCount())
	if w.capMbps > 0 {
		baseline = math.Min(baseline, w.capMbps/float64(w.foregroundFlows))
	}
	return [2]float64{baseline, grants[1] * math.Min(1, pool/total) / float64(w.foregroundFlows)}
}

func (w loadCase) flowCount() int {
	return w.foregroundFlows + (w.sources-1)*w.peerFlows
}

type lossCase struct {
	name       string
	pct        float64
	correlated bool
}

type pairedResult struct {
	mean, p95 [4]float64
	extra     float64
}

// --- 对同一请求重放四组。握手丢失等 1 秒，同一轮数据丢失合并等待一个 RTT。 ---
// 以拥挤出口为假设，保守计入副本占用的串行发送时间。只估算首段完成，不推断真实 TCP 吞吐。
func compareBurst(burst []packetTrace, rates [2]float64, loss lossCase, rtt float64) pairedResult {
	const n = 2048
	rng := rand.New(rand.NewPCG(230, 13))
	var result pairedResult
	var durations [4][n]float64
	for i := range n {
		// 轮换前景请求在突发队列中的顺序，避免总是先于其他连接拿到预算。
		pkt := burst[i%len(burst)]
		result.extra += float64(pkt.extra) / n
		delay := rtt * (0.8 + 0.4*rng.Float64())
		var handshake, data [2]float64
		for j, dup := range pkt.dup {
			original, copyLoss := rng.Float64()*100, rng.Float64()*100
			if original >= loss.pct {
				continue
			}
			retry := delay
			if j == 0 {
				retry = 1000
			}
			dual := retry
			if dup && !loss.correlated && copyLoss >= loss.pct {
				dual = math.Min(retry, float64(firstPktDefaultDelayNs)/1e6)
			}
			if j == 0 {
				handshake = [2]float64{retry, dual}
			} else {
				data[0] = math.Max(data[0], retry)
				data[1] = math.Max(data[1], dual)
			}
		}
		for arm := range durations {
			size := pkt.bytes + (arm%2)*pkt.extra
			durations[arm][i] = 2*delay + handshake[arm%2] + data[arm%2] + float64(size)*0.008/rates[arm/2]
			result.mean[arm] += durations[arm][i] / n
		}
	}
	for arm := range durations {
		slices.Sort(durations[arm][:])
		result.p95[arm] = durations[arm][n*95/100]
	}
	return result
}

func TestOfflineAccelerationMatrix(t *testing.T) {
	workloads := []loadCase{
		{"single", 1, 1, 1, 0}, {"equal", 8, 1, 1, 0}, {"one-vs-many", 2, 1, 12, 0},
		{"many-vs-one", 2, 12, 1, 0}, {"NAT", 1, 16, 1, 0}, {"capped", 4, 1, 1, 8},
		{"crowd", 128, 1, 1, 0}, {"mixed", 8, 1, 4, 0},
	}
	losses := []lossCase{{"clean", 0, false}, {"light", 1, false}, {"loss", 5, false}, {"heavy", 15, false}, {"correlated", 5, true}}
	type summary struct {
		faster, flat, slower int
		mean, p95            [4]float64
		extra                float64
	}
	totals := make([]summary, len(losses))
	for _, w := range workloads {
		for _, pool := range []float64{5, 100, 1000} {
			for _, segments := range []int{1, 12} {
				for _, v6 := range []bool{false, true} {
					burst := replayBurst(t, defaultFirstPacketConfig(pool, false), w.flowCount(), segments, v6)
					for k, l := range losses {
						rates := w.rates(t, pool, l.pct)
						if (w.name == "one-vs-many" && rates[1] <= rates[0]) || (w.name == "many-vs-one" && rates[1] >= rates[0]) {
							t.Fatal("多连接争用方向错误")
						}
						for _, rtt := range []float64{20, 100, 250} {
							r := compareBurst(burst, rates, l, rtt)
							s := &totals[k]
							for j := range r.mean {
								s.mean[j] += r.mean[j]
								s.p95[j] += r.p95[j]
							}
							s.extra += r.extra
							delta := r.mean[3] - r.mean[2]
							if (l.pct == 0 || l.correlated) && (delta < -1e-6 || r.mean[1] < r.mean[0]-1e-6) {
								t.Fatalf("无可挽救丢包却变快：%+v", r)
							}
							switch {
							case delta < -1:
								s.faster++
							case delta > 1:
								s.slower++
							default:
								s.flat++
							}
						}
					}
				}
			}
		}
	}
	for i, s := range totals {
		n := float64(s.faster + s.flat + s.slower)
		// 无可救回的包时只能增加发送开销，独立丢包时不预设退化组的数量。
		noRescue := losses[i].correlated || losses[i].pct == 0
		if n != 288 || (noRescue && (s.faster != 0 || s.slower == 0)) || (!noRescue && s.faster == 0) {
			t.Fatalf("%s 分组异常 %+v", losses[i].name, s)
		}
		for j := range s.mean {
			s.mean[j] = round1(s.mean[j] / n)
			s.p95[j] = round1(s.p95[j] / n)
		}
		t.Logf("%s mean_ms=%v avg_p95_ms=%v extra_B=%.1f faster/flat/slower=%d/%d/%d", losses[i].name, s.mean, s.p95, s.extra/n, s.faster, s.flat, s.slower)
	}
}

func TestOfflineAccelerationPairing(t *testing.T) {
	// 无副本时，即使丢包，四组也必须使用同一批请求与丢包事件。
	trace := []packetTrace{{bytes: 1500, dup: []bool{false, false}}}
	r := compareBurst(trace, [2]float64{10, 10}, lossCase{"loss", 15, false}, 100)
	for arm := 1; arm < 4; arm++ {
		if r.mean[arm] != r.mean[0] || r.p95[arm] != r.p95[0] {
			t.Fatalf("配对不一致 %+v", r)
		}
	}
	// 原包和副本全部丢失，增加的时间只能是多发 1,500 字节的串行开销。
	trace[0].extra = 1500
	trace[0].dup = []bool{true, true}
	r = compareBurst(trace, [2]float64{10, 20}, lossCase{"outage", 100, false}, 100)
	if math.Abs(r.mean[1]-r.mean[0]-1.2) > 1e-6 || math.Abs(r.mean[3]-r.mean[2]-0.6) > 1e-6 {
		t.Fatalf("副本开销错误 %+v", r)
	}
}

func TestOfflineAccelerationGuardTransitions(t *testing.T) {
	for _, pool := range []float64{5, 100, 10000} {
		for _, signal := range [][2]float64{{35, 2}, {45, 1}, {0, 3}} {
			c := newControllerForTest()
			c.cfg.RateConfigured = true
			c.cfg.TotalRateMbps = int(pool)
			state := &c.guard
			now := time.Unix(100, 0)
			tick := func(loss, ratio, delivered float64) {
				now = now.Add(250 * time.Millisecond)
				evaluateGuardAndGain(state, pool, 20, true, true, delivered, loss, ratio, now)
			}
			for range 6 {
				tick(signal[0], signal[1], pool*0.24)
			}
			if state.guardState != "protecting" || state.effectivePoolMbps >= pool {
				t.Fatalf("未进入保护：%v %+v", signal, state)
			}
			cfg := defaultFirstPacketConfig(c.firstPacketBudgetStateLocked())
			if cfg.DataEnabled != 0 {
				t.Fatal("拥堵期仍复制数据")
			}
			replayBurst(t, cfg, 128, 1, true)
			for range 160 {
				tick(0, 1, state.effectivePoolMbps*0.91)
			}
			if state.guardState != "aggressive" || state.effectivePoolMbps != pool {
				t.Fatalf("未恢复：%+v", state)
			}
			recovered := defaultFirstPacketConfig(c.firstPacketBudgetStateLocked())
			if recovered.DataEnabled == 0 {
				t.Fatal("恢复后仍只发握手")
			}
			replayBurst(t, recovered, 4, 12, false)
		}
	}
}

func TestOfflineSharingSamples(t *testing.T) {
	c := newControllerForTest()
	c.cfg.RateConfigured = true
	c.cfg.TotalRateMbps = 100
	now := time.Unix(100, 0)
	c.nowFn = func() time.Time { return now }
	m := SocketMetrics{SndMSS: 1448, NotsentBytes: 65536}
	c.readTCPInfoFn = func(int) (SocketMetrics, error) { return m, nil }
	c.applyParamsFn = func(int, uint64, uint32, uint64) (bool, error) { return true, nil }
	// 同源两条、另一来源一条，另外三条分别为回环、回退和独立端口。
	for i, key := range []string{"A", "A", "B", "C", "D", "E"} {
		id := uint64(i + 1)
		tc := &trackedConn{id: id, rawConn: fakeRawConn{uintptr(id)}, clientKey: key, groupID: uint64(key[0]), engineAct: "brutal", createdAt: now.Add(-time.Second)}
		switch key {
		case "C":
			tc.isLoopback = true
		case "D":
			tc.engineAct = "fallback"
		case "E":
			tc.customPool = true
			tc.opts.RateMbps = 20
		}
		c.conns[id] = tc
	}
	c.step()
	m.BytesSent, m.BytesAcked, m.TotalRetrans = 125000, 100000, 1
	now = now.Add(20 * time.Millisecond)
	c.step()
	if c.sample.SentBytes != 0 {
		t.Fatal("重复唤醒不应结算")
	}
	now = now.Add(180 * time.Millisecond)
	c.step()
	s := c.sample
	if s.AckedBytes != 400000 || s.SentBytes != 500000 || s.RetransBytes != 4*1448 ||
		s.Sharing.Sources != 2 || s.Sharing.FairnessPct != 90 || s.Sharing.MinMbps != 4 || s.Sharing.MaxMbps != 8 {
		t.Fatalf("采样口径错误 %+v", s)
	}
	// 另一位下载者离开，同一来源的两个连接重新共享完整带宽。
	delete(c.conns, 3)
	now = now.Add(250 * time.Millisecond)
	m.BytesAcked += 100000
	m.BytesSent += 100000
	c.step()
	if c.sample.Sharing.Sources != 1 || c.sample.Sharing.FairnessPct != 0 ||
		c.conns[1].appliedRateBps != 12500000 || c.conns[2].appliedRateBps != 12500000 {
		t.Fatalf("退出争用后分组未恢复 %+v", c.sample)
	}
	s = c.sample
	clear(c.conns)
	c.step()
	if c.sample.Sharing.Sources != 0 || c.sample.AckedBytes != s.AckedBytes {
		t.Fatal("空闲应清理分速但保留累计字节")
	}
}

func TestOfflineSharingDemand(t *testing.T) {
	clients := map[string]*smartClientAgg{}
	var groups []*smartClientAgg
	for i, rate := range []float64{0, 0.1, 6, 46, 46} {
		ca := &smartClientAgg{groupID: uint64(i + 1), ewmaMbps: rate, active: i > 0, appliedRateBps: 50 * 125000, newestConnAge: time.Second}
		clients[string(rune('A'+i))] = ca
		groups = append(groups, ca)
	}
	rates, heavy, light := allocateSmartAutoRates(100, 0, 0, groups)
	s := measureSharing(clients)
	if heavy != 2 || light != 2 || s.Sources != 2 || s.FairnessPct != 100 || rates[4] <= 40 || rates[3] < 6 {
		t.Fatalf("轻重负载分配错误：%v %+v", rates, s)
	}
	groups[3].newestConnAge = 0
	if measureSharing(clients).Sources != 2 {
		t.Fatal("同源新建连接不应隐去原有下载")
	}
	groups[3].active = false
	if measureSharing(clients).FairnessPct != 0 {
		t.Fatal("单来源不打分")
	}
}
