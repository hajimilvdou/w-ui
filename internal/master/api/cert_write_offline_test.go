package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 使用内存中的临时证书验证部署和指纹，不启动 TLS 服务 ---
func TestOfflineCertWriteDeploy(t *testing.T) {
	certPEM, keyPEM, pin, err := protocol.GenerateSelfSignedCertPEM("*.example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	const settings = `{"serial":9007199254740993,"certFile":"old","keyFile":"old"}`
	for _, tc := range []struct {
		name, last, trigger string
		status              int
	}{
		{"distinct nodes", settings, "", 200},
		{"ignored inbound", settings, "BEFORE UPDATE OF settings_json ON inbounds WHEN OLD.tag='third' BEGIN SELECT RAISE(IGNORE); END", 500},
		{"version error", settings, "BEFORE UPDATE OF config_version ON nodes WHEN OLD.name='second' BEGIN SELECT RAISE(ABORT,'rollback'); END", 500},
		{"invalid settings", "{", "", 400},
		{"null settings", "null", "", 400},
		{"duplicate source", `{"tlsCertSource":"custom","tlsCertSource":"self_signed"}`, "", 400},
		{"conflicting merge", `{"TLSCertSource":"custom"}`, "", 400},
		{"duplicate certificates", `{"streamSettings":{"tlsSettings":{"certificates":[{}],"certificates":[]}}}`, "", 400},
		{"nested certificate", `{"streamSettings":{"tlsSettings":{"certificates":[{"certificateFile":"old","keyFile":"old"}]}}}`, "", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			db := st.DB()
			cert := store.ManagedCertificate{Domain: "main.example.invalid", SANsJSON: `["*.example.invalid"]`, ChallengeType: "upload", CertPEM: certPEM, KeyPEM: keyPEM, SHA256: "stale"}
			nodes := []store.Node{{Name: "first", ConfigVersion: 5}, {Name: "second", ConfigVersion: 5}}
			for _, v := range []any{&cert, &nodes} {
				if err := db.Create(v).Error; err != nil {
					t.Fatal(err)
				}
			}
			rows := []store.Inbound{
				{Tag: "first", NodeID: nodes[0].ID, TLSMode: "tls", SNIOrDomain: cert.Domain, SettingsJSON: settings},
				{Tag: "second", NodeID: nodes[0].ID, Protocol: "anytls", SNIOrDomain: "one.example.invalid", SettingsJSON: settings},
				{Tag: "third", NodeID: nodes[1].ID, Protocol: "hysteria2", SNIOrDomain: cert.Domain, SettingsJSON: tc.last},
				{Tag: "ignored", NodeID: nodes[1].ID, TLSMode: "tls", SNIOrDomain: "two.one.example.invalid", SettingsJSON: "{}"},
			}
			if err := db.Create(&rows).Error; err != nil {
				t.Fatal(err)
			}
			if tc.trigger != "" {
				if err := db.Exec("CREATE TRIGGER stop_deploy " + tc.trigger).Error; err != nil {
					t.Fatal(err)
				}
			}
			router := chi.NewRouter()
			registerCertAndDNSRoutes(router, router, AdminDeps{Store: st})
			send := func(method, path, body string, want int) map[string]json.RawMessage {
				t.Helper()
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
				if rec.Code != want {
					t.Fatalf("%s status = %d, want %d", path, rec.Code, want)
				}
				if strings.Contains(rec.Body.String(), strings.Split(cert.KeyPEM, "\n")[1]) {
					t.Fatal("unexpected certificate material in response")
				}
				var res map[string]json.RawMessage
				if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
					t.Fatal(err)
				}
				return res
			}
			path := fmt.Sprintf("/api/certs/%d/deploy", cert.ID)
			send(http.MethodPost, path, `{"deploy_nodes":`, http.StatusBadRequest)
			send(http.MethodPost, "/api/certs/999/deploy", "", http.StatusNotFound)
			res := send(http.MethodPost, path, `{"deploy_nodes":true}`, tc.status)
			var after []store.Inbound
			if err := db.Order("id").Find(&after).Error; err != nil || len(after) != len(rows) {
				t.Fatalf("read inbounds: %v", err)
			}
			for i, row := range after {
				if tc.status != 200 || i == 3 {
					if row.SettingsJSON != rows[i].SettingsJSON {
						t.Fatalf("unexpected write to %s", row.Tag)
					}
					continue
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(row.SettingsJSON), &fields); err != nil {
					t.Fatal(err)
				}
				if string(fields["serial"]) != "9007199254740993" || fields["certFile"] != nil || fields["keyFile"] != nil || string(fields["tlsCertSource"]) != `"custom"` || string(fields["tlsKeyPem"]) != fmt.Sprintf("%q", cert.KeyPEM) {
					t.Fatalf("incorrect fields on %s", row.Tag)
				}
				if string(fields["certSha256"]) != fmt.Sprintf("%q", pin) {
					t.Error("部署时沿用了旧指纹")
				}
			}
			for _, node := range nodes {
				var got store.Node
				if err := db.First(&got, node.ID).Error; err != nil {
					t.Fatal(err)
				}
				want := node.ConfigVersion
				if tc.status == 200 {
					want++
				}
				if got.ConfigVersion != want {
					t.Fatalf("node %d version %d, want %d", node.ID, got.ConfigVersion, want)
				}
			}
			if tc.status == 200 {
				if string(res["deployed_nodes"]) != "2" {
					t.Fatal("expected two distinct deployed nodes")
				}
				list := send(http.MethodGet, "/api/certs", "", 200)
				var items []struct {
					Bound int `json:"bound_nodes"`
				}
				if err := json.Unmarshal(list["certs"], &items); err != nil || len(items) != 1 || items[0].Bound != 2 {
					t.Fatal("expected two distinct matching nodes")
				}
			}
		})
	}
}

// --- 不匹配和不完整的证书必须在提交版本号前失败 ---
func TestOfflineInboundCertRotation(t *testing.T) {
	st, send := offlineInboundRouter(t)
	node := store.Node{Name: "offline", ConfigVersion: 11}
	db := st.DB()
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	cert, key, pin, err := protocol.GenerateSelfSignedCertPEM("entry.invalid")
	if err != nil {
		t.Fatal(err)
	}
	other, otherKey, otherPin, err := protocol.GenerateSelfSignedCertPEM("entry.invalid")
	if err != nil {
		t.Fatal(err)
	}
	pem := func(c, k string) string {
		return fmt.Sprintf(`{"tlsCertSource":"custom","tlsCertPem":%q,"tlsKeyPem":%q,"certSha256":%q}`, c, k, pin)
	}
	create := func(raw string, status int) {
		t.Helper()
		send(http.MethodPost, "", fmt.Sprintf(`{"NodeID":%d,"Protocol":"anytls","Tag":"local","ListenPort":8443,"SettingsJSON":%q}`, node.ID, raw), status)
	}
	create(`{"tlsCertSource":"custom"}`, http.StatusBadRequest)
	create(pem(cert, otherKey), http.StatusBadRequest)
	create(pem(cert, key), http.StatusCreated)
	var item store.Inbound
	if err := db.First(&item).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/%d", item.ID)
	edit := func(raw string, status int) {
		t.Helper()
		send(http.MethodPut, path, fmt.Sprintf(`{"settings_json":%q}`, raw), status)
	}
	edit(pem(other, key), http.StatusBadRequest)
	edit(`{"tlsCertSource":"custom","certFile":"incomplete"}`, http.StatusBadRequest)
	edit(pem(other, otherKey), http.StatusOK)
	if err := db.First(&item, item.ID).Error; err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if json.Unmarshal([]byte(item.SettingsJSON), &got) != nil || got["certSha256"] != otherPin || got["tlsCertPem"] != other || got["tlsKeyPem"] != otherKey || got["autoTlsCert"] != false {
		t.Error("轮换后证书、私钥、指纹未同步")
	}
	if err := db.First(&node, node.ID).Error; err != nil || node.ConfigVersion != 13 {
		t.Fatal("失败的证书操作不应递增节点版本")
	}
	// --- 历史错误配置允许停用，重新启用前必须通过检查 ---
	if err := db.Model(&item).Updates(map[string]any{"enabled": false, "settings_json": pem(cert, otherKey)}).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, `{"enabled":true}`, http.StatusBadRequest)
	if err := db.First(&item, item.ID).Error; err != nil || item.Enabled {
		t.Fatal("无效证书不应启用")
	}
}

// --- 模拟签发期间的并发替换、删除和默认值覆盖失败 ---
func TestOfflineCertWriteRenewal(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.DB()
	ctx := t.Context()
	cert := store.ManagedCertificate{Domain: "renew.invalid", AutoRenew: false, AutoDeploy: true}
	if err := upsertManagedCert(ctx, st, nil, &cert); err != nil {
		t.Fatal(err)
	}
	read := func() store.ManagedCertificate {
		t.Helper()
		var row store.ManagedCertificate
		if err := db.First(&row, cert.ID).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	current := read()
	if current.AutoRenew || !current.AutoDeploy {
		t.Fatal("incorrect flags after create")
	}
	current.SANsJSON = `["test.invalid"]`
	current.CertPEM = "renewed"
	current.SHA256 = "changed"
	if err := saveCertRenewal(db, &current); err != nil {
		t.Fatal(err)
	}
	stale := read()
	if stale.CertPEM != current.CertPEM || stale.SANsJSON != current.SANsJSON || stale.SHA256 != current.SHA256 {
		t.Fatal("renewal not persisted")
	}
	replacement := store.ManagedCertificate{Domain: cert.Domain, CertPEM: "replacement"}
	if err := upsertManagedCert(ctx, st, nil, &replacement); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&replacement).UpdateColumn("updated_at", stale.UpdatedAt.Add(time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if err := saveCertRenewal(db, &stale); err == nil {
		t.Fatal("stale renewal accepted")
	}
	got := read()
	if got.CertPEM != replacement.CertPEM || got.AutoDeploy || got.AutoRenew {
		t.Fatal("replacement overwritten")
	}
	if err := db.Delete(&got).Error; err != nil {
		t.Fatal(err)
	}
	if err := saveCertRenewal(db, &got); err == nil {
		t.Fatal("deleted record recreated")
	}
	if err := db.Exec("CREATE TRIGGER skip_flag BEFORE UPDATE OF auto_renew ON managed_certificates BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
		t.Fatal(err)
	}
	failed := store.ManagedCertificate{Domain: "rollback.invalid"}
	if err := upsertManagedCert(ctx, st, nil, &failed); err == nil {
		t.Fatal("ignored flag update accepted")
	}
	var count int64
	if err := db.Model(&store.ManagedCertificate{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("unexpected records: %d, %v", count, err)
	}
}

func makeSyntheticCertMatchData(nCerts, nInbounds int) ([]store.ManagedCertificate, []store.Inbound) {
	certs := make([]store.ManagedCertificate, nCerts)
	for i := 0; i < nCerts; i++ {
		dom := fmt.Sprintf("c%d.example.invalid", i)
		sans := fmt.Sprintf(`["%s","*.c%d.example.invalid","Alt%d.org.invalid"]`, dom, i, i)
		certs[i] = store.ManagedCertificate{ID: uint(i + 1), Domain: dom, SANsJSON: sans}
	}
	inbounds := make([]store.Inbound, nInbounds)
	protos := []string{"vless", "anytls", "hysteria2", "trojan"}
	for i := 0; i < nInbounds; i++ {
		c := i % nCerts
		var sni string
		switch i % 5 {
		case 0:
			sni = fmt.Sprintf("sub%d.C%d.EXAMPLE.INVALID", i%7, c)
		case 1:
			sni = fmt.Sprintf("c%d.example.invalid", c)
		case 2:
			sni = fmt.Sprintf("alt%d.org.invalid", c)
		case 3:
			sni = fmt.Sprintf("deep.sub.c%d.example.invalid", c) // multi-level should not match wildcard
		default:
			sni = fmt.Sprintf("other%d.unrelated.invalid", i)
		}
		tlsMode := "tls"
		if i%4 == 0 {
			tlsMode = "reality" // vless+reality shouldn't match
		}
		inbounds[i] = store.Inbound{
			ID:          uint(i + 1),
			NodeID:      uint(i%20 + 1),
			Protocol:    protos[i%len(protos)],
			TLSMode:     tlsMode,
			SNIOrDomain: sni,
		}
	}
	return certs, inbounds
}

func countCertBoundNodesCurrent(certs []store.ManagedCertificate, inbounds []store.Inbound) []int {
	out := make([]int, len(certs))
	for idx, row := range certs {
		var sans []string
		_ = json.Unmarshal([]byte(row.SANsJSON), &sans)
		boundNodes := make(map[uint]struct{})
		for _, inb := range inbounds {
			if matchesCertInbound(inb, row.Domain, sans) {
				boundNodes[inb.NodeID] = struct{}{}
			}
		}
		out[idx] = len(boundNodes)
	}
	return out
}

func countCertBoundNodesIndexed(certs []store.ManagedCertificate, inbounds []store.Inbound) []int {
	idx := buildCertNodeIndex(inbounds)
	out := make([]int, len(certs))
	for i, row := range certs {
		var sans []string
		_ = json.Unmarshal([]byte(row.SANsJSON), &sans)
		out[i] = idx.countBoundNodes(row.Domain, sans)
	}
	return out
}

func BenchmarkOfflineCertListMatching(b *testing.B) {
	for _, tc := range []struct {
		name      string
		nCerts    int
		nInbounds int
	}{
		{"10x100", 10, 100},
		{"100x1000", 100, 1000},
	} {
		certs, inbounds := makeSyntheticCertMatchData(tc.nCerts, tc.nInbounds)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = countCertBoundNodesIndexed(certs, inbounds)
			}
		})
	}
}

func TestOfflineCertNodeIndexParity(t *testing.T) {
	for _, tc := range [][2]int{{10, 100}, {100, 1000}} {
		certs, inbounds := makeSyntheticCertMatchData(tc[0], tc[1])
		want := countCertBoundNodesCurrent(certs, inbounds)
		got := countCertBoundNodesIndexed(certs, inbounds)
		if !slices.Equal(got, want) {
			t.Fatalf("索引统计 %dx%d 与原规则不一致: got=%v want=%v", tc[0], tc[1], got, want)
		}
	}
}

type fakeCertIssuer struct {
	fn func(ctx context.Context, opts gateway.IssueCertOptions) (string, string, string, gateway.ManagedCertSummary, error)
}

func (f fakeCertIssuer) IssueCertWithOptions(ctx context.Context, opts gateway.IssueCertOptions) (string, string, string, gateway.ManagedCertSummary, error) {
	return f.fn(ctx, opts)
}

type statusErr struct {
	code int
	msg  string
}

func (e statusErr) Error() string   { return e.msg }
func (e statusErr) StatusCode() int { return e.code }

func TestOfflineCertDNSProviderDeleteAndIntegrity(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db := st.DB()
	router := chi.NewRouter()
	registerCertAndDNSRoutes(router, router, AdminDeps{Store: st})

	send := func(method, path string, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != want {
			t.Fatalf("%s %s 返回 %d，预期 %d，正文=%s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.String()
	}

	// 不存在返回 404
	send(http.MethodDelete, "/api/dns-providers/999", http.StatusNotFound)

	prov := store.DNSProvider{Name: "cf-main", ProviderType: "cloudflare", CredentialsJSON: `{"api_token":"tok"}`}
	if err := db.Create(&prov).Error; err != nil {
		t.Fatal(err)
	}
	cert := store.ManagedCertificate{Domain: "a.invalid", DNSProviderID: prov.ID, ChallengeType: "dns01"}
	if err := upsertManagedCert(t.Context(), st, nil, &cert); err != nil {
		t.Fatal(err)
	}

	// 被证书引用时必须返回 409 Conflict
	send(http.MethodDelete, fmt.Sprintf("/api/dns-providers/%d", prov.ID), http.StatusConflict)

	// 删除引用证书后模拟 DELETE 被忽略或中止
	if err := db.Delete(&cert).Error; err != nil {
		t.Fatal(err)
	}
	for _, trig := range []string{
		"BEFORE DELETE ON dns_providers BEGIN SELECT RAISE(IGNORE); END",
		"BEFORE DELETE ON dns_providers BEGIN SELECT RAISE(ABORT, 'db-abort'); END",
	} {
		if err := db.Exec("CREATE TRIGGER test_dns_del " + trig).Error; err != nil {
			t.Fatal(err)
		}
		send(http.MethodDelete, fmt.Sprintf("/api/dns-providers/%d", prov.ID), http.StatusInternalServerError)
		if err := db.Exec("DROP TRIGGER test_dns_del").Error; err != nil {
			t.Fatal(err)
		}
	}

	// 正常删除成功，随后关联已删除提供商的新证书写入被拒绝
	send(http.MethodDelete, fmt.Sprintf("/api/dns-providers/%d", prov.ID), http.StatusOK)
	orphan := store.ManagedCertificate{Domain: "orphan.invalid", DNSProviderID: prov.ID, ChallengeType: "dns01"}
	if err := upsertManagedCert(t.Context(), st, nil, &orphan); !errors.Is(err, errDNSProviderMissing) {
		t.Fatalf("引用已删除提供商的证书写入应失败，实际: %v", err)
	}

	// 查询表故障时不得返回假成功
	if err := db.Migrator().DropTable(&store.ManagedCertificate{}); err != nil {
		t.Fatal(err)
	}
	prov2 := store.DNSProvider{Name: "cf-second", ProviderType: "cloudflare", CredentialsJSON: `{}`}
	if err := db.Create(&prov2).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodDelete, fmt.Sprintf("/api/dns-providers/%d", prov2.ID), http.StatusInternalServerError)
}

func TestOfflineCertExpirySemantics(t *testing.T) {
	frozen := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	ptr := func(d time.Duration) *time.Time {
		tm := frozen.Add(d)
		return &tm
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	rows := []store.ManagedCertificate{
		{Domain: "missing.invalid", NotAfter: nil, Status: ""},
		{Domain: "past.invalid", NotAfter: ptr(-time.Second), Status: "active"},
		{Domain: "exact.invalid", NotAfter: ptr(0), Status: "active"},
		{Domain: "one-sec.invalid", NotAfter: ptr(time.Second), Status: "active"},
		{Domain: "twelve-hours.invalid", NotAfter: ptr(12 * time.Hour), Status: "active"},
		{Domain: "one-day.invalid", NotAfter: ptr(24 * time.Hour), Status: "active"},
		{Domain: "fifteen-days.invalid", NotAfter: ptr(15 * 24 * time.Hour), Status: "active"},
		{Domain: "fifteen-plus.invalid", NotAfter: ptr(15*24*time.Hour + time.Second), Status: "expiring"},
	}
	if err := st.DB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}

	router := chi.NewRouter()
	registerCertAndDNSRoutes(router, router, AdminDeps{Store: st, now: func() time.Time { return frozen }})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/certs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/certs 返回 %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Certs []struct {
			Domain   string `json:"domain"`
			Status   string `json:"status"`
			DaysLeft int    `json:"days_left"`
			NotAfter string `json:"not_after"`
		} `json:"certs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	byDom := make(map[string]struct {
		status string
		days   int
		na     string
	}, len(body.Certs))
	for _, c := range body.Certs {
		byDom[c.Domain] = struct {
			status string
			days   int
			na     string
		}{c.Status, c.DaysLeft, c.NotAfter}
	}
	want := map[string]struct {
		status string
		days   int
		hasNA  bool
	}{
		"missing.invalid":      {"unknown", 0, false},
		"past.invalid":         {"expired", 0, true},
		"exact.invalid":        {"expired", 0, true},
		"one-sec.invalid":      {"expiring", 0, true},
		"twelve-hours.invalid": {"expiring", 0, true},
		"one-day.invalid":      {"expiring", 1, true},
		"fifteen-days.invalid": {"expiring", 15, true},
		"fifteen-plus.invalid": {"active", 15, true},
	}
	for dom, exp := range want {
		got, ok := byDom[dom]
		if !ok {
			t.Fatalf("缺少证书 %s", dom)
		}
		if got.status != exp.status || got.days != exp.days || (got.na != "") != exp.hasNA {
			t.Errorf("%s: got status=%q days=%d na=%q, want status=%q days=%d hasNA=%t",
				dom, got.status, got.days, got.na, exp.status, exp.days, exp.hasNA)
		}
	}
}

func TestOfflineCertRenewalSanitizationAndParity(t *testing.T) {
	const (
		fakeToken = "FAKE_CF_TOKEN_7777"
		fakeBody  = "FAKE_ACME_BODY_8888"
		fakeURL   = "https://dns.secret.invalid/api?token=" + fakeToken
	)
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db := st.DB()
	_ = st.SetSetting(t.Context(), store.SettingCFToken, "GLOBAL_FALLBACK_TOKEN")

	certPEM, keyPEM, shaHex, err := protocol.GenerateSelfSignedCertPEM("renew-ok.invalid")
	if err != nil {
		t.Fatal(err)
	}

	// 1. 指定提供商不存在或凭据损坏时，严禁静默回退到全局 CF Token
	badProv := store.DNSProvider{Name: "broken-creds", ProviderType: "cloudflare", CredentialsJSON: "{broken"}
	if err := db.Create(&badProv).Error; err != nil {
		t.Fatal(err)
	}
	called := 0
	noCallIssuer := fakeCertIssuer{fn: func(ctx context.Context, opts gateway.IssueCertOptions) (string, string, string, gateway.ManagedCertSummary, error) {
		called++
		return certPEM, keyPEM, shaHex, gateway.ManagedCertSummary{}, nil
	}}
	missingProvCert := store.ManagedCertificate{Domain: "missing-prov.invalid", ChallengeType: "dns01", DNSProviderID: 9999, AutoRenew: true}
	brokenCredCert := store.ManagedCertificate{Domain: "broken-cred.invalid", ChallengeType: "dns01", DNSProviderID: badProv.ID, AutoRenew: true}
	if err := db.Create(&missingProvCert).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&brokenCredCert).Error; err != nil {
		t.Fatal(err)
	}
	autoRenewExpiringCertsWithIssuer(t.Context(), st, noCallIssuer, nil, nil, time.Now().UTC())
	if called != 0 {
		t.Fatalf("指定提供商读取失败时回退调用了签发器 %d 次", called)
	}
	var gotMissing, gotBroken store.ManagedCertificate
	_ = db.First(&gotMissing, missingProvCert.ID).Error
	_ = db.First(&gotBroken, brokenCredCert.ID).Error
	if gotMissing.LastError == "" || gotBroken.LastError == "" {
		t.Fatalf("读取失败未记录 last_error: %q / %q", gotMissing.LastError, gotBroken.LastError)
	}

	// 2. 上游签发报错含 URL / 凭据 / 响应正文：手动和自动路径均不得泄露到响应、数据库和日志
	prov := store.DNSProvider{Name: "valid-cf", ProviderType: "cloudflare", CredentialsJSON: fmt.Sprintf(`{"api_token":%q}`, fakeToken)}
	if err := db.Create(&prov).Error; err != nil {
		t.Fatal(err)
	}
	expiring := time.Now().UTC().Add(24 * time.Hour)
	failCert := store.ManagedCertificate{
		Domain: "fail.invalid", SANsJSON: `["fail.invalid"]`, ChallengeType: "dns01",
		DNSProviderID: prov.ID, AutoRenew: true, AutoDeploy: true, NotAfter: &expiring,
	}
	if err := db.Create(&failCert).Error; err != nil {
		t.Fatal(err)
	}
	leakIssuer := fakeCertIssuer{fn: func(ctx context.Context, opts gateway.IssueCertOptions) (string, string, string, gateway.ManagedCertSummary, error) {
		return "", "", "", gateway.ManagedCertSummary{}, statusErr{
			code: http.StatusForbidden,
			msg:  fmt.Sprintf("GET %s failed: %s", fakeURL, fakeBody),
		}
	}}
	router := chi.NewRouter()
	registerCertAndDNSRoutes(router, router, AdminDeps{Store: st, certIssuer: leakIssuer})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/certs/%d/renew", failCert.ID), nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("手动续期失败返回 %d，预期 400", rec.Code)
	}
	autoRenewExpiringCertsWithIssuer(t.Context(), st, leakIssuer, nil, nil, time.Now().UTC())
	var failAfter store.ManagedCertificate
	_ = db.First(&failAfter, failCert.ID).Error
	for _, secret := range []string{fakeToken, fakeBody, "dns.secret.invalid"} {
		if strings.Contains(rec.Body.String(), secret) || strings.Contains(failAfter.LastError, secret) || strings.Contains(logBuf.String(), secret) {
			t.Fatalf("续期失败泄露敏感标记 %q: resp=%q last_error=%q log=%q", secret, rec.Body.String(), failAfter.LastError, logBuf.String())
		}
	}
	if !strings.Contains(rec.Body.String(), "HTTP 403") || !strings.Contains(failAfter.LastError, "HTTP 403") {
		t.Fatalf("续期失败丢失状态码: resp=%q last_error=%q", rec.Body.String(), failAfter.LastError)
	}

	// 3. 自动续期与手动续期成功结果一致，且解析失败不部署
	badPEMIssuer := fakeCertIssuer{fn: func(ctx context.Context, opts gateway.IssueCertOptions) (string, string, string, gateway.ManagedCertSummary, error) {
		return "not-a-pem", keyPEM, shaHex, gateway.ManagedCertSummary{}, nil
	}}
	badRouter := chi.NewRouter()
	registerCertAndDNSRoutes(badRouter, badRouter, AdminDeps{Store: st, certIssuer: badPEMIssuer})
	recBad := httptest.NewRecorder()
	badRouter.ServeHTTP(recBad, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/certs/%d/renew", failCert.ID), nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("无效 PEM 续期返回 %d，预期 400", recBad.Code)
	}

	okIssuer := fakeCertIssuer{fn: func(ctx context.Context, opts gateway.IssueCertOptions) (string, string, string, gateway.ManagedCertSummary, error) {
		if opts.DNSProviderType != "cloudflare" || opts.DNSCredentials["api_token"] != fakeToken {
			return "", "", "", gateway.ManagedCertSummary{}, errors.New("wrong creds")
		}
		return certPEM, keyPEM, shaHex, gateway.ManagedCertSummary{}, nil
	}}
	cManual := store.ManagedCertificate{Domain: "manual-ok.invalid", SANsJSON: `["manual-ok.invalid"]`, ChallengeType: "dns01", DNSProviderID: prov.ID, AutoRenew: false, NotAfter: &expiring}
	cAuto := store.ManagedCertificate{Domain: "auto-ok.invalid", SANsJSON: `["auto-ok.invalid"]`, ChallengeType: "dns01", DNSProviderID: prov.ID, AutoRenew: true, NotAfter: &expiring}
	_ = db.Create(&cManual).Error
	_ = db.Create(&cAuto).Error

	okRouter := chi.NewRouter()
	registerCertAndDNSRoutes(okRouter, okRouter, AdminDeps{Store: st, certIssuer: okIssuer})
	recOK := httptest.NewRecorder()
	okRouter.ServeHTTP(recOK, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/certs/%d/renew", cManual.ID), nil))
	if recOK.Code != http.StatusOK {
		t.Fatalf("手动续期成功路径返回 %d: %s", recOK.Code, recOK.Body.String())
	}
	// 清掉前面干扰续期的失败记录以单测自动续期
	_ = db.Where("id NOT IN ?", []uint{cManual.ID, cAuto.ID}).Delete(&store.ManagedCertificate{}).Error
	autoRenewExpiringCertsWithIssuer(t.Context(), st, okIssuer, nil, nil, time.Now().UTC())
	var mAfter, aAfter store.ManagedCertificate
	_ = db.First(&mAfter, cManual.ID).Error
	_ = db.First(&aAfter, cAuto.ID).Error
	if mAfter.SHA256 != shaHex || aAfter.SHA256 != shaHex || mAfter.Issuer != aAfter.Issuer ||
		mAfter.SANsJSON != aAfter.SANsJSON || mAfter.Status != "active" || aAfter.Status != "active" ||
		mAfter.LastError != "" || aAfter.LastError != "" {
		t.Fatalf("手动与自动续期结果不一致: manual=%+v auto=%+v", mAfter, aAfter)
	}
}

func TestOfflineAlertEventsErrors(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db := st.DB()
	router := chi.NewRouter()
	registerAdminSettingsRoutes(router, AdminDeps{Store: st})

	req := func(method, path string, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != want {
			t.Fatalf("%s %s 返回 %d，预期 %d，正文=%s", method, path, rec.Code, want, rec.Body.String())
		}
		return strings.TrimSpace(rec.Body.String())
	}

	// 空列表返回 []，清空空表成功
	if body := req(http.MethodGet, "/api/alerts/events", http.StatusOK); body != "[]" {
		t.Fatalf("空告警表应返回 []，实际: %s", body)
	}
	req(http.MethodDelete, "/api/alerts/events", http.StatusOK)

	// 写入记录后测试删除中止与忽略触发器
	ev := store.AlertEvent{NodeID: 1, NodeName: "n1", RuleType: "offline", Channel: "webhook", Status: "sent"}
	if err := db.Create(&ev).Error; err != nil {
		t.Fatal(err)
	}
	for _, trig := range []string{
		"BEFORE DELETE ON alert_events BEGIN SELECT RAISE(ABORT, 'rollback-events'); END",
		"BEFORE DELETE ON alert_events BEGIN SELECT RAISE(IGNORE); END",
	} {
		if err := db.Exec("CREATE TRIGGER test_alert_del " + trig).Error; err != nil {
			t.Fatal(err)
		}
		req(http.MethodDelete, "/api/alerts/events", http.StatusInternalServerError)
		if err := db.Exec("DROP TRIGGER test_alert_del").Error; err != nil {
			t.Fatal(err)
		}
		var cnt int64
		if err := db.Model(&store.AlertEvent{}).Count(&cnt).Error; err != nil || cnt != 1 {
			t.Fatalf("失败的清空修改了数据: cnt=%d err=%v", cnt, err)
		}
	}

	// 正常清空
	req(http.MethodDelete, "/api/alerts/events", http.StatusOK)
	if body := req(http.MethodGet, "/api/alerts/events", http.StatusOK); body != "[]" {
		t.Fatalf("清空后应返回 []，实际: %s", body)
	}

	// 表不存在模拟读取失败，不能返回 200 空列表
	if err := db.Migrator().DropTable(&store.AlertEvent{}); err != nil {
		t.Fatal(err)
	}
	req(http.MethodGet, "/api/alerts/events", http.StatusInternalServerError)
	req(http.MethodDelete, "/api/alerts/events", http.StatusInternalServerError)
}
