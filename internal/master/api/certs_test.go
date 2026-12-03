package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"w-ui/internal/master/api"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
)

func generateTestWildcardPEM(t *testing.T, cn string, sans []string) (string, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1001),
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"W-UI Test CA"}},
		DNSNames:     sans,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(89 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	return certPEM, keyPEM
}

func TestCertificatesDNSProvidersAndDomainCheck(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "certs_test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	h := hub.NewHub(st)
	authSvc, err := api.NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}
	tlsMgr, err := gateway.NewTLSManager(filepath.Join(tmpDir, "certs"))
	if err != nil {
		t.Fatal(err)
	}
	skinMgr, err := skin.NewManager(filepath.Join(tmpDir, "skins"))
	if err != nil {
		t.Fatal(err)
	}
	gw := gateway.NewGateway(&gateway.DomainConfig{
		AdminPath: "/w-admin",
		UserPath:  "/u-box",
	}, gateway.Handlers{})
	httpsRT := gateway.NewHTTPSRuntime(gw, tlsMgr, nil, ":0", "", ":12889")
	defer httpsRT.Stop()

	router := api.NewAdminRouter(api.AdminDeps{
		Store:        st,
		Hub:          h,
		Auth:         authSvc,
		Gateway:      gw,
		TLS:          tlsMgr,
		HTTPSRuntime: httpsRT,
		Skins:        skinMgr,
		DataDir:      tmpDir,
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	// Setup admin
	resp, err := http.Post(srv.URL+"/api/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"Password123!"}`))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("setup failed: status=%v err=%v", resp, err)
	}
	cookies := resp.Cookies()
	_ = resp.Body.Close()

	doReq := func(method, path string, body any) (*http.Response, []byte) {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(res.Body)
		return res, buf.Bytes()
	}

	// 1. Validate & create all 6 DNS provider types
	providers := []struct {
		name  string
		ptype string
		creds map[string]string
	}{
		{"CF Main", "cloudflare", map[string]string{"api_token": "cf_tok_1234567890abcdef"}},
		{"Aliyun Main", "alidns", map[string]string{"access_key_id": "LTAI5t123456", "access_key_secret": "SecretAli123456"}},
		{"Tencent Main", "tencentcloud", map[string]string{"secret_id": "AKID123456789", "secret_key": "TencKey987654"}},
		{"DNSPod Main", "dnspod", map[string]string{"token_id": "12345", "token_key": "abcdef1234567890"}},
		{"NameSilo Main", "namesilo", map[string]string{"api_key": "ns_key_1234567890"}},
		{"GoDaddy Main", "godaddy", map[string]string{"api_key": "gd_key_123456", "api_secret": "gd_sec_654321"}},
	}

	createdProvIDs := make([]uint, 0, len(providers))
	for _, p := range providers {
		res, raw := doReq("POST", "/api/dns-providers", map[string]any{
			"name":          p.name,
			"provider_type": p.ptype,
			"credentials":   p.creds,
		})
		if res.StatusCode != 200 {
			t.Fatalf("create DNS provider %s failed: %d %s", p.ptype, res.StatusCode, string(raw))
		}
		var out struct {
			ID uint `json:"id"`
		}
		_ = json.Unmarshal(raw, &out)
		createdProvIDs = append(createdProvIDs, out.ID)
	}

	// Missing required credentials must be rejected with 400
	resBadProv, _ := doReq("POST", "/api/dns-providers", map[string]any{
		"name":          "Broken Aliyun",
		"provider_type": "alidns",
		"credentials":   map[string]string{"access_key_id": "only_id_no_secret"},
	})
	if resBadProv.StatusCode != 400 {
		t.Fatalf("expected 400 for incomplete alidns creds, got %d", resBadProv.StatusCode)
	}

	// List DNS providers & ensure raw secrets are masked
	resListProv, rawListProv := doReq("GET", "/api/dns-providers", nil)
	if resListProv.StatusCode != 200 {
		t.Fatalf("list dns providers failed: %d %s", resListProv.StatusCode, string(rawListProv))
	}
	if strings.Contains(string(rawListProv), "SecretAli123456") || strings.Contains(string(rawListProv), "cf_tok_1234567890abcdef") {
		t.Fatalf("raw DNS secret leaked in GET /api/dns-providers: %s", string(rawListProv))
	}
	if !strings.Contains(string(rawListProv), "****") {
		t.Fatalf("expected masked secrets in GET /api/dns-providers: %s", string(rawListProv))
	}

	// Update provider name while preserving masked credentials
	resUpdProv, rawUpdProv := doReq("PUT", "/api/dns-providers/1", map[string]any{
		"name":        "CF Main Renamed",
		"credentials": map[string]string{"api_token": "cf_t****cdef"},
	})
	if resUpdProv.StatusCode != 200 {
		t.Fatalf("update dns provider failed: %d %s", resUpdProv.StatusCode, string(rawUpdProv))
	}

	// 2. Upload wildcard certificate via admin session (raw PEM)
	certPEM, keyPEM := generateTestWildcardPEM(t, "*.test.example.com", []string{"test.example.com", "*.test.example.com"})
	resUp, rawUp := doReq("POST", "/api/certs/upload", map[string]any{
		"domain":      "*.test.example.com",
		"cert_pem":    certPEM,
		"key_pem":     keyPEM,
		"auto_deploy": true,
	})
	if resUp.StatusCode != 200 {
		t.Fatalf("upload cert failed: %d %s", resUp.StatusCode, string(rawUp))
	}
	var upOut struct {
		ID       uint   `json:"id"`
		Domain   string `json:"domain"`
		DaysLeft int    `json:"days_left"`
	}
	_ = json.Unmarshal(rawUp, &upOut)
	if upOut.ID == 0 || upOut.DaysLeft < 80 {
		t.Fatalf("unexpected upload output: %s", string(rawUp))
	}

	// 3. List certs, extract cert_api_token, and verify PEM download
	resCerts, rawCerts := doReq("GET", "/api/certs", nil)
	if resCerts.StatusCode != 200 {
		t.Fatalf("GET /api/certs failed: %d %s", resCerts.StatusCode, string(rawCerts))
	}
	var certsOut struct {
		Certs              []map[string]any `json:"certs"`
		ExternalHTTPSProxy bool             `json:"external_https_proxy"`
		CertAPIToken       string           `json:"cert_api_token"`
		DNSProviderCount   int              `json:"dns_provider_count"`
	}
	_ = json.Unmarshal(rawCerts, &certsOut)
	if len(certsOut.Certs) != 1 || certsOut.DNSProviderCount != 6 || certsOut.CertAPIToken == "" {
		t.Fatalf("unexpected GET /api/certs payload: %s", string(rawCerts))
	}
	if ar, _ := certsOut.Certs[0]["auto_renew"].(bool); ar {
		t.Fatalf("manually uploaded cert must have auto_renew=false, got true: %s", string(rawCerts))
	}

	resPEM, rawPEM := doReq("GET", "/api/certs/1/pem", nil)
	if resPEM.StatusCode != 200 || !strings.Contains(string(rawPEM), "BEGIN CERTIFICATE") || !strings.Contains(string(rawPEM), "BEGIN EC PRIVATE KEY") {
		t.Fatalf("GET /api/certs/1/pem failed: %d %s", resPEM.StatusCode, string(rawPEM))
	}

	// 4. Verify POST /api/certs/upload-api rejects unauthorized requests and accepts Base64 PEM with Bearer token
	badAPIReq, _ := http.NewRequest("POST", srv.URL+"/api/certs/upload-api", strings.NewReader(`{}`))
	badAPIReq.Header.Set("Authorization", "Bearer invalid_token")
	badAPIRes, err := http.DefaultClient.Do(badAPIReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badAPIRes.Body.Close()
	if badAPIRes.StatusCode != 401 {
		t.Fatalf("expected 401 for bad cert upload API token, got %d", badAPIRes.StatusCode)
	}

	b64Body, _ := json.Marshal(map[string]any{
		"domain":      "api.test.example.com",
		"cert_pem":    base64.StdEncoding.EncodeToString([]byte(certPEM)),
		"key_pem":     base64.StdEncoding.EncodeToString([]byte(keyPEM)),
		"auto_deploy": false,
	})
	goodAPIReq, _ := http.NewRequest("POST", srv.URL+"/api/certs/upload-api", bytes.NewReader(b64Body))
	goodAPIReq.Header.Set("Content-Type", "application/json")
	goodAPIReq.Header.Set("Authorization", "Bearer "+certsOut.CertAPIToken)
	goodAPIRes, err := http.DefaultClient.Do(goodAPIReq)
	if err != nil {
		t.Fatal(err)
	}
	var goodBuf bytes.Buffer
	_, _ = goodBuf.ReadFrom(goodAPIRes.Body)
	_ = goodAPIRes.Body.Close()
	if goodAPIRes.StatusCode != 200 {
		t.Fatalf("POST /api/certs/upload-api base64 failed: %d %s", goodAPIRes.StatusCode, goodBuf.String())
	}

	// 5. Verify POST /api/certs/issue reuses matching wildcard cert from SQLite without hitting external ACME
	resReuse, rawReuse := doReq("POST", "/api/certs/issue", map[string]any{
		"domain": "hy2.test.example.com",
	})
	if resReuse.StatusCode != 200 || !strings.Contains(string(rawReuse), `"reused":true`) {
		t.Fatalf("expected wildcard cert reuse from /api/certs/issue, got %d %s", resReuse.StatusCode, string(rawReuse))
	}

	// 6. Create a Hysteria2 node + inbound matching *.test.example.com and test 1-click deploy
	node := store.Node{Name: "TestNode", PublicIPv4: "127.0.0.1", IsStandalone: true}
	if err := st.DB().WithContext(ctx).Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	inb := store.Inbound{
		NodeID:       node.ID,
		Name:         "Hy2-Wildcard-Test",
		Protocol:     "hysteria2",
		ListenPort:   4433,
		TLSMode:      "tls",
		SNIOrDomain:  "hy2.test.example.com",
		SettingsJSON: `{"tlsCertSource":"self_signed"}`,
	}
	if err := st.DB().WithContext(ctx).Create(&inb).Error; err != nil {
		t.Fatal(err)
	}

	resDep, rawDep := doReq("POST", "/api/certs/1/deploy", nil)
	if resDep.StatusCode != 200 || !strings.Contains(string(rawDep), `"deployed_nodes":1`) {
		t.Fatalf("expected deploy to update 1 matching Hy2 inbound, got %d %s", resDep.StatusCode, string(rawDep))
	}
	var updatedInb store.Inbound
	if err := st.DB().WithContext(ctx).First(&updatedInb, inb.ID).Error; err != nil {
		t.Fatal(err)
	}
	var inbSettings map[string]any
	_ = json.Unmarshal([]byte(updatedInb.SettingsJSON), &inbSettings)
	if inbSettings["tlsCertSource"] != "custom" || !strings.Contains(updatedInb.SettingsJSON, "BEGIN CERTIFICATE") {
		t.Fatalf("inbound cert was not deployed properly: settings=%s", updatedInb.SettingsJSON)
	}

	// 7. Toggle external HTTPS proxy mode & rotate API token
	resExt, rawExt := doReq("PUT", "/api/certs/external-https", map[string]any{"enabled": true})
	if resExt.StatusCode != 200 || !strings.Contains(string(rawExt), `"mode_b_external_nginx"`) {
		t.Fatalf("toggle external HTTPS on failed: %d %s", resExt.StatusCode, string(rawExt))
	}
	resExtOff, rawExtOff := doReq("PUT", "/api/certs/external-https", map[string]any{"enabled": false})
	if resExtOff.StatusCode != 200 || !strings.Contains(string(rawExtOff), `"mode_a"`) {
		t.Fatalf("toggle external HTTPS off failed: %d %s", resExtOff.StatusCode, string(rawExtOff))
	}

	resRot, rawRot := doReq("POST", "/api/certs/rotate-api-token", nil)
	if resRot.StatusCode != 200 || !strings.Contains(string(rawRot), "wui_cert_") {
		t.Fatalf("rotate api token failed: %d %s", resRot.StatusCode, string(rawRot))
	}

	// 8. Live DNS check validation
	resDNSBad, _ := doReq("POST", "/api/domains/check-dns", map[string]any{"domain": ""})
	if resDNSBad.StatusCode != 400 {
		t.Fatalf("expected 400 for empty domain check, got %d", resDNSBad.StatusCode)
	}
	resDNSLocal, rawDNSLocal := doReq("POST", "/api/domains/check-dns", map[string]any{"domain": "localhost"})
	if resDNSLocal.StatusCode != 200 || !strings.Contains(string(rawDNSLocal), `"domain":"localhost"`) {
		t.Fatalf("localhost DNS check failed: %d %s", resDNSLocal.StatusCode, string(rawDNSLocal))
	}

	// 8.5 Dynamic runtime HTTPS enable -> real TLS handshake with uploaded wildcard cert -> disable
	// Without a bound domain, enabling HTTPS must be rejected clearly with 400
	resNoDom, _ := doReq("POST", "/api/certs/https/enable", map[string]any{"mode": "mode_a", "https_addr": "127.0.0.1:0"})
	if resNoDom.StatusCode != 400 {
		t.Fatalf("expected 400 when enabling HTTPS without domain, got %d", resNoDom.StatusCode)
	}
	// Bind probe_domain covered by uploaded *.test.example.com cert & pick a free loopback port
	_ = st.SetSetting(ctx, store.SettingProbeDomain, "panel.test.example.com")
	freeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freeAddr := freeLn.Addr().String()
	_ = freeLn.Close()

	resEnHTTPS, rawEnHTTPS := doReq("POST", "/api/certs/https/enable", map[string]any{
		"mode":       "mode_a",
		"https_addr": freeAddr,
	})
	if resEnHTTPS.StatusCode != 200 || !strings.Contains(string(rawEnHTTPS), `"active":true`) || !strings.Contains(string(rawEnHTTPS), `"cert_ready":true`) {
		t.Fatalf("enable dynamic HTTPS failed: %d %s", resEnHTTPS.StatusCode, string(rawEnHTTPS))
	}
	// Perform real TLS handshake against dynamic listener using SNI panel.test.example.com
	tlsConn, err := tls.Dial("tcp", freeAddr, &tls.Config{
		ServerName:         "panel.test.example.com",
		InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatalf("TLS handshake to dynamic HTTPS listener failed: %v", err)
	}
	peerCN := tlsConn.ConnectionState().PeerCertificates[0].Subject.CommonName
	_ = tlsConn.Close()
	if peerCN != "*.test.example.com" {
		t.Fatalf("expected wildcard cert CN *.test.example.com, got %s", peerCN)
	}
	resDisHTTPS, rawDisHTTPS := doReq("POST", "/api/certs/https/disable", nil)
	if resDisHTTPS.StatusCode != 200 || !strings.Contains(string(rawDisHTTPS), `"active":false`) {
		t.Fatalf("disable dynamic HTTPS failed: %d %s", resDisHTTPS.StatusCode, string(rawDisHTTPS))
	}

	// 9. Clean deletion of cert and DNS provider
	resDelCert, _ := doReq("DELETE", "/api/certs/1", nil)
	if resDelCert.StatusCode != 200 {
		t.Fatalf("delete cert failed: %d", resDelCert.StatusCode)
	}
	for _, id := range createdProvIDs {
		resDelP, _ := doReq("DELETE", "/api/dns-providers/"+strconv.Itoa(int(id)), nil)
		if resDelP.StatusCode != 200 {
			t.Fatalf("delete dns provider %d failed: %d", id, resDelP.StatusCode)
		}
	}
}
