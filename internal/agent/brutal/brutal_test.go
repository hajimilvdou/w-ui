package brutal

import (
	"bytes"
	"context"
	"io"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	proxyproto "github.com/pires/go-proxyproto"

	"w-ui/pkg/protocol"
)

func TestControllerConfigIsolation(t *testing.T) {
	ctrl := NewController()
	defer ctrl.Stop()
	cfg := protocol.DefaultNodeBrutalConfig()
	cfg.CustomPorts = []protocol.CustomBrutalPort{{Name: " example "}}
	ctrl.UpdateConfig(&cfg)
	if cfg.CustomPorts[0].Name != " example " {
		t.Error("规范化修改了调用方传入的配置")
	}
	cfg.CustomPorts[0].Name = "changed"
	*cfg.AutoProtect = false
	got := ctrl.Config()
	if got.CustomPorts[0].Name != "example" || !got.AutoProtectEnabled() {
		t.Error("外部修改影响了运行配置")
	}
	*got.SkylineRedundancy = false
	if !*ctrl.Config().SkylineRedundancy {
		t.Error("读取结果与运行配置共享开关")
	}
}

func TestComputeGroupID(t *testing.T) {
	// Global pool shares group_id=1 across distinct clients.
	g1 := computeGroupID(protocol.BrutalStrategyGlobalPool, "inb-1", "1.1.1.1", false)
	g2 := computeGroupID(protocol.BrutalStrategyGlobalPool, "inb-2", "2.2.2.2", false)
	if g1 != globalPoolGroupID || g2 != globalPoolGroupID {
		t.Fatalf("expected global_pool group_id=1, got %d and %d", g1, g2)
	}

	// Active fair isolates distinct client IPs into non-zero, non-1 group IDs,
	// while keeping the same client IP in the same group across ports.
	a1 := computeGroupID(protocol.BrutalStrategyActiveFair, "inb-1", "10.0.0.1", false)
	a2 := computeGroupID(protocol.BrutalStrategyActiveFair, "inb-2", "10.0.0.1", false)
	b1 := computeGroupID(protocol.BrutalStrategyActiveFair, "inb-1", "10.0.0.2", false)
	if a1 == 0 || a1 == globalPoolGroupID {
		t.Fatalf("invalid active_fair group_id: %d", a1)
	}
	if a1 != a2 {
		t.Fatalf("same client across pool ports should share group_id: %d != %d", a1, a2)
	}
	if a1 == b1 {
		t.Fatalf("different clients should have distinct group_ids: %d == %d", a1, b1)
	}

	// Custom per-port rate ceiling scopes group_id to the port.
	c1 := computeGroupID(protocol.BrutalStrategyActiveFair, "inb-1", "10.0.0.1", true)
	c2 := computeGroupID(protocol.BrutalStrategyActiveFair, "inb-2", "10.0.0.1", true)
	if c1 == c2 || c1 == a1 {
		t.Fatalf("custom per-port rate should scope group_id cleanly: c1=%d c2=%d a1=%d", c1, c2, a1)
	}
}

func TestTransparentProxyWithProxyProtocolV2(t *testing.T) {
	// Start an echo backend wrapped in proxyproto.Listener (identical to Xray system_listener.go).
	rawLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen backend: %v", err)
	}
	backendLn := &proxyproto.Listener{
		Listener: rawLn,
		Policy:   func(upstream net.Addr) (proxyproto.Policy, error) { return proxyproto.REQUIRE, nil },
	}
	defer func() { _ = backendLn.Close() }()

	gotRemoteCh := make(chan string, 1)
	go func() {
		conn, err := backendLn.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		gotRemoteCh <- conn.RemoteAddr().String()
		_, _ = io.Copy(conn, conn)
	}()

	ctrl := NewController()
	defer ctrl.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Bind TransparentProxy on ephemeral port with PROXY protocol v2 enabled.
	rawPub, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe free port: %v", err)
	}
	pubPort := rawPub.Addr().(*net.TCPAddr).Port
	_ = rawPub.Close()

	prx, err := StartTransparentProxy(ctx, ctrl, ProxySpec{
		Key:           "inbound:test",
		Kind:          "inbound",
		Name:          "TestInbound",
		ListenNetwork: "tcp4",
		ListenAddr:    "127.0.0.1",
		ListenPort:    pubPort,
		TargetAddr:    rawLn.Addr().String(),
		Engine:        "brutal",
		Strategy:      "active_fair",
		ProxyProtocol: true,
	})
	if err != nil {
		t.Fatalf("start transparent proxy: %v", err)
	}
	defer prx.Close()

	cli, err := net.DialTimeout("tcp4", prx.ListenAddr().String(), 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer func() { _ = cli.Close() }()

	payload := bytes.Repeat([]byte("W-UI-BRUTAL-SPLICE-TEST-"), 1024)
	go func() {
		_, _ = cli.Write(payload)
		if tc, ok := cli.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()

	echoed, err := io.ReadAll(cli)
	if err != nil {
		t.Fatalf("read echoed payload: %v", err)
	}
	if !bytes.Equal(echoed, payload) {
		t.Fatalf("echo mismatch: got %d bytes, want %d bytes", len(echoed), len(payload))
	}

	select {
	case seenRemote := <-gotRemoteCh:
		if seenRemote != cli.LocalAddr().String() {
			t.Fatalf("PROXY v2 real client addr mismatch: backend saw %s, client was %s", seenRemote, cli.LocalAddr().String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for backend to receive PROXY v2 header")
	}
}

func TestNodeBrutalConfigNormalize(t *testing.T) {
	cfg := protocol.ParseNodeBrutalConfig(`{"enabled":true,"total_rate_mbps":999999,"cwnd_gain":2,"overbook_pct":50,"kernel_profile":"extreme"}`)
	if cfg.TotalRateMbps != 20000 {
		t.Fatalf("expected clamped TotalRateMbps=20000, got %d", cfg.TotalRateMbps)
	}
	if cfg.CwndGain != 5 {
		t.Fatalf("expected clamped CwndGain=5, got %d", cfg.CwndGain)
	}
	if cfg.OverbookPct != 100 {
		t.Fatalf("expected clamped OverbookPct=100, got %d", cfg.OverbookPct)
	}
	if cfg.KernelProfile != "extreme" {
		t.Fatalf("expected extreme profile, got %s", cfg.KernelProfile)
	}
	if cfg.Strategy != protocol.BrutalStrategySmartAuto {
		t.Fatalf("expected default Strategy=smart_auto, got %s", cfg.Strategy)
	}
	if !cfg.AutoProtectEnabled() {
		t.Fatal("expected AutoProtect default true")
	}

	// Legacy strategies transparently normalize to smart_auto; explicit global_pool is preserved.
	for _, legacy := range []string{"", "active_fair", "extreme_auto", "smart_auto", "unknown_val"} {
		c := protocol.ParseNodeBrutalConfig(`{"strategy":"` + legacy + `"}`)
		if c.Strategy != protocol.BrutalStrategySmartAuto {
			t.Fatalf("expected legacy %q -> smart_auto, got %s", legacy, c.Strategy)
		}
	}
	gp := protocol.ParseNodeBrutalConfig(`{"strategy":"global_pool"}`)
	if gp.Strategy != protocol.BrutalStrategyGlobalPool {
		t.Fatalf("expected global_pool preserved, got %s", gp.Strategy)
	}
}

func TestComputeAdaptiveTickMs(t *testing.T) {
	cases := []struct {
		conns   int
		clients int
		wantMs  int
	}{
		{0, 0, 500},
		{1, 1, 500},
		{12, 1, 500},
		{2, 2, 250},
		{50, 10, 250},
		{120, 20, 250},
		{121, 20, 350},
		{150, 20, 350},
	}
	for _, tc := range cases {
		if got := computeAdaptiveTickMs(tc.conns, tc.clients); got != tc.wantMs {
			t.Fatalf("computeAdaptiveTickMs(%d, %d) = %d, want %d", tc.conns, tc.clients, got, tc.wantMs)
		}
	}
}

func TestS13AllocateSmartAutoRates_AllScenarios(t *testing.T) {
	// Scenario T1: 4 keepalives (inactive) + 4x2M light (app-limited) + 1 heavy downloader on 100M pool.
	clientsT1 := []*smartClientAgg{
		{clientKey: "heavy_1", groupID: 100, active: true, ewmaMbps: 60, instMbps: 62, notsentBytes: 128 * 1024, maxUnackedRatio: 0.90, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(70)},
	}
	for i := uint64(1); i <= 4; i++ {
		clientsT1 = append(clientsT1, &smartClientAgg{
			clientKey: "light", groupID: 200 + i, active: true, ewmaMbps: 2.0, instMbps: 2.0, notsentBytes: 0, maxUnackedRatio: 0.08, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(16),
		})
		clientsT1 = append(clientsT1, &smartClientAgg{
			clientKey: "ka", groupID: 300 + i, active: false, ewmaMbps: 0.08, instMbps: 0.08, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(16),
		})
	}
	targetsT1, dCnt, aCnt := allocateSmartAutoRates(100, 0, 2.0, clientsT1)
	if dCnt != 1 || aCnt != 4 {
		t.Fatalf("T1 expected 1 demanding + 4 app-limited, got d=%d a=%d", dCnt, aCnt)
	}
	if targetsT1[100] < 88.0 || targetsT1[100] > 95.0 {
		t.Fatalf("T1 heavy should reclaim ~91 Mbps (not naive 20M), got %.2f", targetsT1[100])
	}
	if targetsT1[201] < 14.0 {
		t.Fatalf("T1 light should keep generous instant burst headroom (>=14M), got %.2f", targetsT1[201])
	}
	if targetsT1[301] < 14.0 {
		t.Fatalf("T1 keepalive should keep instant wakeup headroom (>=14M), got %.2f", targetsT1[301])
	}

	// Scenario T9: 2x12M 4K streams (app-limited!) + 4x1.5M light + 1 heavy downloader on 100M pool.
	clientsT9 := []*smartClientAgg{
		{clientKey: "heavy_1", groupID: 100, active: true, ewmaMbps: 50, instMbps: 52, notsentBytes: 96 * 1024, maxUnackedRatio: 0.85, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(55)},
		{clientKey: "med_1", groupID: 401, active: true, ewmaMbps: 12.0, instMbps: 12.1, notsentBytes: 4096, maxUnackedRatio: 0.20, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(30)},
		{clientKey: "med_2", groupID: 402, active: true, ewmaMbps: 12.0, instMbps: 11.9, notsentBytes: 2048, maxUnackedRatio: 0.18, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(30)},
	}
	for i := uint64(1); i <= 4; i++ {
		clientsT9 = append(clientsT9, &smartClientAgg{
			clientKey: "lt", groupID: 500 + i, active: true, ewmaMbps: 1.5, instMbps: 1.5, notsentBytes: 0, maxUnackedRatio: 0.05, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(16),
		})
	}
	targetsT9, d9, a9 := allocateSmartAutoRates(100, 0, 2.0, clientsT9)
	if d9 != 1 || a9 != 6 {
		t.Fatalf("T9 expected 1 demanding + 6 app-limited (incl. 2x12M 4K), got d=%d a=%d", d9, a9)
	}
	if targetsT9[100] < 64.0 {
		t.Fatalf("T9 heavy should reclaim residual >64M past 4K streams, got %.2f", targetsT9[100])
	}
	if targetsT9[401] < 22.0 {
		t.Fatalf("T9 12M 4K stream should keep comfortable burst ceiling >=22M, got %.2f", targetsT9[401])
	}

	// Scenario T2: 12-thread hog vs 1-thread interactive -> clean link 1.02x vs lossy link 1.12x.
	clientsT2 := []*smartClientAgg{
		{clientKey: "hog_12t", groupID: 10, active: true, ewmaMbps: 48, instMbps: 49, notsentBytes: 200 * 1024, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(51)},
		{clientKey: "single_1t", groupID: 11, active: true, ewmaMbps: 42, instMbps: 43, notsentBytes: 80 * 1024, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(51)},
	}
	targetsClean, _, _ := allocateSmartAutoRates(100, 0, 1.5, clientsT2)
	if targetsClean[10] != targetsClean[11] || targetsClean[10] < 50.5 || targetsClean[10] > 51.5 {
		t.Fatalf("T2 clean link should give equal ~51M (1.02x), got hog=%.2f single=%.2f", targetsClean[10], targetsClean[11])
	}
	targetsLossy, _, _ := allocateSmartAutoRates(100, 0, 8.0, clientsT2)
	if targetsLossy[10] != targetsLossy[11] || targetsLossy[10] < 55.5 || targetsLossy[10] > 56.5 {
		t.Fatalf("T2 lossy link (>=5%%) should give equal ~56M (1.12x), got hog=%.2f single=%.2f", targetsLossy[10], targetsLossy[11])
	}

	// Scenario T3: Instant burst promotion via kernel Notsent_bytes >= 48 KiB BEFORE throughput ramps!
	clientsT3 := []*smartClientAgg{
		{clientKey: "heavy_a", groupID: 20, active: true, ewmaMbps: 80, instMbps: 80, notsentBytes: 128 * 1024, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(90)},
		{clientKey: "burst_b", groupID: 21, active: true, ewmaMbps: 1.5, instMbps: 1.5, notsentBytes: 64 * 1024, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(16)},
	}
	targetsT3, d3, _ := allocateSmartAutoRates(100, 0, 2.0, clientsT3)
	if d3 != 2 || targetsT3[21] < 50.0 {
		t.Fatalf("T3 burst client with 64KiB kernel backlog must immediately promote to equal share (~51M), got d=%d rate=%.2f", d3, targetsT3[21])
	}

	// Scenario PerClientMaxMbps enforcement.
	targetsCapped, _, _ := allocateSmartAutoRates(200, 40, 2.0, clientsT2)
	if targetsCapped[10] != 40.0 || targetsCapped[11] != 40.0 {
		t.Fatalf("PerClientMaxMbps=40 should cap both clients at 40, got %.2f and %.2f", targetsCapped[10], targetsCapped[11])
	}

	// Scenario 5 Mbps low-bandwidth scale-invariance (burstFloor & perDemFloor must never exceed 5M link!).
	clients5M := []*smartClientAgg{
		{clientKey: "h1", groupID: 601, active: true, ewmaMbps: 2.2, instMbps: 2.3, notsentBytes: 64 * 1024, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(2.5)},
		{clientKey: "h2", groupID: 602, active: true, ewmaMbps: 2.1, instMbps: 2.2, notsentBytes: 64 * 1024, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(2.5)},
		{clientKey: "lt", groupID: 603, active: true, ewmaMbps: 0.3, instMbps: 0.3, notsentBytes: 0, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(2.0)},
	}
	targets5M, d5, a5 := allocateSmartAutoRates(5.0, 0, 1.0, clients5M)
	if d5 != 2 || a5 != 1 || targets5M[601] > 2.6 || targets5M[603] > 2.5 {
		t.Fatalf("5M scale-invariance failed: d=%d a=%d h1=%.2f lt=%.2f", d5, a5, targets5M[601], targets5M[603])
	}

	// Scenario 1000 Mbps (1G) high-bandwidth scale-invariance.
	clients1G := []*smartClientAgg{
		{clientKey: "h1", groupID: 701, active: true, ewmaMbps: 750, instMbps: 780, notsentBytes: 256 * 1024, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(900)},
		{clientKey: "lt", groupID: 702, active: true, ewmaMbps: 15, instMbps: 15, notsentBytes: 0, newestConnAge: 5 * time.Second, appliedRateBps: mbpsToBytesPerSec(160)},
	}
	targets1G, d1g, a1g := allocateSmartAutoRates(1000.0, 0, 2.0, clients1G)
	if d1g != 1 || a1g != 1 || targets1G[701] < 950.0 || targets1G[702] < 150.0 {
		t.Fatalf("1000M scale-invariance failed: d=%d a=%d h1=%.2f lt=%.2f", d1g, a1g, targets1G[701], targets1G[702])
	}
}

func TestS13GuardAndGain_TripleTriggerAndNoFalsePositives(t *testing.T) {
	now := time.Now()

	// 1. 3-Tier Adaptive cwnd_gain on clean -> 6% -> 15% -> bloated queue.
	st := guardEvalState{effectivePoolMbps: 100, effectiveGain: 20, guardState: "idle"}
	evaluateGuardAndGain(&st, 100, 20, true, true, 80, 1.5, 1.05, now)
	if st.effectiveGain != 20 {
		t.Fatalf("clean link expected gain=20, got %d", st.effectiveGain)
	}
	for i := 0; i < 4; i++ {
		evaluateGuardAndGain(&st, 100, 20, true, true, 70, 7.0, 1.10, now.Add(time.Duration(i)*250*time.Millisecond))
	}
	if st.effectiveGain != 25 {
		t.Fatalf("moderate loss (4-10%%) expected gain=25, got %d (ewmaRet=%.1f)", st.effectiveGain, st.ewmaRetransPct)
	}
	for i := 0; i < 6; i++ {
		evaluateGuardAndGain(&st, 100, 20, true, true, 55, 16.0, 1.12, now.Add(time.Duration(i)*250*time.Millisecond))
	}
	if st.effectiveGain != 30 {
		t.Fatalf("severe loss (10-28%%) expected gain=30, got %d (ewmaRet=%.1f)", st.effectiveGain, st.ewmaRetransPct)
	}

	// 2. Scenario T11: Extreme 20% random loss must NEVER false-trigger anti-collapse!
	st11 := guardEvalState{effectivePoolMbps: 100, effectiveGain: 20, guardState: "aggressive"}
	for i := 0; i < 20; i++ {
		evaluateGuardAndGain(&st11, 100, 20, true, true, 52.0, 20.0, 1.04, now.Add(time.Duration(i)*250*time.Millisecond))
	}
	if st11.antiCollapseCount != 0 || st11.effectivePoolMbps != 100 {
		t.Fatalf("T11 20%% random loss must NOT trigger anti-collapse, got count=%d pool=%.1f", st11.antiCollapseCount, st11.effectivePoolMbps)
	}
	if st11.effectiveGain != 30 {
		t.Fatalf("T11 20%% loss should maintain 3.0x gain, got %d", st11.effectiveGain)
	}

	// 3. Scenario T6: Neighbor competition (5% loss, RTT 2.1x, delivery 47M on 100M) must NOT false-trigger Trigger C!
	st6 := guardEvalState{effectivePoolMbps: 100, effectiveGain: 20, guardState: "aggressive"}
	for i := 0; i < 15; i++ {
		evaluateGuardAndGain(&st6, 100, 20, true, true, 47.0, 5.0, 2.10, now.Add(time.Duration(i)*250*time.Millisecond))
	}
	if st6.antiCollapseCount != 0 || st6.effectivePoolMbps != 100 {
		t.Fatalf("T6 neighbor fight should NOT surrender pool, got count=%d pool=%.1f", st6.antiCollapseCount, st6.effectivePoolMbps)
	}

	// 4. Scenario T7b: Small-buffer ISP hard policer (300M on 60M, 55% loss, 48M delivery, low RTT 1.08x) -> Trigger B clamps down near 60M!
	st7b := guardEvalState{effectivePoolMbps: 300, effectiveGain: 20, guardState: "aggressive"}
	for i := 0; i < 12; i++ {
		evaluateGuardAndGain(&st7b, 300, 20, true, true, 48.0, 55.0, 1.08, now.Add(time.Duration(i)*250*time.Millisecond))
	}
	if st7b.antiCollapseCount < 3 || st7b.effectivePoolMbps > 80.0 {
		t.Fatalf("T7b Trigger B should converge 300M down near 60M, got count=%d pool=%.1f", st7b.antiCollapseCount, st7b.effectivePoolMbps)
	}
	if st7b.guardState != "protecting" {
		t.Fatalf("expected guardState=protecting, got %s", st7b.guardState)
	}

	// 5. Scenario T7a: Large-buffer pure bufferbloat (300M on 60M, 1% loss, RTT 2.75x, 52M delivery) -> Trigger C clamps!
	st7a := guardEvalState{effectivePoolMbps: 300, effectiveGain: 20, guardState: "aggressive"}
	for i := 0; i < 12; i++ {
		evaluateGuardAndGain(&st7a, 300, 20, true, true, 52.0, 1.0, 2.75, now.Add(time.Duration(i)*250*time.Millisecond))
	}
	if st7a.antiCollapseCount < 2 || st7a.effectivePoolMbps > 160.0 {
		t.Fatalf("T7a Trigger C should clamp pure bufferbloat, got count=%d pool=%.1f", st7a.antiCollapseCount, st7a.effectivePoolMbps)
	}

	// 6. Smooth recovery after healthy ticks & >=2s cooldown.
	poolBeforeRec := st7b.effectivePoolMbps
	recTime := now.Add(10 * time.Second)
	for i := 0; i < 12; i++ {
		evaluateGuardAndGain(&st7b, 300, 20, true, true, 55.0, 2.0, 1.05, recTime.Add(time.Duration(i)*300*time.Millisecond))
	}
	if st7b.effectivePoolMbps <= poolBeforeRec || st7b.guardState != "recovering" {
		t.Fatalf("expected smooth recovery above %.1f, got pool=%.1f state=%s", poolBeforeRec, st7b.effectivePoolMbps, st7b.guardState)
	}

	// 7. AutoProtect=false disables clamping while preserving 3-tier adaptive gain.
	stOff := guardEvalState{effectivePoolMbps: 300, effectiveGain: 20, guardState: "aggressive"}
	for i := 0; i < 6; i++ {
		evaluateGuardAndGain(&stOff, 300, 20, false, true, 48.0, 55.0, 1.08, now.Add(time.Duration(i)*250*time.Millisecond))
	}
	if stOff.antiCollapseCount != 0 || stOff.effectivePoolMbps != 300 {
		t.Fatalf("AutoProtect=false must not clamp pool, got count=%d pool=%.1f", stOff.antiCollapseCount, stOff.effectivePoolMbps)
	}
}

func TestControllerHotMigrateStrategy(t *testing.T) {
	ctrl := NewController()
	defer ctrl.Stop()

	// Seed two synthetic tracked connections (one inheriting node strategy, one explicit override).
	tcInherit := &trackedConn{
		id:              1,
		clientKey:       "10.0.0.10",
		strategy:        protocol.BrutalStrategySmartAuto,
		inheritStrategy: true,
		groupID:         computeGroupID(protocol.BrutalStrategySmartAuto, "inb-1", "10.0.0.10", false),
	}
	tcOverride := &trackedConn{
		id:              2,
		clientKey:       "10.0.0.11",
		strategy:        protocol.BrutalStrategySmartAuto,
		inheritStrategy: false,
		groupID:         computeGroupID(protocol.BrutalStrategySmartAuto, "inb-2", "10.0.0.11", false),
	}
	origOverrideGID := tcOverride.groupID
	ctrl.mu.Lock()
	ctrl.conns[1] = tcInherit
	ctrl.conns[2] = tcOverride
	ctrl.mu.Unlock()

	// Toggle node to global_pool -> inheriting conn must live-migrate to group_id=1.
	cfg := protocol.DefaultNodeBrutalConfig()
	cfg.Strategy = protocol.BrutalStrategyGlobalPool
	ctrl.UpdateConfig(&cfg)

	ctrl.mu.Lock()
	gotInheritGID := tcInherit.groupID
	gotInheritMig := tcInherit.needsGroupMigrate
	gotOverrideGID := tcOverride.groupID
	ctrl.mu.Unlock()

	if gotInheritGID != globalPoolGroupID || !gotInheritMig {
		t.Fatalf("expected inheriting conn to migrate to group_id=1, got gid=%d mig=%v", gotInheritGID, gotInheritMig)
	}
	if gotOverrideGID != origOverrideGID {
		t.Fatalf("explicit per-port strategy override should not be overwritten by node toggle: %d != %d", gotOverrideGID, origOverrideGID)
	}
}

func TestSnapshotByteWeightedRetransPct(t *testing.T) {
	ctrl := NewController()
	defer ctrl.Stop()

	now := time.Now()
	ctrl.mu.Lock()
	// 1 heavy flow: 1,000,000 bytes sent, 20,000 bytes retransmitted (2.0%)
	ctrl.conns[1] = &trackedConn{
		id:               1,
		opts:             AttachOptions{PortKey: "inbound:vless", PortKind: "inbound", PortName: "VLESS", ListenPort: 443},
		lastActiveAt:     now,
		engineAct:        "brutal",
		groupID:          100,
		retransPct:       2.0,
		lastSentBytes:    1_000_000,
		lastRetransBytes: 20_000,
	}
	// 5 tiny keepalive flows: 1,448 bytes sent, 1 single packet retransmitted (100% each)
	for i := uint64(2); i <= 6; i++ {
		ctrl.conns[i] = &trackedConn{
			id:               i,
			opts:             AttachOptions{PortKey: "inbound:vless", PortKind: "inbound", PortName: "VLESS", ListenPort: 443},
			lastActiveAt:     now,
			engineAct:        "brutal",
			groupID:          100 + i,
			retransPct:       100.0,
			lastSentBytes:    1448,
			lastRetransBytes: 1448,
		}
	}
	ctrl.mu.Unlock()

	snap := ctrl.Snapshot()
	// True byte-weighted loss: (20000 + 5*1448) / (1000000 + 5*1448) = 2.7% (NOT unweighted 83.7%!)
	if snap.AvgRetransPct < 2.0 || snap.AvgRetransPct > 3.5 {
		t.Fatalf("expected true byte-weighted AvgRetransPct ~2.7%%, got %.1f%%", snap.AvgRetransPct)
	}
	if len(snap.Ports) != 1 || snap.Ports[0].RetransPct < 2.0 || snap.Ports[0].RetransPct > 3.5 {
		t.Fatalf("expected byte-weighted per-port RetransPct ~2.7%%, got %+v", snap.Ports)
	}
}

func TestBuildDepsInstallScriptPOSIXSyntax(t *testing.T) {
	for _, tc := range []struct {
		kver      string
		needClang bool
		gccMajor  string
	}{
		{"5.10.0-46-amd64", false, "10"},
		{"6.12.118+deb13-amd64", false, "14"},
		{"6.8.0-45-generic", true, ""},
		{"5.14.0-741.el9.x86_64", false, ""},
		{"6.12.81-0-virt", false, ""},
	} {
		script := buildDepsInstallScript(tc.kver, tc.needClang, tc.gccMajor)
		if strings.Contains(script, "%!") {
			t.Fatalf("fmt.Sprintf format error in script for %s: %s", tc.kver, script)
		}
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sh -n failed for %s: %v\n%s", tc.kver, err, string(out))
		}
	}
}

func TestBuildShellEnvAndSkylineScripts(t *testing.T) {
	// Root env must always force HOME=/root and deduplicate stale HOME / SKYLINE_FEEDBACK.
	rootEnv := buildShellEnv([]string{"PATH=/usr/bin", "HOME=/home/ubuntu", "USER=ubuntu", "SKYLINE_FEEDBACK=yes"}, true)
	envMap := make(map[string]string, len(rootEnv))
	for _, kv := range rootEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, dup := envMap[k]; dup {
			t.Fatalf("duplicate env key %q in %v", k, rootEnv)
		}
		envMap[k] = v
	}
	if envMap["HOME"] != "/root" || envMap["USER"] != "root" || envMap["LOGNAME"] != "root" {
		t.Fatalf("expected root HOME/USER/LOGNAME, got %v", envMap)
	}
	if envMap["SKYLINE_FEEDBACK"] != "no" || envMap["DEBIAN_FRONTEND"] != "noninteractive" {
		t.Fatalf("expected noninteractive env, got %v", envMap)
	}

	// Non-root env must preserve caller HOME.
	userEnv := buildShellEnv([]string{"PATH=/usr/bin", "HOME=/home/alice"}, false)
	foundHome := ""
	for _, kv := range userEnv {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "HOME" {
			foundHome = v
		}
	}
	if foundHome != "/home/alice" {
		t.Fatalf("expected non-root HOME preserved, got %q", foundHome)
	}

	// Verify Skyline install & failure cleanup scripts have valid POSIX syntax and no fmt errors.
	for name, script := range map[string]string{
		"skyline_install": buildSkylineInstallScript(skylineBootstrap),
		"skyline_cleanup": buildSkylineFailureCleanupScript(),
	} {
		if strings.Contains(script, "%!") {
			t.Fatalf("%s has fmt error: %s", name, script)
		}
		if !strings.Contains(script, "HOME=/root") {
			t.Fatalf("%s must export HOME=/root", name)
		}
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sh -n failed for %s: %v\n%s", name, err, string(out))
		}
	}
}
