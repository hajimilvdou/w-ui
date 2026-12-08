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

	active       bool
	activeMode   string
	httpsAddr    string
	httpAddr     string
	lastErr      string
	tlsSrv       *http.Server
	challengeSrv *http.Server
	rawLn        net.Listener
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
		httpsAddr:        defaultHTTPSAddr,
		httpAddr:         defaultHTTPAddr,
	}
}

// Start binds and serves the built-in HTTPS listener in Mode A or Mode C.
// In Mode B (external Nginx/Caddy reverse proxy), it safely stops the internal HTTPS listener.
func (r *HTTPSRuntime) Start(mode, httpsAddr, httpAddr string) error {
	return r.StartAndPersist(mode, httpsAddr, httpAddr, nil)
}

// StartAndPersist 启用候选监听，保存失败时恢复旧监听。
func (r *HTTPSRuntime) StartAndPersist(mode, httpsAddr, httpAddr string, persist func() error) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	wasActive := r.active
	oldMode, oldAddr, oldHTTP := r.activeMode, r.httpsAddr, r.httpAddr
	reopenAddr := oldAddr
	if r.rawLn != nil {
		reopenAddr = r.rawLn.Addr().String()
	}
	err := r.startLocked(mode, httpsAddr, httpAddr)
	if err == nil && persist != nil {
		err = persist()
	}
	if err == nil {
		return nil
	}
	if wasActive {
		if restoreErr := r.startLocked(oldMode, reopenAddr, oldHTTP); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("恢复旧 HTTPS 监听失败: %w", restoreErr))
		} else if oldAddr != "" && !strings.HasSuffix(oldAddr, ":0") {
			r.httpsAddr = oldAddr
		}
	} else {
		r.stopLocked()
		r.activeMode, r.httpsAddr, r.httpAddr = oldMode, oldAddr, oldHTTP
	}
	r.lastErr = err.Error()
	return err
}

func (r *HTTPSRuntime) startLocked(mode, httpsAddr, httpAddr string) error {
	r.stopLocked()

	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "mode_a"
	}
	if mode == "mode_c_sni_mux" {
		mode = "mode_c"
	}
	if mode == "mode_b_external_nginx" {
		r.activeMode = mode
		r.lastErr = ""
		return nil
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

	rawLn, err := net.Listen("tcp", httpsAddr)
	if err != nil {
		msg := fmt.Sprintf("无法监听 HTTPS 端口 %s：%v", httpsAddr, err)
		if strings.Contains(strings.ToLower(err.Error()), "address already in use") {
			msg = fmt.Sprintf(
				"端口 %s 已被本机其他服务（如 Nginx / 宝塔 / Caddy）占用！推荐切换为「模式 B · 外部反代」，或改用其他空闲 HTTPS 端口（如 :8443）",
				httpsAddr,
			)
		} else if strings.Contains(strings.ToLower(err.Error()), "permission denied") {
			msg = fmt.Sprintf("无权限监听特权端口 %s（需 root 或 CAP_NET_BIND_SERVICE），可改用高端口如 :8443", httpsAddr)
		}
		r.lastErr = msg
		return errors.New(msg)
	}

	actualHTTPSAddr := rawLn.Addr().String()
	// Keep user-friendly ":443" display if listening on wildcard address
	if strings.HasPrefix(httpsAddr, ":") {
		actualHTTPSAddr = httpsAddr
	}

	tlsSrv := &http.Server{
		Handler:           r.gw,
		ReadHeaderTimeout: 10 * time.Second,
	}

	if mode == "mode_c" {
		lookup := r.realityLookup
		if lookup == nil {
			lookup = func(string) string { return "" }
		}
		demux := NewSNIDemuxer(rawLn.Addr(), r.gw.IsPanelOrProbeSNI, lookup)
		go func() {
			if serr := demux.Serve(rawLn); serr != nil && !errors.Is(serr, net.ErrClosed) {
				log.Printf("[https-runtime] Mode C SNI Demuxer stopped: %v", serr)
			}
		}()
		go func() {
			tlsLn := tls.NewListener(demux.PanelListener(), r.tlsMgr.TLSConfig())
			if serr := tlsSrv.Serve(tlsLn); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
				log.Printf("[https-runtime] Mode C HTTPS server stopped: %v", serr)
			}
		}()
		log.Printf("[https-runtime] Mode C 443 TLS SNI Demuxer active on %s", actualHTTPSAddr)
	} else {
		go func() {
			tlsLn := tls.NewListener(rawLn, r.tlsMgr.TLSConfig())
			if serr := tlsSrv.Serve(tlsLn); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
				log.Printf("[https-runtime] Mode A HTTPS server stopped: %v", serr)
			}
		}()
		log.Printf("[https-runtime] Mode A Auto-HTTPS active on %s", actualHTTPSAddr)
	}

	// Opportunistically bind :80 for HTTP-01 challenge + HTTPS redirect when listening on :443.
	// Never fail HTTPS startup if :80 is busy (DNS-01 & uploaded certs do not need :80).
	var chSrv *http.Server
	if httpAddr != "" && (httpsAddr == ":443" || strings.HasSuffix(httpsAddr, ":443")) {
		if chLn, chErr := net.Listen("tcp", httpAddr); chErr == nil {
			chSrv = &http.Server{
				Handler:           r.tlsMgr.HTTPChallengeHandler(),
				ReadHeaderTimeout: 10 * time.Second,
			}
			go func() {
				if serr := chSrv.Serve(chLn); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
					log.Printf("[https-runtime] HTTP-01 redirect server stopped: %v", serr)
				}
			}()
		} else {
			log.Printf("[https-runtime] optional HTTP-01 listener (%s) skipped: %v", httpAddr, chErr)
		}
	}

	r.active = true
	r.activeMode = mode
	r.httpsAddr = actualHTTPSAddr
	r.httpAddr = httpAddr
	r.lastErr = ""
	r.rawLn = rawLn
	r.tlsSrv = tlsSrv
	r.challengeSrv = chSrv
	return nil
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
	if r.tlsSrv != nil {
		_ = r.tlsSrv.Shutdown(shCtx)
		r.tlsSrv = nil
	}
	if r.challengeSrv != nil {
		_ = r.challengeSrv.Shutdown(shCtx)
		r.challengeSrv = nil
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
	active := r.active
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
