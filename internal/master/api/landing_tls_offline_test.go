package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 只构建同步帧，不连接节点或启动代理 ---
func TestOfflineInboundLandingRotation(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	const domain = "landing.invalid"
	nodes := []store.Node{
		{Name: "landing", PublicHost: domain, ConfigVersion: 10},
		{Name: "transit", ConfigVersion: 20},
		{Name: "other", ConfigVersion: 30},
	}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	rows := []store.Inbound{
		{NodeID: nodes[0].ID, Tag: "first", Protocol: "anytls", TLSMode: "tls", ListenPort: 8443, SNIOrDomain: domain},
		{NodeID: nodes[0].ID, Tag: "second", Protocol: "trojan", TLSMode: "tls", ListenPort: 9443, SNIOrDomain: domain},
		{NodeID: nodes[1].ID, Tag: "one", Protocol: "socks5", TLSMode: "none", ListenPort: 20001},
		{NodeID: nodes[1].ID, Tag: "two", Protocol: "socks5", TLSMode: "none", ListenPort: 20002},
		{NodeID: nodes[2].ID, Tag: "unused", Protocol: "socks5", TLSMode: "none", ListenPort: 20003},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	route := func(name string, entry, landing int) store.ChainRoute {
		return store.ChainRoute{Name: name, TransitNodeID: rows[entry].NodeID, TransitInboundID: rows[entry].ID, LandingNodeID: rows[landing].NodeID, LandingInboundID: rows[landing].ID}
	}
	chains := []store.ChainRoute{route("one", 2, 0), route("two", 3, 1), route("client", 4, 0), route("external", 4, 1), route("disabled", 4, 0)}
	chains[2].DeliveryMode = "client_dialer"
	chains[3].ChainType = "node_to_http"
	if err := db.Create(&chains).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&chains[4]).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}

	checkVersions := func(landing, transit int64) {
		t.Helper()
		var versions []int64
		if err := db.Model(&store.Node{}).Order("id").Pluck("config_version", &versions).Error; err != nil || !slices.Equal(versions, []int64{landing, transit, 30}) {
			t.Fatalf("配置版本 %v，预期 %d/%d/30，错误 %v", versions, landing, transit, err)
		}
	}
	checkPins := func(version int64, first, second string) {
		t.Helper()
		cfg, err := hub.BuildNodeConfig(t.Context(), st, nodes[1].ID)
		if err != nil || cfg.Version != version || len(cfg.ChainOutbounds) != 2 {
			t.Fatalf("中转同步帧无效，错误 %v", err)
		}
		pins := map[string]string{}
		for _, ch := range cfg.ChainOutbounds {
			var out struct {
				Pin    string `json:"certSha256"`
				Stream struct {
					TLS struct {
						Pin string `json:"pinnedPeerCertSha256"`
					} `json:"tlsSettings"`
				} `json:"streamSettings"`
			}
			if err := json.Unmarshal(ch.SettingsJSON, &out); err != nil {
				t.Fatal(err)
			}
			if ch.Protocol == "anytls" {
				pins[ch.Protocol] = out.Pin
			} else {
				pins[ch.Protocol] = out.Stream.TLS.Pin
			}
		}
		if pins["anytls"] != first || pins["trojan"] != second {
			t.Fatal("两条链路未使用各自最新的落地证书指纹")
		}
	}
	cert, key, pin, err := protocol.GenerateSelfSignedCertPEM(domain)
	if err != nil {
		t.Fatal(err)
	}
	record := store.ManagedCertificate{Domain: domain, CertPEM: cert, KeyPEM: key, ChallengeType: "upload"}
	if err := db.Create(&record).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TRIGGER reject_transit BEFORE UPDATE OF config_version ON nodes WHEN OLD.name='transit' BEGIN SELECT RAISE(ABORT,'test-db-error'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := deployCertToMatchingInbounds(t.Context(), st, nil, record.ID); err == nil {
		t.Fatal("中转更新失败应回滚证书部署")
	}
	checkVersions(10, 20)
	var count int64
	if err := db.Model(&store.Inbound{}).Where("settings_json LIKE ?", "%tlsCertPem%").Count(&count).Error; err != nil || count != 0 {
		t.Fatal("失败后仍有证书写入")
	}
	if err := db.Exec("DROP TRIGGER reject_transit").Error; err != nil {
		t.Fatal(err)
	}
	if deployed, err := deployCertToMatchingInbounds(t.Context(), st, nil, record.ID); err != nil || deployed != 1 {
		t.Fatalf("实际部署节点数 %d，错误 %v", deployed, err)
	}
	checkVersions(11, 21)
	checkPins(21, pin, pin)

	path := fmt.Sprintf("/%d", rows[0].ID)
	send(http.MethodPut, path, `{"name":"renamed"}`, http.StatusOK)
	checkVersions(12, 21)
	cert, key, next, err := protocol.GenerateSelfSignedCertPEM(domain)
	if err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"tlsCertSource":"custom","tlsCertPem":%q,"tlsKeyPem":%q}`, cert, key)
	send(http.MethodPut, path, fmt.Sprintf(`{"settings_json":%q}`, raw), http.StatusOK)
	checkVersions(13, 22)
	checkPins(22, next, pin)

	// --- 多条链路引用同一落地节点时只推一次，未选用的备用地址不触发同步 ---
	update := func(patch map[string]any, want ...uint) {
		t.Helper()
		change, err := saveNodePatch(db, nodes[0].ID, patch)
		slices.Sort(change.syncIDs)
		if err != nil || !slices.Equal(change.syncIDs, want) {
			t.Fatalf("同步节点 %v，预期 %v，错误 %v", change.syncIDs, want, err)
		}
	}
	const backup = "2001:db8::3"
	update(map[string]any{"public_ipv6": backup})
	checkVersions(13, 22)
	update(map[string]any{"public_host": ""}, nodes[1].ID)
	checkVersions(13, 23)
	cfg, err := hub.BuildNodeConfig(t.Context(), st, nodes[1].ID)
	if err != nil || len(cfg.ChainOutbounds) != 2 {
		t.Fatal("无法构建中转配置")
	}
	for _, out := range cfg.ChainOutbounds {
		if out.TargetHost != backup {
			t.Fatal("中转未切换到备用地址")
		}
	}
	if err := db.Exec("CREATE TRIGGER block_address BEFORE UPDATE OF public_host ON nodes BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := saveNodePatch(db, nodes[0].ID, map[string]any{"public_host": domain}); err == nil {
		t.Fatal("地址未保存时应失败")
	}
	checkVersions(13, 23)
	if err := db.Exec("DROP TRIGGER block_address").Error; err != nil {
		t.Fatal(err)
	}
	local := route("local", 0, 1)
	if err := db.Create(&local).Error; err != nil {
		t.Fatal(err)
	}
	update(map[string]any{"public_host": domain, "report_sec": 45}, nodes[0].ID, nodes[1].ID)
	checkVersions(14, 24)
}
