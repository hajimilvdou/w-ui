package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// --- 仅用内存路由与模拟遥测，覆盖隐藏落地、客户端链、套餐授权及单线用尽 ---
func TestOfflineServiceHealth(t *testing.T) {
	st, send := offlineAdminRouter(t, func(router chi.Router, deps AdminDeps) {
		deps.Hub = hub.NewHub(deps.Store)
		registerDiagnostics(router, deps)
		registerAdminUserRoutes(router, deps)
	})
	db := st.DB()
	create := func(v any) {
		t.Helper()
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	create(&[]store.Node{{Name: "entry", PublicHost: "entry.invalid"}, {Name: "exit", PublicHost: "exit.invalid"}})
	create(&[]store.Inbound{
		{NodeID: 1, Name: "front", Tag: "front", Protocol: "vless", ListenPort: 10101},
		{NodeID: 2, Name: "hidden", Tag: "hidden", Protocol: "vless", ListenPort: 10102},
		{NodeID: 1, Name: "other", Tag: "other", Protocol: "vless", ListenPort: 10103},
	})
	create(&store.ChainRoute{Name: "relay", TransitNodeID: 1, TransitInboundID: 1, LandingNodeID: 2, LandingInboundID: 2, HideLandingNode: true})
	create(&[]store.Plan{{Name: "allow"}, {Name: "restricted", EnforceRules: true}, {Name: "quota", TrafficLimitBytes: 10}})
	create(&[]store.User{
		{Username: "member", PlanID: 1, UUID: "id1", SubToken: "sub1"},
		{Username: "other", PlanID: 2, UUID: "id2", SubToken: "sub2"},
		{Username: "expired", PlanID: 3, UUID: "id3", SubToken: "sub3", TrafficUsedBytes: 10},
	})
	get := func() accountHealth {
		t.Helper()
		rec := send("GET", "nodes/2/impact", "", 200)
		var users []accountHealth
		if err := json.Unmarshal(rec.Body.Bytes(), &users); err != nil || len(users) != 1 || users[0].ID != 1 || len(users[0].Lines) != 1 || users[0].Lines[0].Name != "relay" || len(users[0].Lines[0].Servers) != 2 || strings.Contains(rec.Body.String(), "sub1") {
			t.Fatalf("落地机影响范围错误 %s", rec.Body)
		}
		return users[0]
	}
	get()
	online := map[uint]*hub.NodeLiveState{1: {Online: true, AppliedConfigVersion: 1}}
	rows, err := inspectAccounts(db, online, 0, 2, time.Now())
	if err != nil || len(rows) != 1 || rows[0].Alternatives != 1 {
		t.Fatalf("备用线路 %v %v", rows, err)
	}
	// --- 隐藏落地依赖和备用入口同时存在。入口用尽或将用尽时单列，重置后恢复。 ---
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	create(&store.NodeTrafficDaily{NodeID: 1, StatDate: "2026-12-10", NICTxBytes: 90, NICTotalBytes: 90})
	for _, tc := range []struct {
		quota int64
		at    time.Time
		risk  int
	}{
		{90, now, 1}, {91, now, 1}, {1000, now, 0}, {90, now.AddDate(0, 1, 0), 0}, {0, now, 0},
	} {
		if err := db.Model(&store.Node{}).Where("id = ?", 1).Updates(map[string]any{"monthly_quota_bytes": tc.quota, "quota_reset_day": 1, "traffic_calc_mode": "up_only"}).Error; err != nil {
			t.Fatal(err)
		}
		reports, err := inspectAccounts(db, online, 0, 2, tc.at)
		if err != nil || len(reports) != 1 || reports[0].AtRisk != tc.risk || reports[0].Alternatives != 1-tc.risk || len(reports[0].Lines[0].QuotaWarnings) != tc.risk {
			t.Fatalf("组合配额风险 %+v: %+v %v", tc, reports, err)
		}
	}
	if err := db.Model(&store.ChainRoute{}).Where("id = 1").Update("delivery_mode", "client_dialer").Error; err != nil {
		t.Fatal(err)
	}
	get()
	if err := db.Model(&store.Plan{}).Where("id = 1").Updates(map[string]any{
		"enforce_rules": true, "node_overrides_json": `{"items":{"inb:1":{"quota_gb":1}}}`,
		"forward_quota_json": `{"enabled":true,"max_rules":1,"allowed_chain_ids":[1]}`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	get()
	create(&store.LineUsage{UserID: 1, InboundID: 1, BilledBytes: 1 << 30})
	if got := send("GET", "nodes/2/impact", "", 200).Body.String(); strings.TrimSpace(got) != "[]" {
		t.Fatalf("耗尽线路仍入列 %s", got)
	}
	for path, want := range map[string]string{"users/1/diagnosis": "单线流量已用完", "users/3/diagnosis": "本期流量已用完"} {
		if r := send("GET", path, "", 200); !strings.Contains(r.Body.String(), want) {
			t.Fatal(r.Body.String())
		}
	}
	send("GET", "nodes/99/impact", "", 404)
	send("GET", "users/0/diagnosis", "", 400)
	create(&store.TrafficDaily{UserID: 1, NodeID: 1, InboundID: 3, StatDate: time.Now().UTC().Format(time.DateOnly), RawDownBytes: 51})
	var report usageReport
	r := send("GET", "users/1/usage", "", 200)
	if err := json.Unmarshal(r.Body.Bytes(), &report); err != nil || len(report.History) != 1 || report.History[0].Line != "other" || report.History[0].Server != "entry" || report.History[0].Down != 51 {
		t.Fatal(r.Body.String())
	}
}
