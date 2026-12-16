package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
	"w-ui/pkg/protocol"
)

func TestOfflinePlanExecution(t *testing.T) {
	f := newSubscriptionFixture(t)
	db := f.st.DB()
	id, nodeID := f.inbound.ID, f.inbound.NodeID
	route := store.ChainRoute{Name: "transit", TransitNodeID: nodeID, TransitInboundID: id, Enabled: true, ChainType: "node_to_socks5", DeliveryMode: "client_dialer", ExitHost: "landing.invalid", ExitPort: 80}
	if err := db.Create(&route).Error; err != nil {
		t.Fatal(err)
	}
	plan := f.plan
	plan.AutoThrottleRulesJSON = `[{"threshold_mbps":8,"duration_sec":5,"limit_mbps":2,"penalty_min":1}]`
	plan.NodeOverridesJSON = fmt.Sprintf(`{"items":{"inb:%d":{"multiplier":2,"speed_mbps":3,"max_conns":2,"quota_gb":0.5}}}`, id)
	save := func() {
		t.Helper()
		sync, err := savePlanEdit(db, plan.ID, &plan, []string{"EnforceRules", "NodeOverridesJSON", "AutoThrottleRulesJSON", "ForwardQuotaJSON"}, "")
		if err != nil || !sync {
			t.Fatalf("未同步套餐 %v", err)
		}
		f.user.Plan = plan
	}
	check := func(allow bool) protocol.UserPolicy {
		t.Helper()
		nodes, err := buildUserNodesIR(db, &f.user)
		if err != nil || (len(nodes) > 0) != allow {
			t.Fatalf("订阅授权不符 %v", err)
		}
		cfg, err := hub.BuildNodeConfig(t.Context(), f.st, nodeID)
		if err != nil || len(cfg.Inbounds) != 1 || (len(cfg.Inbounds[0].UserIDs) > 0) != allow {
			t.Fatalf("接入授权不符 %v", err)
		}
		return cfg.Users[0]
	}
	save()
	if check(true).Limits != nil {
		t.Fatal("已保存的旧规则提前执行")
	}
	plan.EnforceRules = true
	save()
	check(false)
	plan.ForwardQuotaJSON = fmt.Sprintf(`{"enabled":true,"allowed_chain_ids":[%d],"max_rules":1,"max_entry_ports":1,"speed_limit_mbps":5,"max_conns":3}`, route.ID)
	save()
	limits := check(true).Limits
	line := limits.Lines[id]
	if !line.Forward || line.QuotaBytes != 1<<29 || line.SpeedKbps != 3000 || line.MaxConns != 2 || len(limits.Throttle) != 1 || limits.Forward.SpeedKbps != 5000 || limits.Forward.MaxConns != 3 {
		t.Fatal("规则下发不完整")
	}
	now := time.Now().UTC()
	report := protocol.TrafficReportPayload{NodeID: nodeID, XrayBootID: t.Name(), BatchID: t.Name(), Seq: 1, UserDeltas: []protocol.UserTrafficDelta{{UserID: f.user.ID, InboundID: id, DownBytes: 25}}}
	for _, dup := range []bool{false, true} {
		res, err := f.st.IngestTrafficReport(t.Context(), report, now)
		if err != nil || res.Duplicate != dup || res.LineUsed[f.user.ID] == nil || (*res.LineUsed[f.user.ID])[id] != 50 {
			t.Fatalf("回执扣量不符 %v", err)
		}
	}
	date := now.Format(time.DateOnly)
	if err := store.RebuildLineUsage(db, []uint{f.user.ID}, date, date); err != nil {
		t.Fatal(err)
	}
	if u := check(true); u.LineUsed == nil || (*u.LineUsed)[id] != 50 {
		t.Fatal("月结后单线扣量不符")
	}
	if err := store.ClearLineUsage(db, []uint{f.user.ID}); err != nil {
		t.Fatal(err)
	}
	if check(true).LineUsed != nil {
		t.Fatal("手动清零仍保留单线用量")
	}
}

func TestOfflinePortalPermissions(t *testing.T) {
	f := newSubscriptionFixture(t)
	send := portalRequest(t, f)
	stat := store.TrafficDaily{UserID: f.user.ID, InboundID: f.inbound.ID, NodeID: f.inbound.NodeID, StatDate: time.Now().UTC().Format(time.DateOnly), RawUpBytes: 15, BilledBytes: 30}
	other := stat
	other.UserID++
	other.BilledBytes = 90
	if err := f.st.DB().Create(&[]store.TrafficDaily{stat, other}).Error; err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/me/usage", "/api/me/reset-token"} {
		method := http.MethodGet
		if path == "/api/me/reset-token" {
			method = http.MethodPost
		}
		if rec := send(method, path, true); rec.Code != 403 {
			t.Fatalf("基础权限可操作 %s %d", path, rec.Code)
		}
	}
	for _, access := range []uint8{store.PortalLines, store.PortalTrend, store.PortalTrend | store.PortalLines} {
		if err := f.st.DB().Model(&f.user).Update("portal_access", access).Error; err != nil {
			t.Fatal(err)
		}
		rec := send(http.MethodGet, "/api/me/usage?days=30", true)
		var result usageReport
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil {
			t.Fatalf("读取失败 %d %s", rec.Code, rec.Body.String())
		}
		if len(result.History) != 0 || (len(result.Days) == 30) != (access&store.PortalTrend != 0) || (len(result.Lines) == 1) != (access&store.PortalLines != 0) {
			t.Fatal("权限不符")
		}
		if len(result.Days) > 0 && result.Days[29].Billed != 30 || len(result.Lines) > 0 && (result.Lines[0].Label != f.inbound.Name || result.Lines[0].Billed != 30) {
			t.Fatal("统计混入了其他账号或丢失了名称")
		}
	}
}

func TestOfflineRulePreview(t *testing.T) {
	st, send := offlinePlanRouter(t)
	db := st.DB()
	old := store.Plan{Name: "old"}
	node := store.Node{Name: "host", PublicHost: "node.invalid"}
	for _, row := range []any{&old, &node} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 2; i++ {
		name := fmt.Sprintf("line-%d", i)
		entry := store.Inbound{NodeID: node.ID, Name: name, Tag: name, Protocol: "vless", ListenPort: 9000 + i, Enabled: true}
		if err := db.Create(&entry).Error; err != nil {
			t.Fatal(err)
		}
		ch := store.ChainRoute{TransitNodeID: node.ID, TransitInboundID: entry.ID, Name: name, Enabled: true, ChainType: "node_to_http", ExitHost: "exit.invalid", ExitPort: 80}
		if err := db.Create(&ch).Error; err != nil {
			t.Fatal(err)
		}
	}
	u := store.User{Username: t.Name(), UUID: t.Name(), SubToken: t.Name(), PlanID: old.ID}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		`{"enabled":true,"allowed_chain_ids":[1,2],"max_rules":1}`,
		`{"enabled":true,"allowed_chain_ids":[1,2],"max_rules":2,"max_entry_ports":1}`,
		`{"enabled":true,"allowed_chain_ids":[3],"max_rules":1}`,
	} {
		send("POST", "plans", fmt.Sprintf(`{"Name":"invalid","ForwardQuotaJSON":%q}`, invalid), 400)
	}
	const q = `{"enabled":true,"allowed_chain_ids":[1],"max_rules":1}`
	patch := fmt.Sprintf(`{"EnforceRules":true,"ForwardQuotaJSON":%q}`, q)
	readPreview := func(method, path, body string) planImpact {
		t.Helper()
		response := send(method, path, body, 200)
		var got planImpact
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Total != 1 || len(got.Removed) != 1 || got.Removed[0] != "line-2" || got.Availability["clash"].Count != 1 || got.Availability["surge"].Count != 0 {
			t.Fatalf("预计应只保留首条自管转发线路，实际 %+v", got)
		}
		return got
	}
	path := fmt.Sprintf("plans/%d", old.ID)
	if readPreview("POST", path+"/preview-rules", patch).Members != 1 {
		t.Fatal("影响人数不符")
	}
	var current store.Plan
	if err := db.First(&current, old.ID).Error; err != nil || current.EnforceRules {
		t.Fatal("预览不应写入套餐")
	}
	var created store.Plan
	res := send("POST", "plans", fmt.Sprintf(`{"Name":"new","ForwardQuotaJSON":%q}`, q), 201)
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil || !created.EnforceRules {
		t.Fatal("新套餐没有立即执行规则")
	}
	readPreview("GET", fmt.Sprintf("users/%d/compatibility?plan_id=%d", u.ID, created.ID), "")
	send("PUT", path, patch, 200)
	if err := db.First(&current, old.ID).Error; err != nil || !current.EnforceRules {
		t.Fatal("确认后未启用")
	}
	send("PUT", path, `{"EnforceRules":false}`, 400)
	send("PUT", fmt.Sprintf("users/%d", u.ID), `{"portal_access":16}`, 400)

	// --- 同入口已有服务端转发，单独授予客户端链不会产生可用的入口 ---
	shared := store.ChainRoute{TransitNodeID: node.ID, TransitInboundID: 1, Name: "shared", Enabled: true, DeliveryMode: "client_dialer", ChainType: "node_to_http", ExitHost: "shared.invalid", ExitPort: 80}
	if err := db.Create(&shared).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ids    []uint
		status int
	}{
		{[]uint{shared.ID}, 400},
		{[]uint{1, shared.ID}, 200},
	} {
		quota, err := json.Marshal(store.ForwardQuota{Enabled: true, MaxRules: 2, MaxEntryPorts: 1, ChainIDs: tc.ids})
		if err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"ForwardQuotaJSON":%q}`, quota)
		send("POST", path+"/preview-rules", body, tc.status)
		send("PUT", path, body, tc.status)
	}
}

func TestOfflineSubscriptionCompatibility(t *testing.T) {
	st, send := offlinePlanRouter(t)
	db := st.DB()
	src := store.ExternalSub{Name: "feed", ParsedNodesJSON: sub.MarshalParsedNodes([]sub.ProxyNodeIR{
		{Name: "hidden-parent", Protocol: "http", Server: "entry.invalid", Port: 80},
		{Name: "child", Protocol: "http", Server: "exit.invalid", Port: 80, DialerProxy: "hidden-parent"},
	})}
	if err := db.Create(&src).Error; err != nil {
		t.Fatal(err)
	}
	plan := store.Plan{Name: t.Name(), NodeOverridesJSON: fmt.Sprintf(`{"selected_keys":["ext:%d:1"]}`, src.ID)}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{Username: t.Name(), UUID: t.Name(), SubToken: t.Name(), PlanID: plan.ID}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	for _, expired := range []bool{false, true} {
		if expired {
			if err := db.Model(&user).Update("expire_at", time.Now().Add(-time.Hour)).Error; err != nil {
				t.Fatal(err)
			}
		}
		rec := send(http.MethodGet, fmt.Sprintf("users/%d/compatibility", user.ID), "", 200)
		var got planImpact
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		skipped := got.Availability["clash"].Skipped
		if got.Unavailable != expired || got.Total != 0 || len(skipped) != 1 || !strings.Contains(skipped[0], "child") || strings.Contains(rec.Body.String(), "hidden-parent") {
			t.Fatalf("兼容性报告未正确处理未授权的前置线路或账号状态 %s", rec.Body)
		}
	}
}
