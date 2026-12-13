package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	subIPCertRestoreBefore = 2 * time.Hour  // 缓存恢复时至少保留两小时有效期
	subIPCertRenewBefore   = 72 * time.Hour // Renew ~160h Let's Encrypt shortlived IP certs when <= 72h remain
	subIPCertFailBackoff   = 6 * time.Hour  // Cooldown for automatic background retries after failure
	subIPCertIssueTimeout  = 90 * time.Second
	defaultACMEHTTP01Port  = 80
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

	runMu sync.Mutex
	// --- 诊断和签发期间允许停用，配置切换后丢弃旧任务的结果 ---
	policyMu      sync.Mutex
	policyVersion uint64
	stateMu       sync.RWMutex
	status        SubIPCertStatus
	certExpiry    time.Time
	lastFailAt    time.Time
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
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if !m.stopIfInactive(ctx) {
		m.restoreCertificate()
	}
}

// --- 启动、手动切换和定时检查共用停用逻辑，调用方持有 policyMu ---
func (m *SubIPCertManager) stopIfInactive(ctx context.Context) bool {
	enabled := m.isEnabled(ctx)
	status, reason := "disabled", ""
	if enabled {
		superseded, why := m.IsSupersededByDomainCert(ctx)
		if !superseded {
			return false
		}
		status, reason = "superseded", why
	}
	m.policyVersion++
	if m.demux != nil {
		m.demux.ClearCertificate()
	}
	m.setState(SubIPCertStatus{
		Status: status, Enabled: enabled, HTTPSPort: m.listenPort(),
		SupersededReason: reason, LastCheckedAt: time.Now().UTC().Format(time.RFC3339),
	}, time.Time{})
	return true
}

func (m *SubIPCertManager) restoreCertificate() {
	m.policyVersion++
	port := m.listenPort()

	if !m.loadPersistedCertificate("", "", subIPCertRestoreBefore).IsZero() {
		return
	}
	if m.demux != nil {
		m.demux.ClearCertificate()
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
				st.SubBaseURL = ""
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
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if m.stopIfInactive(ctx) {
		return
	}
	cur := m.Status()
	if cur.Status == "superseded" || cur.Status == "disabled" {
		m.restoreCertificate()
		go m.CheckAndProvision(context.Background(), false)
	}
}

// --- 慢操作不占用配置锁。重新获取锁后，旧任务只能读回最新状态 ---
func (m *SubIPCertManager) runDiagnostic(fn func()) bool {
	version := m.policyVersion
	m.policyMu.Unlock()
	func() {
		defer m.policyMu.Lock()
		fn()
	}()
	return version == m.policyVersion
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

	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if m.stopIfInactive(ctx) {
		return m.Status()
	}
	port := m.listenPort()
	now := time.Now().UTC()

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

	// --- 续签退避只限制重复签发，仍需识别正在使用的地址是否发生变化 ---
	backoff := !force && curStatus.Status == "failed" && !lastFail.IsZero() && time.Since(lastFail) < subIPCertFailBackoff
	if backoff && !curStatus.CertValid {
		return m.Status()
	}

	// Step 1: Ensure Master is not bound exclusively to loopback.
	fwHint := ""
	if m.detectFirewall != nil && !m.runDiagnostic(func() { fwHint = m.detectFirewall() }) {
		return m.Status()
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
	if m.detectPublicIP != nil && !m.runDiagnostic(func() { pubIP = strings.TrimSpace(m.detectPublicIP(ctx)) }) {
		return m.Status()
	}
	// If temporary network hiccup prevented IP detection while an active cert is still fresh (>72h), keep serving safely.
	if pubIP == "" && !force && curStatus.Status == "active" && !curExp.IsZero() && time.Until(curExp) > subIPCertRenewBefore && (m.demux == nil || m.demux.IsActive()) {
		return m.Status()
	}
	if !isEligiblePublicIP(pubIP) {
		if backoff {
			return m.Status()
		}
		return m.recordFailure(SubIPCertStatus{
			Status:        "failed",
			Enabled:       true,
			HTTPSPort:     port,
			ErrorCode:     "no_public_ip",
			ErrorMessage:  "未检测到可用的独立公网 IP 地址，无法向 Let's Encrypt 申请公网 IP 证书",
			ErrorDetail:   "public IP detection returned empty or private/RFC1918 address",
			FirewallHint:  fwHint,
			LastCheckedAt: now.Format(time.RFC3339),
			ShowWarning:   true,
		})
	}

	pubIP = net.ParseIP(pubIP).String()
	if backoff && curStatus.PublicIP == pubIP {
		return m.Status()
	}
	// --- 公网地址变更后立即停止使用旧证书 ---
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
		m.status.Issuer, m.status.NotAfter, m.status.HoursLeft = "", "", 0
		m.stateMu.Unlock()
		curExp = time.Time{}
		curStatus.CertValid = false
	}

	// Fast no-op when cert is already active for THIS exact public IP with >72h remaining.
	if !force && curStatus.Status == "active" && curStatus.PublicIP == pubIP && !curExp.IsZero() && time.Until(curExp) > subIPCertRenewBefore && (m.demux == nil || m.demux.IsActive()) {
		return m.Status()
	}

	// --- 重启时不能再恢复已确认失效的地址。保留原密钥，待新证书整组写入 ---
	if saved := m.store.GetSetting(ctx, store.SettingSubIPCertIP, ""); saved != "" && !net.ParseIP(saved).Equal(net.ParseIP(pubIP)) {
		if err := m.store.SetSetting(ctx, store.SettingSubIPCertIP, ""); err != nil {
			return m.recordFailure(SubIPCertStatus{
				Status: "failed", Enabled: true, PublicIP: pubIP, HTTPSPort: port,
				ErrorCode: "save_failed", ErrorMessage: "旧证书地址更新失败，请检查数据库后重试",
				LastCheckedAt: now.Format(time.RFC3339), ShowWarning: true,
			})
		}
	}
	// --- 重新启用时先恢复仍有效的同址证书，进入续签窗口也能继续提供 HTTPS ---
	minRemaining := subIPCertRenewBefore
	if !curStatus.CertValid {
		minRemaining = subIPCertRestoreBefore
	}
	if expiry := m.loadPersistedCertificate(pubIP, fwHint, minRemaining); time.Until(expiry) > subIPCertRenewBefore {
		return m.Status()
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
		var owner string
		var permDenied bool
		var perr error
		if !m.runDiagnostic(func() { owner, permDenied, perr = m.probePort80(m.challengePort) }) {
			return m.Status()
		}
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
	var certPEM, keyPEM, issuer string
	var err error
	if !m.runDiagnostic(func() {
		certPEM, keyPEM, issuer, _, _, err = m.issueIPCert(issueCtx, pubIP, m.challengePort)
	}) || m.stopIfInactive(ctx) {
		return m.Status()
	}
	fail := func(code, message, detail string) SubIPCertStatus {
		return m.recordFailure(SubIPCertStatus{
			Status: "failed", Enabled: true, PublicIP: pubIP, HTTPSPort: port,
			ErrorCode: code, ErrorMessage: message, ErrorDetail: detail,
			FirewallHint: fwHint, LastCheckedAt: now.Format(time.RFC3339), ShowWarning: true,
		})
	}
	if err != nil {
		code, humanMsg := classifyACMEIPError(err)
		return fail(code, humanMsg, err.Error())
	}

	cert, err := gateway.ParseIPCertificate(certPEM, keyPEM, net.ParseIP(pubIP))
	if err != nil {
		return fail("acme_failed", "签发的证书与当前公网 IP、私钥或有效期不匹配", "")
	}
	notAfter := cert.NotAfter()
	// --- 先提交完整证书，再切换运行时。写入失败时继续使用同一地址的有效旧证书 ---
	if err := m.store.SetSettings(ctx, map[string]string{
		store.SettingSubIPCertIP:       pubIP,
		store.SettingSubIPCertPEM:      certPEM,
		store.SettingSubIPKeyPEM:       keyPEM,
		store.SettingSubIPCertIssuer:   issuer,
		store.SettingSubIPCertNotAfter: notAfter.UTC().Format(time.RFC3339),
	}); err != nil {
		return fail("save_failed", "公网 IP 证书保存失败，请检查数据库后重试", "")
	}
	return m.activateCertificate(cert, pubIP, issuer, fwHint)
}

// --- 签发成功和缓存恢复共用同一套证书状态与订阅地址 ---
func (m *SubIPCertManager) activateCertificate(cert *gateway.IPCertificate, ip, issuer, fwHint string) SubIPCertStatus {
	expires := cert.NotAfter()
	port := m.listenPort()
	st := SubIPCertStatus{
		Status: "active", Enabled: true, CertValid: true, PublicIP: ip,
		HTTPSPort: port, SubBaseURL: formatIPHTTPSOrigin(ip, port), Issuer: issuer,
		NotAfter:     expires.UTC().Format(time.RFC3339),
		HoursLeft:    maxInt(0, int(time.Until(expires).Hours())),
		FirewallHint: fwHint, LastCheckedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if m.demux != nil {
		m.demux.ActivateCertificate(cert)
	}
	m.setState(st, expires)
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
		if failed.PublicIP == "" {
			failed.PublicIP = m.status.PublicIP
		}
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

// --- 启用前检查同一份缓存中的地址、密钥与实际有效期，避免短暂载入旧 IP 的证书 ---
func (m *SubIPCertManager) loadPersistedCertificate(expectedIP, fwHint string, minRemaining time.Duration) time.Time {
	saved := m.store.AllSettings()
	ip := strings.TrimSpace(saved[store.SettingSubIPCertIP])
	if !isEligiblePublicIP(ip) {
		return time.Time{}
	}
	addr := net.ParseIP(ip)
	ip = addr.String()
	if expectedIP != "" && ip != expectedIP {
		return time.Time{}
	}
	certPEM := strings.TrimSpace(saved[store.SettingSubIPCertPEM])
	keyPEM := strings.TrimSpace(saved[store.SettingSubIPKeyPEM])
	cert, err := gateway.ParseIPCertificate(certPEM, keyPEM, addr)
	if err != nil || time.Until(cert.NotAfter()) <= minRemaining {
		return time.Time{}
	}
	issuer := strings.TrimSpace(saved[store.SettingSubIPCertIssuer])
	if issuer == "" {
		issuer = "Let's Encrypt"
	}
	m.activateCertificate(cert, ip, issuer, fwHint)
	return cert.NotAfter()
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
	reqHTTPS := gateway.RequestIsHTTPS(r)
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
		if err := readJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "证书检查参数无效")
			return
		}
		if req.Enable {
			if deps.Store == nil || deps.Store.SetSetting(r.Context(), store.SettingSubIPCertEnabled, "true") != nil {
				writeErr(w, http.StatusInternalServerError, "启用公网 IP 证书失败")
				return
			}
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
