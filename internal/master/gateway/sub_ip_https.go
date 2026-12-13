package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	tlsHandshakeRecordByte = 0x16
	subIPPeekTimeout       = 5 * time.Second
	maxConcurrentPeeks     = 512
)

// SubIPHTTPSDemux multiplexes Master's primary listen socket so that:
//   - Plaintext HTTP / WebSocket connections proceed transparently to the normal Gateway HTTP server
//     (and automatically 307-redirect browser HTTP requests to HTTPS when a non-expired IP cert is active).
//   - TLS connections (first byte 0x16) are served when an active, non-expired Let's Encrypt public-IP
//     certificate is loaded, delivering full CA-trusted HTTPS for /s/* subscriptions as well as
//     Admin/User/Probe access on the exact same port.
//
// Because it reuses Master's existing panel port, operators do not need to open an additional firewall or
// cloud security-group port for encrypted IP-based HTTPS delivery.
type SubIPHTTPSDemux struct {
	rawLn      net.Listener
	httpLn     *ChanListener
	tlsLn      *ChanListener
	tlsSrv     *http.Server
	tlsHandler http.Handler
	peekSem    chan struct{}

	activeCert atomic.Pointer[IPCertificate]

	startOnce sync.Once
	closeOnce sync.Once
}

// NewSubIPHTTPSDemux wraps rawLn and exposes HTTPListener() for Master's primary HTTP server while
// hosting a Let's Encrypt IP-certificate TLS server on the same socket.
func NewSubIPHTTPSDemux(rawLn net.Listener, tlsHandler http.Handler) *SubIPHTTPSDemux {
	d := &SubIPHTTPSDemux{
		rawLn:      rawLn,
		httpLn:     NewChanListener(rawLn.Addr()),
		tlsLn:      NewChanListener(rawLn.Addr()),
		tlsHandler: tlsHandler,
		peekSem:    make(chan struct{}, maxConcurrentPeeks),
	}
	d.tlsSrv = &http.Server{
		Handler:           d.buildTLSHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return d
}

// HTTPListener returns the virtual net.Listener that receives all non-TLS (HTTP/WebSocket) connections.
func (d *SubIPHTTPSDemux) HTTPListener() net.Listener {
	return d.httpLn
}

// ListenPort returns the bound TCP port of the underlying listener.
func (d *SubIPHTTPSDemux) ListenPort() int {
	if d == nil || d.rawLn == nil {
		return 0
	}
	if ta, ok := d.rawLn.Addr().(*net.TCPAddr); ok {
		return ta.Port
	}
	return 0
}

// IsLoopbackOnly reports whether Master's primary listener is bound strictly to localhost/loopback.
func (d *SubIPHTTPSDemux) IsLoopbackOnly() bool {
	if d == nil || d.rawLn == nil {
		return false
	}
	if ta, ok := d.rawLn.Addr().(*net.TCPAddr); ok && ta.IP != nil {
		return ta.IP.IsLoopback()
	}
	return false
}

// IPCertificate 把密钥、IP 列表和有效期放在同一份只读证书中，避免热切换时读到不同版本。
type IPCertificate struct {
	pair tls.Certificate
}

// ParseIPCertificate 校验证书与私钥，指定目标地址时还要求证书覆盖该 IP。
func ParseIPCertificate(certPEM, keyPEM string, expectedIP net.IP) (*IPCertificate, error) {
	pair, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		return nil, fmt.Errorf("加载 IP 证书失败: %w", err)
	}
	// --- 兼容运行时关闭 X509KeyPair 自动填充 Leaf 的情况 ---
	if pair.Leaf == nil {
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return nil, fmt.Errorf("解析 IP 证书失败: %w", err)
		}
	}
	cert := &IPCertificate{pair: pair}
	if !cert.validAt(time.Now()) {
		return nil, errors.New("IP 证书尚未生效或已过期")
	}
	if len(pair.Leaf.IPAddresses) == 0 || (expectedIP != nil && pair.Leaf.VerifyHostname(expectedIP.String()) != nil) {
		return nil, errors.New("证书缺少匹配的 IP 地址")
	}
	return cert, nil
}

// NotAfter 返回证书实际到期时间。
func (c *IPCertificate) NotAfter() time.Time { return c.pair.Leaf.NotAfter }

func (c *IPCertificate) validAt(now time.Time) bool {
	return c != nil && c.pair.Leaf != nil && !now.Before(c.pair.Leaf.NotBefore) && now.Before(c.NotAfter())
}

// SetCertificate 仅在新证书校验成功后替换当前证书。
func (d *SubIPHTTPSDemux) SetCertificate(certPEM, keyPEM string) error {
	cert, err := ParseIPCertificate(certPEM, keyPEM, nil)
	if err != nil {
		return err
	}
	d.ActivateCertificate(cert)
	return nil
}

// ActivateCertificate 一次性发布已校验的 IP 证书。
func (d *SubIPHTTPSDemux) ActivateCertificate(cert *IPCertificate) {
	d.activeCert.Store(cert)
}

// ClearCertificate 停止 IP 证书服务，保留明文 HTTP 入口。
func (d *SubIPHTTPSDemux) ClearCertificate() { d.activeCert.Store(nil) }

func (d *SubIPHTTPSDemux) currentCertificate() *tls.Certificate {
	if d != nil {
		if cert := d.activeCert.Load(); cert.validAt(time.Now()) {
			return &cert.pair
		}
	}
	return nil
}

// IsActive 检查当前证书是否在有效期内。
func (d *SubIPHTTPSDemux) IsActive() bool { return d.currentCertificate() != nil }

// matchTrustedRedirectIP strictly validates r.Host (blocking Host-header injection such as
// "1.2.3.4:39889@evil.com") and returns the matched canonical cert IP when an HTTP -> HTTPS
// 307 upgrade is safe and appropriate.
func (d *SubIPHTTPSDemux) matchTrustedRedirectIP(r *http.Request) (net.IP, int, bool) {
	cert := d.currentCertificate()
	if cert == nil || r == nil {
		return nil, 0, false
	}
	if RequestIsHTTPS(r) {
		return nil, 0, false
	}
	p := r.URL.Path
	if p == "/ws/agent" || p == "/ws/agent/register" || p == "/ws/agent/update-bin" || p == "/scripts/install-agent.sh" {
		return nil, 0, false
	}

	rawHost := strings.TrimSpace(r.Host)
	if rawHost == "" || strings.ContainsAny(rawHost, "@/\\ \t\r\n") {
		return nil, 0, false
	}

	hostPart := rawHost
	portNum := d.ListenPort()
	if h, portStr, err := net.SplitHostPort(rawHost); err == nil {
		parsedPort, perr := strconv.Atoi(portStr)
		if perr != nil || parsedPort < 1 || parsedPort > 65535 {
			return nil, 0, false
		}
		hostPart = h
		portNum = parsedPort
	} else if strings.Contains(rawHost, ":") {
		// Could be bare IPv6 literal (with or without brackets) without port; reject malformed host:badport.
		trimmed := strings.Trim(rawHost, "[]")
		if net.ParseIP(trimmed) == nil {
			return nil, 0, false
		}
		hostPart = trimmed
	}

	reqIP := net.ParseIP(strings.Trim(hostPart, "[]"))
	if reqIP == nil || reqIP.IsLoopback() {
		return nil, 0, false
	}
	for _, certIP := range cert.Leaf.IPAddresses {
		if certIP != nil && certIP.Equal(reqIP) {
			return certIP, portNum, true
		}
	}
	return nil, 0, false
}

// ShouldRedirectHTTPToHTTPS reports whether an incoming plaintext HTTP request on Master's listen port
// should be upgraded via 307 Temporary Redirect to the active Let's Encrypt IP-HTTPS listener.
func (d *SubIPHTTPSDemux) ShouldRedirectHTTPToHTTPS(r *http.Request) bool {
	_, _, ok := d.matchTrustedRedirectIP(r)
	return ok
}

// WrapHTTPWithRedirect wraps Master's plaintext HTTP handler so browser requests matching the active
// public-IP certificate are automatically upgraded to HTTPS via 307 Temporary Redirect using a
// server-constructed authority (never reflecting untrusted r.Host bytes) and avoiding permanent 301 caching.
func (d *SubIPHTTPSDemux) WrapHTTPWithRedirect(next http.Handler, skipRedirect func(*http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if certIP, portNum, ok := d.matchTrustedRedirectIP(r); ok && (skipRedirect == nil || !skipRedirect(r)) {
			reqURI := r.URL.RequestURI()
			if !strings.HasPrefix(reqURI, "/") || strings.HasPrefix(reqURI, "//") {
				reqURI = "/"
			}
			targetHost := certIP.String()
			if strings.Contains(targetHost, ":") {
				targetHost = "[" + targetHost + "]"
			}
			var targetURL string
			if portNum > 0 && portNum != 443 {
				targetURL = fmt.Sprintf("https://%s:%d%s", targetHost, portNum, reqURI)
			} else {
				targetURL = fmt.Sprintf("https://%s%s", targetHost, reqURI)
			}
			http.Redirect(w, r, targetURL, http.StatusTemporaryRedirect)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Start launches the accept/peek demux loop and the IP-HTTPS TLS server in background goroutines.
func (d *SubIPHTTPSDemux) Start() {
	d.startOnce.Do(func() {
		go func() {
			tlsListener := tls.NewListener(d.tlsLn, d.tlsConfig())
			if err := d.tlsSrv.Serve(tlsListener); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				log.Printf("[sub-ip-https] IP TLS server stopped: %v", err)
			}
		}()
		go d.serveRaw()
	})
}

// Shutdown gracefully drains the IP-HTTPS TLS server and closes listeners.
func (d *SubIPHTTPSDemux) Shutdown(ctx context.Context) {
	d.closeOnce.Do(func() {
		if d.tlsSrv != nil {
			_ = d.tlsSrv.Shutdown(ctx)
		}
		_ = d.tlsLn.Close()
		_ = d.httpLn.Close()
		if d.rawLn != nil {
			_ = d.rawLn.Close()
		}
	})
}

func (d *SubIPHTTPSDemux) tlsConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		CipherSuites: []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		},
		NextProtos: []string{"h2", "http/1.1"},
		// RFC 6066 prohibits literal IP addresses in TLS SNI, so clients send empty ServerName.
		// Always return the active non-expired IP certificate regardless of SNI.
		GetCertificate: func(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
			cert := d.currentCertificate()
			if cert == nil {
				return nil, errors.New("IP TLS certificate not active")
			}
			return cert, nil
		},
	}
}

func (d *SubIPHTTPSDemux) buildTLSHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.tlsHandler == nil {
			Silent404(w)
			return
		}
		d.tlsHandler.ServeHTTP(w, r)
	})
}

func (d *SubIPHTTPSDemux) serveRaw() {
	defer func() {
		_ = d.httpLn.Close()
		_ = d.tlsLn.Close()
	}()
	for {
		conn, err := d.rawLn.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if ne, ok := err.(net.Error); ok && ne.Temporary() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return
		}
		select {
		case d.peekSem <- struct{}{}:
			go func(c net.Conn) {
				defer func() { <-d.peekSem }()
				d.dispatchConn(c)
			}(conn)
		default:
			// Protect low-RAM VPSes against idle TCP connection floods during peek phase.
			_ = conn.Close()
		}
	}
}

func (d *SubIPHTTPSDemux) dispatchConn(raw net.Conn) {
	_ = raw.SetReadDeadline(time.Now().Add(subIPPeekTimeout))
	var first [1]byte
	n, err := io.ReadFull(raw, first[:])
	_ = raw.SetReadDeadline(time.Time{})
	if err != nil || n != 1 {
		_ = raw.Close()
		return
	}

	replayed := &PrefixConn{
		Conn:   raw,
		prefix: first[:],
	}

	if first[0] == tlsHandshakeRecordByte {
		if !d.IsActive() {
			// No active/valid IP cert (disabled, failed, expired, or superseded): drop silently.
			_ = raw.Close()
			return
		}
		d.tlsLn.Enqueue(replayed)
		return
	}

	d.httpLn.Enqueue(replayed)
}
