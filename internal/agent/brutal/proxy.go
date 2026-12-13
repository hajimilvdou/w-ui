package brutal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	proxyproto "github.com/pires/go-proxyproto"

	"w-ui/pkg/protocol"
)

// ProxySpec configures one transparent zero-copy TCP Brutal / Skyline port wrapper.
type ProxySpec struct {
	Key           string
	Kind          string // inbound | custom
	Name          string
	ListenNetwork string // tcp | tcp4 | tcp6
	ListenAddr    string // e.g. "::", "0.0.0.0"
	ListenPort    int
	TargetAddr    string // e.g. "127.0.0.1:41234"
	Engine        string
	Strategy      string
	RateMbps      int
	CwndGain      int
	ProxyProtocol bool // Write PROXY protocol v2 header preserving real client IP:port
}

// TransparentProxy accepts public TCP connections on ListenAddr:ListenPort, applies TCP Brutal v2
// or Skyline Speeder sockopts via Controller, dials TargetAddr, optionally emits a binary PROXY
// protocol v2 header, and splices both *net.TCPConn legs using Linux zero-copy splice(2).
type TransparentProxy struct {
	spec       atomic.Pointer[ProxySpec]
	controller *Controller
	listener   net.Listener
	ctx        context.Context
	cancel     context.CancelFunc
	dialer     net.Dialer

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
}

// StartTransparentProxy binds the public TCP listener and starts its accept loop.
func StartTransparentProxy(parentCtx context.Context, ctrl *Controller, spec ProxySpec) (*TransparentProxy, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if spec.ListenPort <= 0 || spec.ListenPort > 65535 {
		return nil, fmt.Errorf("invalid listen port %d", spec.ListenPort)
	}
	if strings.TrimSpace(spec.TargetAddr) == "" {
		return nil, errors.New("missing target address")
	}

	network := spec.ListenNetwork
	if network == "" {
		if spec.ListenAddr == "0.0.0.0" {
			network = "tcp4"
		} else if spec.ListenAddr == "::" || strings.Contains(spec.ListenAddr, ":") {
			network = "tcp"
		} else {
			network = "tcp"
		}
	}
	bindAddr := net.JoinHostPort(spec.ListenAddr, strconv.Itoa(spec.ListenPort))
	ln, err := net.Listen(network, bindAddr)
	if err != nil && (spec.ListenAddr == "::" || spec.ListenAddr == "") {
		// Fallback to IPv4-only when IPv6 is disabled on the host.
		ln, err = net.Listen("tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(spec.ListenPort)))
	}
	if err != nil {
		return nil, fmt.Errorf("brutal proxy listen %s: %w", bindAddr, err)
	}

	ctx, cancel := context.WithCancel(parentCtx)
	specCopy := spec
	p := &TransparentProxy{
		controller: ctrl,
		listener:   ln,
		ctx:        ctx,
		cancel:     cancel,
		dialer:     net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second},
		conns:      make(map[net.Conn]struct{}),
	}
	p.spec.Store(&specCopy)
	if ctrl != nil {
		ctrl.RegisterPort(spec.Key, spec.Kind, spec.Name, spec.ListenPort, spec.TargetAddr, spec.Engine, spec.Strategy, spec.RateMbps, spec.CwndGain)
	}
	go p.acceptLoop()
	return p, nil
}

// UpdatePolicy hot-updates mutable Brutal/Skyline parameters (name, engine, strategy, rate, gain)
// for subsequent accepted connections without rebinding the listening socket.
func (p *TransparentProxy) UpdatePolicy(name, engine, strategy string, rateMbps, cwndGain int) {
	if p == nil {
		return
	}
	cur := p.spec.Load()
	if cur == nil {
		return
	}
	next := *cur
	next.Name = name
	next.Engine = engine
	next.Strategy = strategy
	next.RateMbps = rateMbps
	next.CwndGain = cwndGain
	p.spec.Store(&next)
}

// ListenAddr returns the actual bound TCP address (useful in tests binding port 0).
func (p *TransparentProxy) ListenAddr() net.Addr {
	if p == nil || p.listener == nil {
		return nil
	}
	return p.listener.Addr()
}

// Close stops accepting new connections and closes all active proxied TCP sockets cleanly.
func (p *TransparentProxy) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	conns := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		conns = append(conns, c)
	}
	p.conns = nil
	p.mu.Unlock()

	p.cancel()
	if p.listener != nil {
		_ = p.listener.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	if p.controller != nil {
		if sp := p.spec.Load(); sp != nil {
			p.controller.UnregisterPort(sp.Key)
		}
	}
}

func (p *TransparentProxy) trackConn(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.conns[c] = struct{}{}
	return true
}

func (p *TransparentProxy) untrackConn(c net.Conn) {
	p.mu.Lock()
	if p.conns != nil {
		delete(p.conns, c)
	}
	p.mu.Unlock()
}

func (p *TransparentProxy) acceptLoop() {
	var tempDelay time.Duration
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			if p.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			if tempDelay == 0 {
				tempDelay = 5 * time.Millisecond
			} else {
				tempDelay *= 2
				if tempDelay > time.Second {
					tempDelay = time.Second
				}
			}
			select {
			case <-time.After(tempDelay):
			case <-p.ctx.Done():
				return
			}
			continue
		}
		tempDelay = 0
		if !p.trackConn(conn) {
			_ = conn.Close()
			return
		}
		go p.handleConn(conn)
	}
}

func (p *TransparentProxy) handleConn(clientConn net.Conn) {
	defer func() {
		p.untrackConn(clientConn)
		_ = clientConn.Close()
	}()

	spec := *p.spec.Load()

	var detach func()
	if tcpClient, ok := clientConn.(*net.TCPConn); ok {
		_ = tcpClient.SetNoDelay(true)
		_ = tcpClient.SetKeepAlive(true)
		_ = tcpClient.SetKeepAlivePeriod(30 * time.Second)
		if p.controller != nil {
			clientKey := ""
			if ta, ok := tcpClient.RemoteAddr().(*net.TCPAddr); ok && ta != nil && ta.IP != nil {
				clientKey = ta.IP.String()
			}
			detach = p.controller.AttachConn(tcpClient, AttachOptions{
				PortKey:    spec.Key,
				PortKind:   spec.Kind,
				PortName:   spec.Name,
				ListenPort: spec.ListenPort,
				TargetAddr: spec.TargetAddr,
				ClientKey:  clientKey,
				Engine:     spec.Engine,
				Strategy:   spec.Strategy,
				RateMbps:   spec.RateMbps,
				CwndGain:   spec.CwndGain,
			})
		}
	}
	if detach != nil {
		defer detach()
	}

	backendConn, err := p.dialer.DialContext(p.ctx, "tcp", spec.TargetAddr)
	if err != nil {
		return
	}
	if !p.trackConn(backendConn) {
		_ = backendConn.Close()
		return
	}
	defer func() {
		p.untrackConn(backendConn)
		_ = backendConn.Close()
	}()
	if tcpBack, ok := backendConn.(*net.TCPConn); ok {
		_ = tcpBack.SetNoDelay(true)
	}

	if spec.ProxyProtocol {
		hdr := proxyproto.HeaderProxyFromAddrs(2, clientConn.RemoteAddr(), clientConn.LocalAddr())
		if hdr != nil {
			_ = backendConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := hdr.WriteTo(backendConn); err != nil {
				return
			}
			_ = backendConn.SetWriteDeadline(time.Time{})
		}
	}

	// Bidirectional splice: when both legs are raw *net.TCPConn on Linux, io.Copy invokes
	// *net.TCPConn.ReadFrom -> kernel splice(2) zero-copy!
	// Apply a graceful 10s half-close drain deadline once either direction finishes so
	// broken NAT peers cannot leak goroutines, FDs, or Controller tracked slots indefinitely.
	const halfCloseDrain = 10 * time.Second
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(backendConn, clientConn)
		if cw, ok := backendConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		_ = backendConn.SetReadDeadline(time.Now().Add(halfCloseDrain))
	}()

	_, _ = io.Copy(clientConn, backendConn)
	if cw, ok := clientConn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	_ = clientConn.SetReadDeadline(time.Now().Add(halfCloseDrain))
	wg.Wait()
}

// CustomPortManager manages standalone transparent Brutal/Skyline wrappers for external TCP ports.
type CustomPortManager struct {
	mu         sync.Mutex
	controller *Controller
	proxies    map[string]*TransparentProxy
	specs      map[string]protocol.CustomBrutalPort
}

func NewCustomPortManager(ctrl *Controller) *CustomPortManager {
	return &CustomPortManager{
		controller: ctrl,
		proxies:    make(map[string]*TransparentProxy),
		specs:      make(map[string]protocol.CustomBrutalPort),
	}
}

// Sync reconciles running custom transparent port wrappers against cfg.CustomPorts.
// Unchanged ports keep running with zero disconnects; rate/strategy changes take effect immediately
// on both existing and newly accepted connections via UpdatePolicy + Controller.UpdatePortPolicy.
func (m *CustomPortManager) Sync(ctx context.Context, cfg *protocol.NodeBrutalConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	desired := make(map[string]protocol.CustomBrutalPort)
	if cfg != nil {
		for i, cp := range cfg.CustomPorts {
			if !cp.Enabled || cp.ListenPort <= 0 || cp.ListenPort > 65535 || strings.TrimSpace(cp.TargetAddr) == "" {
				continue
			}
			cp.ID = cp.EffectiveID(i)
			desired[cp.ID] = cp
		}
	}

	// Stop removed or topology-changed proxies.
	for key := range m.proxies {
		next, keep := desired[key]
		prev := m.specs[key]
		if !keep || prev.ListenPort != next.ListenPort || prev.TargetAddr != next.TargetAddr || prev.ProxyProtocol != next.ProxyProtocol {
			m.removeLocked(key)
		}
	}
	return m.upsertLocked(ctx, desired)
}

func (m *CustomPortManager) removeLocked(key string) {
	m.proxies[key].Close()
	delete(m.proxies, key)
	delete(m.specs, key)
}

// --- 正常同步和回滚共用启动逻辑，不触碰本批次之外的转发 ---
func (m *CustomPortManager) upsertLocked(ctx context.Context, desired map[string]protocol.CustomBrutalPort) error {
	var firstErr error
	for key, cp := range desired {
		name := cp.Name
		if name == "" {
			name = fmt.Sprintf("外部端口 :%d", cp.ListenPort)
		}
		if existing, ok := m.proxies[key]; ok && existing != nil {
			prev := m.specs[key]
			m.specs[key] = cp
			existing.UpdatePolicy(name, cp.Engine, cp.Strategy, cp.RateMbps, cp.CwndGain)
			if m.controller != nil {
				m.controller.RegisterPort("custom:"+key, "custom", name, cp.ListenPort, cp.TargetAddr, cp.Engine, cp.Strategy, cp.RateMbps, cp.CwndGain)
				if prev.Engine != cp.Engine || prev.Strategy != cp.Strategy || prev.RateMbps != cp.RateMbps || prev.CwndGain != cp.CwndGain {
					m.controller.UpdatePortPolicy("custom:"+key, cp.Engine, cp.Strategy, cp.RateMbps, cp.CwndGain)
				}
			}
			continue
		}
		prx, err := StartTransparentProxy(ctx, m.controller, ProxySpec{
			Key:           "custom:" + key,
			Kind:          "custom",
			Name:          name,
			ListenAddr:    "::",
			ListenPort:    cp.ListenPort,
			TargetAddr:    cp.TargetAddr,
			Engine:        cp.Engine,
			Strategy:      cp.Strategy,
			RateMbps:      cp.RateMbps,
			CwndGain:      cp.CwndGain,
			ProxyProtocol: cp.ProxyProtocol,
		})
		if err != nil {
			log.Printf("[brutal] 启动自定义端口 %d 失败: %v", cp.ListenPort, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		m.proxies[key] = prx
		m.specs[key] = cp
	}
	return firstErr
}

// Stop tears down all active custom transparent port wrappers.
func (m *CustomPortManager) Stop() {
	m.mu.Lock()
	proxies := m.proxies
	m.proxies = make(map[string]*TransparentProxy)
	m.specs = make(map[string]protocol.CustomBrutalPort)
	m.mu.Unlock()
	for _, p := range proxies {
		p.Close()
	}
}
