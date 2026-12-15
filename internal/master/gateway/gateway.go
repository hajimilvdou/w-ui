package gateway

import (
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
)

// DomainConfig holds hot-reloadable routing rules for single-domain camouflage or dual-domain isolation.
type DomainConfig struct {
	ProbeDomain   string // e.g. "status.example.com" (empty during initial bootstrap permits local Host)
	PanelDomain   string // Empty => single-domain camouflage mode; non-empty => strict dual-domain isolation
	AdminPath     string // Random secret admin prefix, e.g. "/w-9x2k4a"
	UserPath      string // Random friend self-service prefix, e.g. "/u-7p3m1c" (separate from AdminPath!)
	ProbeDisabled bool   // When true, all public probe static/API/WS routes return zero-fingerprint Silent404
}

// Handlers groups the decoupled backend and embedded static handlers for the three zones.
type Handlers struct {
	ProbeStatic     http.Handler // Wrapped by skin.Manager for custom probe skin support
	ProbeSnapshot   http.Handler // GET /api/probe/snapshot (strictly sanitized public JSON)
	ProbeHistory    http.Handler // GET /api/probe/history?node_id=...&range=...
	ProbeBadge      http.Handler // GET /api/probe/badge/{id}.svg (sanitized SVG status badge)
	ProbeSummary    http.Handler // GET /api/probe/summary (compact sanitized summary JSON)
	ProbeManifest   http.Handler // GET /manifest.webmanifest (PWA mobile manifest)
	ProbeAuthStatus http.Handler // GET /api/probe/auth-status
	ProbeAuth       http.Handler // POST /api/probe/auth
	ProbeWS         http.Handler // WS  /ws/probe
	UserStatic      http.Handler // Friend self-service SPA
	UserAPI         http.Handler // Friend self-service API
	AdminStatic     http.Handler // W-UI Meow Admin SPA
	AdminAPI        http.Handler // W-UI Admin REST API
	SubHandler      http.Handler // GET /s/<32-char-token>
	AgentWS         http.Handler // WS  /ws/agent & POST /ws/agent/register
	ScriptsHandler  http.Handler // GET /scripts/install-agent.sh (served only on PanelHost)
}

// Gateway performs lock-free multi-host + 3-zone path dispatch with default silent 404 camouflage.
type Gateway struct {
	updateMu sync.Mutex
	cfg      atomic.Pointer[DomainConfig]
	handlers Handlers
}

// NewGateway creates a Gateway with initial DomainConfig and zone handlers.
func NewGateway(initial *DomainConfig, h Handlers) *Gateway {
	g := &Gateway{handlers: h}
	g.UpdateConfig(initial)
	return g
}

// SetHandlers attaches or updates the zone handlers before serving traffic.
func (g *Gateway) SetHandlers(h Handlers) {
	g.handlers = h
}

func (g *Gateway) storeConfigLocked(next *DomainConfig) *DomainConfig {
	if next == nil {
		next = &DomainConfig{}
	}
	norm := &DomainConfig{
		ProbeDomain:   strings.ToLower(strings.TrimSpace(next.ProbeDomain)),
		PanelDomain:   strings.ToLower(strings.TrimSpace(next.PanelDomain)),
		AdminPath:     normalizePrefix(next.AdminPath),
		UserPath:      normalizePrefix(next.UserPath),
		ProbeDisabled: next.ProbeDisabled,
	}
	g.cfg.Store(norm)
	return norm
}

// UpdateConfig atomically swaps routing domains and secret paths with zero downtime.
func (g *Gateway) UpdateConfig(next *DomainConfig) {
	g.updateMu.Lock()
	defer g.updateMu.Unlock()
	g.storeConfigLocked(next)
}

// RefreshConfig serializes reading authoritative settings and publishing the normalized
// DomainConfig so concurrent writers never overwrite newer gateway state with stale reads.
func (g *Gateway) RefreshConfig(build func() *DomainConfig) *DomainConfig {
	g.updateMu.Lock()
	defer g.updateMu.Unlock()
	return g.storeConfigLocked(build())
}

// Config returns the active immutable DomainConfig snapshot.
func (g *Gateway) Config() *DomainConfig {
	return g.cfg.Load()
}

// IsIsolatedProbeHost 判断当前探针请求是否落在独立域名。
func (g *Gateway) IsIsolatedProbeHost(r *http.Request) bool {
	cfg := g.Config()
	return cfg.ProbeDomain != "" && cfg.PanelDomain != "" &&
		cfg.ProbeDomain != cfg.PanelDomain &&
		strings.EqualFold(stripPort(r.Host), cfg.ProbeDomain)
}

// IsPanelOrProbeSNI reports whether a TLS ClientHello SNI belongs to Master (used by Mode C 443 SNI Demuxer).
func (g *Gateway) IsPanelOrProbeSNI(sni string) bool {
	cfg := g.cfg.Load()
	s := strings.ToLower(strings.TrimSpace(sni))
	if s == "" {
		return false
	}
	if cfg.PanelDomain != "" && s == cfg.PanelDomain {
		return true
	}
	if cfg.ProbeDomain != "" && s == cfg.ProbeDomain {
		// When probe is disabled in dual-domain mode, stop answering dedicated probe-only SNI.
		if !cfg.ProbeDisabled || cfg.PanelDomain == "" {
			return true
		}
	}
	return false
}

// ServeHTTP enforces strict host/path isolation across Probe, User, Admin, Subscription, and Agent zones.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cfg := g.cfg.Load()
	host := strings.ToLower(stripPort(r.Host))
	path := r.URL.Path
	if hasIllegalPathCharsOrDotDot(path) {
		Silent404(w)
		return
	}

	isSingleMode := cfg.PanelDomain == "" || cfg.PanelDomain == cfg.ProbeDomain
	bootstrapOpen := cfg.ProbeDomain == "" && cfg.PanelDomain == ""

	isProbeHost := bootstrapOpen || (cfg.ProbeDomain != "" && host == cfg.ProbeDomain)
	isPanelHost := bootstrapOpen || (!isSingleMode && cfg.PanelDomain != "" && host == cfg.PanelDomain) || (isSingleMode && isProbeHost)

	// Embedded standalone local agent connects directly over loopback even after PanelDomain is configured.
	if !isPanelHost && path == "/ws/agent" && isDirectLoopbackRequest(r, host) {
		setSecurityHeaders(w, r, host)
		serveOr404(g.handlers.AgentWS, w, r)
		return
	}

	// 1. Block direct IP access or unknown scanner domains immediately with empty 404.
	if !isProbeHost && !isPanelHost {
		Silent404(w)
		return
	}

	// 2. Panel Host sensitive routes: Agent WSS, Subscription delivery, Admin SPA/API, Friend User Portal.
	if isPanelHost {
		switch {
		case path == "/ws/agent" || path == "/ws/agent/register" || path == "/ws/agent/update-bin":
			setSecurityHeaders(w, r, host)
			serveOr404(g.handlers.AgentWS, w, r)
			return
		case path == "/scripts/install-agent.sh" || path == "/scripts/uninstall.sh":
			setSecurityHeaders(w, r, host)
			serveOr404(g.handlers.ScriptsHandler, w, r)
			return
		case strings.HasPrefix(path, "/s/"):
			setSecurityHeaders(w, r, host)
			serveOr404(g.handlers.SubHandler, w, r)
			return
		case cfg.AdminPath != "" && matchPrefix(path, cfg.AdminPath):
			setSecurityHeaders(w, r, host)
			g.dispatchZone(w, r, cfg.AdminPath, g.handlers.AdminAPI, g.handlers.AdminStatic)
			return
		case cfg.UserPath != "" && matchPrefix(path, cfg.UserPath):
			setSecurityHeaders(w, r, host)
			g.dispatchZone(w, r, cfg.UserPath, g.handlers.UserAPI, g.handlers.UserStatic)
			return
		}
	}

	// 3. Public Probe Host: strictly sanitized public snapshot, history, badge, summary, manifest, auth gate, WS push, and static/custom skin assets.
	// When ProbeDisabled is true (default pure-proxy mode), return featureless Silent404 for all public probe endpoints.
	if isProbeHost && !cfg.ProbeDisabled {
		setSecurityHeaders(w, r, host)
		switch {
		case path == "/api/probe/snapshot":
			serveOr404(g.handlers.ProbeSnapshot, w, r)
			return
		case path == "/api/probe/history":
			serveOr404(g.handlers.ProbeHistory, w, r)
			return
		case path == "/api/probe/summary":
			serveOr404(g.handlers.ProbeSummary, w, r)
			return
		case strings.HasPrefix(path, "/api/probe/badge/"):
			serveOr404(g.handlers.ProbeBadge, w, r)
			return
		case path == "/manifest.webmanifest":
			serveOr404(g.handlers.ProbeManifest, w, r)
			return
		case path == "/api/probe/auth-status":
			serveOr404(g.handlers.ProbeAuthStatus, w, r)
			return
		case path == "/api/probe/auth":
			serveOr404(g.handlers.ProbeAuth, w, r)
			return
		case path == "/ws/probe":
			serveOr404(g.handlers.ProbeWS, w, r)
			return
		default:
			serveOr404(g.handlers.ProbeStatic, w, r)
			return
		}
	}

	Silent404(w)
}

func setSecurityHeaders(w http.ResponseWriter, r *http.Request, host string) {
	hdr := w.Header()
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("X-Frame-Options", "SAMEORIGIN")
	if RequestIsHTTPS(r) && !isIPLiteralHost(host) {
		hdr.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	}
}

func isIPLiteralHost(host string) bool {
	if host == "" {
		return false
	}
	if host[0] == '[' {
		if end := strings.IndexByte(host, ']'); end > 1 {
			host = host[1:end]
		}
	} else if idx := strings.LastIndexByte(host, ':'); idx > 0 && strings.IndexByte(host, ':') == idx {
		host = host[:idx]
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	_, err := netip.ParseAddr(host)
	return err == nil
}

func hasIllegalPathCharsOrDotDot(path string) bool {
	segStart := 0
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c == '\\' || c == 0 {
			return true
		}
		if c == '/' {
			if i-segStart == 2 && path[segStart] == '.' && path[segStart+1] == '.' {
				return true
			}
			segStart = i + 1
		}
	}
	return len(path)-segStart == 2 && path[segStart] == '.' && path[segStart+1] == '.'
}

func (g *Gateway) dispatchZone(w http.ResponseWriter, r *http.Request, prefix string, apiHandler, staticHandler http.Handler) {
	// Ensure trailing slash on bare zone root so Vite's relative './assets' and './api' URLs always stay inside the zone!
	if r.URL.Path == prefix && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		target := prefix + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, prefix)
	if trimmed == "" {
		trimmed = "/"
	}
	// Shallow-copy Request and URL (matching stdlib http.StripPrefix) instead of r.Clone()
	// to avoid deep-cloning r.Header on every Admin/User API and static request.
	r2 := new(http.Request)
	*r2 = *r
	u2 := new(url.URL)
	*u2 = *r.URL
	u2.Path = trimmed
	if r.URL.RawPath != "" {
		rp := strings.TrimPrefix(r.URL.RawPath, prefix)
		if rp == "" {
			rp = "/"
		}
		u2.RawPath = rp
	}
	r2.URL = u2
	if strings.HasPrefix(trimmed, "/api/") {
		if !allowBrowserAPI(r) {
			Silent404(w)
			return
		}
		serveOr404(apiHandler, w, r2)
		return
	}
	serveOr404(staticHandler, w, r2)
}

func allowBrowserAPI(r *http.Request) bool {
	upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		if !upgrade {
			return true
		}
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		site := r.Header.Get("Sec-Fetch-Site")
		return site == "" || site == "same-origin" || site == "none"
	}
	if len(origins) != 1 {
		return false
	}
	origin, err := url.Parse(origins[0])
	if err != nil || origin.User != nil || origin.Hostname() == "" ||
		origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return false
	}
	scheme := "http"
	defaultPort := "80"
	if RequestIsHTTPS(r) {
		scheme, defaultPort = "https", "443"
	}
	host := &url.URL{Host: r.Host}
	port := func(u *url.URL) string {
		if value := u.Port(); value != "" {
			return value
		}
		return defaultPort
	}
	return origin.Scheme == scheme && strings.EqualFold(origin.Hostname(), host.Hostname()) &&
		port(origin) == port(host)
}

func serveOr404(h http.Handler, w http.ResponseWriter, r *http.Request) {
	if h == nil {
		Silent404(w)
		return
	}
	h.ServeHTTP(w, r)
}

// Silent404 returns a featureless empty HTTP 404 response leaving zero framework or proxy fingerprint.
func Silent404(w http.ResponseWriter) {
	hdr := w.Header()
	hdr.Del("Server")
	hdr.Del("X-Powered-By")
	hdr.Del("X-Content-Type-Options")
	hdr.Del("Referrer-Policy")
	hdr.Del("X-Frame-Options")
	hdr.Del("Strict-Transport-Security")
	w.WriteHeader(http.StatusNotFound)
}

func normalizePrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}

func matchPrefix(path, prefix string) bool {
	return strings.HasPrefix(path, prefix) && (len(path) == len(prefix) || path[len(prefix)] == '/')
}

func stripPort(host string) string {
	if i := strings.LastIndex(host, ":"); i != -1 && !strings.Contains(host[i:], "]") {
		return host[:i]
	}
	return host
}

func isDirectLoopbackRequest(r *http.Request, host string) bool {
	if !isLoopbackRemote(r.RemoteAddr) {
		return false
	}
	cleanHost := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if cleanHost != "localhost" {
		addr, err := netip.ParseAddr(cleanHost)
		if err != nil || !addr.Unmap().IsLoopback() {
			return false
		}
	}
	return r.Header.Get("X-Forwarded-For") == "" &&
		r.Header.Get("Forwarded") == "" &&
		r.Header.Get("X-Real-IP") == ""
}

func isLoopbackRemote(remoteAddr string) bool {
	h := stripPort(strings.TrimSpace(remoteAddr))
	h = strings.Trim(h, "[]")
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.Unmap().IsLoopback()
}
