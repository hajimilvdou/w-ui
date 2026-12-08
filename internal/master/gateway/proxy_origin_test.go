package gateway

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestWithTrustedHTTPSProxiesClientIPAndHTTPSOrigin(t *testing.T) {
	peers := map[netip.Addr]struct{}{
		netip.MustParseAddr("127.0.0.1"):  {},
		netip.MustParseAddr("172.18.0.2"): {},
	}

	var gotHTTPS bool
	var gotIP string
	var gotMissing bool

	handler := WithTrustedHTTPSProxies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHTTPS = RequestIsHTTPS(r)
		gotIP, gotMissing = RequestClientIP(r)
		w.WriteHeader(http.StatusOK)
	}), peers)

	// 1. Untrusted direct peer spoofing X-Forwarded-Proto & X-Forwarded-For -> ignored!
	req1 := httptest.NewRequest("GET", "/", nil)
	req1.RemoteAddr = "198.51.100.10:54321"
	req1.Header.Set("X-Forwarded-Proto", "https")
	req1.Header.Set("X-Forwarded-For", "127.0.0.1")
	handler.ServeHTTP(httptest.NewRecorder(), req1)
	if gotHTTPS || gotIP != "198.51.100.10" || gotMissing {
		t.Fatalf("untrusted peer spoof leaked: https=%v ip=%q missing=%v", gotHTTPS, gotIP, gotMissing)
	}

	// 2. Registered loopback reverse proxy with valid multi-hop XFF (skips trusted proxy 172.18.0.2 right-to-left).
	req2 := httptest.NewRequest("GET", "/", nil)
	req2.RemoteAddr = "127.0.0.1:41234"
	req2.Header.Set("X-Forwarded-Proto", "https")
	req2.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.55, 172.18.0.2")
	handler.ServeHTTP(httptest.NewRecorder(), req2)
	if !gotHTTPS || gotIP != "203.0.113.55" || gotMissing {
		t.Fatalf("trusted multi-hop XFF mismatch: https=%v ip=%q missing=%v", gotHTTPS, gotIP, gotMissing)
	}

	// 3. Registered container proxy missing XFF -> missingProxyClient=true (conservative shared bucket, NOT exempt!).
	req3 := httptest.NewRequest("GET", "/", nil)
	req3.RemoteAddr = "172.18.0.2:33221"
	req3.Header.Set("X-Forwarded-Proto", "https")
	handler.ServeHTTP(httptest.NewRecorder(), req3)
	if !gotHTTPS || gotIP != "172.18.0.2" || !gotMissing {
		t.Fatalf("trusted proxy missing XFF mismatch: https=%v ip=%q missing=%v", gotHTTPS, gotIP, gotMissing)
	}

	// 4. Registered proxy with malformed XFF entry -> fail closed (missingProxyClient=true).
	req4 := httptest.NewRequest("GET", "/", nil)
	req4.RemoteAddr = "127.0.0.1:33222"
	req4.Header.Set("X-Forwarded-Proto", "https")
	req4.Header.Set("X-Forwarded-For", "203.0.113.9, bogus-ip")
	handler.ServeHTTP(httptest.NewRecorder(), req4)
	if !gotHTTPS || gotIP != "127.0.0.1" || !gotMissing {
		t.Fatalf("malformed XFF should fail closed: https=%v ip=%q missing=%v", gotHTTPS, gotIP, gotMissing)
	}
}
