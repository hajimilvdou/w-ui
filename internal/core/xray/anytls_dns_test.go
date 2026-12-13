package xray

import (
	"context"
	"fmt"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/pkg/protocol"
)

var (
	testDNSv4 = netip.AddrFrom4([4]byte{192, 0, 2, 1})
	testDNSv6 = netip.MustParseAddr("2001:db8::1")
)

// --- 只编译 AnyTLS 路由，不启动内核或监听。出口切换不能改写原配置或链式出口 ---
func TestOfflineUoTDNSRoutes(t *testing.T) {
	cfg := &protocol.ConfigSyncPayload{
		Inbounds: []protocol.InboundRuntimeSpec{
			{Tag: "direct", Protocol: "anytls", ExitIPMode: protocol.IPModeDualPreferV6},
			{Tag: "chain", Protocol: "anytls", ExitIPMode: protocol.IPModeDualPreferV6},
			{Tag: "strict", Protocol: "anytls", ExitIPMode: protocol.IPModeV6Only},
			{Tag: "prefer4", Protocol: "anytls", ExitIPMode: protocol.IPModeDualPreferV4},
		},
		ChainOutbounds: []protocol.ChainOutboundSpec{{TransitInboundTag: "chain", OutboundTag: "landing", Protocol: "freedom"}},
	}
	for _, tc := range []struct {
		cap          EgressCapabilities
		want6, want4 protocol.IPStackMode
	}{
		{EgressCapabilities{HasIPv4: true}, protocol.IPModeV4Only, protocol.IPModeDualPreferV4},
		{EgressCapabilities{HasIPv6: true}, protocol.IPModeDualPreferV6, protocol.IPModeV6Only},
		{EgressCapabilities{HasIPv4: true, HasIPv6: true}, protocol.IPModeDualPreferV6, protocol.IPModeDualPreferV4},
	} {
		compiled, err := CompileConfigWithEgress(cfg, tc.cap)
		if err != nil {
			t.Fatal(err)
		}
		got := compiled.anyTLSInbounds
		if len(got) != 4 || got[0].ExitIPMode != tc.want6 || got[1].ExitIPMode != protocol.IPModeDualPreferV6 || got[2].ExitIPMode != protocol.IPModeV6Only || got[3].ExitIPMode != tc.want4 {
			t.Fatalf("出口切换后 DNS 策略不正确: %+v", tc.cap)
		}
	}
	if cfg.Inbounds[0].ExitIPMode != protocol.IPModeDualPreferV6 || cfg.Inbounds[3].ExitIPMode != protocol.IPModeDualPreferV4 {
		t.Fatal("编译改写了原配置")
	}
}

func TestOfflineUoTDNSFamilies(t *testing.T) {
	calls := make(map[string]int)
	dns := newUoTDNS(t.Context(), func(_ context.Context, network, host string) ([]netip.Addr, error) {
		calls[network]++
		if host != "entry.invalid" {
			return nil, fmt.Errorf("域名未规范化")
		}
		return []netip.Addr{netip.AddrFrom16(testDNSv4.As16()), testDNSv6, netip.IPv6Loopback()}, nil
	})
	for _, tc := range []struct {
		mode protocol.IPStackMode
		want netip.Addr
	}{
		{protocol.IPModeDualPreferV4, testDNSv4},
		{protocol.IPModeDualPreferV6, testDNSv6},
		{protocol.IPModeV4Only, testDNSv4},
		{protocol.IPModeV6Only, testDNSv6},
	} {
		for _, host := range []string{" Entry.INVALID ", "entry.invalid"} {
			if got := dns.resolve(t.Context(), host, tc.mode); got != tc.want {
				t.Fatalf("%s 地址选择错误: %v", tc.mode, got)
			}
		}
	}
	if calls["ip"] != 1 || calls["ip4"] != 1 || calls["ip6"] != 1 {
		t.Fatal(calls)
	}
	only4 := newUoTDNS(t.Context(), func(context.Context, string, string) ([]netip.Addr, error) { return []netip.Addr{testDNSv4}, nil })
	if only4.resolve(t.Context(), "entry.invalid", protocol.IPModeV6Only).IsValid() ||
		only4.resolve(t.Context(), "entry.invalid", protocol.IPModeDualPreferV6) != testDNSv4 {
		t.Fatal("严格模式或双栈回退错误")
	}
}

func TestOfflineUoTDNSCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var queries int
		dns := newUoTDNS(t.Context(), func(context.Context, string, string) ([]netip.Addr, error) {
			queries++
			return []netip.Addr{testDNSv6}, nil
		})
		lookup := func(i int) {
			if dns.resolve(t.Context(), fmt.Sprintf("node-%d.invalid", i), protocol.IPModeDualPreferV4) != testDNSv6 {
				t.Fatal("解析结果错误")
			}
		}
		for i := 0; i < 256; i++ {
			lookup(i)
		}
		lookup(0)
		lookup(256)
		lookup(0)
		if queries != 257 {
			t.Fatal("缓存满后丢失热记录")
		}
		lookup(1)
		if queries != 258 {
			t.Fatal("未淘汰最久未使用的记录")
		}
		time.Sleep(59 * time.Second)
		lookup(0)
		time.Sleep(time.Second)
		lookup(0)
		if queries != 259 {
			t.Fatal("缓存过期时间错误")
		}
	})
}

func TestOfflineUoTDNSConcurrent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner, stop := context.WithCancel(t.Context())
		defer stop()
		var calls atomic.Int32
		ready := make(chan struct{})
		dns := newUoTDNS(owner, func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
			calls.Add(1)
			select {
			case <-ready:
				return []netip.Addr{testDNSv4, testDNSv6}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		first, cancel := context.WithCancel(owner)
		result := make(chan netip.Addr, 17)
		go func() { result <- dns.resolve(first, "entry.invalid", protocol.IPModeDualPreferV4) }()
		synctest.Wait()
		for range 16 {
			go func() { result <- dns.resolve(owner, "entry.invalid", protocol.IPModeDualPreferV6) }()
		}
		synctest.Wait()
		cancel()
		synctest.Wait()
		if len(result) != 1 || (<-result).IsValid() {
			t.Fatal("取消一个请求影响了其他会话")
		}
		close(ready)
		for range 16 {
			if <-result != testDNSv6 {
				t.Fatal("共享结果错误")
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("重复查询 %d 次", calls.Load())
		}
		if dns.resolve(first, "entry.invalid", protocol.IPModeDualPreferV4).IsValid() {
			t.Fatal("已取消会话仍使用缓存")
		}
		stop()
		if dns.resolve(t.Context(), "entry.invalid", protocol.IPModeDualPreferV4).IsValid() {
			t.Fatal("已停止内核仍使用缓存")
		}
	})
}

func TestOfflineUoTDNSShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner, stop := context.WithCancel(t.Context())
		defer stop()
		dns := newUoTDNS(owner, func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
			<-ctx.Done()
			return []netip.Addr{testDNSv6}, nil
		})
		start := time.Now()
		result := make(chan netip.Addr, 1)
		go func() { result <- dns.resolve(t.Context(), "late.invalid", protocol.IPModeV6Only) }()
		synctest.Wait()
		stop()
		synctest.Wait()
		if (<-result).IsValid() || time.Since(start) != 0 || dns.answers.Exist("ip6|late.invalid") {
			t.Fatal("内核退出时未取消查询或缓存了迟到的结果")
		}
	})
}

func TestOfflineUoTDNSTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		count := 0
		dns := newUoTDNS(t.Context(), func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
			count++
			if count == 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return []netip.Addr{testDNSv4}, nil
		})
		start := time.Now()
		if dns.resolve(t.Context(), "retry.invalid", protocol.IPModeV4Only).IsValid() || time.Since(start) != 3*time.Second {
			t.Fatal("查询未按时终止")
		}
		if dns.resolve(t.Context(), "retry.invalid", protocol.IPModeV4Only) != testDNSv4 || count != 2 {
			t.Fatal("超时结果污染缓存")
		}
	})
}
