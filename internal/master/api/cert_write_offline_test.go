package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
)

// --- 仅用占位字符串验证数据库和接口，不签发证书或启动 TLS 服务 ---
func TestOfflineCertWriteDeploy(t *testing.T) {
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			db := st.DB()
			cert := store.ManagedCertificate{Domain: "main.invalid", SANsJSON: `["*.example.invalid"]`, ChallengeType: "upload", CertPEM: "sample-certificate", KeyPEM: "sample-content"}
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
				if strings.Contains(rec.Body.String(), cert.KeyPEM) {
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
