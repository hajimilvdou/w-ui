package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/libdns/cloudflare"
)

// ManagedCertSummary describes a locally persisted ACME certificate ready for proxy TLS reuse.
type ManagedCertSummary struct {
	Domain   string   `json:"domain"`
	SANs     []string `json:"sans,omitempty"`
	Issuer   string   `json:"issuer"`
	NotAfter string   `json:"not_after"`
	DaysLeft int      `json:"days_left"`
	SHA256   string   `json:"sha256"`
	CertPath string   `json:"cert_path"`
	KeyPath  string   `json:"key_path"`
}

// CustomCertEntry represents an uploaded or DB-managed certificate loaded into TLSConfig().
type CustomCertEntry struct {
	Domains []string
	CertPEM string
	KeyPEM  string
}

// IssueCertOptions configures advanced ACME issuance (multi-CA, wildcard, HTTP-01 vs DNS-01).
type IssueCertOptions struct {
	Domains         []string
	Email           string
	CAProvider      string            // letsencrypt | letsencrypt_staging | zerossl | google
	ChallengeType   string            // dns01 | http01
	DNSProviderType string            // cloudflare | alidns | tencentcloud | dnspod | namesilo | godaddy
	DNSCredentials  map[string]string
}

type cachedCustomCert struct {
	cert     *tls.Certificate
	notAfter time.Time
}

// TLSManager wraps Caddy's CertMagic ACME engine with persistent certificate storage,
// hot-loaded custom/uploaded certificates, and switching between HTTP-01 and multi-provider DNS-01.
type TLSManager struct {
	mu           sync.Mutex
	certDir      string
	magic        *certmagic.Config
	activeIssuer atomic.Pointer[certmagic.ACMEIssuer]
	domains      []string
	cfToken      string
	customMu     sync.RWMutex
	customCerts  map[string]cachedCustomCert
}

// NewTLSManager initializes a CertMagic instance storing certificates under certDir.
func NewTLSManager(certDir string) (*TLSManager, error) {
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		return nil, fmt.Errorf("create certmagic storage dir: %w", err)
	}
	var cfg *certmagic.Config
	cache := certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert: func(cert certmagic.Certificate) (*certmagic.Config, error) {
			return cfg, nil
		},
	})
	cfg = certmagic.New(cache, certmagic.Config{
		Storage: &certmagic.FileStorage{Path: certDir},
	})
	initIssuer := certmagic.NewACMEIssuer(cfg, certmagic.ACMEIssuer{
		CA:     certmagic.LetsEncryptProductionCA,
		Agreed: true,
	})
	cfg.Issuers = []certmagic.Issuer{initIssuer}
	m := &TLSManager{
		certDir:     certDir,
		magic:       cfg,
		customCerts: make(map[string]cachedCustomCert),
	}
	m.activeIssuer.Store(initIssuer)
	return m, nil
}

func preferCustomCert(existing, candidate cachedCustomCert, now time.Time) bool {
	if existing.cert == nil {
		return true
	}
	exValid := existing.notAfter.IsZero() || now.Before(existing.notAfter)
	candValid := candidate.notAfter.IsZero() || now.Before(candidate.notAfter)
	if candValid != exValid {
		return candValid
	}
	if !candidate.notAfter.IsZero() && !existing.notAfter.IsZero() {
		return candidate.notAfter.After(existing.notAfter)
	}
	return true
}

// LoadCustomCerts hot-loads uploaded / SQLite-managed PEM certificates into memory for panel HTTPS serving.
func (m *TLSManager) LoadCustomCerts(entries []CustomCertEntry) {
	now := time.Now()
	next := make(map[string]cachedCustomCert, len(entries)*2)
	setIfBetter := func(dom string, item cachedCustomCert) {
		dom = strings.ToLower(strings.TrimSpace(dom))
		if dom == "" {
			return
		}
		if cur, ok := next[dom]; !ok || preferCustomCert(cur, item, now) {
			next[dom] = item
		}
	}
	for _, e := range entries {
		if strings.TrimSpace(e.CertPEM) == "" || strings.TrimSpace(e.KeyPEM) == "" {
			continue
		}
		pair, err := tls.X509KeyPair([]byte(e.CertPEM), []byte(e.KeyPEM))
		if err != nil {
			continue
		}
		certCopy := pair
		var notAfter time.Time
		_, _, cn, sans, _, na, _, metaErr := ParseCertFullMeta([]byte(e.CertPEM))
		if metaErr == nil {
			notAfter = na
		}
		item := cachedCustomCert{cert: &certCopy, notAfter: notAfter}
		for _, d := range e.Domains {
			setIfBetter(d, item)
		}
		if metaErr == nil {
			setIfBetter(cn, item)
			for _, s := range sans {
				setIfBetter(s, item)
			}
		}
	}
	m.customMu.Lock()
	m.customCerts = next
	m.customMu.Unlock()
}

func (m *TLSManager) matchCustomCert(serverName string) *tls.Certificate {
	sn := strings.ToLower(strings.TrimSpace(serverName))
	if sn == "" {
		return nil
	}
	now := time.Now()
	m.customMu.RLock()
	defer m.customMu.RUnlock()
	if c, ok := m.customCerts[sn]; ok && c.cert != nil {
		if c.notAfter.IsZero() || now.Before(c.notAfter) {
			return c.cert
		}
	}
	if idx := strings.Index(sn, "."); idx > 0 {
		wc := "*" + sn[idx:]
		if c, ok := m.customCerts[wc]; ok && c.cert != nil {
			if c.notAfter.IsZero() || now.Before(c.notAfter) {
				return c.cert
			}
		}
	}
	return nil
}

// ApplyDomains hot-updates managed TLS domains and optionally switches to Cloudflare DNS-01.
func (m *TLSManager) ApplyDomains(ctx context.Context, probeDomain, panelDomain, cfToken string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configureIssuerLocked(cfToken)

	var domains []string
	if d := strings.ToLower(strings.TrimSpace(probeDomain)); d != "" {
		domains = append(domains, d)
	}
	if d := strings.ToLower(strings.TrimSpace(panelDomain)); d != "" && d != strings.ToLower(strings.TrimSpace(probeDomain)) {
		domains = append(domains, d)
	}
	m.domains = domains
	if len(domains) == 0 {
		return nil
	}
	return m.magic.ManageAsync(ctx, domains)
}

func (m *TLSManager) configureIssuerLocked(cfToken string) {
	cfToken = strings.TrimSpace(cfToken)
	if cfToken == m.cfToken {
		return
	}
	m.cfToken = cfToken
	var issuer *certmagic.ACMEIssuer
	if cfToken != "" {
		issuer = certmagic.NewACMEIssuer(m.magic, certmagic.ACMEIssuer{
			CA:     certmagic.LetsEncryptProductionCA,
			Agreed: true,
			DNS01Solver: &certmagic.DNS01Solver{
				DNSManager: certmagic.DNSManager{
					DNSProvider: &cloudflare.Provider{APIToken: cfToken},
				},
			},
		})
	} else {
		issuer = certmagic.NewACMEIssuer(m.magic, certmagic.ACMEIssuer{
			CA:     certmagic.LetsEncryptProductionCA,
			Agreed: true,
		})
	}
	m.magic.Issuers = []certmagic.Issuer{issuer}
	m.activeIssuer.Store(issuer)
}

func resolveACMECA(caProvider string) string {
	switch strings.ToLower(strings.TrimSpace(caProvider)) {
	case "letsencrypt_staging", "staging":
		return certmagic.LetsEncryptStagingCA
	case "zerossl":
		return certmagic.ZeroSSLProductionCA
	case "google":
		return "https://dv.acme-v02.api.pki.goog/directory"
	default:
		return certmagic.LetsEncryptProductionCA
	}
}

// IssueCertWithOptions issues a real ACME certificate supporting wildcards, multi-CA, HTTP-01, and 6 DNS-01 providers.
func (m *TLSManager) IssueCertWithOptions(ctx context.Context, opts IssueCertOptions) (certPEM, keyPEM, shaHex string, summary ManagedCertSummary, err error) {
	cleanDomains := make([]string, 0, len(opts.Domains))
	seen := make(map[string]struct{})
	hasWildcard := false
	for _, d := range opts.Domains {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" || !strings.Contains(d, ".") {
			continue
		}
		if strings.HasPrefix(d, "*.") {
			hasWildcard = true
		}
		if _, dup := seen[d]; !dup {
			seen[d] = struct{}{}
			cleanDomains = append(cleanDomains, d)
		}
	}
	if len(cleanDomains) == 0 {
		return "", "", "", summary, fmt.Errorf("请至少填写一个有效域名（例如 example.com 或 *.example.com）")
	}
	challenge := strings.ToLower(strings.TrimSpace(opts.ChallengeType))
	if challenge == "" {
		challenge = "dns01"
	}
	if hasWildcard && challenge != "dns01" {
		return "", "", "", summary, fmt.Errorf("泛域名通配符证书（*.domain）必须使用 DNS-01 验证方式")
	}

	var dnsSolver *certmagic.DNS01Solver
	if challenge == "dns01" {
		prov, perr := BuildDNSProvider(opts.DNSProviderType, opts.DNSCredentials)
		if perr != nil {
			return "", "", "", summary, perr
		}
		dnsSolver = &certmagic.DNS01Solver{
			DNSManager: certmagic.DNSManager{
				DNSProvider: prov,
			},
		}
	}

	// Build a dedicated isolated CertMagic config sharing storage so custom CA / DNS solver never mutates panel defaults mid-flight.
	var cfg *certmagic.Config
	cache := certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert: func(cert certmagic.Certificate) (*certmagic.Config, error) {
			return cfg, nil
		},
	})
	defer cache.Stop()
	cfg = certmagic.New(cache, certmagic.Config{
		Storage: &certmagic.FileStorage{Path: m.certDir},
	})
	acmeOpts := certmagic.ACMEIssuer{
		CA:          resolveACMECA(opts.CAProvider),
		Email:       strings.TrimSpace(opts.Email),
		Agreed:      true,
		DNS01Solver: dnsSolver,
	}
	if challenge == "dns01" {
		acmeOpts.DisableHTTPChallenge = true
		acmeOpts.DisableTLSALPNChallenge = true
	}
	cfg.Issuers = []certmagic.Issuer{certmagic.NewACMEIssuer(cfg, acmeOpts)}

	if err := cfg.ManageSync(ctx, cleanDomains); err != nil {
		return "", "", "", summary, fmt.Errorf("ACME 证书签发失败: %w", err)
	}

	// Export the issued leaf cert + key PEM for the primary domain (handle wildcard filename 'wildcard_.domain').
	primary := cleanDomains[0]
	return m.ExportManagedCertPEM(primary)
}

// IssueDomainCertPEM issues (or reuses cached) a real Let's Encrypt ACME certificate for a single proxy domain.
func (m *TLSManager) IssueDomainCertPEM(ctx context.Context, domain, cfToken string) (certPEM, keyPEM, shaHex string, summary ManagedCertSummary, err error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == "" || !strings.Contains(domain, ".") {
		return "", "", "", summary, fmt.Errorf("请输入有效的自有域名（例如 hy2.yourdomain.com）")
	}

	m.mu.Lock()
	m.configureIssuerLocked(cfToken)
	m.mu.Unlock()

	if err := m.magic.ManageSync(ctx, []string{domain}); err != nil {
		return "", "", "", summary, fmt.Errorf("ACME 证书签发失败: %w（若 80 端口被占用，请在「证书管理 -> DNS 提供商」配置 API 凭证走 DNS-01 免 80 签发）", err)
	}

	return m.ExportManagedCertPEM(domain)
}

// IssueIPCert issues (or renews) a real Let's Encrypt short-lived public IP certificate (~160h)
// using ACME HTTP-01 validation on httpChallengePort (default 80) and the "shortlived" ACME profile.
// Storage is isolated under <certDir>/sub-ip so internal IP certs never mix with user domain certs.
func (m *TLSManager) IssueIPCert(ctx context.Context, ip string, httpChallengePort int, staging bool) (certPEM, keyPEM, issuer string, notBefore, notAfter time.Time, err error) {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return "", "", "", time.Time{}, time.Time{}, fmt.Errorf("无效的公网 IP 地址: %q", ip)
	}
	cleanIP := parsed.String()
	if !certmagic.SubjectQualifiesForPublicCert(cleanIP) {
		return "", "", "", time.Time{}, time.Time{}, fmt.Errorf("IP 地址 %s 属于内网或保留地址，无法申请 Let's Encrypt 公网 IP 证书", cleanIP)
	}
	if httpChallengePort <= 0 {
		httpChallengePort = 80
	}

	ipDir := filepath.Join(m.certDir, "sub-ip")
	if err := os.MkdirAll(ipDir, 0o700); err != nil {
		return "", "", "", time.Time{}, time.Time{}, fmt.Errorf("创建 IP 证书存储目录失败: %w", err)
	}
	storage := &certmagic.FileStorage{Path: ipDir}

	var cfg *certmagic.Config
	cache := certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert: func(cert certmagic.Certificate) (*certmagic.Config, error) {
			return cfg, nil
		},
	})
	defer cache.Stop()

	cfg = certmagic.New(cache, certmagic.Config{
		Storage:            storage,
		RenewalWindowRatio: 0.45, // Renew ~160h shortlived certs once <= 72h remain
	})
	caURL := certmagic.LetsEncryptProductionCA
	if staging {
		caURL = certmagic.LetsEncryptStagingCA
	}
	acmeIssuer := certmagic.NewACMEIssuer(cfg, certmagic.ACMEIssuer{
		CA:                      caURL,
		Agreed:                  true,
		Profile:                 "shortlived",
		DisableHTTPChallenge:    false,
		DisableTLSALPNChallenge: true, // Never interfere with port 443 (Xray REALITY / Mode C)
		AltHTTPPort:             httpChallengePort,
	})
	cfg.Issuers = []certmagic.Issuer{acmeIssuer}

	if err := cfg.ManageSync(ctx, []string{cleanIP}); err != nil {
		return "", "", "", time.Time{}, time.Time{}, fmt.Errorf("Let's Encrypt IP 证书签发失败: %w", err)
	}

	issuerKey := acmeIssuer.IssuerKey()
	certBytes, err := storage.Load(ctx, certmagic.StorageKeys.SiteCert(issuerKey, cleanIP))
	if err != nil {
		return "", "", "", time.Time{}, time.Time{}, fmt.Errorf("读取已签发 IP 证书失败: %w", err)
	}
	keyBytes, err := storage.Load(ctx, certmagic.StorageKeys.SitePrivateKey(issuerKey, cleanIP))
	if err != nil {
		return "", "", "", time.Time{}, time.Time{}, fmt.Errorf("读取已签发 IP 私钥失败: %w", err)
	}
	if _, err := tls.X509KeyPair(certBytes, keyBytes); err != nil {
		return "", "", "", time.Time{}, time.Time{}, fmt.Errorf("校验证书与私钥匹配失败: %w", err)
	}
	_, issuer, _, _, notBefore, notAfter, _, err = ParseCertFullMeta(certBytes)
	if err != nil {
		return "", "", "", time.Time{}, time.Time{}, err
	}
	if !notAfter.After(time.Now()) {
		return "", "", "", time.Time{}, time.Time{}, fmt.Errorf("签发的 IP 证书已过期 (%s)", notAfter.Format(time.RFC3339))
	}
	return string(certBytes), string(keyBytes), issuer, notBefore, notAfter, nil
}

// ExportManagedCertPEM locates a CertMagic-managed certificate + key PEM on disk for domain.
func (m *TLSManager) ExportManagedCertPEM(domain string) (certPEM, keyPEM, shaHex string, summary ManagedCertSummary, err error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	safeName := strings.ReplaceAll(domain, "*", "wildcard_")
	var foundCert, foundKey string
	_ = filepath.WalkDir(m.certDir, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "sub-ip" {
				return filepath.SkipDir
			}
			return nil
		}
		base := strings.ToLower(d.Name())
		if base == domain+".crt" || base == safeName+".crt" {
			foundCert = path
		} else if base == domain+".key" || base == safeName+".key" {
			foundKey = path
		}
		return nil
	})
	if foundCert == "" || foundKey == "" {
		return "", "", "", summary, fmt.Errorf("尚未找到域名 %s 的已签发证书", domain)
	}
	cb, err := os.ReadFile(foundCert)
	if err != nil {
		return "", "", "", summary, err
	}
	kb, err := os.ReadFile(foundKey)
	if err != nil {
		return "", "", "", summary, err
	}
	shaHex, issuer, _, sans, _, notAfter, daysLeft, err := ParseCertFullMeta(cb)
	if err != nil {
		return "", "", "", summary, err
	}
	summary = ManagedCertSummary{
		Domain:   domain,
		SANs:     sans,
		Issuer:   issuer,
		NotAfter: notAfter.Format("2006-01-02"),
		DaysLeft: daysLeft,
		SHA256:   shaHex,
		CertPath: foundCert,
		KeyPath:  foundKey,
	}
	return string(cb), string(kb), shaHex, summary, nil
}

// ListManagedCerts returns all locally cached CertMagic ACME certificates.
func (m *TLSManager) ListManagedCerts() []ManagedCertSummary {
	out := make([]ManagedCertSummary, 0)
	seen := make(map[string]struct{})
	_ = filepath.WalkDir(m.certDir, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "sub-ip" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".crt") {
			return nil
		}
		ext := filepath.Ext(name)
		dom := strings.ToLower(strings.ReplaceAll(strings.TrimSuffix(name, ext), "wildcard_", "*"))
		if _, dup := seen[dom]; dup {
			return nil
		}
		keyPath := strings.TrimSuffix(path, ext) + ".key"
		if _, err := os.Stat(keyPath); err != nil {
			return nil
		}
		cb, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		shaHex, issuer, _, sans, _, notAfter, daysLeft, err := ParseCertFullMeta(cb)
		if err != nil {
			return nil
		}
		seen[dom] = struct{}{}
		out = append(out, ManagedCertSummary{
			Domain:   dom,
			SANs:     sans,
			Issuer:   issuer,
			NotAfter: notAfter.Format("2006-01-02"),
			DaysLeft: daysLeft,
			SHA256:   shaHex,
			CertPath: path,
			KeyPath:  keyPath,
		})
		return nil
	})
	return out
}

// ParseCertFullMeta validates a PEM certificate chain and extracts SHA-256, issuer, CN, SANs, NotBefore, NotAfter, and days remaining.
func ParseCertFullMeta(certPEM []byte) (shaHex, issuer, commonName string, sans []string, notBefore, notAfter time.Time, daysLeft int, err error) {
	blk, _ := pem.Decode(certPEM)
	if blk == nil {
		return "", "", "", nil, time.Time{}, time.Time{}, 0, fmt.Errorf("无效的 PEM 证书内容")
	}
	parsed, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return "", "", "", nil, time.Time{}, time.Time{}, 0, fmt.Errorf("解析 X.509 证书失败: %w", err)
	}
	sum := sha256.Sum256(parsed.Raw)
	shaHex = hex.EncodeToString(sum[:])
	issuer = parsed.Issuer.CommonName
	if issuer == "" && len(parsed.Issuer.Organization) > 0 {
		issuer = parsed.Issuer.Organization[0]
	}
	commonName = parsed.Subject.CommonName
	sans = append([]string(nil), parsed.DNSNames...)
	for _, ip := range parsed.IPAddresses {
		if ipStr := ip.String(); ipStr != "" {
			sans = append(sans, ipStr)
		}
	}
	if len(sans) == 0 && commonName != "" {
		sans = []string{commonName}
	}
	notBefore = parsed.NotBefore
	notAfter = parsed.NotAfter
	daysLeft = int(time.Until(parsed.NotAfter).Hours() / 24)
	return shaHex, issuer, commonName, sans, notBefore, notAfter, daysLeft, nil
}

// ParseCertPEMMeta validates a PEM certificate chain and returns its leaf SHA-256 fingerprint, issuer, and expiry.
func ParseCertPEMMeta(certPEM []byte) (shaHex, issuer string, notAfter time.Time, daysLeft int, err error) {
	shaHex, issuer, _, _, _, notAfter, daysLeft, err = ParseCertFullMeta(certPEM)
	return shaHex, issuer, notAfter, daysLeft, err
}

// TLSConfig returns a production TLS 1.2+ config prioritizing hot-loaded custom/DB certs then CertMagic dynamic certs.
func (m *TLSManager) TLSConfig() *tls.Config {
	tlsCfg := m.magic.TLSConfig()
	tlsCfg.MinVersion = tls.VersionTLS12
	tlsCfg.CipherSuites = []uint16{
		tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
		tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	}
	tlsCfg.NextProtos = append([]string{"h2", "http/1.1"}, tlsCfg.NextProtos...)
	origGetCert := tlsCfg.GetCertificate
	tlsCfg.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if hello != nil {
			if c := m.matchCustomCert(hello.ServerName); c != nil {
				return c, nil
			}
		}
		if origGetCert != nil {
			return origGetCert(hello)
		}
		return nil, fmt.Errorf("no matching TLS certificate for %q", hello.ServerName)
	}
	return tlsCfg
}

func (m *TLSManager) isAllowedRedirectHost(rawHost string) bool {
	h := strings.ToLower(strings.TrimSpace(stripPort(rawHost)))
	if h == "" || strings.ContainsAny(h, "/\\@ \t\r\n") {
		return false
	}
	m.mu.Lock()
	for _, d := range m.domains {
		if d == h {
			m.mu.Unlock()
			return true
		}
	}
	m.mu.Unlock()
	if m.matchCustomCert(h) != nil {
		return true
	}
	return false
}

// HTTPChallengeHandler wraps an HTTP :80 redirect handler with CertMagic's active ACME HTTP-01 solver.
func (m *TLSManager) HTTPChallengeHandler() http.Handler {
	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.isAllowedRedirectHost(r.Host) {
			Silent404(w)
			return
		}
		cleanHost := strings.ToLower(strings.TrimSpace(stripPort(r.Host)))
		reqPath := r.URL.RequestURI()
		if !strings.HasPrefix(reqPath, "/") || strings.HasPrefix(reqPath, "//") {
			reqPath = "/"
		}
		target := "https://" + cleanHost + reqPath
		http.Redirect(w, r, target, http.StatusMovedPermanently)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/") {
			if acmeIssuer := m.activeIssuer.Load(); acmeIssuer != nil {
				acmeIssuer.HTTPChallengeHandler(redirect).ServeHTTP(w, r)
				return
			}
		}
		redirect.ServeHTTP(w, r)
	})
}
