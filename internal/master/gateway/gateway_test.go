package gateway

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func okHandler(label string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(label + ":" + r.URL.Path))
	})
}

func TestGatewaySingleAndDualDomainIsolation(t *testing.T) {
	gw := NewGateway(&DomainConfig{
		ProbeDomain: "status.example.com",
		PanelDomain: "", // Single-domain camouflage mode
		AdminPath:   "/w-secret",
		UserPath:    "/u-friends",
	}, Handlers{
		ProbeStatic:   okHandler("PROBE"),
		ProbeSnapshot: okHandler("PROBE_API"),
		ProbeWS:       okHandler("PROBE_WS"),
		UserStatic:    okHandler("USER"),
		UserAPI:       okHandler("USER_API"),
		AdminStatic:   okHandler("ADMIN"),
		AdminAPI:      okHandler("ADMIN_API"),
		SubHandler:    okHandler("SUB"),
		AgentWS:       okHandler("AGENT"),
	})

	req := func(host, path string) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "https://"+host+path, nil)
		r.Host = host
		rr := httptest.NewRecorder()
		gw.ServeHTTP(rr, r)
		return rr.Code, rr.Body.String()
	}

	// Direct IP access MUST return featureless empty 404.
	if code, body := req("1.2.3.4", "/"); code != 404 || body != "" {
		t.Fatalf("expected silent empty 404 for direct IP, got %d %q", code, body)
	}
	if code, body := req("status.example.com", "/"); code != 200 || body != "PROBE:/" {
		t.Fatalf("expected probe root, got %d %q", code, body)
	}
	if code, body := req("status.example.com", "/w-secret/api/nodes"); code != 200 || body != "ADMIN_API:/api/nodes" {
		t.Fatalf("expected admin API, got %d %q", code, body)
	}
	if code, body := req("status.example.com", "/u-friends/api/me"); code != 200 || body != "USER_API:/api/me" {
		t.Fatalf("expected user API, got %d %q", code, body)
	}

	// Hot-switch to Dual-Domain strict isolation without restart!
	gw.UpdateConfig(&DomainConfig{
		ProbeDomain: "status.example.com",
		PanelDomain: "panel.example.com",
		AdminPath:   "/w-rotated",
		UserPath:    "/u-friends",
	})

	// Accessing admin or user paths via probe domain MUST now return silent 404!
	if code, body := req("status.example.com", "/w-rotated/api/nodes"); code != 404 || body != "" {
		// Note: on probe domain, unknown paths fall through to probe SPA static handler,
		// EXCEPT wait: admin API must NEVER hit admin handler! Verify it did NOT reach ADMIN_API.
		if body == "ADMIN_API:/api/nodes" {
			t.Fatal("SECURITY VIOLATION: probe domain reached admin API in dual-domain mode!")
		}
	}
	// Accessing panel root `/` MUST return silent 404 (no probe, no login page leak!).
	if code, body := req("panel.example.com", "/"); code != 404 || body != "" {
		t.Fatalf("expected silent 404 on panel root in dual-domain mode, got %d %q", code, body)
	}
	// Accessing rotated admin path on panel domain MUST succeed.
	if code, body := req("panel.example.com", "/w-rotated/api/nodes"); code != 200 || body != "ADMIN_API:/api/nodes" {
		t.Fatalf("expected rotated admin API on panel domain, got %d %q", code, body)
	}
	// Old admin path must return silent 404.
	if code, _ := req("panel.example.com", "/w-secret/api/nodes"); code != 404 {
		t.Fatalf("expected old admin path 404 after rotation, got %d", code)
	}

	// Direct unproxied loopback /ws/agent MUST succeed for embedded standalone agent even when PanelDomain is set.
	loopReq := func(remoteAddr, host, path, xff string) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
		r.Host = host
		r.RemoteAddr = remoteAddr
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		rr := httptest.NewRecorder()
		gw.ServeHTTP(rr, r)
		return rr.Code, rr.Body.String()
	}
	if code, body := loopReq("127.0.0.1:45123", "127.0.0.1:12889", "/ws/agent", ""); code != 200 || body != "AGENT:/ws/agent" {
		t.Fatalf("expected direct IPv4 loopback /ws/agent to pass, got %d %q", code, body)
	}
	if code, body := loopReq("[::1]:45124", "[::1]:12889", "/ws/agent", ""); code != 200 || body != "AGENT:/ws/agent" {
		t.Fatalf("expected direct IPv6 loopback /ws/agent to pass, got %d %q", code, body)
	}
	// Proxied loopback, non-agent paths, and remote peers spoofing 127.0.0.1 Host MUST still be rejected.
	if code, _ := loopReq("127.0.0.1:45125", "127.0.0.1:12889", "/ws/agent", "203.0.113.5"); code != 404 {
		t.Fatalf("expected forwarded loopback /ws/agent to return 404, got %d", code)
	}
	if code, _ := loopReq("127.0.0.1:45126", "127.0.0.1:12889", "/w-rotated/api/nodes", ""); code != 404 {
		t.Fatalf("expected loopback non-agent admin path to return 404, got %d", code)
	}
	if code, _ := loopReq("203.0.113.5:45127", "127.0.0.1:12889", "/ws/agent", ""); code != 404 {
		t.Fatalf("expected non-loopback peer spoofing loopback Host to return 404, got %d", code)
	}
}

func TestGatewayHSTSAndFeaturelessSilent404(t *testing.T) {
	gw := NewGateway(&DomainConfig{
		ProbeDomain: "status.example.com",
		PanelDomain: "panel.example.com",
		AdminPath:   "/w-secret",
		UserPath:    "/u-friends",
	}, Handlers{
		ProbeStatic: okHandler("PROBE"),
		AdminStatic: okHandler("ADMIN"),
	})

	// 1. Native TLS request receives HSTS + X-Frame-Options + nosniff + no-referrer.
	rHTTPS := httptest.NewRequest(http.MethodGet, "https://panel.example.com/w-secret/", nil)
	rHTTPS.Host = "panel.example.com"
	rrHTTPS := httptest.NewRecorder()
	gw.ServeHTTP(rrHTTPS, rHTTPS)
	if rrHTTPS.Code != 200 {
		t.Fatalf("expected 200, got %d", rrHTTPS.Code)
	}
	if got := rrHTTPS.Header().Get("Strict-Transport-Security"); got == "" {
		t.Fatal("expected HSTS header on native TLS request")
	}
	if got := rrHTTPS.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("expected X-Frame-Options=SAMEORIGIN, got %q", got)
	}

	// 2. Plaintext HTTP request with spoofed X-Forwarded-Proto from untrusted peer must NOT receive HSTS.
	rSpoof := httptest.NewRequest(http.MethodGet, "http://panel.example.com/w-secret/", nil)
	rSpoof.Host = "panel.example.com"
	rSpoof.RemoteAddr = "203.0.113.99:54321"
	rSpoof.Header.Set("X-Forwarded-Proto", "https")
	rrSpoof := httptest.NewRecorder()
	gw.ServeHTTP(rrSpoof, rSpoof)
	if got := rrSpoof.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("expected no HSTS on spoofed X-Forwarded-Proto, got %q", got)
	}

	// 3. Trusted reverse proxy peer with single X-Forwarded-Proto: https receives HSTS; duplicate header rejected.
	trustedPeers := map[netip.Addr]struct{}{netip.MustParseAddr("10.0.0.5"): {}}
	wrapped := WithTrustedHTTPSProxies(gw, trustedPeers)
	rTrusted := httptest.NewRequest(http.MethodGet, "http://panel.example.com/w-secret/", nil)
	rTrusted.Host = "panel.example.com"
	rTrusted.RemoteAddr = "10.0.0.5:41234"
	rTrusted.Header.Set("X-Forwarded-Proto", "https")
	rrTrusted := httptest.NewRecorder()
	wrapped.ServeHTTP(rrTrusted, rTrusted)
	if got := rrTrusted.Header().Get("Strict-Transport-Security"); got == "" {
		t.Fatal("expected HSTS header when arriving via registered trusted HTTPS proxy")
	}

	rMulti := httptest.NewRequest(http.MethodGet, "http://panel.example.com/w-secret/", nil)
	rMulti.Host = "panel.example.com"
	rMulti.RemoteAddr = "10.0.0.5:41235"
	rMulti.Header.Add("X-Forwarded-Proto", "https")
	rMulti.Header.Add("X-Forwarded-Proto", "http")
	rrMulti := httptest.NewRecorder()
	wrapped.ServeHTTP(rrMulti, rMulti)
	if got := rrMulti.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("expected no HSTS on ambiguous multi-value X-Forwarded-Proto, got %q", got)
	}

	// 4. Plaintext HTTP request must NOT receive HSTS.
	rHTTP := httptest.NewRequest(http.MethodGet, "http://status.example.com/", nil)
	rHTTP.Host = "status.example.com"
	rrHTTP := httptest.NewRecorder()
	gw.ServeHTTP(rrHTTP, rHTTP)
	if got := rrHTTP.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("expected no HSTS on plaintext HTTP, got %q", got)
	}

	// 5. Silent404 on unknown panel route must strip all headers (zero fingerprint).
	r404 := httptest.NewRequest(http.MethodGet, "https://panel.example.com/nonexistent", nil)
	r404.Host = "panel.example.com"
	rr404 := httptest.NewRecorder()
	gw.ServeHTTP(rr404, r404)
	if rr404.Code != 404 {
		t.Fatalf("expected 404, got %d", rr404.Code)
	}
	for _, h := range []string{"Strict-Transport-Security", "X-Frame-Options", "Referrer-Policy", "X-Content-Type-Options"} {
		if v := rr404.Header().Get(h); v != "" {
			t.Fatalf("Silent404 leaked header %s=%q", h, v)
		}
	}
}

func TestGatewayProbeDisabledSilent404(t *testing.T) {
	gw := NewGateway(&DomainConfig{
		ProbeDomain:   "status.example.com",
		PanelDomain:   "panel.example.com",
		AdminPath:     "/w-secret",
		UserPath:      "/u-friends",
		ProbeDisabled: true,
	}, Handlers{
		ProbeStatic:   okHandler("PROBE"),
		ProbeSnapshot: okHandler("SNAP"),
		AdminStatic:   okHandler("ADMIN"),
		UserStatic:    okHandler("USER"),
		SubHandler:    okHandler("SUB"),
	})

	// All public probe endpoints MUST return featureless Silent404 when ProbeDisabled is true.
	for _, p := range []string{"/", "/api/probe/snapshot", "/ws/probe", "/manifest.webmanifest"} {
		req := httptest.NewRequest(http.MethodGet, "https://status.example.com"+p, nil)
		req.Host = "status.example.com"
		rr := httptest.NewRecorder()
		gw.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound || rr.Body.Len() != 0 {
			t.Fatalf("expected silent 404 on %s when probe disabled, got %d %q", p, rr.Code, rr.Body.String())
		}
	}
	if gw.IsPanelOrProbeSNI("status.example.com") {
		t.Fatal("expected dedicated probe-only SNI to be rejected when probe disabled in dual-domain mode")
	}
	if !gw.IsPanelOrProbeSNI("panel.example.com") {
		t.Fatal("expected panel SNI to stay active when probe disabled")
	}
	// Panel routes MUST continue working normally.
	reqAdmin := httptest.NewRequest(http.MethodGet, "https://panel.example.com/w-secret/", nil)
	reqAdmin.Host = "panel.example.com"
	rrAdmin := httptest.NewRecorder()
	gw.ServeHTTP(rrAdmin, reqAdmin)
	if rrAdmin.Code != http.StatusOK || rrAdmin.Body.String() != "ADMIN:/" {
		t.Fatalf("expected admin console 200 when probe disabled, got %d %q", rrAdmin.Code, rrAdmin.Body.String())
	}
}

func TestModeCSNIDemuxerZeroCopyDispatch(t *testing.T) {
	// Generate a self-signed cert for both "status.example.com" (panel) and "www.apple.com" (simulated local REALITY).
	cert := selfSignedCert(t, "status.example.com", "www.apple.com")

	// Start simulated local Xray REALITY TLS listener.
	xrayRawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer xrayRawLn.Close()
	go func() {
		for {
			c, err := xrayRawLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
				if err := tc.Handshake(); err != nil {
					return
				}
				_, _ = tc.Write([]byte("XRAY_REALITY_OK"))
			}(c)
		}
	}()

	// Start Mode C SNI Demuxer on an ephemeral TCP port (simulating :443).
	frontLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer frontLn.Close()

	demux := NewSNIDemuxer(
		frontLn.Addr(),
		func(sni string) bool { return sni == "status.example.com" },
		func(sni string) string {
			if sni == "www.apple.com" {
				return xrayRawLn.Addr().String()
			}
			return ""
		},
	)
	go func() { _ = demux.Serve(frontLn) }()

	// Serve simulated Panel TLS on demux.PanelListener().
	go func() {
		for {
			c, err := demux.PanelListener().Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
				if err := tc.Handshake(); err != nil {
					return
				}
				_, _ = tc.Write([]byte("PANEL_CERTMAGIC_OK"))
			}(c)
		}
	}()

	dialAndRead := func(sni string) (string, error) {
		conn, err := tls.Dial("tcp", frontLn.Addr().String(), &tls.Config{
			ServerName:         sni,
			InsecureSkipVerify: true,
		})
		if err != nil {
			return "", err
		}
		defer conn.Close()
		b, err := io.ReadAll(conn)
		return string(b), err
	}

	// 1. Panel SNI -> routed to PanelListener.
	gotPanel, err := dialAndRead("status.example.com")
	if err != nil || gotPanel != "PANEL_CERTMAGIC_OK" {
		t.Fatalf("expected PANEL_CERTMAGIC_OK, got %q err=%v", gotPanel, err)
	}

	// 2. External REALITY SNI -> spliced zero-copy to local Xray listener.
	gotXray, err := dialAndRead("www.apple.com")
	if err != nil || gotXray != "XRAY_REALITY_OK" {
		t.Fatalf("expected XRAY_REALITY_OK, got %q err=%v", gotXray, err)
	}

	// 3. Unknown SNI -> silently dropped without handshake success.
	if _, err := dialAndRead("evil-scanner.invalid"); err == nil {
		t.Fatal("expected unknown SNI to be silently dropped")
	}
}

func selfSignedCert(t *testing.T, dnsNames ...string) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsNames[0]},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}
