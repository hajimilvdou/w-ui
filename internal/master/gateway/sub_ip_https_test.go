package gateway

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func generateTestIPCertPEM(t *testing.T, ip net.IP, validFor time.Duration) (certPEM, keyPEM string, pool *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: ip.String()},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(validFor),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{ip},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyBytes := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	pool = x509.NewCertPool()
	pool.AppendCertsFromPEM(certBytes)
	return string(certBytes), string(keyBytes), pool
}

func TestParseCertFullMetaExtractsIPSAN(t *testing.T) {
	certPEM, _, _ := generateTestIPCertPEM(t, net.ParseIP("203.0.113.42"), 160*time.Hour)
	_, _, _, sans, _, notAfter, _, err := ParseCertFullMeta([]byte(certPEM))
	if err != nil {
		t.Fatalf("ParseCertFullMeta failed: %v", err)
	}
	found := false
	for _, s := range sans {
		if s == "203.0.113.42" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected IP SAN 203.0.113.42 in sans=%v", sans)
	}
	if time.Until(notAfter) < 150*time.Hour {
		t.Fatalf("unexpected short expiry: %v", notAfter)
	}
}

func TestSubIPHTTPSDemuxSamePortGatewayAndNoHSTSOnIP(t *testing.T) {
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gw := NewGateway(&DomainConfig{
		AdminPath: "/w-admin",
		UserPath:  "/u-box",
	}, Handlers{
		SubHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("SUB_OK:" + r.URL.Path))
		}),
		AdminStatic: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ADMIN_OK:" + r.URL.Path))
		}),
		ProbeStatic: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("PROBE_OK"))
				return
			}
			Silent404(w)
		}),
	})

	demux := NewSubIPHTTPSDemux(rawLn, gw)
	demux.Start()
	httpSrv := &http.Server{Handler: gw, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = httpSrv.Serve(demux.HTTPListener()) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		demux.Shutdown(ctx)
	}()

	addr := rawLn.Addr().String()

	// 1. Plain HTTP works before any IP certificate is loaded.
	resp, err := http.Get("http://" + addr + "/w-admin/")
	if err != nil {
		t.Fatalf("plain HTTP failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(body), "ADMIN_OK:") {
		t.Fatalf("unexpected plain HTTP response: status=%d body=%q", resp.StatusCode, string(body))
	}

	// 2. Load IP cert for 127.0.0.1 and verify strict CA verification over bare-IP HTTPS.
	certPEM, keyPEM, pool := generateTestIPCertPEM(t, net.ParseIP("127.0.0.1"), 160*time.Hour)
	if err := demux.SetCertificate(certPEM, keyPEM); err != nil {
		t.Fatalf("SetCertificate failed: %v", err)
	}
	if !demux.IsActive() {
		t.Fatalf("expected demux.IsActive() == true")
	}

	httpsClient := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:    pool,
				MinVersion: tls.VersionTLS12,
			},
		},
	}

	// 2a. /s/<token> over bare-IP HTTPS succeeds with real X.509 IP SAN verification & NO HSTS on bare IP.
	sResp, err := httpsClient.Get("https://" + addr + "/s/abcdef1234567890")
	if err != nil {
		t.Fatalf("HTTPS /s/<token> failed: %v", err)
	}
	sBody, _ := io.ReadAll(sResp.Body)
	_ = sResp.Body.Close()
	if sResp.StatusCode != http.StatusOK || string(sBody) != "SUB_OK:/s/abcdef1234567890" {
		t.Fatalf("unexpected HTTPS /s/ response: status=%d body=%q", sResp.StatusCode, string(sBody))
	}
	if hsts := sResp.Header.Get("Strict-Transport-Security"); hsts != "" {
		t.Fatalf("expected no HSTS header on bare-IP HTTPS, got %q", hsts)
	}

	// 2b. Browser-upgraded Admin Console over bare-IP HTTPS also works seamlessly (zero 404 lockout!).
	aResp, err := httpsClient.Get("https://" + addr + "/w-admin/")
	if err != nil {
		t.Fatalf("HTTPS /w-admin/ failed: %v", err)
	}
	aBody, _ := io.ReadAll(aResp.Body)
	_ = aResp.Body.Close()
	if aResp.StatusCode != http.StatusOK || !strings.HasPrefix(string(aBody), "ADMIN_OK:") {
		t.Fatalf("expected Admin Console over bare-IP HTTPS to work, got status=%d body=%q", aResp.StatusCode, string(aBody))
	}

	// 2c. Unknown paths still return empty Silent404.
	uResp, err := httpsClient.Get("https://" + addr + "/nonexistent-secret-probe")
	if err != nil {
		t.Fatalf("HTTPS unknown path transport error: %v", err)
	}
	uBody, _ := io.ReadAll(uResp.Body)
	_ = uResp.Body.Close()
	if uResp.StatusCode != http.StatusNotFound || len(uBody) != 0 {
		t.Fatalf("expected empty Silent404 on unknown path, got status=%d body=%q", uResp.StatusCode, string(uBody))
	}

	// 3. Clearing certificate immediately disables IP-TLS while plain HTTP continues working cleanly.
	demux.ClearCertificate()
	if demux.IsActive() {
		t.Fatalf("expected demux.IsActive() == false after ClearCertificate")
	}
	httpsClient.CloseIdleConnections()
	if _, err := httpsClient.Get("https://" + addr + "/s/abcdef1234567890"); err == nil {
		t.Fatalf("expected TLS connection to fail after ClearCertificate")
	}

	resp2, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatalf("plain HTTP after ClearCertificate failed: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || string(body2) != "PROBE_OK" {
		t.Fatalf("unexpected plain HTTP response after ClearCertificate: status=%d body=%q", resp2.StatusCode, string(body2))
	}
}

func TestOfflineIPCertValidation(t *testing.T) {
	addr := net.ParseIP("2001:db8::11")
	certPEM, keyPEM, _ := generateTestIPCertPEM(t, addr, time.Hour)
	if _, err := ParseIPCertificate(certPEM, keyPEM, net.ParseIP("2001:db8::12")); err == nil {
		t.Fatal("接受了其他 IP 的证书")
	}
	cert, err := ParseIPCertificate(certPEM, keyPEM, addr)
	if err != nil {
		t.Fatal(err)
	}
	start := cert.pair.Leaf.NotBefore
	if cert.validAt(start.Add(-time.Second)) || !cert.validAt(start) || cert.validAt(cert.NotAfter()) {
		t.Fatal("证书生效或过期边界错误")
	}
	demux := &SubIPHTTPSDemux{}
	demux.ActivateCertificate(cert)
	_, otherKey, _ := generateTestIPCertPEM(t, addr, time.Hour)
	if err := demux.SetCertificate(certPEM, otherKey); err == nil {
		t.Fatal("接受了不匹配的私钥")
	}
	get := demux.tlsConfig().GetCertificate
	if current, err := get(nil); err != nil || current != &cert.pair {
		t.Fatal("更新失败后原有证书被替换")
	}
	demux.ClearCertificate()
	if current, err := get(nil); err == nil || current != nil {
		t.Fatal("停用后 TLS 仍返回证书")
	}
}

func TestSubIPHTTPSDemuxAutoRedirect307(t *testing.T) {
	demux := &SubIPHTTPSDemux{}
	pubIP := "203.0.113.99"
	certPEM, keyPEM, _ := generateTestIPCertPEM(t, net.ParseIP(pubIP), 160*time.Hour)
	if err := demux.SetCertificate(certPEM, keyPEM); err != nil {
		t.Fatalf("SetCertificate: %v", err)
	}

	wrapped := demux.WrapHTTPWithRedirect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), func(r *http.Request) bool {
		return strings.HasPrefix(r.URL.Path, "/s/") && r.URL.Query().Get("force") == "1"
	})

	// 1. Plain HTTP browser request targeting the active public IP -> 307 Temporary Redirect to https://
	rec := newHTTPTestRecorder()
	req, _ := http.NewRequest(http.MethodGet, "http://"+pubIP+":39889/w-admin/?x=1", nil)
	wrapped.ServeHTTP(rec, req)
	if rec.statusCode != http.StatusTemporaryRedirect || rec.header.Get("Location") != "https://"+pubIP+":39889/w-admin/?x=1" {
		t.Fatalf("expected 307 redirect to https, got status=%d loc=%q", rec.statusCode, rec.header.Get("Location"))
	}

	// 2. Agent WebSocket / install script / loopback / skipRedirect / crafted Host injection MUST NOT redirect!
	for _, tc := range []struct {
		url  string
		host string
	}{
		{url: "http://" + pubIP + ":39889/ws/agent"},
		{url: "http://" + pubIP + ":39889/scripts/install-agent.sh"},
		{url: "http://127.0.0.1:39889/w-admin/"},
		{url: "http://" + pubIP + ":39889/s/tok?force=1"},
		{url: "http://" + pubIP + ":39889/w-admin/", host: pubIP + ":39889@evil.com"},
		{url: "http://" + pubIP + ":39889/w-admin/", host: pubIP + "@evil.com"},
		{url: "http://" + pubIP + ":39889/w-admin/", host: pubIP + ":notaport"},
		{url: "http://" + pubIP + ":39889/w-admin/", host: "evil.com:39889"},
	} {
		r2 := newHTTPTestRecorder()
		q2, _ := http.NewRequest(http.MethodGet, tc.url, nil)
		if tc.host != "" {
			q2.Host = tc.host
		}
		wrapped.ServeHTTP(r2, q2)
		if r2.statusCode != http.StatusOK {
			t.Fatalf("expected no redirect (200) for url=%s host=%q, got %d (loc=%q)", tc.url, tc.host, r2.statusCode, r2.header.Get("Location"))
		}
	}

	// 2b. Legitimate IPv6 public IP certificate redirects with canonical bracketed IPv6 host.
	v6IP := "2001:db8::9"
	v6Cert, v6Key, _ := generateTestIPCertPEM(t, net.ParseIP(v6IP), 160*time.Hour)
	if err := demux.SetCertificate(v6Cert, v6Key); err != nil {
		t.Fatalf("SetCertificate IPv6: %v", err)
	}
	rv6 := newHTTPTestRecorder()
	qv6, _ := http.NewRequest(http.MethodGet, "http://["+v6IP+"]:39889/w-admin/", nil)
	wrapped.ServeHTTP(rv6, qv6)
	if rv6.statusCode != http.StatusTemporaryRedirect || rv6.header.Get("Location") != "https://["+v6IP+"]:39889/w-admin/" {
		t.Fatalf("expected IPv6 307 redirect, got status=%d loc=%q", rv6.statusCode, rv6.header.Get("Location"))
	}

	// 3. Clearing certificate immediately stops redirecting so HTTP fallback stays usable.
	demux.ClearCertificate()
	r3 := newHTTPTestRecorder()
	q3, _ := http.NewRequest(http.MethodGet, "http://"+pubIP+":39889/w-admin/", nil)
	wrapped.ServeHTTP(r3, q3)
	if r3.statusCode != http.StatusOK {
		t.Fatalf("expected 200 after ClearCertificate, got %d", r3.statusCode)
	}
}

func TestSubIPHTTPSDemuxExpiredCertNeverLocksOut(t *testing.T) {
	synctest.Test(t, checkIPCertExpiry)
}

func checkIPCertExpiry(t *testing.T) {
	demux := &SubIPHTTPSDemux{}
	pubIP := "203.0.113.55"

	// Already-expired cert must be rejected by SetCertificate.
	expCert, expKey, _ := generateTestIPCertPEM(t, net.ParseIP(pubIP), -1*time.Minute)
	if err := demux.SetCertificate(expCert, expKey); err == nil {
		t.Fatalf("expected SetCertificate to reject already-expired cert")
	}

	// Valid cert that expires after 1 second must stop redirecting automatically once expired.
	shortCert, shortKey, _ := generateTestIPCertPEM(t, net.ParseIP(pubIP), 1*time.Second)
	if err := demux.SetCertificate(shortCert, shortKey); err != nil {
		t.Fatalf("SetCertificate short: %v", err)
	}
	if !demux.IsActive() {
		t.Fatalf("expected IsActive() == true before expiry")
	}
	req, _ := http.NewRequest(http.MethodGet, "http://"+pubIP+":39889/w-admin/", nil)
	if !demux.ShouldRedirectHTTPToHTTPS(req) {
		t.Fatalf("expected redirect while cert valid")
	}

	// --- 使用虚拟时间跨过证书有效期，运行时没有独立的到期时间副本 ---
	time.Sleep(time.Second)
	if demux.IsActive() || demux.ShouldRedirectHTTPToHTTPS(req) {
		t.Fatal("到期后仍在启用 IP HTTPS 或重定向")
	}
	if cert, err := demux.tlsConfig().GetCertificate(nil); err == nil || cert != nil {
		t.Fatal("TLS 仍返回已过期的证书")
	}
}

type simpleRecorder struct {
	header     http.Header
	statusCode int
}

func newHTTPTestRecorder() *simpleRecorder {
	return &simpleRecorder{header: make(http.Header), statusCode: http.StatusOK}
}

func (r *simpleRecorder) Header() http.Header         { return r.header }
func (r *simpleRecorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *simpleRecorder) WriteHeader(code int)        { r.statusCode = code }
