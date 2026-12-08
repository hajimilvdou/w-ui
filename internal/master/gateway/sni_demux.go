package gateway

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"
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

const maxConcurrentSNIPeeks = 512

// SNIDemuxer implements Mode C (Single-Machine 443 Port Sharing):
//   - SNI matching panel/probe domains -> forwarded to internal CertMagic HTTPS ChanListener.
//   - SNI matching local Xray REALITY serverNames -> spliced transparently to local Xray address.
//   - Unknown SNI / direct IP / malformed probes -> silently closed to avoid fingerprinting.
type SNIDemuxer struct {
	panelListener *ChanListener
	isPanelSNI    func(sni string) bool
	realityTarget func(sni string) string // returns "127.0.0.1:<port>" if SNI belongs to local Xray REALITY
	peekSem       chan struct{}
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
		peekSem:       make(chan struct{}, maxConcurrentSNIPeeks),
	}
}

// PanelListener returns the virtual net.Listener fed with connections destined for W-UI Master HTTPS.
func (d *SNIDemuxer) PanelListener() net.Listener {
	return d.panelListener
}

func isTransientAcceptError(err error) bool {
	if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EAGAIN) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// Serve accepts connections from rawListener (:443) and dispatches each connection concurrently.
func (d *SNIDemuxer) Serve(rawListener net.Listener) error {
	defer func() { _ = d.panelListener.Close() }()
	var tempDelay time.Duration
	for {
		conn, err := rawListener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			if isTransientAcceptError(err) {
				if tempDelay == 0 {
					tempDelay = 5 * time.Millisecond
				} else {
					tempDelay *= 2
					if tempDelay > time.Second {
						tempDelay = time.Second
					}
				}
				time.Sleep(tempDelay)
				continue
			}
			return err
		}
		tempDelay = 0
		select {
		case d.peekSem <- struct{}{}:
			go d.handleConn(conn)
		default:
			_ = conn.Close()
		}
	}
}

func tuneTCPConn(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}
}

func (d *SNIDemuxer) handleConn(raw net.Conn) {
	sni, replayed, err := PeekClientHelloSNI(raw, defaultPeekTimeout)
	<-d.peekSem
	if err != nil || sni == "" {
		_ = raw.Close()
		return
	}

	if d.isPanelSNI != nil && d.isPanelSNI(sni) {
		tuneTCPConn(raw)
		d.panelListener.Enqueue(replayed)
		return
	}

	if d.realityTarget != nil {
		if targetAddr := d.realityTarget(sni); targetAddr != "" {
			spliceTCP(replayed, targetAddr)
			return
		}
	}

	// Unknown SNI: silently drop without sending TLS alert or HTTP error fingerprint.
	_ = raw.Close()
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

func spliceTCP(client net.Conn, targetAddr string) {
	defer func() { _ = client.Close() }()
	dialer := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	upstream, err := dialer.Dial("tcp", targetAddr)
	if err != nil {
		return
	}
	defer func() { _ = upstream.Close() }()

	// Unwrap PrefixConn so we replay the peeked ClientHello once and then pass two raw
	// *net.TCPConn endpoints into io.Copy, activating Linux splice(2) kernel zero-copy in both directions.
	rawClient := client
	var prefix []byte
	if pc, ok := client.(*PrefixConn); ok {
		prefix = pc.prefix
		pc.prefix = nil
		rawClient = pc.Conn
	}
	tuneTCPConn(rawClient)
	tuneTCPConn(upstream)

	if len(prefix) > 0 {
		_ = upstream.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := writeAllBytes(upstream, prefix); err != nil {
			return
		}
		_ = upstream.SetWriteDeadline(time.Time{})
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, rawClient)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		_ = upstream.SetReadDeadline(time.Now().Add(5 * time.Second))
	}()

	_, _ = io.Copy(rawClient, upstream)
	if tc, ok := rawClient.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	_ = rawClient.SetReadDeadline(time.Now().Add(5 * time.Second))
	wg.Wait()
}
