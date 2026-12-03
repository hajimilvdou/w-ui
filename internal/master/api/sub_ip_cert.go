package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/agent/checker"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/store"
)

const (
	subIPCertRenewBefore  = 72 * time.Hour // Renew ~160h Let's Encrypt shortlived IP certs when <= 72h remain
	subIPCertFailBackoff  = 6 * time.Hour  // Cooldown for automatic background retries after failure
	subIPCertIssueTimeout = 90 * time.Second
	defaultACMEHTTP01Port = 80
)

// SubIPCertStatus describes the live state and diagnostic metadata of W-UI's automatic
// Let's Encrypt public-IP HTTPS certificate subsystem.
type SubIPCertStatus struct {
	Status           string `json:"status"` // "active" | "checking" | "failed" | "superseded" | "disabled"
	Enabled          bool   `json:"enabled"`
	CertValid        bool   `json:"cert_valid"` // true while a non-expired IP cert is actively serving TLS (even if upcoming renewal failed)
	PublicIP         string `json:"public_ip,omitempty"`
	HTTPSPort        int    `json:"https_port,omitempty"`
	SubBaseURL       string `json:"sub_base_url,omitempty"`
	Issuer           string `json:"issuer,omitempty"`
	NotAfter         string `json:"not_after,omitempty"`
	HoursLeft        int    `json:"hours_left,omitempty"`
	ErrorCode        string `json:"error_code,omitempty"`
	ErrorMessage     string `json:"error_message,omitempty"`
	ErrorDetail      string `json:"error_detail,omitempty"`
	Port80Owner      string `json:"port_80_owner,omitempty"`
	FirewallHint     string `json:"firewall_hint,omitempty"`
	SupersededReason string `json:"superseded_reason,omitempty"`
	LastCheckedAt    string `json:"last_checked_at,omitempty"`
	ShowWarning      bool   `json:"show_warning"`
}

// SubIPCertManager automates zero-domain Let's Encrypt "shortlived" public-IP certificate issuance,
// renewal, health diagnostics, dynamic IP drift detection, and automatic deactivation once a formal
// domain HTTPS certificate is active.
type SubIPCertManager struct {
	store         *store.Store
	tlsMgr        *gateway.TLSManager
	httpsRT       *gateway.HTTPSRuntime
	demux         *gateway.SubIPHTTPSDemux
	challengePort int

	// Injectable hooks for deterministic unit testing.
	detectPublicIP func(context.Context) string
	probePort80    func(port int) (owner string, permDenied bool, err error)
	issueIPCert    func(ctx context.Context, ip string, httpPort int) (certPEM, keyPEM, issuer string, notBefore, notAfter time.Time, err error)
	detectFirewall func() string

	runMu      sync.Mutex
	stateMu    sync.RWMutex
	status     SubIPCertStatus
	certExpiry time.Time
	lastFailAt time.Time
}

// NewSubIPCertManager constructs a manager tied to Master's store, TLSManager, formal HTTPSRuntime, and SubIPHTTPSDemux.
func NewSubIPCertManager(
	st *store.Store,
	tlsMgr *gateway.TLSManager,
	httpsRT *gateway.HTTPSRuntime,
	demux *gateway.SubIPHTTPSDemux,
) *SubIPCertManager {
	m := &SubIPCertManager{
		store:         st,
		tlsMgr:        tlsMgr,
		httpsRT:       httpsRT,
		demux:         demux,
		challengePort: defaultACMEHTTP01Port,
		status: SubIPCertStatus{
			Status:  "checking",
			Enabled: true,
		},
	}
	m.detectPublicIP = defaultDetectPublicIP
	m.probePort80 = defaultProbePort80
	m.detectFirewall = defaultDetectFirewall
	m.issueIPCert = func(ctx context.Context, ip string, httpPort int) (string, string, string, time.Time, time.Time, error) {
		if m.tlsMgr == nil {
			return "", "", "", time.Time{}, time.Time{}, fmt.Errorf("TLS 证书管理器未初始化")
		}
		return m.tlsMgr.IssueIPCert(ctx, ip, httpPort, false)
	}
	return m
}

// Bootstrap synchronously evaluates persisted state at startup and hot-loads any valid cached IP certificate
// so HTTPS subscriptions and panel access work immediately without waiting for an ACME round-trip.
func (m *SubIPCertManager) Bootstrap(ctx context.Context) {
	if m == nil || m.store == nil {
		return
	}
	port := m.listenPort()
	if !m.isEnabled(ctx) {
		if m.demux != nil {
			m.demux.ClearCertificate()
		}
		m.setState(SubIPCertStatus{
			Status:    "disabled",
			Enabled:   false,
			CertValid: false,
			HTTPSPort: port,
		}, time.Time{})
		return
	}
	if superseded, reason := m.IsSupersededByDomainCert(ctx); superseded {
		if m.demux != nil {
			m.demux.ClearCertificate()
		}
		m.setState(SubIPCertStatus{
			Status:           "superseded",
			Enabled:          true,
			CertValid:        false,
			HTTPSPort:        port,
			SupersededReason: reason,
			LastCheckedAt:    time.Now().UTC().Format(time.RFC3339),
		}, time.Time{})
		return
	}

	// Hot-load previously persisted valid IP certificate from SQLite if present.
	if ip, issuer, notAfter, ok := m.tryLoadPersistedCert(ctx); ok {
		hoursLeft := maxInt(0, int(time.Until(notAfter).Hours()))
		m.setState(SubIPCertStatus{
			Status:        "active",
			Enabled:       true,
			CertValid:     true,
			PublicIP:      ip,
			HTTPSPort:     port,
			SubBaseURL:    formatIPHTTPSOrigin(ip, port),
			Issuer:        issuer,
			NotAfter:      notAfter.UTC().Format(time.RFC3339),
			HoursLeft:     hoursLeft,
			LastCheckedAt: time.Now().UTC().Format(time.RFC3339),
			ShowWarning:   false,
		}, notAfter)
		log.Printf("[sub-ip-cert] restored active Let's Encrypt IP cert for %s (expires %s, %dh left)", formatIPHTTPSOrigin(ip, port), notAfter.UTC().Format(time.RFC3339), hoursLeft)
		return
	}

	m.setState(SubIPCertStatus{
		Status:    "checking",
		Enabled:   true,
		CertValid: false,
		HTTPSPort: port,
	}, time.Time{})
}

// StartBackground runs an initial non-blocking check shortly after Master boots.
func (m *SubIPCertManager) StartBackground(ctx context.Context) {
	if m == nil {
		return
	}
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		m.CheckAndProvision(ctx, false)
	}()
}

// Status returns a live point-in-time snapshot of the IP certificate state,
// dynamically reflecting expiration the exact second NotAfter passes.
func (m *SubIPCertManager) Status() SubIPCertStatus {
	if m == nil {
		return SubIPCertStatus{Status: "disabled", Enabled: false}
	}
	m.stateMu.RLock()
	st := m.status
	exp := m.certExpiry
	m.stateMu.RUnlock()

	if !exp.IsZero() {
		rem := time.Until(exp)
		if rem <= 0 {
			st.CertValid = false
			st.HoursLeft = 0
			st.SubBaseURL = ""
			if st.Status == "active" {
				st.Status = "failed"
				st.ShowWarning = st.Enabled
				st.ErrorCode = "cert_expired"
				st.ErrorMessage = "公网 IP 证书已过期（已自动回退明文 HTTP 防止锁死面板），请排查 80 端口后点击检测续签"
			}
		} else {
			st.HoursLeft = maxInt(0, int(rem.Hours()))
			if m.demux != nil && !m.demux.IsActive() {
				st.CertValid = false
			}
		}
	}
	return st
}

// Reevaluate synchronously updates superseded/disabled status (immediately stopping IP-TLS when a formal
// domain certificate takes over) and asynchronously re-provisions if domain HTTPS was turned off.
func (m *SubIPCertManager) Reevaluate(ctx context.Context) {
	if m == nil || m.store == nil {
		return
	}
	port := m.listenPort()
	if !m.isEnabled(ctx) {
		if m.demux != nil {
			m.demux.ClearCertificate()
		}
		m.setState(SubIPCertStatus{
			Status:        "disabled",
			Enabled:       false,
			CertValid:     false,
			HTTPSPort:     port,
			LastCheckedAt: time.Now().UTC().Format(time.RFC3339),
		}, time.Time{})
		return
	}
	if superseded, reason := m.IsSupersededByDomainCert(ctx); superseded {
		if m.demux != nil {
			m.demux.ClearCertificate()
		}
		m.setState(SubIPCertStatus{
			Status:           "superseded",
			Enabled:          true,
			CertValid:        false,
			HTTPSPort:        port,
			SupersededReason: reason,
			LastCheckedAt:    time.Now().UTC().Format(time.RFC3339),
			ShowWarning:      false,
		}, time.Time{})
		log.Printf("[sub-ip-cert] automatically superseded by formal domain HTTPS: %s", reason)
		return
	}

	cur := m.Status()
	if cur.Status == "superseded" || cur.Status == "disabled" {
		m.Bootstrap(ctx)
		go m.CheckAndProvision(context.Background(), false)
	}
}

// IsSupersededByDomainCert returns true once the operator has configured formal domain HTTPS
// (either built-in HTTPSRuntime with a valid SQLite/CertMagic domain cert or external Nginx/Caddy proxy).
func (m *SubIPCertManager) IsSupersededByDomainCert(ctx context.Context) (bool, string) {
	if m == nil || m.store == nil {
		return false, ""
	}
	extHTTPS := strings.EqualFold(m.store.GetSetting(ctx, store.SettingExternalHTTPS, "false"), "true")
	ingressMode := strings.ToLower(strings.TrimSpace(m.store.GetSetting(ctx, store.SettingIngressMode, "")))
	if extHTTPS || ingressMode == "mode_b_external_nginx" {
		return true, "已启用外部反代 HTTPS（Nginx / Caddy），裸 IP 证书已自动覆盖并停用"
	}

	probeDom := strings.ToLower(strings.TrimSpace(m.store.GetSetting(ctx, store.SettingProbeDomain, "")))
	panelDom := strings.ToLower(strings.TrimSpace(m.store.GetSetting(ctx, store.SettingPanelDomain, "")))
	if probeDom == "" && panelDom == "" {
		return false, ""
	}
	if m.httpsRT == nil {
		return false, ""
	}
	var rows []store.ManagedCertificate
	_ = m.store.DB().WithContext(ctx).Find(&rows).Error
	hs := buildHTTPSStatus(ctx, AdminDeps{
		Store:        m.store,
		HTTPSRuntime: m.httpsRT,
	}, rows)
	if hs.Active && len(hs.BoundDomains) > 0 {
		certReady := hs.CertReady
		if !certReady && m.tlsMgr != nil {
			// Also detect valid CertMagic disk-cached domain certs not yet mirrored into SQLite.
			allDiskReady := true
			for _, dom := range hs.BoundDomains {
				if _, _, _, sum, err := m.tlsMgr.ExportManagedCertPEM(dom); err != nil || sum.DaysLeft <= 0 {
					allDiskReady = false
					break
				}
			}
			certReady = allDiskReady
		}
		if certReady {
			return true, fmt.Sprintf("已绑定正式域名证书并启用内置 HTTPS（%s），裸 IP 证书已自动覆盖并停用", strings.Join(hs.BoundDomains, ", "))
		}
	}
	return false, ""
}

// CheckAndProvision runs diagnostics, detects dynamic public-IP drift, and automatically issues or renews
// a Let's Encrypt shortlived public IP certificate when needed. When force == false (startup / hourly tick),
// it respects fresh certs (>72h left for the current public IP) and failure backoff (6h) so Let's Encrypt
// rate limits are never wasted.
func (m *SubIPCertManager) CheckAndProvision(ctx context.Context, force bool) SubIPCertStatus {
	if m == nil || m.store == nil {
		return SubIPCertStatus{Status: "disabled", Enabled: false}
	}
	m.runMu.Lock()
	defer m.runMu.Unlock()

	port := m.listenPort()
	now := time.Now().UTC()

	if !m.isEnabled(ctx) {
		if m.demux != nil {
			m.demux.ClearCertificate()
		}
		st := SubIPCertStatus{
			Status:        "disabled",
			Enabled:       false,
			CertValid:     false,
			HTTPSPort:     port,
			LastCheckedAt: now.Format(time.RFC3339),
		}
		m.setState(st, time.Time{})
		return st
	}

	if superseded, reason := m.IsSupersededByDomainCert(ctx); superseded {
		if m.demux != nil {
			m.demux.ClearCertificate()
		}
		st := SubIPCertStatus{
			Status:           "superseded",
			Enabled:          true,
			CertValid:        false,
			HTTPSPort:        port,
			SupersededReason: reason,
			LastCheckedAt:    now.Format(time.RFC3339),
			ShowWarning:      false,
		}
		m.setState(st, time.Time{})
		return st
	}

	m.stateMu.RLock()
	curStatus := m.status
	curExp := m.certExpiry
	lastFail := m.lastFailAt
	m.stateMu.RUnlock()

	// If an older cert has already expired, immediately clear it from demux so plain HTTP fallback is never blocked.
	if !curExp.IsZero() && time.Until(curExp) <= 0 {
		if m.demux != nil {
			m.demux.ClearCertificate()
		}
		m.stateMu.Lock()
		m.certExpiry = time.Time{}
		m.status.CertValid = false
		m.status.SubBaseURL = ""
		m.status.HoursLeft = 0
		m.stateMu.Unlock()
		curExp = time.Time{}
		curStatus.CertValid = false
	}

	// Respect 6-hour backoff on automatic retries after failure (manual "点击检测" always bypasses backoff).
	if !force && curStatus.Status == "failed" && !lastFail.IsZero() && time.Since(lastFail) < subIPCertFailBackoff {
		return m.Status()
	}

	// Step 1: Ensure Master is not bound exclusively to loopback.
	fwHint := ""
	if m.detectFirewall != nil {
		fwHint = m.detectFirewall()
	}
	if m.demux != nil && m.demux.IsLoopbackOnly() {
		return m.recordFailure(SubIPCertStatus{
			Status:        "failed",
			Enabled:       true,
			HTTPSPort:     port,
			ErrorCode:     "loopback_only",
			ErrorMessage:  "面板当前仅监听本机回环地址 (127.0.0.1)，外部客户端无法直连该 IP 的 HTTPS 端口",
			ErrorDetail:   "listen address is loopback-only; bind 0.0.0.0:<port> or enable External Reverse Proxy HTTPS in Certificates",
			FirewallHint:  fwHint,
			LastCheckedAt: now.Format(time.RFC3339),
			ShowWarning:   true,
		})
	}

	// Step 2: Detect current public IP first so dynamic-IP VPSes or cloned snapshots immediately notice IP drift!
	pubIP := ""
	if m.detectPublicIP != nil {
		pubIP = strings.TrimSpace(m.detectPublicIP(ctx))
	}
	// If temporary network hiccup prevented IP detection while an active cert is still fresh (>72h), keep serving safely.
	if pubIP == "" && !force && curStatus.Status == "active" && !curExp.IsZero() && time.Until(curExp) > subIPCertRenewBefore && (m.demux == nil || m.demux.IsActive()) {
		return m.Status()
	}
	if pubIP == "" || !isEligiblePublicIP(pubIP) {
		return m.recordFailure(SubIPCertStatus{
			Status:        "failed",
			Enabled:       true,
			PublicIP:      pubIP,
			HTTPSPort:     port,
			ErrorCode:     "no_public_ip",
			ErrorMessage:  "未检测到可用的独立公网 IP 地址，无法向 Let's Encrypt 申请公网 IP 证书",
			ErrorDetail:   "public IP detection returned empty or private/RFC1918 address",
			FirewallHint:  fwHint,
			LastCheckedAt: now.Format(time.RFC3339),
			ShowWarning:   true,
		})
	}

	// Detect public IP change (e.g. dynamic IP or cloned VPS disk image): immediately invalidate stale IP cert.
	if curStatus.PublicIP != "" && curStatus.PublicIP != pubIP {
		log.Printf("[sub-ip-cert] public IP changed (%s -> %s); clearing stale IP certificate", curStatus.PublicIP, pubIP)
		if m.demux != nil {
			m.demux.ClearCertificate()
		}
		m.stateMu.Lock()
		m.certExpiry = time.Time{}
		m.status.CertValid = false
		m.status.SubBaseURL = ""
		m.status.PublicIP = pubIP
		m.stateMu.Unlock()
		curExp = time.Time{}
		curStatus.CertValid = false
	}

	// Fast no-op when cert is already active for THIS exact public IP with >72h remaining.
	if !force && curStatus.Status == "active" && curStatus.PublicIP == pubIP && !curExp.IsZero() && time.Until(curExp) > subIPCertRenewBefore && (m.demux == nil || m.demux.IsActive()) {
		return m.Status()
	}

	// Step 3: If persisted valid cert already matches current public IP with >72h remaining, reuse without calling ACME.
	if savedIP, savedIssuer, savedExp, ok := m.tryLoadPersistedCert(ctx); ok && savedIP == pubIP && time.Until(savedExp) > subIPCertRenewBefore {
		st := SubIPCertStatus{
			Status:        "active",
			Enabled:       true,
			CertValid:     true,
			PublicIP:      pubIP,
			HTTPSPort:     port,
			SubBaseURL:    formatIPHTTPSOrigin(pubIP, port),
			Issuer:        savedIssuer,
			NotAfter:      savedExp.UTC().Format(time.RFC3339),
			HoursLeft:     maxInt(0, int(time.Until(savedExp).Hours())),
			FirewallHint:  fwHint,
			LastCheckedAt: now.Format(time.RFC3339),
			ShowWarning:   false,
		}
		m.setState(st, savedExp)
		return st
	}

	// Mark checking while live diagnostics / ACME validation run (preserving existing CertValid if still active).
	m.stateMu.Lock()
	m.status.Status = "checking"
	m.status.ShowWarning = false
	m.status.HTTPSPort = port
	m.status.PublicIP = pubIP
	m.stateMu.Unlock()

	// Step 4: Preflight local port 80 bind check BEFORE contacting Let's Encrypt (saves ACME rate limits).
	if m.probePort80 != nil {
		owner, permDenied, perr := m.probePort80(m.challengePort)
		if perr != nil {
			if permDenied {
				return m.recordFailure(SubIPCertStatus{
					Status:        "failed",
					Enabled:       true,
					PublicIP:      pubIP,
					HTTPSPort:     port,
					ErrorCode:     "port_80_permission",
					ErrorMessage:  "当前进程无权限临时监听 80 端口（需 root 运行或授予 CAP_NET_BIND_SERVICE）",
					ErrorDetail:   perr.Error(),
					FirewallHint:  fwHint,
					LastCheckedAt: now.Format(time.RFC3339),
					ShowWarning:   true,
				})
			}
			msg := "本机 80 端口已被其他程序占用，无法完成 Let's Encrypt HTTP-01 验证"
			if owner != "" {
				msg = fmt.Sprintf("本机 80 端口已被 %s 占用，无法完成 Let's Encrypt HTTP-01 验证", owner)
			}
			return m.recordFailure(SubIPCertStatus{
				Status:        "failed",
				Enabled:       true,
				PublicIP:      pubIP,
				HTTPSPort:     port,
				ErrorCode:     "port_80_busy",
				ErrorMessage:  msg,
				ErrorDetail:   perr.Error(),
				Port80Owner:   owner,
				FirewallHint:  fwHint,
				LastCheckedAt: now.Format(time.RFC3339),
				ShowWarning:   true,
			})
		}
	}

	// Step 5: Request real Let's Encrypt shortlived IP certificate via transient HTTP-01 on port 80.
	issueCtx, cancel := context.WithTimeout(ctx, subIPCertIssueTimeout)
	defer cancel()
	certPEM, keyPEM, issuer, _, notAfter, err := m.issueIPCert(issueCtx, pubIP, m.challengePort)
	if err != nil {
		code, humanMsg := classifyACMEIPError(err)
		return m.recordFailure(SubIPCertStatus{
			Status:        "failed",
			Enabled:       true,
			PublicIP:      pubIP,
			HTTPSPort:     port,
			ErrorCode:     code,
			ErrorMessage:  humanMsg,
			ErrorDetail:   err.Error(),
			FirewallHint:  fwHint,
			LastCheckedAt: now.Format(time.RFC3339),
			ShowWarning:   true,
		})
	}

	if m.demux != nil {
		if lerr := m.demux.SetCertificate(certPEM, keyPEM); lerr != nil {
			return m.recordFailure(SubIPCertStatus{
				Status:        "failed",
				Enabled:       true,
				PublicIP:      pubIP,
				HTTPSPort:     port,
				ErrorCode:     "acme_failed",
				ErrorMessage:  "证书签发成功但载入 TLS 运行时失败",
				ErrorDetail:   lerr.Error(),
				FirewallHint:  fwHint,
				LastCheckedAt: now.Format(time.RFC3339),
				ShowWarning:   true,
			})
		}
	}

	// Persist in SQLite for instant hot-restore across restarts.
	_ = m.store.SetSetting(ctx, store.SettingSubIPCertIP, pubIP)
	_ = m.store.SetSetting(ctx, store.SettingSubIPCertPEM, certPEM)
	_ = m.store.SetSetting(ctx, store.SettingSubIPKeyPEM, keyPEM)
	_ = m.store.SetSetting(ctx, store.SettingSubIPCertIssuer, issuer)
	_ = m.store.SetSetting(ctx, store.SettingSubIPCertNotAfter, notAfter.UTC().Format(time.RFC3339))

	hoursLeft := maxInt(0, int(time.Until(notAfter).Hours()))
	st := SubIPCertStatus{
		Status:        "active",
		Enabled:       true,
		CertValid:     true,
		PublicIP:      pubIP,
		HTTPSPort:     port,
		SubBaseURL:    formatIPHTTPSOrigin(pubIP, port),
		Issuer:        issuer,
		NotAfter:      notAfter.UTC().Format(time.RFC3339),
		HoursLeft:     hoursLeft,
		FirewallHint:  fwHint,
		LastCheckedAt: now.Format(time.RFC3339),
		ShowWarning:   false,
	}
	m.setState(st, notAfter)
	log.Printf("[sub-ip-cert] issued Let's Encrypt shortlived IP certificate for %s (issuer=%s, expires=%s, %dh left)", st.SubBaseURL, issuer, st.NotAfter, hoursLeft)
	return st
}

func (m *SubIPCertManager) recordFailure(failed SubIPCertStatus) SubIPCertStatus {
	m.stateMu.Lock()
	m.lastFailAt = time.Now()
	// If an existing non-expired certificate is still actively serving TLS for this same IP,
	// preserve its live HTTPS metadata (CertValid=true, SubBaseURL, Issuer, NotAfter, HoursLeft)
	// so subscriptions never prematurely downgrade to plaintext HTTP during the 72h renewal window!
	if !m.certExpiry.IsZero() && time.Until(m.certExpiry) > 0 &&
		(m.demux == nil || m.demux.IsActive()) &&
		(failed.PublicIP == "" || m.status.PublicIP == "" || failed.PublicIP == m.status.PublicIP) {
		failed.CertValid = true
		if m.status.SubBaseURL != "" {
			failed.SubBaseURL = m.status.SubBaseURL
		} else if failed.PublicIP != "" {
			failed.SubBaseURL = formatIPHTTPSOrigin(failed.PublicIP, failed.HTTPSPort)
		}
		if m.status.Issuer != "" {
			failed.Issuer = m.status.Issuer
		}
		failed.NotAfter = m.certExpiry.UTC().Format(time.RFC3339)
		failed.HoursLeft = maxInt(0, int(time.Until(m.certExpiry).Hours()))
	} else {
		failed.CertValid = false
		failed.SubBaseURL = ""
		failed.HoursLeft = 0
		m.certExpiry = time.Time{}
		if m.demux != nil {
			m.demux.ClearCertificate()
		}
	}
	m.status = failed
	m.stateMu.Unlock()
	log.Printf("[sub-ip-cert] check/issuance failed (%s, cert_valid=%v): %s | detail=%s", failed.ErrorCode, failed.CertValid, failed.ErrorMessage, failed.ErrorDetail)
	return failed
}

func (m *SubIPCertManager) setState(st SubIPCertStatus, exp time.Time) {
	m.stateMu.Lock()
	m.status = st
	m.certExpiry = exp
	if st.Status != "failed" {
		m.lastFailAt = time.Time{}
	}
	m.stateMu.Unlock()
}

func (m *SubIPCertManager) isEnabled(ctx context.Context) bool {
	if m.store == nil {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(m.store.GetSetting(ctx, store.SettingSubIPCertEnabled, "true")), "false")
}

func (m *SubIPCertManager) listenPort() int {
	if m.demux != nil {
		if p := m.demux.ListenPort(); p > 0 {
			return p
		}
	}
	return 12889
}

func (m *SubIPCertManager) tryLoadPersistedCert(ctx context.Context) (ip, issuer string, notAfter time.Time, ok bool) {
	ip = strings.TrimSpace(m.store.GetSetting(ctx, store.SettingSubIPCertIP, ""))
	certPEM := strings.TrimSpace(m.store.GetSetting(ctx, store.SettingSubIPCertPEM, ""))
	keyPEM := strings.TrimSpace(m.store.GetSetting(ctx, store.SettingSubIPKeyPEM, ""))
	if ip == "" || certPEM == "" || keyPEM == "" {
		return "", "", time.Time{}, false
	}
	_, parsedIssuer, _, _, _, na, _, err := gateway.ParseCertFullMeta([]byte(certPEM))
	if err != nil || time.Until(na) <= 2*time.Hour {
		return "", "", time.Time{}, false
	}
	if m.demux != nil {
		if err := m.demux.SetCertificate(certPEM, keyPEM); err != nil {
			return "", "", time.Time{}, false
		}
	}
	issuer = parsedIssuer
	if issuer == "" {
		issuer = strings.TrimSpace(m.store.GetSetting(ctx, store.SettingSubIPCertIssuer, "Let's Encrypt"))
	}
	return ip, issuer, na, true
}

// ResolveSubscriptionOrigin picks the highest-security origin for /s/<token> subscription & portal URLs:
//  1. Formal domain HTTPS (current HTTPS domain request OR active domain HTTPS/external reverse proxy)
//  2. Active non-expired Let's Encrypt public-IP HTTPS channel (https://<public_ip>:<panel_port>)
//  3. Current request origin fallback (http(s)://<r.Host>)
func ResolveSubscriptionOrigin(
	ctx context.Context,
	st *store.Store,
	httpsRT *gateway.HTTPSRuntime,
	subIPMgr *SubIPCertManager,
	r *http.Request,
) string {
	reqHTTPS := r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
	if reqHTTPS && r.Host != "" {
		hostOnly := extractHostNoPort(r.Host)
		if hostOnly != "" && net.ParseIP(hostOnly) == nil && !strings.EqualFold(hostOnly, "localhost") {
			return "https://" + r.Host
		}
	}

	if subIPMgr != nil {
		if superseded, _ := subIPMgr.IsSupersededByDomainCert(ctx); superseded && st != nil {
			dom := strings.TrimSpace(st.GetSetting(ctx, store.SettingPanelDomain, ""))
			if dom == "" {
				dom = strings.TrimSpace(st.GetSetting(ctx, store.SettingProbeDomain, ""))
			}
			if dom != "" {
				portSuffix := ""
				if httpsRT != nil {
					hs := httpsRT.Status("", st.GetSetting(ctx, store.SettingHTTPSListenAddr, ":443"), nil, false, "")
					if hs.Active && hs.HTTPSAddr != "" && hs.HTTPSAddr != ":443" && !strings.HasSuffix(hs.HTTPSAddr, ":443") {
						if _, p, err := net.SplitHostPort(hs.HTTPSAddr); err == nil && p != "" && p != "443" {
							portSuffix = ":" + p
						}
					}
				}
				return "https://" + dom + portSuffix
			}
		}
		if cur := subIPMgr.Status(); cur.CertValid && cur.SubBaseURL != "" {
			return cur.SubBaseURL
		}
	}

	scheme := "http"
	if reqHTTPS {
		scheme = "https"
	}
	if r == nil {
		return ""
	}
	return scheme + "://" + r.Host
}

func registerSubIPCertRoutes(pr chi.Router, deps AdminDeps) {
	pr.Get("/api/sub-ip-cert/status", func(w http.ResponseWriter, r *http.Request) {
		if deps.SubIPCert == nil {
			writeJSON(w, http.StatusOK, SubIPCertStatus{Status: "disabled", Enabled: false})
			return
		}
		writeJSON(w, http.StatusOK, deps.SubIPCert.Status())
	})

	pr.Post("/api/sub-ip-cert/check", func(w http.ResponseWriter, r *http.Request) {
		if deps.SubIPCert == nil {
			writeErr(w, http.StatusServiceUnavailable, "公网 IP 证书管理器未初始化")
			return
		}
		var req struct {
			Enable bool `json:"enable"`
		}
		_ = readJSON(r, &req)
		if req.Enable && deps.Store != nil {
			_ = deps.Store.SetSetting(r.Context(), store.SettingSubIPCertEnabled, "true")
		}
		res := deps.SubIPCert.CheckAndProvision(r.Context(), true)
		if res.Status == "active" {
			auditAdmin(r, deps.Store, "cert.sub_ip_issue", res.PublicIP, fmt.Sprintf("签发 Let's Encrypt 公网 IP 证书 (%s)", res.SubBaseURL))
		}
		writeJSON(w, http.StatusOK, res)
	})
}

func formatIPHTTPSOrigin(ip string, port int) string {
	host := ip
	if strings.Contains(ip, ":") {
		host = "[" + ip + "]"
	}
	if port <= 0 || port == 443 {
		return "https://" + host
	}
	return fmt.Sprintf("https://%s:%d", host, port)
}

func extractHostNoPort(hostPort string) string {
	hostPort = strings.TrimSpace(hostPort)
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(hostPort, "[]")
}

func isEligiblePublicIP(raw string) bool {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return false
	}
	return !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsUnspecified() && !ip.IsMulticast()
}

func defaultDetectPublicIP(ctx context.Context) string {
	dCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ips := checker.DetectPublicIPs(dCtx)
	if isEligiblePublicIP(ips.IPv4) {
		return ips.IPv4
	}
	if isEligiblePublicIP(ips.IPv6) {
		return ips.IPv6
	}
	return ""
}

func defaultProbePort80(port int) (owner string, permDenied bool, err error) {
	if port <= 0 {
		port = defaultACMEHTTP01Port
	}
	ln, lerr := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if lerr == nil {
		_ = ln.Close()
		return "", false, nil
	}
	low := strings.ToLower(lerr.Error())
	if strings.Contains(low, "permission denied") {
		return "", true, lerr
	}
	return detectListeningProcess(port), false, lerr
}

var ssProcessRe = regexp.MustCompile(`users:\(\("([^"]+)",pid=(\d+)`)

func detectListeningProcess(port int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if ssBin, err := exec.LookPath("ss"); err == nil {
		out, err := exec.CommandContext(ctx, ssBin, "-tlnp", fmt.Sprintf("( sport = :%d )", port)).CombinedOutput()
		if err == nil {
			if m := ssProcessRe.FindStringSubmatch(string(out)); len(m) == 3 {
				return fmt.Sprintf("%s (PID %s)", m[1], m[2])
			}
		}
	}
	if lsofBin, err := exec.LookPath("lsof"); err == nil {
		out, err := exec.CommandContext(ctx, lsofBin, "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-F", "pc").CombinedOutput()
		if err == nil {
			var pid, cmd string
			for _, line := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(line, "p") && pid == "" {
					pid = strings.TrimPrefix(line, "p")
				} else if strings.HasPrefix(line, "c") && cmd == "" {
					cmd = strings.TrimPrefix(line, "c")
				}
			}
			if cmd != "" && pid != "" {
				return fmt.Sprintf("%s (PID %s)", cmd, pid)
			}
		}
	}
	return ""
}

func defaultDetectFirewall() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if ufwBin, err := exec.LookPath("ufw"); err == nil {
		if out, err := exec.CommandContext(ctx, ufwBin, "status").CombinedOutput(); err == nil {
			if strings.Contains(strings.ToLower(string(out)), "status: active") {
				return "ufw"
			}
		}
	}
	if fwBin, err := exec.LookPath("firewall-cmd"); err == nil {
		if out, err := exec.CommandContext(ctx, fwBin, "--state").CombinedOutput(); err == nil {
			if strings.Contains(strings.ToLower(string(out)), "running") {
				return "firewalld"
			}
		}
	}
	return ""
}

func classifyACMEIPError(err error) (code, humanMsg string) {
	if err == nil {
		return "", ""
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "429") || strings.Contains(low, "ratelimit") || strings.Contains(low, "too many"):
		return "acme_rate_limit", "触发了 Let's Encrypt 频控限制（同一 IP 短时间内失败或签发次数过多），请约 1 小时后再点击检测"
	case strings.Contains(low, "address already in use"):
		return "port_80_busy", "本机 80 端口被占用，无法启动临时 HTTP-01 验证服务"
	case strings.Contains(low, "permission denied"):
		return "port_80_permission", "当前进程无权限临时监听 80 端口"
	case strings.Contains(low, "timeout") ||
		strings.Contains(low, "connection refused") ||
		strings.Contains(low, "no route") ||
		strings.Contains(low, "firewall") ||
		strings.Contains(low, "unreachable") ||
		strings.Contains(low, "during secondary validation") ||
		strings.Contains(low, "fetching http://"):
		return "port_80_unreachable", "公网 80 端口外网不可达（大概率被 VPS 防火墙 / 云商安全组拦截，或当前为无独立 80 端口的 NAT VPS）"
	default:
		return "acme_failed", "Let's Encrypt 公网 IP 证书签发失败，请查看下方详细诊断并排查 80 端口与网络连通性"
	}
}

// Keep encoding/json imported for future structured persistence checks if needed.
var _ = json.Marshal
