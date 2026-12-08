package gateway_test

import (
	"archive/zip"
	"bytes"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/skin"
)

func buildZipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestZipSkinOriginIsolationAndBrowserAPIGuard(t *testing.T) {
	skinMgr, err := skin.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	zipSkin, err := skinMgr.InstallZip("ZipProbe", buildZipBytes(t, map[string]string{
		"index.html": "<html>ZIP_SKIN_EXEC</html>",
	}))
	if err != nil {
		t.Fatal(err)
	}
	cssSkin, err := skinMgr.InstallCSS([]byte("body{background:#222;}"))
	if err != nil {
		t.Fatal(err)
	}

	builtInProbe := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("BUILTIN_PROBE_PAGE"))
	})
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	gw := gateway.NewGateway(&gateway.DomainConfig{
		ProbeDomain:   "panel.example.com",
		PanelDomain:   "", // Single-domain mode
		AdminPath:     "/w-admin",
		UserPath:      "/u-box",
		ProbeDisabled: false,
	}, gateway.Handlers{})
	gw.SetHandlers(gateway.Handlers{
		ProbeStatic:   skinMgr.WrapStaticHandler(builtInProbe, gw.IsIsolatedProbeHost),
		ProbeSnapshot: okHandler,
		ProbeWS:       okHandler,
		AdminAPI:      okHandler,
		UserAPI:       okHandler,
	})

	// 1. Single-domain mode: ZIP skin MUST fall back to built-in probe UI!
	skinMgr.Activate(zipSkin)
	recSingle := httptest.NewRecorder()
	reqSingle := httptest.NewRequest(http.MethodGet, "https://panel.example.com/", nil)
	reqSingle.Host = "panel.example.com"
	gw.ServeHTTP(recSingle, reqSingle)
	if recSingle.Code != http.StatusOK || recSingle.Body.String() != "BUILTIN_PROBE_PAGE" {
		t.Fatalf("single-domain ZIP skin must fall back to built-in UI, got %d %q", recSingle.Code, recSingle.Body.String())
	}

	// Same-domain explicit (ProbeDomain == PanelDomain): ZIP skin ALSO falls back.
	gw.UpdateConfig(&gateway.DomainConfig{
		ProbeDomain:   "panel.example.com",
		PanelDomain:   "panel.example.com",
		AdminPath:     "/w-admin",
		UserPath:      "/u-box",
		ProbeDisabled: false,
	})
	recSame := httptest.NewRecorder()
	gw.ServeHTTP(recSame, reqSingle)
	if recSame.Body.String() != "BUILTIN_PROBE_PAGE" {
		t.Fatalf("same-domain ZIP skin must fall back to built-in UI, got %q", recSame.Body.String())
	}

	// Single-domain CSS skin MUST still work on /custom-skin.css!
	skinMgr.Activate(cssSkin)
	recCSS := httptest.NewRecorder()
	reqCSS := httptest.NewRequest(http.MethodGet, "https://panel.example.com/custom-skin.css", nil)
	reqCSS.Host = "panel.example.com"
	gw.ServeHTTP(recCSS, reqCSS)
	if recCSS.Code != http.StatusOK || !strings.Contains(recCSS.Body.String(), "#222") {
		t.Fatalf("CSS skin must still work on single-domain, got %d %q", recCSS.Code, recCSS.Body.String())
	}

	// 2. Dual-domain isolated probe host: ZIP skin IS served on status.example.com!
	skinMgr.Activate(zipSkin)
	gw.UpdateConfig(&gateway.DomainConfig{
		ProbeDomain:   "status.example.com",
		PanelDomain:   "panel.example.com",
		AdminPath:     "/w-admin",
		UserPath:      "/u-box",
		ProbeDisabled: false,
	})
	recDual := httptest.NewRecorder()
	reqDual := httptest.NewRequest(http.MethodGet, "https://status.example.com/", nil)
	reqDual.Host = "status.example.com"
	gw.ServeHTTP(recDual, reqDual)
	if recDual.Code != http.StatusOK || !strings.Contains(recDual.Body.String(), "ZIP_SKIN_EXEC") {
		t.Fatalf("dual-domain isolated probe host should serve ZIP skin, got %d %q", recDual.Code, recDual.Body.String())
	}
	// Dedicated probe API & WS remain accessible on status.example.com.
	for _, p := range []string{"/api/probe/snapshot", "/ws/probe"} {
		recP := httptest.NewRecorder()
		reqP := httptest.NewRequest(http.MethodGet, "https://status.example.com"+p, nil)
		reqP.Host = "status.example.com"
		reqP.Header.Set("Origin", "https://status.example.com")
		if p == "/ws/probe" {
			reqP.Header.Set("Upgrade", "websocket")
		}
		gw.ServeHTTP(recP, reqP)
		if recP.Code != http.StatusOK {
			t.Fatalf("expected 200 on probe endpoint %s, got %d", p, recP.Code)
		}
	}

	// 3. Browser origin & fetch-site checks on Admin and User APIs (including trusted reverse proxy & WS upgrades).
	trustedGW := gateway.WithTrustedHTTPSProxies(gw, map[netip.Addr]struct{}{netip.MustParseAddr("127.0.0.1"): {}})
	cases := []struct {
		name      string
		method    string
		path      string
		tls       bool
		xfp       string
		origin    string
		fetchSite string
		upgrade   string
		wantCode  int
	}{
		{name: "non-browser POST no origin", method: http.MethodPost, path: "/w-admin/api/users", tls: true, wantCode: http.StatusOK},
		{name: "same-origin HTTPS POST", method: http.MethodPost, path: "/w-admin/api/users", tls: true, origin: "https://panel.example.com", wantCode: http.StatusOK},
		{name: "same-origin trusted proxy HTTPS POST", method: http.MethodPost, path: "/u-box/api/me/password", xfp: "https", origin: "https://panel.example.com", wantCode: http.StatusOK},
		{name: "cross-subdomain POST from probe origin rejected", method: http.MethodPost, path: "/w-admin/api/users", tls: true, origin: "https://status.example.com", wantCode: http.StatusNotFound},
		{name: "null origin POST rejected", method: http.MethodPost, path: "/u-box/api/me/password", tls: true, origin: "null", wantCode: http.StatusNotFound},
		{name: "scheme mismatch POST rejected", method: http.MethodPost, path: "/w-admin/api/users", tls: true, origin: "http://panel.example.com", wantCode: http.StatusNotFound},
		{name: "port mismatch POST rejected", method: http.MethodPost, path: "/w-admin/api/users", tls: true, origin: "https://panel.example.com:8443", wantCode: http.StatusNotFound},
		{name: "Sec-Fetch-Site same-site without Origin rejected", method: http.MethodPost, path: "/w-admin/api/users", tls: true, fetchSite: "same-site", wantCode: http.StatusNotFound},
		{name: "Sec-Fetch-Site cross-site without Origin rejected", method: http.MethodDelete, path: "/w-admin/api/users/1", tls: true, fetchSite: "cross-site", wantCode: http.StatusNotFound},
		{name: "Sec-Fetch-Site same-origin without Origin allowed", method: http.MethodPost, path: "/w-admin/api/users", tls: true, fetchSite: "same-origin", wantCode: http.StatusOK},
		{name: "cross-origin WS upgrade on admin API rejected", method: http.MethodGet, path: "/w-admin/api/ws", tls: true, origin: "https://status.example.com", upgrade: "websocket", wantCode: http.StatusNotFound},
		{name: "same-origin WS upgrade on admin API allowed", method: http.MethodGet, path: "/w-admin/api/ws", tls: true, origin: "https://panel.example.com", upgrade: "websocket", wantCode: http.StatusOK},
		{name: "plain GET without WS upgrade allowed", method: http.MethodGet, path: "/w-admin/api/users", tls: true, origin: "https://status.example.com", wantCode: http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "http://panel.example.com"+tc.path, nil)
			req.Host = "panel.example.com"
			req.RemoteAddr = "127.0.0.1:45678"
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			if tc.xfp != "" {
				req.Header.Set("X-Forwarded-Proto", tc.xfp)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			if tc.upgrade != "" {
				req.Header.Set("Upgrade", tc.upgrade)
			}
			trustedGW.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("got HTTP %d, want %d", rec.Code, tc.wantCode)
			}
		})
	}
}

func TestHTTPSRuntimeStartAndPersistRestoresPreviousListenerOnFailure(t *testing.T) {
	tlsMgr, err := gateway.NewTLSManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gw := gateway.NewGateway(&gateway.DomainConfig{
		ProbeDomain: "panel.example.com",
		AdminPath:   "/w-admin",
	}, gateway.Handlers{})

	rt := gateway.NewHTTPSRuntime(gw, tlsMgr, nil, "127.0.0.1:0", "", "127.0.0.1:12889")
	defer rt.Stop()

	// 1. Start initial listener on an ephemeral loopback port.
	if err := rt.Start("mode_a", "127.0.0.1:0", ""); err != nil {
		t.Fatalf("initial Start failed: %v", err)
	}
	st1 := rt.Status("mode_a", "", []string{"panel.example.com"}, false, "")
	if !st1.Active || st1.HTTPSAddr == "" {
		t.Fatalf("expected active HTTPSRuntime, got %+v", st1)
	}
	origAddr := st1.HTTPSAddr

	// 2. Occupy another port and attempt StartAndPersist -> must fail and restore origAddr!
	busyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busyLn.Close() }()
	busyAddr := busyLn.Addr().String()

	persistCalled := false
	if err := rt.StartAndPersist("mode_a", busyAddr, "", func() error {
		persistCalled = true
		return nil
	}); err == nil {
		t.Fatal("expected StartAndPersist failure on occupied port")
	}
	if persistCalled {
		t.Fatal("persist callback must not run when bind fails")
	}
	st2 := rt.Status("mode_a", "", []string{"panel.example.com"}, false, "")
	if !st2.Active || st2.HTTPSAddr != origAddr {
		t.Fatalf("expected previous listener %s restored, got %+v", origAddr, st2)
	}
	if c, dialErr := net.DialTimeout("tcp", origAddr, time.Second); dialErr != nil {
		t.Fatalf("restored listener %s is not accepting TCP connections: %v", origAddr, dialErr)
	} else {
		_ = c.Close()
	}

	// 3. Allocate a free candidate port, succeed bind, fail persist -> must restore origAddr and close candidate!
	candLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	candAddr := candLn.Addr().String()
	_ = candLn.Close()

	if err := rt.StartAndPersist("mode_a", candAddr, "", func() error {
		return errors.New("simulated sqlite write error")
	}); err == nil || !strings.Contains(err.Error(), "simulated sqlite write error") {
		t.Fatalf("expected persist error returned, got %v", err)
	}
	st3 := rt.Status("mode_a", "", []string{"panel.example.com"}, false, "")
	if !st3.Active || st3.HTTPSAddr != origAddr {
		t.Fatalf("expected listener restored to %s after persist error, got %+v", origAddr, st3)
	}
	if c, dialErr := net.DialTimeout("tcp", origAddr, time.Second); dialErr != nil {
		t.Fatalf("restored listener %s not reachable after persist rollback: %v", origAddr, dialErr)
	} else {
		_ = c.Close()
	}
	if c, dialErr := net.DialTimeout("tcp", candAddr, 150*time.Millisecond); dialErr == nil {
		_ = c.Close()
		t.Fatalf("failed candidate listener %s should have been closed", candAddr)
	}
}
