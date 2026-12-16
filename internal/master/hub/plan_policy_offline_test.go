package hub

import (
	"encoding/json"
	"slices"
	"testing"

	"w-ui/internal/core"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestOfflinePlanPolicySync(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	create := func(row any) {
		t.Helper()
		if err := st.DB().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	node := store.Node{Name: "offline"}
	create(&node)
	inb := store.Inbound{NodeID: node.ID, Tag: "entry", Name: "entry", Protocol: "offline", TLSMode: "none"}
	create(&inb)
	good := store.Plan{Name: "valid"}
	bad := store.Plan{Name: "invalid", NodeOverridesJSON: "broken"}
	create(&good)
	create(&bad)
	member := func(plan store.Plan) store.User {
		u := store.User{Username: plan.Name, UUID: plan.Name, SubToken: plan.Name, PlanID: plan.ID}
		create(&u)
		return u
	}
	a, b := member(good), member(bad)
	cfg, err := BuildNodeConfig(t.Context(), st, node.ID)
	if err != nil || len(cfg.Inbounds) != 1 || !slices.Equal(cfg.Inbounds[0].UserIDs, []uint{a.ID}) || !slices.Equal(cfg.BlockedUsers, []string{b.UUID}) {
		t.Fatalf("全量配置未隔离损坏的套餐，错误 %v", err)
	}
	// --- 仅生成内存消息，不建立连接或启动服务 ---
	h := &Hub{store: st}
	check := func(want protocol.UserDeltaAction) {
		t.Helper()
		frames, err := h.buildCurrentUserDelta(t.Context(), &agentConn{nodeID: node.ID}, b.ID, b.UUID, false)
		if err != nil || len(frames) != 1 {
			t.Fatalf("增量消息异常 %v", err)
		}
		var delta protocol.UserDeltaPayload
		if err := json.Unmarshal(frames[0].Payload, &delta); err != nil || delta.Action != want || delta.QuotaOnly || delta.User.Enabled != (want == protocol.UserDeltaUpsert) {
			t.Fatal("增量授权状态错误")
		}
	}
	check(protocol.UserDeltaBlock)
	if err := st.DB().Model(&bad).Update("node_overrides_json", "{}").Error; err != nil {
		t.Fatal(err)
	}
	check(protocol.UserDeltaUpsert)
}

// --- 仅构建消息。静态和动态协议共用节点时，完整配置开通新权限，增量只能收紧旧权限 ---
func TestOfflinePlanPolicyStaticSync(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db := st.DB()
	plan := store.Plan{Name: "mixed", TrafficLimitBytes: 100, EnforceRules: true,
		AutoThrottleRulesJSON: `[{"threshold_mbps":8,"limit_mbps":4,"duration_sec":10,"penalty_min":2}]`}
	node := store.Node{Name: "mixed"}
	for _, row := range []any{&plan, &node} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	u := store.User{PlanID: plan.ID, Username: t.Name(), UUID: t.Name(), SubToken: t.Name()}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	rows := []store.Inbound{
		{NodeID: node.ID, Tag: "old", Protocol: "vless", TLSMode: "none", ListenPort: 20001},
		{NodeID: node.ID, Tag: "new", Protocol: "socks5", TLSMode: "none", ListenPort: 20002, TagsJSON: `["selected"]`},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHub(st)
	ac := &agentConn{nodeID: node.ID}
	h.agents[node.ID] = ac
	deltas := func(revokeOnly bool, count int) []protocol.UserDeltaPayload {
		t.Helper()
		frames, err := h.buildCurrentUserDelta(t.Context(), ac, u.ID, u.UUID, revokeOnly)
		if err != nil || len(frames) != count {
			t.Fatalf("增量消息数量 %d，预期 %d，错误 %v", len(frames), count, err)
		}
		got := make([]protocol.UserDeltaPayload, count)
		for i, frame := range frames {
			if frame.Type != protocol.MsgUserDelta || json.Unmarshal(frame.Payload, &got[i]) != nil || got[i].User.UserID != u.ID {
				t.Fatal("发送了额外的完整配置或错误的用户增量")
			}
		}
		return got
	}
	deltas(true, 0)
	if err := db.Model(&plan).Update("node_tags_json", `["selected"]`).Error; err != nil {
		t.Fatal(err)
	}
	cfg, err := BuildNodeConfig(t.Context(), st, node.ID)
	if err != nil || len(cfg.Inbounds) != 2 || cfg.Inbounds[0].UserIDs == nil || len(cfg.Inbounds[0].UserIDs) != 0 ||
		!slices.Equal(cfg.Inbounds[1].UserIDs, []uint{u.ID}) {
		t.Fatalf("全量配置未正确切换入站 %v", err)
	}
	revoked := deltas(true, 1)[0]
	if revoked.Action != protocol.UserDeltaRemove || !slices.Equal(revoked.InboundTags, []string{"old"}) {
		t.Fatal("静态账号同步遗漏了对旧入站的撤权")
	}
	pair := deltas(false, 2)
	if pair[1].User.Limits == nil || cfg.Users[0].Limits == nil || !slices.Equal(pair[1].User.Limits.Throttle, cfg.Users[0].Limits.Throttle) || len(pair[1].User.Limits.Throttle) != 1 {
		t.Fatal("增量和全量下发的自动降速规则不一致")
	}
	if pair[0].Action != protocol.UserDeltaRemove || pair[1].Action != protocol.UserDeltaUpsert ||
		!slices.Equal(pair[1].InboundTags, []string{"new"}) {
		t.Fatal("未安排全量同步的节点丢失了成对的授权更新")
	}
	if err := db.Model(&u).Update("traffic_used_bytes", 100).Error; err != nil {
		t.Fatal(err)
	}
	exhausted := deltas(true, 2)
	if block := exhausted[0]; block.Action != protocol.UserDeltaBlock || !block.QuotaOnly || !block.User.Enabled {
		t.Fatal("额度耗尽时应保留凭据并追加额度阻断")
	}
	if revoke := exhausted[1]; revoke.Action != protocol.UserDeltaRemove || revoke.QuotaOnly || !slices.Equal(revoke.InboundTags, revoked.InboundTags) {
		t.Fatal("恢复额度不能带回旧套餐权限")
	}
	if err := db.Model(&u).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if block := deltas(true, 1)[0]; block.Action != protocol.UserDeltaBlock || block.QuotaOnly || block.User.Enabled {
		t.Fatal("停用账号必须独立撤权")
	}
}

func TestOfflinePlanPolicyFreeLine(t *testing.T) {
	plan := &store.Plan{EnforceRules: true, NodeOverridesJSON: `{"items":{"inb:1":{"quota_gb":1}}}`}
	acl, err := plan.NodePolicy()
	if err != nil {
		t.Fatal(err)
	}
	if nodeQuotaRule(plan, acl, 0, []store.Inbound{{ID: 2}}) != nil {
		t.Fatal("没有单线额度的免费入口无需额外计费规则")
	}
	entries := []store.Inbound{{ID: 1}}
	tracker := core.NewTrafficTracker()
	enforcer := core.NewPolicyEnforcer(tracker)
	user := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true, Limits: acl.NodeLimits(entries)}
	tracker.Counter(1, 1).AddDown(1 << 30)
	for _, mult := range []float64{1, 0} {
		user.QuotaRule = nodeQuotaRule(plan, acl, mult, entries)
		enforcer.UpsertUser(user)
		if enforcer.ShouldFlushQuotaEarly() != (mult == 1) {
			t.Fatalf("单线额度 1 GiB，倍率 %g 时提前上报判断错误", mult)
		}
	}
}
