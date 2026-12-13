package brutal

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"syscall"
)

var errForwardLoop = errors.New("自定义 TCP 转发目标形成循环")

// --- 同一管理器共享正在拨号和转发的路径，多个连接共用一条边时分别计数 ---
type forwardRoutes struct {
	mu    sync.Mutex
	links map[netip.AddrPort]map[netip.AddrPort]int
}

type forwardAttempt struct {
	routes     *forwardRoutes
	from       netip.AddrPort
	candidates []netip.AddrPort
	finished   bool
}

// --- 自定义监听覆盖所有本地地址，统一回环、未指定地址及 IPv4 映射写法 ---
func forwardEndpoint(addr netip.AddrPort) netip.AddrPort {
	ip := addr.Addr().Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() {
		ip = netip.IPv6Loopback()
	}
	return netip.AddrPortFrom(ip, addr.Port())
}

func tcpEndpoint(addr net.Addr) netip.AddrPort {
	tcp, _ := addr.(*net.TCPAddr)
	return forwardEndpoint(tcp.AddrPort())
}

func (g *forwardRoutes) guard(dialer *net.Dialer, local net.Addr) *forwardAttempt {
	a := &forwardAttempt{routes: g, from: tcpEndpoint(local)}
	dialer.ControlContext = a.check
	return a
}

// --- 只检查拨号器实际选出的地址。先登记再连接，避免两条并发路径互相漏检 ---
func (a *forwardAttempt) check(ctx context.Context, _, address string, _ syscall.RawConn) error {
	dst, err := netip.ParseAddrPort(address)
	if err != nil || dst.Port() == 0 || !a.from.IsValid() || a.from.Port() == 0 {
		return errors.New("无法校验 TCP 转发地址")
	}
	to := forwardEndpoint(dst)
	g := a.routes
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.finished {
		return net.ErrClosed
	}
	out := g.links[a.from]
	if out[to] == 0 && g.reaches(to, a.from) {
		return errForwardLoop
	}
	if out == nil {
		if g.links == nil {
			g.links = make(map[netip.AddrPort]map[netip.AddrPort]int)
		}
		out = make(map[netip.AddrPort]int)
		g.links[a.from] = out
	}
	out[to]++
	a.candidates = append(a.candidates, to)
	return nil
}

// --- 只在新增路径时搜索。同一域名可同时指向多个候选地址 ---
func (g *forwardRoutes) reaches(start, goal netip.AddrPort) bool {
	stack := []netip.AddrPort{start}
	seen := make(map[netip.AddrPort]bool)
	for len(stack) > 0 {
		at := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if at == goal || (at.Port() == goal.Port() && at.Addr().IsLoopback()) {
			return true
		}
		if seen[at] {
			continue
		}
		seen[at] = true
		for next := range g.links[at] {
			stack = append(stack, next)
		}
	}
	return false
}

// --- 双栈并发拨号只保留最终连接。失败或转发结束时传入 nil 释放所有引用 ---
func (a *forwardAttempt) retain(remote net.Addr) bool {
	keep := tcpEndpoint(remote)
	g := a.routes
	g.mu.Lock()
	defer g.mu.Unlock()
	a.finished = true
	out := g.links[a.from]
	kept := a.candidates[:0]
	for _, to := range a.candidates {
		if to == keep && len(kept) == 0 {
			kept = append(kept, to)
			continue
		}
		if out[to]--; out[to] == 0 {
			delete(out, to)
		}
	}
	if len(out) == 0 {
		delete(g.links, a.from)
	}
	a.candidates = kept
	return len(kept) != 0
}
