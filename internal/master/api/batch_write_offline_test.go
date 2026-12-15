package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 通过内存库模拟写入被拒绝、静默跳过和过期表单 ---
func TestOfflineBatchWrite(t *testing.T) {
	const original = `{"counter":9007199254740993,"tcpBrutal":{"rate_mbps":12}}`
	const toggle = `{"config":{"total_rate_mbps":90},"toggle_all_tcp":true}`
	const overrides = `{"inbound_overrides":{"1":{"enabled":true,"rate_mbps":12},"2":{"enabled":true},"3":{"enabled":true}}}`
	for _, tc := range []struct {
		name, second, trigger, body string
		status                      int
	}{
		{"reject second", "{}", "BEFORE UPDATE OF settings_json ON inbounds WHEN OLD.tag='second' BEGIN SELECT RAISE(ABORT,'test'); END", toggle, 500},
		{"ignore version", "{}", "BEFORE UPDATE OF config_version ON nodes BEGIN SELECT RAISE(IGNORE); END", toggle, 500},
		{"invalid settings", "{", "", toggle, 400},
		{"null settings", "null", "", toggle, 400},
		{"invalid nested settings", `{"tcpBrutal":[]}`, "", toggle, 400},
		{"duplicate option", `{"tcpBrutal":{"enabled":false,"enabled":true}}`, "", toggle, 400},
		{"conflicting toggle", `{"tcpBrutal":{"Enabled":false}}`, "", toggle, 400},
		{"conflicting merge", `{"TCPBrutal":{}}`, "", toggle, 400},
		{"stale form", "{}", "", `{"inbound_overrides":{"1":{"enabled":true},"999":{}}}`, 400},
		{"save twice", "{}", "", toggle, 200},
		{"inbounds only", "{}", "", overrides, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, send := offlineNodeRouter(t, "nodes")
			db := st.DB()
			node := store.Node{Name: "offline", ConfigVersion: 7, BrutalConfigJSON: `{"rate_configured":true,"total_rate_mbps":100}`}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			rows := []store.Inbound{
				{NodeID: node.ID, Tag: "first", Protocol: "vless", ListenPort: 15001, SettingsJSON: original},
				{NodeID: node.ID, Tag: "second", Protocol: "vless", ListenPort: 15002, SettingsJSON: tc.second},
				{NodeID: node.ID, Tag: "skip", Protocol: "hysteria2", ListenPort: 15003, SettingsJSON: "{}"},
			}
			if err := db.Create(&rows).Error; err != nil {
				t.Fatal(err)
			}
			if tc.trigger != "" {
				if err := db.Exec("CREATE TRIGGER fail_batch " + tc.trigger).Error; err != nil {
					t.Fatal(err)
				}
			}
			path := fmt.Sprintf("%d/brutal/config", node.ID)
			save := func() {
				t.Helper()
				if status := send(http.MethodPost, path, tc.body); status != tc.status {
					t.Fatalf("status = %d, want %d", status, tc.status)
				}
			}
			save()
			if tc.status == 200 {
				save()
			}
			var got store.Node
			if err := db.First(&got, node.ID).Error; err != nil {
				t.Fatal(err)
			}
			var after []store.Inbound
			if err := db.Order("id").Find(&after).Error; err != nil || len(after) != len(rows) {
				t.Fatalf("read inbounds: %d, %v", len(after), err)
			}
			if tc.status != 200 {
				if got.ConfigVersion != node.ConfigVersion || got.BrutalConfigJSON != node.BrutalConfigJSON {
					t.Fatal("partial node update")
				}
				for i := range rows {
					if after[i].SettingsJSON != rows[i].SettingsJSON {
						t.Fatalf("partial inbound update: %d", i)
					}
				}
				return
			}
			configChanged := got.BrutalConfigJSON != node.BrutalConfigJSON
			if got.ConfigVersion != 8 || configChanged != (tc.body == toggle) || after[2].SettingsJSON != "{}" {
				t.Fatalf("unexpected version or settings, version=%d", got.ConfigVersion)
			}
			for i, row := range after[:2] {
				var saved struct {
					Counter   int64
					TCPBrutal struct {
						Enabled bool
						Rate    int `json:"rate_mbps"`
					}
				}
				if err := json.Unmarshal([]byte(row.SettingsJSON), &saved); err != nil || !saved.TCPBrutal.Enabled {
					t.Fatalf("settings %d: %s", i, row.SettingsJSON)
				}
				if i == 0 && (saved.Counter != 9007199254740993 || saved.TCPBrutal.Rate != 12) {
					t.Fatalf("lost settings: %s", row.SettingsJSON)
				}
			}
		})
	}
}

func TestOfflineBatchWriteRateConfiguredState(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	db := st.DB()
	node := store.Node{Name: "rate-node", ConfigVersion: 1, BrutalConfigJSON: "{}"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%d/brutal/config", node.ID)

	// 1. 保存未设速率的节点基础参数（无活跃共享 Brutal 入站）应保持 RateConfigured=false
	if status := send(http.MethodPost, path, `{"config":{"default_engine":"brutal","total_rate_mbps":0,"rate_configured":false}}`); status != 200 {
		t.Fatalf("unconfigured save status = %d", status)
	}
	var got store.Node
	if err := db.First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if cfg := protocol.ParseNodeBrutalConfig(got.BrutalConfigJSON); cfg.RateConfigured {
		t.Fatalf("expected RateConfigured=false without rate, got %s", got.BrutalConfigJSON)
	}

	// 2. 显式回传 normalized 的 total_rate_mbps=200 且 rate_configured=false 不得被强改成 true (C03)
	if status := send(http.MethodPost, path, `{"config":{"default_engine":"brutal","total_rate_mbps":200,"rate_configured":false}}`); status != 200 {
		t.Fatalf("round-trip save status = %d", status)
	}
	if err := db.First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if cfg := protocol.ParseNodeBrutalConfig(got.BrutalConfigJSON); cfg.RateConfigured {
		t.Fatalf("expected RateConfigured=false preserved on round-trip with 200 Mbps, got %s", got.BrutalConfigJSON)
	}

	// 3. F04: 传 rate_configured=true 却省略 total_rate_mbps（或 < 5 Mbps）必须返回 400！
	for _, badBody := range []string{
		`{"config":{"rate_configured":true}}`,
		`{"config":{"rate_configured":true,"total_rate_mbps":0}}`,
		`{"config":{"rate_configured":true,"total_rate_mbps":4}}`,
		`{"config":{"total_rate_mbps":4}}`,
	} {
		if status := send(http.MethodPost, path, badBody); status != http.StatusBadRequest {
			t.Fatalf("F04: %s => status %d, want 400", badBody, status)
		}
	}

	// 4. 显式保存 5 Mbps 低带宽档应完整保留且标记 RateConfigured=true (C03)
	if status := send(http.MethodPost, path, `{"config":{"default_engine":"brutal","total_rate_mbps":5}}`); status != 200 {
		t.Fatalf("5 Mbps save status = %d", status)
	}
	if err := db.First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if cfg := protocol.ParseNodeBrutalConfig(got.BrutalConfigJSON); !cfg.RateConfigured || cfg.TotalRateMbps != 5 {
		t.Fatalf("expected RateConfigured=true rate=5, got %+v (%s)", cfg, got.BrutalConfigJSON)
	}

	// 5. 显式保存本机带宽上限后，标记 RateConfigured=true
	if status := send(http.MethodPost, path, `{"config":{"default_engine":"brutal","total_rate_mbps":600}}`); status != 200 {
		t.Fatalf("explicit rate save status = %d", status)
	}
	if err := db.First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if cfg := protocol.ParseNodeBrutalConfig(got.BrutalConfigJSON); !cfg.RateConfigured || cfg.TotalRateMbps != 600 {
		t.Fatalf("expected RateConfigured=true rate=600, got %+v (%s)", cfg, got.BrutalConfigJSON)
	}
}

func TestOfflineBatchWritePartialPatchConflictAndUnknownSubfields(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	db := st.DB()
	initialCfg := `{"enabled":true,"default_engine":"brutal","strategy":"smart_auto","rate_configured":false,"total_rate_mbps":200,"cwnd_gain":25,"custom_ports":[{"id":"cp1","name":"ExtSSH","enabled":true,"listen_port":2443,"target_addr":"127.0.0.1:22","rate_mbps":30}]}`
	node := store.Node{Name: "patch-node", ConfigVersion: 10, BrutalConfigJSON: initialCfg}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	inb := store.Inbound{
		NodeID:       node.ID,
		Tag:          "vless-1",
		Protocol:     "vless",
		ListenPort:   16001,
		SettingsJSON: `{"decryption":"none","tcpBrutal":{"enabled":true,"rate_mbps":30,"future_flag":42}}`,
	}
	if err := db.Create(&inb).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%d/brutal/config", node.ID)

	// 1. C01/C02/B08: Lightweight partial toggle (no `config`) flips first_packet_redundancy while preserving custom_ports, cwnd_gain, rate_configured=false, AND unknown top-level fields!
	initialWithUnknown := `{"enabled":true,"default_engine":"brutal","strategy":"smart_auto","rate_configured":false,"total_rate_mbps":200,"cwnd_gain":25,"future_top_level":{"k":"keep-me"},"custom_ports":[{"id":"cp1","name":"ExtSSH","enabled":true,"listen_port":2443,"target_addr":"127.0.0.1:22","rate_mbps":30}]}`
	if err := db.Model(&store.Node{}).Where("id = ?", node.ID).Update("brutal_config_json", initialWithUnknown).Error; err != nil {
		t.Fatal(err)
	}
	if status := send(http.MethodPost, path, `{"first_packet_redundancy":true,"expected_config_version":10}`); status != 200 {
		t.Fatalf("partial first_packet toggle status = %d", status)
	}
	var got store.Node
	if err := db.First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	cfg := protocol.ParseNodeBrutalConfig(got.BrutalConfigJSON)
	if !cfg.FirstPacketRedundancyEnabled() || cfg.DefaultEngine != protocol.BrutalEngineBrutal || cfg.CwndGain != 25 || cfg.RateConfigured || len(cfg.CustomPorts) != 1 || cfg.CustomPorts[0].ListenPort != 2443 {
		t.Fatalf("partial patch clobbered stored config: %+v (%s)", cfg, got.BrutalConfigJSON)
	}
	if !strings.Contains(got.BrutalConfigJSON, `"future_top_level"`) || !strings.Contains(got.BrutalConfigJSON, `"keep-me"`) {
		t.Fatalf("B08: partial first_packet_redundancy patch dropped unknown top-level field: %s", got.BrutalConfigJSON)
	}
	if got.ConfigVersion != 11 {
		t.Fatalf("expected ConfigVersion=11, got %d", got.ConfigVersion)
	}

	// 2. C02: Stale expected_config_version (10 != 11) must be rejected with 409 Conflict!
	if status := send(http.MethodPost, path, `{"first_packet_redundancy":false,"expected_config_version":10}`); status != http.StatusConflict {
		t.Fatalf("stale version status = %d, want 409", status)
	}

	// 3. C01: Turn off all TCP inbounds + built-in first-packet WITHOUT `config` must NOT drop custom_ports!
	if status := send(http.MethodPost, path, `{"toggle_all_tcp":false,"first_packet_redundancy":false,"expected_config_version":11}`); status != 200 {
		t.Fatalf("toggle_all_tcp=false partial status = %d", status)
	}
	if err := db.First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	cfg = protocol.ParseNodeBrutalConfig(got.BrutalConfigJSON)
	if cfg.FirstPacketRedundancyEnabled() || len(cfg.CustomPorts) != 1 || cfg.CustomPorts[0].ListenPort != 2443 {
		t.Fatalf("disable-all partial patch lost custom_ports: %+v", cfg)
	}

	// 4. C02: Explicit inbound override preserves unknown subfield (`future_flag: 42`).
	if status := send(http.MethodPost, path, fmt.Sprintf(`{"inbound_overrides":{"%d":{"enabled":true,"rate_mbps":50}}}`, inb.ID)); status != 200 {
		t.Fatalf("explicit inbound override status = %d", status)
	}
	var updatedInb store.Inbound
	if err := db.First(&updatedInb, inb.ID).Error; err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(updatedInb.SettingsJSON), &parsed); err != nil {
		t.Fatalf("unmarshal updated inbound: %v", err)
	}
	tb, _ := parsed["tcpBrutal"].(map[string]any)
	if tb == nil || tb["future_flag"] != float64(42) || tb["rate_mbps"] != float64(50) || tb["enabled"] != true {
		t.Fatalf("unknown tcpBrutal subfield lost or wrong update: %s", updatedInb.SettingsJSON)
	}
}

func TestOfflineBatchWriteAuditB03F04AndB08AtomicState(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "b03-f04-b08.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db := st.DB()

	node := store.Node{
		Name:             "brutal-guard",
		ConfigVersion:    5,
		BrutalConfigJSON: `{"default_engine":"brutal","rate_configured":false,"total_rate_mbps":200}`,
	}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	inbActive := store.Inbound{
		NodeID:       node.ID,
		Tag:          "active-brutal",
		Protocol:     "vless",
		ListenPort:   20101,
		Enabled:      true,
		SettingsJSON: `{"tcpBrutal":{"enabled":false}}`,
	}
	inbDisabled := store.Inbound{
		NodeID:       node.ID,
		Tag:          "disabled-brutal",
		Protocol:     "vless",
		ListenPort:   20102,
		Enabled:      true,
		SettingsJSON: `{"tcpBrutal":{"enabled":true}}`,
	}
	if err := db.Create(&inbActive).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&inbDisabled).Error; err != nil {
		t.Fatal(err)
	}
	// Mark inbDisabled as disabled in DB (F04 reverse boundary: must NOT block unconfigured config saves!).
	if err := db.Model(&inbDisabled).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	registerAdminNodeRoutes(r, AdminDeps{Store: st})

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. B03: toggle_all_tcp=true MUST be rejected (400) because active-brutal uses shared pool while rate_configured=false!
	rec := doReq(http.MethodPost, fmt.Sprintf("/api/nodes/%d/brutal/config", node.ID), `{"toggle_all_tcp":true,"expected_config_version":5}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("B03: expected 400 rejecting shared-pool brutal without confirmed rate, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify transaction rolled back completely.
	var checkInb store.Inbound
	if err := db.First(&checkInb, inbActive.ID).Error; err != nil {
		t.Fatal(err)
	}
	if protocol.ParseInboundBrutalSpec([]byte(checkInb.SettingsJSON)).Enabled {
		t.Fatalf("B03: failed batch leaked enabled=true to inbound: %s", checkInb.SettingsJSON)
	}

	// 2. F04 reverse boundary: disabled inbound with tcpBrutal.enabled=true MUST NOT block saving unconfigured node config!
	rec = doReq(http.MethodPost, fmt.Sprintf("/api/nodes/%d/brutal/config", node.ID),
		fmt.Sprintf(`{"config":{"rate_configured":false,"total_rate_mbps":0},"inbound_overrides":{"%d":{"enabled":true,"rate_mbps":5}},"expected_config_version":5}`, inbActive.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("F04: disabled inbound must not block per-port 5 Mbps save, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. F04 general node PUT validation: PUT /api/nodes/{id} rejects {"rate_configured":true} without valid rate!
	rec = doReq(http.MethodPut, fmt.Sprintf("/api/nodes/%d", node.ID), `{"brutal_config_json":"{\"rate_configured\":true}"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("F04: PUT /api/nodes/{id} must reject rate_configured=true without total_rate_mbps, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. B08: Single-transaction GET /api/nodes/{id}/brutal/state returns matching config_version, config, and inbounds!
	rec = doReq(http.MethodGet, fmt.Sprintf("/api/nodes/%d/brutal/state", node.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("B08: GET /brutal/state status = %d: %s", rec.Code, rec.Body.String())
	}
	var stateResp struct {
		NodeID        uint                      `json:"node_id"`
		ConfigVersion int64                     `json:"config_version"`
		Config        protocol.NodeBrutalConfig `json:"config"`
		Inbounds      []brutalInboundSummary    `json:"inbounds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stateResp); err != nil {
		t.Fatalf("decode /brutal/state: %v", err)
	}
	if stateResp.NodeID != node.ID || stateResp.ConfigVersion != 6 || len(stateResp.Inbounds) != 2 || stateResp.Config.RateConfigured || !stateResp.Inbounds[0].TCPBrutal.Enabled || stateResp.Inbounds[0].TCPBrutal.RateMbps != 5 {
		t.Fatalf("B08: unexpected atomic /brutal/state response: %+v", stateResp)
	}
}

func TestOfflineRound4PortRateValidationAndLegacySkylineCleanup(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "r02-r05.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db := st.DB()

	node := store.Node{
		Name:             "r02-r05-node",
		ConfigVersion:    12,
		BrutalConfigJSON: `{"enabled":true,"default_engine":"skyline","skyline_preset":"aggressive","skyline_redundancy":true,"rate_configured":true,"total_rate_mbps":100,"future_key":"keep"}`,
	}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	inb := store.Inbound{
		NodeID:       node.ID,
		Tag:          "vless-r02",
		Protocol:     "vless",
		ListenPort:   21001,
		Enabled:      true,
		SettingsJSON: `{"decryption":"none","tcpBrutal":{"enabled":true,"rate_mbps":0}}`,
	}
	if err := db.Create(&inb).Error; err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	registerAdminNodeRoutes(r, AdminDeps{Store: st})
	registerAdminInboundRoutes(r, AdminDeps{Store: st})

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// R02: saveBrutalBatch rejects invalid per-port rates (1, 3, 4, 20001, -1) on both inbound_overrides and custom_ports!
	for _, badRate := range []int{-1, 1, 3, 4, 20001} {
		body := fmt.Sprintf(`{"inbound_overrides":{"%d":{"enabled":true,"rate_mbps":%d}}}`, inb.ID, badRate)
		if rec := doReq(http.MethodPost, fmt.Sprintf("/api/nodes/%d/brutal/config", node.ID), body); rec.Code != http.StatusBadRequest {
			t.Fatalf("R02 inbound override rate=%d => status %d, want 400 (%s)", badRate, rec.Code, rec.Body.String())
		}
		cpBody := fmt.Sprintf(`{"config":{"rate_configured":true,"total_rate_mbps":100,"custom_ports":[{"id":"c1","name":"ext","enabled":true,"listen_port":22001,"target_addr":"127.0.0.1:22","rate_mbps":%d}]}}`, badRate)
		if rec := doReq(http.MethodPost, fmt.Sprintf("/api/nodes/%d/brutal/config", node.ID), cpBody); rec.Code != http.StatusBadRequest {
			t.Fatalf("R02 custom_port rate=%d => status %d, want 400 (%s)", badRate, rec.Code, rec.Body.String())
		}
	}

	// R02: Single-inbound PUT rejects rate_mbps=3 while accepting 0 and 5!
	if rec := doReq(http.MethodPut, fmt.Sprintf("/api/inbounds/%d", inb.ID), `{"settings_json":"{\"decryption\":\"none\",\"tcpBrutal\":{\"enabled\":true,\"rate_mbps\":3}}"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("R02 single-inbound PUT rate=3 => status %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, fmt.Sprintf("/api/inbounds/%d", inb.ID), `{"settings_json":"{\"decryption\":\"none\",\"tcpBrutal\":{\"enabled\":true,\"rate_mbps\":5}}"}`); rec.Code != http.StatusOK {
		t.Fatalf("R02 single-inbound PUT rate=5 => status %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// R05: Partial first_packet_redundancy patch cleans retired skyline keys in raw DB JSON while keeping unknown future fields!
	if rec := doReq(http.MethodPost, fmt.Sprintf("/api/nodes/%d/brutal/config", node.ID), `{"first_packet_redundancy":true}`); rec.Code != http.StatusOK {
		t.Fatalf("R05 partial patch status %d: %s", rec.Code, rec.Body.String())
	}
	var updatedNode store.Node
	if err := db.First(&updatedNode, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(updatedNode.BrutalConfigJSON, "skyline") {
		t.Fatalf("R05: partial patch left legacy skyline keys in raw DB JSON: %s", updatedNode.BrutalConfigJSON)
	}
	if !strings.Contains(updatedNode.BrutalConfigJSON, `"future_key":"keep"`) || !strings.Contains(updatedNode.BrutalConfigJSON, `"default_engine":"brutal"`) {
		t.Fatalf("R05: partial patch failed to clean engine or preserve future_key: %s", updatedNode.BrutalConfigJSON)
	}
}
