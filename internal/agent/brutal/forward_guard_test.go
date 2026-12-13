package brutal

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
)

// --- 仅向拨号前的回调传入模拟解析结果，不调用 Dial 或监听端口 ---
func fakeEndpoint(address string) *net.TCPAddr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(address))
}

type offlineForward struct {
	*forwardAttempt
	dialer net.Dialer
}

func newOfflineForward(t *testing.T, g *forwardRoutes, source string) *offlineForward {
	t.Helper()
	f := &offlineForward{}
	f.forwardAttempt = g.guard(&f.dialer, fakeEndpoint(source))
	t.Cleanup(func() { f.retain(nil) })
	return f
}

func (f *offlineForward) try(target string) error {
	return f.dialer.ControlContext(context.Background(), "tcp", target, nil)
}

func TestForwardGuardCandidates(t *testing.T) {
	g := &forwardRoutes{}
	const source = "[2001:db8::1]:15001"
	const remote = "[2001:db8::2]:15001"
	f := newOfflineForward(t, g, source)
	ip := netip.AddrFrom4([4]byte{127, 0, 0, 2})
	for _, target := range []string{
		source, "[::1]:15001", "[::]:15001", "[::1%lo]:15001",
		netip.AddrPortFrom(ip, 15001).String(), netip.AddrPortFrom(netip.AddrFrom16(ip.As16()), 15001).String(),
	} {
		if err := f.try(target); !errors.Is(err, errForwardLoop) {
			t.Fatalf("未拦截自连接 %q: %v", target, err)
		}
	}
	if err := f.try("unresolved.invalid:15001"); err == nil {
		t.Fatal("未解析的目标不能通过")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.dialer.ControlContext(ctx, "tcp6", remote, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("取消后仍登记候选地址")
	}
	if len(g.links) != 0 {
		t.Fatal("失败候选地址残留")
	}
	if err := f.try(remote); err != nil || !f.retain(fakeEndpoint(remote)) {
		t.Fatalf("同端口远端回退失败: %v", err)
	}
	if err := f.try("[::1]:443"); !errors.Is(err, net.ErrClosed) {
		t.Fatal("拨号返回后仍接受迟到的候选地址")
	}
	f.retain(nil)
	if len(g.links) != 0 {
		t.Fatal("连接结束后未清空路径")
	}
}

func TestForwardGuardPaths(t *testing.T) {
	g := &forwardRoutes{}
	const a, b, c, d = "[::1]:15001", "[2001:db8::2]:15002", "[::1]:15003", "[2001:db8::4]:15002"
	first := newOfflineForward(t, g, a)
	second := newOfflineForward(t, g, a)
	for _, f := range []*offlineForward{first, second} {
		for _, target := range []string{d, b, b} {
			if err := f.try(target); err != nil {
				t.Fatal(err)
			}
		}
		if !f.retain(fakeEndpoint(b)) {
			t.Fatal("成功候选未保留")
		}
	}
	// --- 落选地址不应占用路径。释放一个连接后，另一个仍须阻止回环 ---
	first.retain(nil)
	if err := newOfflineForward(t, g, d).try(a); err != nil {
		t.Fatalf("落选地址残留: %v", err)
	}
	if err := newOfflineForward(t, g, b).try(c); err != nil {
		t.Fatal(err)
	}
	last := newOfflineForward(t, g, c)
	if err := last.try(a); !errors.Is(err, errForwardLoop) {
		t.Fatal("未拦截三跳循环")
	}
	second.retain(nil)
	if err := last.try(a); err != nil {
		t.Fatalf("旧路径释放后仍然误判: %v", err)
	}
	if last.retain(fakeEndpoint(b)) {
		t.Fatal("不应接受未经检查的地址")
	}
}

func TestForwardGuardDualStack(t *testing.T) {
	g := &forwardRoutes{}
	const source, selected = "[::1]:15001", "[2001:db8::2]:15002"
	v4 := netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, 1}), 15002)
	f := newOfflineForward(t, g, source)
	if err := f.try(selected); err != nil {
		t.Fatal(err)
	}

	// --- 落选回调可能先于或晚于成功返回，两种时序都不能留下额外的边 ---
	var wg sync.WaitGroup
	wg.Go(func() {
		err := f.dialer.ControlContext(context.Background(), "tcp4", v4.String(), nil)
		if err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	wg.Go(func() {
		if !f.retain(fakeEndpoint(selected)) {
			t.Error("未保留成功连接")
		}
	})
	wg.Wait()
	out := g.links[f.from]
	if len(out) != 1 || out[netip.MustParseAddrPort(selected)] != 1 {
		t.Fatal("双栈选择结果与登记路径不一致")
	}
	f.retain(nil)
	if len(g.links) != 0 {
		t.Fatal("双栈连接结束后未释放路径")
	}
}

func TestForwardGuardParallel(t *testing.T) {
	g := &forwardRoutes{}
	const a, b = "[::1]:15001", "[::1]:15002"
	left := newOfflineForward(t, g, a)
	right := newOfflineForward(t, g, b)
	var wg sync.WaitGroup
	var ab, ba error
	wg.Go(func() { ab = left.try(b) })
	wg.Go(func() { ba = right.try(a) })
	wg.Wait()
	if !((ab == nil && errors.Is(ba, errForwardLoop)) || (ba == nil && errors.Is(ab, errForwardLoop))) {
		t.Fatalf("并发互连应只允许一侧通过: %v %v", ab, ba)
	}
	// --- 模拟连接失败与双栈候选回调交错 ---
	wg.Go(func() { left.retain(nil) })
	wg.Go(func() { right.retain(nil) })
	wg.Go(func() {
		if err := left.try("[::1]:443"); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	wg.Wait()
	if len(g.links) != 0 {
		t.Fatal("失败拨号残留路径")
	}
}
