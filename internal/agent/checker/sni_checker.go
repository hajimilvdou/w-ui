package checker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"
)

// Official Cloudflare IPv4 & IPv6 edge ranges (https://www.cloudflare.com/ips/).
// Stealing a Cloudflare-proxied domain for REALITY allows attackers to forge arbitrary
// HTTP Host headers on fallback connections and abuse the VPS as an open CF proxy!
var cloudflareCIDRs = mustParseCIDRs([]string{
	// IPv4
	"173.245.48.0/20",
	"103.21.244.0/22",
	"103.22.200.0/22",
	"103.31.4.0/22",
	"141.101.64.0/18",
	"108.162.192.0/18",
	"190.93.240.0/20",
	"188.114.96.0/20",
	"197.234.240.0/22",
	"198.41.128.0/17",
	"162.158.0.0/15",
	"104.16.0.0/13",
	"104.24.0.0/14",
	"172.64.0.0/13",
	"131.0.72.0/22",
	// IPv6
	"2400:cb00::/32",
	"2606:4700::/32",
	"2803:f800::/32",
	"2405:b500::/32",
	"2405:8100::/32",
	"2a06:98c0::/29",
	"2c0f:f248::/32",
})

func mustParseCIDRs(list []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// IsCloudflareIP reports whether ipStr belongs to any Cloudflare edge IPv4/IPv6 CIDR block.
func IsCloudflareIP(ipStr string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(ipStr))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, p := range cloudflareCIDRs {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func isCloudflareDomainSuffix(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, suf := range []string{"cloudflare.com", "cloudflare.net", "workers.dev", "pages.dev", "trycloudflare.com"} {
		if h == suf || strings.HasSuffix(h, "."+suf) {
			return true
		}
	}
	return false
}

func isAppleOrICloudHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, suf := range []string{"apple.com", "icloud.com", "mzstatic.com", "cdn-apple.com"} {
		if h == suf || strings.HasSuffix(h, "."+suf) {
			return true
		}
	}
	return false
}

func certIndicatesCloudflare(certs []*x509.Certificate) bool {
	for _, c := range certs {
		cn := strings.ToLower(c.Subject.CommonName)
		if strings.Contains(cn, "cloudflare") || strings.Contains(cn, "sni.cloudflaressl.com") {
			return true
		}
		for _, org := range c.Subject.Organization {
			if strings.Contains(strings.ToLower(org), "cloudflare") {
				return true
			}
		}
		for _, san := range c.DNSNames {
			s := strings.ToLower(san)
			if strings.Contains(s, "cloudflaressl.com") || s == "*.cloudflare.com" {
				return true
			}
		}
	}
	return false
}

// CDNRiskResult summarizes fast DNS-level CDN/Cloudflare safety check for a REALITY SNI domain.
type CDNRiskResult struct {
	Domain       string `json:"domain"`
	ResolvedIP   string `json:"resolved_ip,omitempty"`
	IsCloudflare bool   `json:"is_cloudflare"`
	CDNProvider  string `json:"cdn_provider,omitempty"`
	RiskLevel    string `json:"risk_level"` // safe | warn | danger
	Reason       string `json:"reason,omitempty"`
}

// CheckDomainCDNRisk performs a fast DNS lookup & suffix check (safe to run on Master API before saving an Inbound).
func CheckDomainCDNRisk(ctx context.Context, rawDomain string) CDNRiskResult {
	host := strings.ToLower(strings.TrimSpace(rawDomain))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	res, _ := resolveTarget(ctx, host)
	return res
}

// --- 检查全部 A/AAAA，拨号复用同一组公网地址，避免解析失败被算作通过 ---
func resolveTarget(ctx context.Context, host string) (CDNRiskResult, []netip.Addr) {
	if isCloudflareDomainSuffix(host) || IsCloudflareIP(host) {
		return classifyTarget(host, nil), nil
	}
	lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(lookup, "ip", host)
	if err != nil {
		ips = nil
	}
	return classifyTarget(host, ips), ips
}

func classifyTarget(host string, ips []netip.Addr) CDNRiskResult {
	r := CDNRiskResult{Domain: host, RiskLevel: "safe"}
	r.IsCloudflare = isCloudflareDomainSuffix(host) || IsCloudflareIP(host)
	for _, ip := range ips {
		if IsCloudflareIP(ip.String()) {
			r.IsCloudflare = true
			r.ResolvedIP = ip.String()
			break
		}
		if !PublicEndpoint(ip) {
			r.RiskLevel = "unknown"
			r.Reason = "解析包含非公网地址，未验证"
		}
		if r.ResolvedIP == "" {
			r.ResolvedIP = ip.String()
		}
	}
	if r.IsCloudflare {
		r.CDNProvider = "Cloudflare"
		r.RiskLevel = "danger"
		r.Reason = "检测到 Cloudflare 网络，作为 REALITY 回落目标存在流量滥用风险"
	} else if len(ips) == 0 {
		r.RiskLevel = "unknown"
		r.Reason = "DNS 解析失败，域名风险未验证"
	} else if r.RiskLevel == "safe" {
		switch {
		case isAppleOrICloudHost(host):
			r.CDNProvider = "Apple"
		case strings.HasSuffix(host, ".cloudfront.net"):
			r.CDNProvider = "CloudFront"
		case strings.HasSuffix(host, ".fastly.net"):
			r.CDNProvider = "Fastly"
		case strings.HasSuffix(host, ".akamaiedge.net"):
			r.CDNProvider = "Akamai"
		}
		if r.CDNProvider != "" {
			r.RiskLevel = "warn"
			r.Reason = "识别到 " + r.CDNProvider + " 托管域名，请核对回落风险"
		}
	}
	return r
}

// PublicEndpoint 仅允许对公网单播地址进行诊断。
func PublicEndpoint(ip netip.Addr) bool {
	ip = ip.Unmap()
	return isPublicRoutableAddr(ip) && (!ip.Is4() || ip.As4()[0] != 0 && ip.As4()[0] < 240) && (!ip.Is6() || ip.As16()[0]>>5 == 1)
}

// SNICheckResult summarizes whether a candidate domain is suitable as a VLESS+REALITY camouflage target.
type SNICheckResult struct {
	Domain         string `json:"domain"`
	ResolvedIP     string `json:"resolved_ip,omitempty"`
	Reachable      bool   `json:"reachable"`
	TLS13          bool   `json:"tls13"`
	H2             bool   `json:"h2"`
	CertChainBytes int    `json:"cert_chain_bytes"`
	CipherSuite    string `json:"cipher_suite,omitempty"`
	RTTMs          int64  `json:"rtt_ms"`
	IsCloudflare   bool   `json:"is_cloudflare"`
	CDNProvider    string `json:"cdn_provider,omitempty"`
	RiskLevel      string `json:"risk_level"`  // safe | warn | danger
	Recommended    bool   `json:"recommended"` // TLS 1.3 + H2 + Non-CF + CertChain <= 5200B DER
	Warning        string `json:"warning,omitempty"`
	Error          string `json:"error,omitempty"`
}

// CheckRealitySNI dials domain:443 with TLS 1.3 + ALPN h2/http1.1 and verifies REALITY suitability,
// checking TLS 1.3, HTTP/2, Cloudflare CDN traffic-theft risk, and xtls/reality's 8192B cert-record limit.
func CheckRealitySNI(ctx context.Context, domain string, timeout time.Duration) SNICheckResult {
	domain = strings.TrimSpace(strings.ToLower(domain))
	res := SNICheckResult{Domain: domain, RiskLevel: "safe"}
	if domain == "" {
		res.Error = "empty domain"
		res.RiskLevel = "warn"
		return res
	}
	if timeout <= 0 {
		timeout = 4 * time.Second
	}

	host := domain
	port := "443"
	if h, p, err := net.SplitHostPort(domain); err == nil {
		host, port = h, p
		res.Domain = host
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	risk, ips := resolveTarget(ctx, host)
	res.IsCloudflare, res.CDNProvider, res.RiskLevel, res.Warning, res.ResolvedIP = risk.IsCloudflare, risk.CDNProvider, risk.RiskLevel, risk.Reason, risk.ResolvedIP
	if risk.IsCloudflare || risk.RiskLevel == "unknown" {
		return res
	}
	dialer := net.Dialer{}
	start := time.Now()
	var rawConn net.Conn
	for i, ip := range ips {
		left, _ := ctx.Deadline()
		part, stop := context.WithTimeout(ctx, time.Until(left)/time.Duration(len(ips)-i))
		conn, err := dialer.DialContext(part, "tcp", net.JoinHostPort(ip.String(), port))
		stop()
		if err == nil {
			rawConn = conn
			res.ResolvedIP = ip.String()
			break
		}
	}
	if rawConn == nil {
		res.Error = "目标连接失败，请检查域名与端口"
		res.RiskLevel = "warn"
		return res
	}
	defer rawConn.Close()

	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2", "http/1.1"},
	})
	_ = tlsConn.SetDeadline(time.Now().Add(timeout))
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		res.Error = fmt.Sprintf("tls handshake failed: %v", err)
		res.RiskLevel = "warn"
		return res
	}
	res.RTTMs = time.Since(start).Milliseconds()
	res.Reachable = true

	st := tlsConn.ConnectionState()
	res.TLS13 = st.Version == tls.VersionTLS13
	res.H2 = st.NegotiatedProtocol == "h2"
	res.CipherSuite = tls.CipherSuiteName(st.CipherSuite)
	for _, cert := range st.PeerCertificates {
		res.CertChainBytes += len(cert.Raw)
	}
	if certIndicatesCloudflare(st.PeerCertificates) {
		res.IsCloudflare = true
		res.CDNProvider = "Cloudflare"
	}

	switch {
	case res.IsCloudflare:
		res.RiskLevel = "danger"
		res.Recommended = false
		res.Warning = fmt.Sprintf("高危：目标受 Cloudflare CDN 保护 (%s)，易被恶意伪造 Host 头偷跑流量！严禁作为 REALITY SNI", res.ResolvedIP)
	case !res.TLS13:
		res.RiskLevel = "warn"
		res.Warning = "目标不支持 TLS 1.3（REALITY 强依赖 TLS 1.3）"
	case !res.H2:
		res.RiskLevel = "warn"
		res.Warning = "目标未协商 HTTP/2 (ALPN h2)，不推荐用于 REALITY"
	case res.CertChainBytes > 5200:
		res.RiskLevel = "warn"
		res.Warning = fmt.Sprintf("证书链过大 (%dB DER > 5200B 安全上限)，易触发 REALITY 8192B 握手记录超限导致连不上", res.CertChainBytes)
	case risk.RiskLevel == "warn":
		res.Warning = risk.Reason
	case res.RTTMs > 120:
		res.RiskLevel = "warn"
		res.Warning = fmt.Sprintf("握手延迟偏高 (%dms)，建议优先选择与当前 VPS 延迟更低的目标", res.RTTMs)
		res.Recommended = true
	default:
		res.RiskLevel = "safe"
		res.Recommended = true
	}
	return res
}

// CheckBatch probes multiple candidate domains concurrently and sorts recommended lowest-RTT targets first,
// pushing Cloudflare high-risk domains to the end.
func CheckBatch(ctx context.Context, domains []string, timeout time.Duration) []SNICheckResult {
	// Deduplicate while preserving order
	uniq := make([]string, 0, len(domains))
	seen := make(map[string]struct{}, len(domains))
	for _, d := range domains {
		k := strings.ToLower(strings.TrimSpace(d))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		uniq = append(uniq, k)
	}

	out := make([]SNICheckResult, len(uniq))
	var workers sync.WaitGroup
	jobs := make(chan int, len(uniq))
	for i := range uniq {
		jobs <- i
	}
	close(jobs)
	for range min(len(uniq), 6) {
		workers.Go(func() {
			for i := range jobs {
				out[i] = CheckRealitySNI(ctx, uniq[i], timeout)
			}
		})
	}
	workers.Wait()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsCloudflare != out[j].IsCloudflare {
			return !out[i].IsCloudflare
		}
		if out[i].Recommended != out[j].Recommended {
			return out[i].Recommended
		}
		if out[i].Reachable != out[j].Reachable {
			return out[i].Reachable
		}
		return out[i].RTTMs < out[j].RTTMs
	})
	return out
}

// DualStackProbeResult reports actual IPv4 and IPv6 egress reachability from the VPS.
type DualStackProbeResult struct {
	HasIPv4 bool  `json:"has_ipv4"`
	HasIPv6 bool  `json:"has_ipv6"`
	V4RTTMs int64 `json:"v4_rtt_ms"`
	V6RTTMs int64 `json:"v6_rtt_ms"`
}

// ProbeDualStackEgress checks real tcp4 and tcp6 connectivity from the VPS to guide Entry/Exit IP policies.
func ProbeDualStackEgress(ctx context.Context, timeout time.Duration) DualStackProbeResult {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	probeAny := func(network string, addrs []string) (bool, int64) {
		perAttempt := timeout / time.Duration(len(addrs))
		if perAttempt < 800*time.Millisecond {
			perAttempt = 800 * time.Millisecond
		}
		for _, addr := range addrs {
			d := &net.Dialer{Timeout: perAttempt}
			start := time.Now()
			c, err := d.DialContext(ctx, network, addr)
			if err == nil {
				_ = c.Close()
				return true, time.Since(start).Milliseconds()
			}
		}
		return false, -1
	}

	var res DualStackProbeResult
	done := make(chan struct{}, 2)
	go func() {
		res.HasIPv4, res.V4RTTMs = probeAny("tcp4", []string{"1.1.1.1:443", "8.8.8.8:443", "223.5.5.5:443"})
		done <- struct{}{}
	}()
	go func() {
		res.HasIPv6, res.V6RTTMs = probeAny("tcp6", []string{"[2606:4700:4700::1111]:443", "[2001:4860:4860::8888]:443", "[2400:3200::1]:443"})
		done <- struct{}{}
	}()
	<-done
	<-done
	return res
}
