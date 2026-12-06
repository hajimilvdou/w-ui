package gateway

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsIPLiteralHostIPv6AndPathTraversalRejected(t *testing.T) {
	ipCases := []string{
		"127.0.0.1",
		"127.0.0.1:8443",
		"203.0.113.10",
		"localhost",
		"localhost:8080",
		"[::1]:443",
		"[::1]",
		"::1",
		"[2001:db8::1]:8443",
		"2001:db8::1",
	}
	for _, h := range ipCases {
		if !isIPLiteralHost(h) {
			t.Errorf("isIPLiteralHost(%q) = false, want true", h)
		}
	}

	domainCases := []string{
		"example.com",
		"panel.example.com:8443",
		"sub-01.example.org",
	}
	for _, h := range domainCases {
		if isIPLiteralHost(h) {
			t.Errorf("isIPLiteralHost(%q) = true, want false", h)
		}
	}

	gw := NewGateway(&DomainConfig{
		AdminPath: "/w-secret",
		UserPath:  "/u-portal",
	}, Handlers{
		AdminStatic: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
		UserStatic: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
		ProbeStatic: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})

	req := httptest.NewRequest(http.MethodGet, "https://[2001:db8::1]:8443/w-secret/../../etc/passwd", nil)
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on traversal path, got %d", rec.Code)
	}

	// Valid TLS request over IPv6 literal must NOT emit HSTS header.
	req2 := httptest.NewRequest(http.MethodGet, "https://[2001:db8::1]:8443/w-secret/", nil)
	req2.TLS = &tls.ConnectionState{}
	rec2 := httptest.NewRecorder()
	gw.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid admin path, got %d", rec2.Code)
	}
	if hsts := rec2.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Fatalf("expected no HSTS header on IPv6 literal host, got %q", hsts)
	}

	// Valid TLS request over real domain SHOULD emit HSTS header.
	req3 := httptest.NewRequest(http.MethodGet, "https://panel.example.com/w-secret/", nil)
	req3.TLS = &tls.ConnectionState{}
	rec3 := httptest.NewRecorder()
	gw.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 on domain admin path, got %d", rec3.Code)
	}
	if hsts := rec3.Header().Get("Strict-Transport-Security"); hsts == "" {
		t.Fatal("expected HSTS header on HTTPS domain host")
	}
}
