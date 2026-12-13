package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"w-ui/internal/relay"
)

const (
	defaultPeekTimeout = 5 * time.Second
	maxClientHelloPeek = 16 * 1024 // Accommodates post-quantum X25519MLKEM768 ClientHello (~1.7KB+)
)

var errPeekCaptured = errors.New("sni peek complete")

// PrefixConn replays already-peeked ClientHello bytes before streaming from the underlying net.Conn,
// guaranteeing bit-for-bit preservation of TLS fingerprints for both certmagic and Xray REALITY.
type PrefixConn struct {
	net.Conn
	prefix []byte
}

func (c *PrefixConn) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		if len(c.prefix) == 0 {
			c.prefix = nil // Release peeked ClientHello buffer for GC once replayed.
		}
		return n, nil
	}
	return c.Conn.Read(p)
}

// PeekClientHelloSNI non-destructively reads the TLS ClientHello SNI using Go's stdlib TLS parser
// without sending any bytes back to the client. Returns the lowercased SNI (empty if absent) and a
// PrefixConn that transparently replays every peeked byte.
func PeekClientHelloSNI(raw net.Conn, timeout time.Duration) (string, net.Conn, error) {
	if timeout <= 0 {
		timeout = defaultPeekTimeout
	}
	_ = raw.SetReadDeadline(time.Now().Add(timeout))
	defer func() { _ = raw.SetReadDeadline(time.Time{}) }()

	var buf bytes.Buffer
	buf.Grow(2048)
	ro := &peekOnlyConn{
		r: io.TeeReader(io.LimitReader(raw, maxClientHelloPeek), &buf),
	}

	var sni string
	tlsSrv := tls.Server(ro, &tls.Config{
		GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
			sni = strings.ToLower(strings.TrimSpace(chi.ServerName))
			return nil, errPeekCaptured
		},
	})
	err := tlsSrv.Handshake()

	replayed := &PrefixConn{
		Conn:   raw,
		prefix: buf.Bytes(),
	}

	if errors.Is(err, errPeekCaptured) {
		return sni, replayed, nil
	}
	// Not a valid TLS ClientHello (e.g. raw scanner or plain HTTP on 443).
	return "", replayed, err
}

type peekOnlyConn struct {
	r io.Reader
}

func (c *peekOnlyConn) Read(p []byte) (int, error)         { return c.r.Read(p) }
func (c *peekOnlyConn) Write(p []byte) (int, error)        { return 0, io.ErrClosedPipe }
func (c *peekOnlyConn) Close() error                       { return nil }
func (c *peekOnlyConn) LocalAddr() net.Addr                { return dummyAddr{} }
func (c *peekOnlyConn) RemoteAddr() net.Addr               { return dummyAddr{} }
func (c *peekOnlyConn) SetDeadline(t time.Time) error      { return nil }
func (c *peekOnlyConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *peekOnlyConn) SetWriteDeadline(t time.Time) error { return nil }

type dummyAddr struct{}

func (dummyAddr) Network() string { return "tcp" }
func (dummyAddr) String() string  { return "0.0.0.0:0" }

// ChanListener adapts hand-off net.Conn streams from the Mode C 443 SNI demuxer into a standard net.Listener
// consumed directly by Master's certmagic HTTPS server.
type ChanListener struct {
	addr      net.Addr
	ch        chan net.Conn
	closed    chan struct{}
	once      sync.Once
	enqueueMu sync.Mutex
	enqueueWG sync.WaitGroup
}

func NewChanListener(addr net.Addr) *ChanListener {
	return &ChanListener{
		addr:   addr,
		ch:     make(chan net.Conn, 128),
		closed: make(chan struct{}),
	}
}

func (l *ChanListener) Enqueue(conn net.Conn) bool {
	l.enqueueMu.Lock()
	select {
	case <-l.closed:
		l.enqueueMu.Unlock()
		_ = conn.Close()
		return false
	default:
		l.enqueueWG.Add(1)
	}
	l.enqueueMu.Unlock()
	defer l.enqueueWG.Done()

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-l.closed:
		_ = conn.Close()
		return false
	case l.ch <- conn:
		return true
	case <-timer.C:
		_ = conn.Close()
		return false
	}
}

func (l *ChanListener) Accept() (net.Conn, error) {
	select {
	case <-l.closed:
		return nil, net.ErrClosed
	case conn := <-l.ch:
		select {
		case <-l.closed:
			if conn != nil {
				_ = conn.Close()
			}
			return nil, net.ErrClosed
		default:
			return conn, nil
		}
	}
}

func (l *ChanListener) Close() error {
	l.once.Do(func() {
		l.enqueueMu.Lock()
		close(l.closed)
		l.enqueueMu.Unlock()
		l.enqueueWG.Wait()
		for {
			select {
			case c := <-l.ch:
				if c != nil {
					_ = c.Close()
				}
			default:
				return
			}
		}
	})
	return nil
}

func (l *ChanListener) Addr() net.Addr { return l.addr }

// SNIDemuxer implements Mode C (Single-Machine 443 Port Sharing):
//   - SNI matching panel/probe domains -> forwarded to internal CertMagic HTTPS ChanListener.
//   - SNI matching local Xray REALITY serverNames -> spliced transparently to local Xray address.
//   - Unknown SNI / direct IP / malformed probes -> silently closed to avoid fingerprinting.
type SNIDemuxer struct {
	panelListener *ChanListener
	isPanelSNI    func(sni string) bool
	realityTarget func(sni string) string // returns "127.0.0.1:<port>" if SNI belongs to local Xray REALITY
}

func NewSNIDemuxer(
	listenAddr net.Addr,
	isPanelSNI func(sni string) bool,
	realityTarget func(sni string) string,
) *SNIDemuxer {
	return &SNIDemuxer{
		panelListener: NewChanListener(listenAddr),
		isPanelSNI:    isPanelSNI,
		realityTarget: realityTarget,
	}
}

// PanelListener returns the virtual net.Listener fed with connections destined for W-UI Master HTTPS.
func (d *SNIDemuxer) PanelListener() net.Listener {
	return d.panelListener
}

// Serve 在原始监听关闭后中止未完成的握手与转发，等待本代分流任务退出。
func (d *SNIDemuxer) Serve(rawListener net.Listener) error {
	return serveDemux(rawListener, d.handleConn, d.panelListener)
}

func tuneTCPConn(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}
}

func (d *SNIDemuxer) handleConn(ctx context.Context, raw net.Conn) func() {
	release := interruptOnCancel(ctx, raw)
	sni, replayed, err := PeekClientHelloSNI(raw, defaultPeekTimeout)
	if !release() {
		return nil
	}
	if err == nil && sni != "" {
		if d.isPanelSNI != nil && d.isPanelSNI(sni) {
			tuneTCPConn(raw)
			d.panelListener.Enqueue(replayed)
			return nil
		}
		if d.realityTarget != nil {
			if target := d.realityTarget(sni); target != "" {
				return func() { spliceTCP(ctx, replayed, target) }
			}
		}
	}
	_ = raw.Close()
	return nil
}

func writeAllBytes(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func spliceTCP(ctx context.Context, client net.Conn, targetAddr string) {
	defer func() { _ = client.Close() }()
	dialer := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	upstream, err := dialer.DialContext(ctx, "tcp", targetAddr)
	if err != nil {
		return
	}
	defer func() { _ = upstream.Close() }()
	relayTCP(ctx, client, upstream)
}

// --- 先回放已读字节，再把原始 TCP 连接交给共用转发逻辑，保留内核零拷贝 ---
func relayTCP(ctx context.Context, client, upstream net.Conn) {
	var prefix []byte
	if pc, ok := client.(*PrefixConn); ok {
		prefix, pc.prefix = pc.prefix, nil
		client = pc.Conn
	}
	tuneTCPConn(client)
	tuneTCPConn(upstream)

	if len(prefix) > 0 {
		release := interruptOnCancel(ctx, upstream)
		_ = upstream.SetWriteDeadline(time.Now().Add(5 * time.Second))
		err := writeAllBytes(upstream, prefix)
		if !release() || err != nil {
			return
		}
		_ = upstream.SetWriteDeadline(time.Time{})
	}
	relay.RunWithDrain(ctx, client, upstream, io.Copy, 5*time.Second)
}
