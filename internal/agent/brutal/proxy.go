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
	spec       ProxySpec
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
	p := &TransparentProxy{
		spec:       spec,
		controller: ctrl,
		listener:   ln,
		ctx:        ctx,
		cancel:     cancel,
		dialer:     net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second},
		conns:      make(map[net.Conn]struct{}),
	}
	if ctrl != nil {
		ctrl.RegisterPort(spec.Key, spec.Kind, spec.Name, spec.ListenPort, spec.TargetAddr, spec.Engine, spec.Strategy, spec.RateMbps, spec.CwndGain)
	}
	go p.acceptLoop()
	return p, nil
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
		p.controller.UnregisterPort(p.spec.Key)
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
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			if p.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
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

	var detach func()
	if tcpClient, ok := clientConn.(*net.TCPConn); ok {
		_ = tcpClient.SetNoDelay(true)
		if p.controller != nil {
			clientKey := ""
			if ta, ok := tcpClient.RemoteAddr().(*net.TCPAddr); ok && ta != nil && ta.IP != nil {
				clientKey = ta.IP.String()
			}
			detach = p.controller.AttachConn(tcpClient, AttachOptions{
				PortKey:    p.spec.Key,
				PortKind:   p.spec.Kind,
				PortName:   p.spec.Name,
				ListenPort: p.spec.ListenPort,
				TargetAddr: p.spec.TargetAddr,
				ClientKey:  clientKey,
				Engine:     p.spec.Engine,
				Strategy:   p.spec.Strategy,
				RateMbps:   p.spec.RateMbps,
				CwndGain:   p.spec.CwndGain,
			})
		}
	}
	if detach != nil {
		defer detach()
	}

	backendConn, err := p.dialer.DialContext(p.ctx, "tcp", p.spec.TargetAddr)
	if err != nil {
		return
	}
	defer func() { _ = backendConn.Close() }()
	if tcpBack, ok := backendConn.(*net.TCPConn); ok {
		_ = tcpBack.SetNoDelay(true)
	}

	if p.spec.ProxyProtocol {
		hdr := proxyproto.HeaderProxyFromAddrs(2, clientConn.RemoteAddr(), clientConn.LocalAddr())
		if hdr != nil {
			if _, err := hdr.WriteTo(backendConn); err != nil {
				return
			}
		}
	}

	// Bidirectional splice: when both legs are raw *net.TCPConn on Linux, io.Copy invokes
	// *net.TCPConn.ReadFrom -> kernel splice(2) zero-copy!
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(backendConn, clientConn)
		if cw, ok := backendConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()

	_, _ = io.Copy(clientConn, backendConn)
	if cw, ok := clientConn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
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
// Unchanged ports keep running with zero disconnects; rate/strategy changes take effect via Controller.
func (m *CustomPortManager) Sync(ctx context.Context, cfg *protocol.NodeBrutalConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	desired := make(map[string]protocol.CustomBrutalPort)
	if cfg != nil {
		for i, cp := range cfg.CustomPorts {
			if !cp.Enabled || cp.ListenPort <= 0 || cp.ListenPort > 65535 || strings.TrimSpace(cp.TargetAddr) == "" {
				continue
			}
			key := cp.ID
			if key == "" {
				key = fmt.Sprintf("custom-%d-%d", cp.ListenPort, i+1)
				cp.ID = key
			}
			desired[key] = cp
		}
	}

	// Stop removed or topology-changed proxies.
	for key, prx := range m.proxies {
		next, keep := desired[key]
		prev := m.specs[key]
		if !keep || prev.ListenPort != next.ListenPort || prev.TargetAddr != next.TargetAddr || prev.ProxyProtocol != next.ProxyProtocol {
			prx.Close()
			delete(m.proxies, key)
			delete(m.specs, key)
		}
	}

	// Start new proxies (and refresh metadata for unchanged ones).
	var firstErr error
	for key, cp := range desired {
		if existing, ok := m.proxies[key]; ok && existing != nil {
			m.specs[key] = cp
			if m.controller != nil {
				m.controller.RegisterPort("custom:"+key, "custom", cp.Name, cp.ListenPort, cp.TargetAddr, cp.Engine, cp.Strategy, cp.RateMbps, cp.CwndGain)
			}
			continue
		}
		name := cp.Name
		if name == "" {
			name = fmt.Sprintf("外部端口 :%d", cp.ListenPort)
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
			log.Printf("[brutal] failed to start custom port %s (:%d -> %s): %v", name, cp.ListenPort, cp.TargetAddr, err)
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
