package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func genFakeIPCert(t *testing.T, ipStr string, validFor time.Duration) (string, string, time.Time, time.Time) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	nb := time.Now().UTC().Add(-5 * time.Minute)
	na := time.Now().UTC().Add(validFor)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(42),
		Subject:               pkix.Name{CommonName: ipStr},
		NotBefore:             nb,
		NotAfter:              na,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP(ipStr)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	kder, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	cPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	kPEM := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}))
	return cPEM, kPEM, nb, na
}

func TestSubIPCertManagerLifecycleAndOverride(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	rawLn, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = rawLn.Close() }()

	demux := gateway.NewSubIPHTTPSDemux(rawLn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	demux.Start()
	defer demux.Shutdown(ctx)

	mgr := NewSubIPCertManager(st, nil, nil, demux)
	mgr.detectPublicIP = func(context.Context) string { return "203.0.113.88" }
	mgr.detectFirewall = func() string { return "ufw" }

	acmeCalls := 0
	port80Busy := true
	acmeTimeout := false
	mgr.probePort80 = func(int) (string, bool, error) {
		if port80Busy {
			return "nginx (PID 999)", false, errors.New("listen tcp :80: bind: address already in use")
		}
		return "", false, nil
	}
	mgr.issueIPCert = func(ctx context.Context, ip string, httpPort int) (string, string, string, time.Time, time.Time, error) {
		acmeCalls++
		if acmeTimeout {
			return "", "", "", time.Time{}, time.Time{}, errors.New("urn:ietf:params:acme:error:connection: Fetching http://203.0.113.88/.well-known/acme-challenge/abc: Timeout during connect (likely firewall problem)")
		}
		cPEM, kPEM, nb, na := genFakeIPCert(t, ip, 160*time.Hour)
		return cPEM, kPEM, "E6", nb, na, nil
	}

	// 1. Port 80 busy -> fails fast WITHOUT consuming ACME calls, shows warning & owner process.
	res1 := mgr.CheckAndProvision(ctx, true)
	if res1.Status != "failed" || !res1.ShowWarning || res1.ErrorCode != "port_80_busy" {
		t.Fatalf("expected port_80_busy failure, got %+v", res1)
	}
	if res1.Port80Owner != "nginx (PID 999)" || acmeCalls != 0 {
		t.Fatalf("expected nginx owner and 0 ACME calls, got owner=%q acmeCalls=%d", res1.Port80Owner, acmeCalls)
	}

	// 2. Port 80 free locally but firewalled externally -> classified as port_80_unreachable.
	port80Busy = false
	acmeTimeout = true
	res2 := mgr.CheckAndProvision(ctx, true)
	if res2.Status != "failed" || !res2.ShowWarning || res2.ErrorCode != "port_80_unreachable" {
		t.Fatalf("expected port_80_unreachable, got %+v", res2)
	}
	if acmeCalls != 1 {
		t.Fatalf("expected 1 ACME call, got %d", acmeCalls)
	}

	// 3. Firewall opened -> manual recheck succeeds, hides warning, activates demux, persists cert!
	acmeTimeout = false
	res3 := mgr.CheckAndProvision(ctx, true)
	if res3.Status != "active" || res3.ShowWarning {
		t.Fatalf("expected active status without warning, got %+v", res3)
	}
	if !strings.HasPrefix(res3.SubBaseURL, "https://203.0.113.88:") || !demux.IsActive() {
		t.Fatalf("expected active demux and https IP base URL, got %+v demuxActive=%v", res3, demux.IsActive())
	}

	// 4. Subscription origin automatically upgrades HTTP panel requests to Let's Encrypt IP HTTPS!
	httpReq := httptest.NewRequest(http.MethodGet, "http://203.0.113.88:39889/w-admin/api/users", nil)
	origin := ResolveSubscriptionOrigin(ctx, st, nil, mgr, httpReq)
	if origin != res3.SubBaseURL {
		t.Fatalf("expected ResolveSubscriptionOrigin=%q, got %q", res3.SubBaseURL, origin)
	}

	// 5. Simulated restart: fresh manager restores persisted valid IP cert in Bootstrap() with ZERO ACME calls.
	mgr2 := NewSubIPCertManager(st, nil, nil, demux)
	mgr2.detectPublicIP = func(context.Context) string { return "203.0.113.88" }
	mgr2.issueIPCert = func(context.Context, string, int) (string, string, string, time.Time, time.Time, error) {
		t.Fatalf("should not call ACME when persisted cert has >72h remaining")
		return "", "", "", time.Time{}, time.Time{}, nil
	}
	mgr2.Bootstrap(ctx)
	if st2 := mgr2.Status(); st2.Status != "active" || st2.ShowWarning {
		t.Fatalf("expected Bootstrap to restore active IP cert, got %+v", st2)
	}

	// 6. Binding formal domain + external HTTPS proxy immediately supersedes & disables IP cert!
	_ = st.SetSetting(ctx, store.SettingPanelDomain, "panel.example.com")
	_ = st.SetSetting(ctx, store.SettingExternalHTTPS, "true")
	mgr2.Reevaluate(ctx)
	stSup := mgr2.Status()
	if stSup.Status != "superseded" || stSup.ShowWarning || demux.IsActive() {
		t.Fatalf("expected superseded status & inactive demux, got %+v demuxActive=%v", stSup, demux.IsActive())
	}
	originAfterDomain := ResolveSubscriptionOrigin(ctx, st, nil, mgr2, httpReq)
	if originAfterDomain != "https://panel.example.com" {
		t.Fatalf("expected formal domain origin https://panel.example.com, got %q", originAfterDomain)
	}

	// 7. Verify Admin API endpoints (/api/sub-ip-cert/status, /api/settings never leaks PEM key).
	authSvc, err := NewAuthService(st)
	if err != nil {
		t.Fatalf("init auth: %v", err)
	}
	h := hub.NewHub(st)
	adminRouter := NewAdminRouter(AdminDeps{
		Store:     st,
		Hub:       h,
		Auth:      authSvc,
		SubIPCert: mgr2,
	})
	tok, _ := authSvc.IssueToken(1, "admin", "admin", time.Hour)
	reqSet := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	reqSet.AddCookie(&http.Cookie{Name: AdminCookieName, Value: tok})
	recSet := httptest.NewRecorder()
	adminRouter.ServeHTTP(recSet, reqSet)
	if recSet.Code != http.StatusOK {
		t.Fatalf("GET /api/settings status=%d", recSet.Code)
	}
	var setMap map[string]string
	_ = json.Unmarshal(recSet.Body.Bytes(), &setMap)
	if _, leaked := setMap[store.SettingSubIPKeyPEM]; leaked {
		t.Fatalf("SECURITY BUG: sub_ip_key_pem leaked via /api/settings")
	}
	if _, leaked := setMap[store.SettingSubIPCertPEM]; leaked {
		t.Fatalf("SECURITY BUG: sub_ip_cert_pem leaked via /api/settings")
	}

	reqSt := httptest.NewRequest(http.MethodGet, "/api/sub-ip-cert/status", nil)
	reqSt.AddCookie(&http.Cookie{Name: AdminCookieName, Value: tok})
	recSt := httptest.NewRecorder()
	adminRouter.ServeHTTP(recSt, reqSt)
	if recSt.Code != http.StatusOK {
		t.Fatalf("GET /api/sub-ip-cert/status status=%d", recSt.Code)
	}
	var apiStatus SubIPCertStatus
	_ = json.Unmarshal(recSt.Body.Bytes(), &apiStatus)
	if apiStatus.Status != "superseded" || apiStatus.ShowWarning {
		t.Fatalf("unexpected /api/sub-ip-cert/status payload: %+v", apiStatus)
	}
}

func TestSubIPCertRenewalPreservesHTTPSAndDynamicIPDrift(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	rawLn, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = rawLn.Close() }()

	demux := gateway.NewSubIPHTTPSDemux(rawLn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	demux.Start()
	defer demux.Shutdown(ctx)

	curIP := "203.0.113.88"
	port80Busy := false
	mgr := NewSubIPCertManager(st, nil, nil, demux)
	mgr.detectPublicIP = func(context.Context) string { return curIP }
	mgr.detectFirewall = func() string { return "" }
	mgr.probePort80 = func(int) (string, bool, error) {
		if port80Busy {
			return "nginx (PID 42)", false, errors.New("address already in use")
		}
		return "", false, nil
	}
	certLife := 48 * time.Hour // Inside <=72h renewal window
	mgr.issueIPCert = func(ctx context.Context, ip string, httpPort int) (string, string, string, time.Time, time.Time, error) {
		cPEM, kPEM, nb, na := genFakeIPCert(t, ip, certLife)
		return cPEM, kPEM, "YE2", nb, na, nil
	}

	// 1. Issue initial cert with 48h remaining.
	r1 := mgr.CheckAndProvision(ctx, true)
	if r1.Status != "active" || !r1.CertValid {
		t.Fatalf("expected active cert_valid=true, got %+v", r1)
	}

	// 2. Nginx starts on port 80; hourly renewal attempt fails, YET CertValid stays true & HTTPS sub_url is preserved!
	port80Busy = true
	r2 := mgr.CheckAndProvision(ctx, false)
	if r2.Status != "failed" || !r2.ShowWarning || !r2.CertValid || !strings.HasPrefix(r2.SubBaseURL, "https://203.0.113.88:") {
		t.Fatalf("expected renewal warning while preserving active HTTPS, got %+v", r2)
	}
	req := httptest.NewRequest(http.MethodGet, "http://203.0.113.88:39889/w-admin/api/users", nil)
	if got := ResolveSubscriptionOrigin(ctx, st, nil, mgr, req); got != r2.SubBaseURL {
		t.Fatalf("expected ResolveSubscriptionOrigin to stay HTTPS during renewal window, got %q", got)
	}

	// 3. Simulate certificate expiring in real time -> Status() immediately flips CertValid=false & drops HTTPS origin!
	mgr.stateMu.Lock()
	mgr.certExpiry = time.Now().Add(-1 * time.Minute)
	mgr.status.Status = "active"
	mgr.stateMu.Unlock()
	expSt := mgr.Status()
	if expSt.CertValid || expSt.SubBaseURL != "" || expSt.ErrorCode != "cert_expired" || !expSt.ShowWarning {
		t.Fatalf("expected live expired state with warning and empty SubBaseURL, got %+v", expSt)
	}
	if got := ResolveSubscriptionOrigin(ctx, st, nil, mgr, req); !strings.HasPrefix(got, "http://") {
		t.Fatalf("expected HTTP fallback once cert expired, got %q", got)
	}

	// 4. Re-issue fresh 160h cert, then simulate VPS public IP migration -> must detect drift and issue for new IP!
	port80Busy = false
	certLife = 160 * time.Hour
	r4 := mgr.CheckAndProvision(ctx, true)
	if r4.Status != "active" || r4.PublicIP != "203.0.113.88" {
		t.Fatalf("expected fresh active cert on old IP, got %+v", r4)
	}

	curIP = "198.51.100.77"
	r5 := mgr.CheckAndProvision(ctx, false)
	if r5.Status != "active" || r5.PublicIP != "198.51.100.77" || !strings.HasPrefix(r5.SubBaseURL, "https://198.51.100.77:") {
		t.Fatalf("expected dynamic public IP drift to re-issue for new IP, got %+v", r5)
	}

	// 5. NAT VPS pause (sub_ip_cert_enabled=false) disables warning & TLS; POST /check {enable:true} re-enables!
	_ = st.SetSetting(ctx, store.SettingSubIPCertEnabled, "false")
	mgr.Reevaluate(ctx)
	if stDis := mgr.Status(); stDis.Status != "disabled" || stDis.ShowWarning || demux.IsActive() {
		t.Fatalf("expected disabled status & inactive demux, got %+v", stDis)
	}
	authSvc, _ := NewAuthService(st)
	adminRouter := NewAdminRouter(AdminDeps{Store: st, Hub: hub.NewHub(st), Auth: authSvc, SubIPCert: mgr})
	tok, _ := authSvc.IssueToken(1, "admin", "admin", time.Hour)
	reReq := httptest.NewRequest(http.MethodPost, "/api/sub-ip-cert/check", strings.NewReader(`{"enable":true}`))
	reReq.AddCookie(&http.Cookie{Name: AdminCookieName, Value: tok})
	reRec := httptest.NewRecorder()
	adminRouter.ServeHTTP(reRec, reReq)
	var reStatus SubIPCertStatus
	_ = json.Unmarshal(reRec.Body.Bytes(), &reStatus)
	if reRec.Code != http.StatusOK || reStatus.Status != "active" || !reStatus.Enabled || !reStatus.CertValid {
		t.Fatalf("expected POST /check {enable:true} to re-enable and restore active IP cert, code=%d status=%+v", reRec.Code, reStatus)
	}
}
