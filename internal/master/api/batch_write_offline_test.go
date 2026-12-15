package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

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
			node := store.Node{Name: "offline", ConfigVersion: 7, BrutalConfigJSON: "{}"}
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

	// 1. 仅保存免填速率的 Skyline 配置（total_rate_mbps=0）不应误标记本机已设速率
	if status := send(http.MethodPost, path, `{"config":{"default_engine":"skyline","total_rate_mbps":0,"rate_configured":false}}`); status != 200 {
		t.Fatalf("skyline-only save status = %d", status)
	}
	var got store.Node
	if err := db.First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if cfg := protocol.ParseNodeBrutalConfig(got.BrutalConfigJSON); cfg.RateConfigured {
		t.Fatalf("expected RateConfigured=false for skyline-only save without rate, got %s", got.BrutalConfigJSON)
	}

	// 2. 显式保存本机带宽上限后，标记 RateConfigured=true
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
