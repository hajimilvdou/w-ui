package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"
)

// HTTPSRuntimeStatus reports live runtime state of W-UI's built-in HTTPS / Mode C listener.
type HTTPSRuntimeStatus struct {
	Active         bool     `json:"active"`
	Mode           string   `json:"mode"`
	HTTPSAddr      string   `json:"https_addr"`
	HTTPAddr       string   `json:"http_addr"`
	ListenAddr     string   `json:"listen_addr"`
	Port443Busy    bool     `json:"port_443_busy"`
	BoundDomains   []string `json:"bound_domains"`
	CertReady      bool     `json:"cert_ready"`
	MatchedCertDom string   `json:"matched_cert_domain,omitempty"`
	LastError      string   `json:"last_error,omitempty"`
}

// HTTPSRuntime dynamically manages W-UI's built-in Mode A (Auto-HTTPS) and Mode C (443 SNI Demuxer)
// listeners at runtime so operators can switch from IP:port HTTP to Domain HTTPS with 1 click
// directly from the Web UI without restarting or rewriting systemd flags.
type HTTPSRuntime struct {
	mu               sync.Mutex
	gw               *Gateway
	tlsMgr           *TLSManager
	realityLookup    func(sni string) string
	defaultHTTPSAddr string
	defaultHTTPAddr  string
	listenAddr       string
	listen           func(network, address string) (net.Listener, error)

	active       bool
	activeMode   string
	httpsAddr    string
	httpAddr     string
	lastErr      string
	tlsSrv       *http.Server
	challengeSrv *http.Server
	rawLn        net.Listener
	challengeLn  net.Listener
	demuxDone    <-chan struct{}
	tlsDone      <-chan struct{}
}

// NewHTTPSRuntime constructs a dynamic runtime controller for panel HTTPS listeners.
func NewHTTPSRuntime(
	gw *Gateway,
	tlsMgr *TLSManager,
	realityLookup func(sni string) string,
	defaultHTTPSAddr, defaultHTTPAddr, listenAddr string,
) *HTTPSRuntime {
	if strings.TrimSpace(defaultHTTPSAddr) == "" {
		defaultHTTPSAddr = ":443"
	}
	if strings.TrimSpace(defaultHTTPAddr) == "" {
		defaultHTTPAddr = ":80"
	}
	return &HTTPSRuntime{
		gw:               gw,
		tlsMgr:           tlsMgr,
		realityLookup:    realityLookup,
		defaultHTTPSAddr: defaultHTTPSAddr,
		defaultHTTPAddr:  defaultHTTPAddr,
		listenAddr:       listenAddr,
		listen:           net.Listen,
		httpsAddr:        defaultHTTPSAddr,
		httpAddr:         defaultHTTPAddr,
	}
}

// Start binds and serves the built-in HTTPS listener in Mode A or Mode C.
// In Mode B (external Nginx/Caddy reverse proxy), it safely stops the internal HTTPS listener.
func (r *HTTPSRuntime) Start(mode, httpsAddr, httpAddr string) error {
	return r.StartAndPersist(mode, httpsAddr, httpAddr, nil)
}

// StartAndPersist 优先保留旧监听，候选端口和配置保存均成功后才切换。
func (r *HTTPSRuntime) StartAndPersist(mode, httpsAddr, httpAddr string, persist func() error) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	wasActive := r.servingLocked()
	oldMode, oldAddr, oldHTTP := r.activeMode, r.httpsAddr, r.httpAddr
	reopenAddr := oldAddr
	if r.rawLn != nil {
		reopenAddr = r.rawLn.Addr().String()
	}
	err := r.startLocked(mode, httpsAddr, httpAddr, persist)
	if err == nil {
		r.lastErr = ""
		return nil
	}
	if wasActive && !r.active {
		if restoreErr := r.startLocked(oldMode, reopenAddr, oldHTTP, nil); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("恢复旧 HTTPS 监听失败: %w", restoreErr))
		} else if oldAddr != "" && !strings.HasSuffix(oldAddr, ":0") {
			r.httpsAddr = oldAddr
		}
	}
	r.lastErr = err.Error()
	return err
}

func (r *HTTPSRuntime) startLocked(mode, httpsAddr, httpAddr string, persist func() error) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "mode_a"
	}
	if mode == "mode_c_sni_mux" {
		mode = "mode_c"
	}

	if strings.TrimSpace(httpsAddr) == "" {
		httpsAddr = r.defaultHTTPSAddr
	}
	if !strings.Contains(httpsAddr, ":") {
		httpsAddr = ":" + httpsAddr
	}
	if strings.TrimSpace(httpAddr) == "" {
		httpAddr = r.defaultHTTPAddr
	}

	// --- 证书和域名已有热更新机制，相同配置只需保存，无需断开会话 ---
	external := mode == "mode_b_external_nginx"
	unchanged := r.servingLocked() && mode == r.activeMode && httpsAddr == r.httpsAddr && httpAddr == r.httpAddr
	if external || unchanged {
		if persist != nil {
			if err := persist(); err != nil {
				return err
			}
		}
		if external {
			r.stopLocked()
			r.activeMode = mode
		} else {
			r.ensureChallengeLocked(httpsAddr, httpAddr)
		}
		return nil
	}

	rawLn, err := r.listen("tcp", httpsAddr)
	// --- 只有本服务占用同一端口时才需要先释放旧监听再重试 ---
	if addressInUse(err) && (listenerUsesPort(r.rawLn, httpsAddr) || listenerUsesPort(r.challengeLn, httpsAddr)) {
		r.stopLocked()
		rawLn, err = r.listen("tcp", httpsAddr)
	}
	if err != nil {
		msg := fmt.Sprintf("无法监听 HTTPS 端口 %s：%v", httpsAddr, err)
		if addressInUse(err) {
			msg = fmt.Sprintf(
				"端口 %s 已被本机其他服务（如 Nginx / 宝塔 / Caddy）占用！推荐切换为「模式 B · 外部反代」，或改用其他空闲 HTTPS 端口（如 :8443）",
				httpsAddr,
			)
		} else if strings.Contains(strings.ToLower(err.Error()), "permission denied") {
			msg = fmt.Sprintf("无权限监听特权端口 %s（需 root 或 CAP_NET_BIND_SERVICE），可改用高端口如 :8443", httpsAddr)
		}
		return errors.New(msg)
	}
	if persist != nil {
		if err := persist(); err != nil {
			_ = rawLn.Close()
			return err
		}
	}
	r.stopLocked()

	actualHTTPSAddr := rawLn.Addr().String()
	// Keep user-friendly ":443" display if listening on wildcard address
	if strings.HasPrefix(httpsAddr, ":") {
		actualHTTPSAddr = httpsAddr
	}

	tlsSrv := &http.Server{
		Handler:           r.gw,
		ReadHeaderTimeout: 10 * time.Second,
	}

	source := rawLn
	if mode == "mode_c" {
		demux := NewSNIDemuxer(rawLn.Addr(), r.gw.IsPanelOrProbeSNI, r.realityLookup)
		r.demuxDone = startSNIDemux(demux, rawLn)
		source = demux.PanelListener()
	}
	done := make(chan struct{})
	r.tlsDone = done
	tlsLn := tls.NewListener(source, r.tlsMgr.TLSConfig())
	go func() {
		defer close(done)
		if err := tlsSrv.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			log.Printf("[https-runtime] %s HTTPS server stopped: %v", mode, err)
		}
		if mode == "mode_c" {
			_ = rawLn.Close()
		}
	}()
	log.Printf("[https-runtime] %s HTTPS active on %s", mode, actualHTTPSAddr)

	r.ensureChallengeLocked(httpsAddr, httpAddr)
	r.active = true
	r.activeMode = mode
	r.httpsAddr = actualHTTPSAddr
	r.httpAddr = httpAddr
	r.rawLn = rawLn
	r.tlsSrv = tlsSrv
	return nil
}

// --- 意外退出后不能复用失效的监听，同配置重试也要重新绑定 ---
func (r *HTTPSRuntime) servingLocked() bool {
	select {
	case <-r.tlsDone:
		return false
	case <-r.demuxDone:
		return false
	default:
		return r.active
	}
}

func addressInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || (err != nil && strings.Contains(strings.ToLower(err.Error()), "address already in use"))
}

func listenerUsesPort(ln net.Listener, addr string) bool {
	if ln == nil {
		return false
	}
	host, requested, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	current, bound, err := net.SplitHostPort(ln.Addr().String())
	if err != nil || bound != requested {
		return false
	}
	a, b := net.ParseIP(current), net.ParseIP(host)
	return a == nil || b == nil || a.IsUnspecified() || b.IsUnspecified() || a.Equal(b)
}

// --- 验证端口可选，重复启用时允许补开上次被占用的端口 ---
func (r *HTTPSRuntime) ensureChallengeLocked(httpsAddr, httpAddr string) {
	if r.challengeLn != nil || httpAddr == "" || !strings.HasSuffix(httpsAddr, ":443") {
		return
	}
	ln, err := r.listen("tcp", httpAddr)
	if err != nil {
		log.Printf("[https-runtime] optional HTTP-01 listener (%s) skipped: %v", httpAddr, err)
		return
	}
	srv := &http.Server{
		Handler:           r.tlsMgr.HTTPChallengeHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	r.challengeLn, r.challengeSrv = ln, srv
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[https-runtime] HTTP-01 redirect server stopped: %v", err)
		}
	}()
}

func startSNIDemux(demux *SNIDemuxer, raw net.Listener) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := demux.Serve(raw); err != nil {
			log.Printf("[https-runtime] Mode C SNI Demuxer stopped: %v", err)
		}
	}()
	return done
}

// Stop gracefully closes any active built-in HTTPS and HTTP-01 listeners.
func (r *HTTPSRuntime) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopLocked()
	r.lastErr = ""
}

func (r *HTTPSRuntime) stopLocked() {
	shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// --- 模式 C 的原始监听由分流器独占，先停止接入，再等待 HTTP 请求收尾 ---
	if r.demuxDone != nil {
		_ = r.rawLn.Close()
		r.rawLn = nil
		select {
		case <-r.demuxDone:
		case <-shCtx.Done():
			log.Print("[https-runtime] 等待旧分流任务退出超时")
		}
		r.demuxDone = nil
	}
	if r.tlsSrv != nil {
		_ = r.tlsSrv.Shutdown(shCtx)
		r.tlsSrv = nil
		r.tlsDone = nil
	}
	if r.challengeSrv != nil {
		_ = r.challengeSrv.Shutdown(shCtx)
		r.challengeSrv = nil
	}
	// --- Serve 尚未登记监听就发生回滚时，Shutdown 无法代为释放端口 ---
	if r.challengeLn != nil {
		_ = r.challengeLn.Close()
		r.challengeLn = nil
	}
	if r.rawLn != nil {
		_ = r.rawLn.Close()
		r.rawLn = nil
	}
	r.active = false
}

// Status returns a point-in-time snapshot of built-in HTTPS availability and port 443 occupancy.
func (r *HTTPSRuntime) Status(configuredMode, configuredHTTPSAddr string, boundDomains []string, certReady bool, matchedCertDom string) HTTPSRuntimeStatus {
	r.mu.Lock()
	active := r.servingLocked()
	activeMode := r.activeMode
	activeAddr := r.httpsAddr
	httpAddr := r.httpAddr
	listenAddr := r.listenAddr
	lastErr := r.lastErr
	defaultAddr := r.defaultHTTPSAddr
	r.mu.Unlock()

	if configuredHTTPSAddr == "" {
		configuredHTTPSAddr = defaultAddr
	}
	addr := configuredHTTPSAddr
	if active && activeAddr != "" {
		addr = activeAddr
	}
	mode := configuredMode
	if active && activeMode != "" {
		mode = activeMode
	}

	port443Busy := false
	if !active {
		if c, err := net.DialTimeout("tcp", "127.0.0.1:443", 150*time.Millisecond); err == nil {
			_ = c.Close()
			port443Busy = true
		}
	}

	return HTTPSRuntimeStatus{
		Active:         active,
		Mode:           mode,
		HTTPSAddr:      addr,
		HTTPAddr:       httpAddr,
		ListenAddr:     listenAddr,
		Port443Busy:    port443Busy,
		BoundDomains:   boundDomains,
		CertReady:      certReady,
		MatchedCertDom: matchedCertDom,
		LastError:      lastErr,
	}
}
