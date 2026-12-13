package hub

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/testutil"
	"w-ui/pkg/protocol"
)

// --- 内存库只有一条连接。读事务结束后才能写证书，同机中转和落地应共用新指纹 ---
func TestOfflineNodeSnapshotLocalTLS(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node := store.Node{Name: "local", PublicHost: "local.invalid"}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	rows := []store.Inbound{
		{NodeID: node.ID, Tag: "transit", Protocol: "http", TLSMode: "none", ListenPort: 18001},
		{NodeID: node.ID, Tag: "landing", Protocol: "anytls", TLSMode: "tls", ListenPort: 18002, SNIOrDomain: node.PublicHost},
	}
	if err := st.DB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	route := store.ChainRoute{Name: "local", TransitNodeID: node.ID, LandingNodeID: node.ID,
		TransitInboundID: rows[0].ID, LandingInboundID: rows[1].ID}
	if err := st.DB().Create(&route).Error; err != nil {
		t.Fatal(err)
	}
	writes := 0
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:tls_writes", func(tx *gorm.DB) {
		if tx.Statement.Table == "inbounds" {
			writes++
		}
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var pin string
	for range 2 {
		cfg, err := BuildNodeConfig(ctx, st, node.ID)
		if err != nil || len(cfg.Inbounds) != 2 || len(cfg.ChainOutbounds) != 1 || writes != 1 {
			t.Fatalf("同机落地配置错误，证书写入 %d 次，错误 %v", writes, err)
		}
		for _, raw := range []json.RawMessage{cfg.Inbounds[1].SettingsJSON, cfg.ChainOutbounds[0].SettingsJSON} {
			var settings struct {
				Pin string `json:"certSha256"`
			}
			if json.Unmarshal(raw, &settings) != nil || settings.Pin == "" || (pin != "" && pin != settings.Pin) {
				t.Fatal("同机链路两端或重复构建时的证书指纹不一致")
			}
			pin = settings.Pin
		}
	}
}

// --- 文件库提供独立读写连接。在两条查询之间提交修改，不用延时猜测执行顺序 ---
func TestOfflineNodeSnapshotConcurrentEdit(t *testing.T) {
	for _, table := range []string{"nodes", "users"} {
		t.Run(table, func(t *testing.T) {
			st, err := store.Open(filepath.Join(testutil.TempDir(t), "snapshot.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			if st.ReadDB() == st.DB() {
				t.Fatal("需要独立的读写连接")
			}
			node := store.Node{Name: "blue", ConfigVersion: 8}
			plan := store.Plan{Name: "group", NodeTagsJSON: `["red"]`, TrafficLimitBytes: 100}
			create := func(row any) {
				t.Helper()
				if err := st.DB().Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			create(&node)
			create(&plan)
			inb := store.Inbound{NodeID: node.ID, Tag: "entry", Protocol: "vless", TLSMode: "none", ListenPort: 18001}
			user := store.User{Username: "member", PlanID: plan.ID, UUID: t.Name(), SubToken: t.Name()}
			create(&inb)
			create(&user)

			// --- 修改前后都不匹配，只有混读新旧两份数据才会误授权 ---
			changed := false
			err = st.ReadDB().Callback().Query().After("gorm:after_query").Register("test:config_edit", func(tx *gorm.DB) {
				if changed || tx.Statement.Table != table {
					return
				}
				changed = true
				_ = tx.AddError(st.UpdateWithSettings(t.Context(), map[string]string{
					store.SettingProbeEnabled: "true", store.SettingProbeWSIntervalSec: "6",
				}, func(db *gorm.DB) error {
					if err := db.Model(&node).Updates(map[string]any{"name": "red", "config_version": 9, "traffic_multiplier": 2}).Error; err != nil {
						return err
					}
					if err := db.Model(&inb).Update("listen_port", 18002).Error; err != nil {
						return err
					}
					return db.Model(&plan).Update("node_tags_json", `["blue"]`).Error
				}))
			})
			if err != nil {
				t.Fatal(err)
			}
			check := func(version int64, port, interval int, quota int64) {
				t.Helper()
				cfg, err := BuildNodeConfig(t.Context(), st, node.ID)
				if err != nil || cfg.Version != version || cfg.TelemetrySec != interval || len(cfg.Inbounds) != 1 ||
					cfg.Inbounds[0].ListenPort != port || cfg.Inbounds[0].UserIDs == nil || len(cfg.Inbounds[0].UserIDs) != 0 ||
					len(cfg.Users) != 1 || cfg.Users[0].QuotaRemainingBytes != quota {
					t.Fatalf("完整配置混用了不同版本，预期版本 %d，错误 %v", version, err)
				}
			}
			if table == "nodes" {
				check(8, 18001, 10, 100)
			} else {
				h := NewHub(st)
				frames, err := h.buildCurrentUserDelta(t.Context(), &agentConn{nodeID: node.ID}, user.ID, user.UUID, false)
				var delta protocol.UserDeltaPayload
				if err != nil || len(frames) != 1 || json.Unmarshal(frames[0].Payload, &delta) != nil ||
					delta.Action != protocol.UserDeltaRemove || !slices.Equal(delta.InboundTags, []string{"entry"}) {
					t.Fatalf("增量授权混用了不同版本，错误 %v", err)
				}
			}
			if !changed {
				t.Fatal("未触发并发修改")
			}
			check(9, 18002, 6, 50)
		})
	}
}
