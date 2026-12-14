package hub

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"w-ui/internal/core"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 仅在内存中传递策略、计数和回执，不创建服务、连接或代理实例 ---
func TestOfflineQuotaMeter(t *testing.T) {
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
	node := store.Node{Name: "offline", TrafficMultiplier: 2}
	create(&node)
	for _, name := range []string{"free", "fraction", "default"} {
		create(&store.Inbound{NodeID: node.ID, Name: name, Protocol: "offline", TLSMode: "none", Tag: name})
	}
	plan := store.Plan{Name: "meter", TrafficLimitBytes: 100, TrafficCalcMode: "down_only",
		NodeOverridesJSON: `{"items":{"inb:1":{"multiplier":0},"inb:2":{"multiplier":0.29},"inb:99":{"multiplier":3}}}`}
	create(&plan)
	expiry := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	user := store.User{Username: "member", UUID: t.Name(), SubToken: t.Name(), PlanID: plan.ID, ExpireAt: &expiry}
	create(&user)
	cfg, err := BuildNodeConfig(t.Context(), st, node.ID)
	if err != nil || len(cfg.Users) != 1 {
		t.Fatalf("全量配置异常 %v", err)
	}
	policy := cfg.Users[0]
	if policy.QuotaRemainingBytes != 50 || policy.QuotaBilledBytes != 100 || policy.QuotaRule == nil || len(policy.QuotaRule.Inbounds) != 2 {
		t.Fatal("全量配置应保留旧阈值并仅下发本机覆盖倍率")
	}
	h := &Hub{store: st}
	frames, err := h.buildCurrentUserDelta(t.Context(), &agentConn{nodeID: node.ID}, user.ID, user.UUID, false)
	if err != nil || len(frames) != 1 {
		t.Fatalf("增量配置异常 %v", err)
	}
	var delta protocol.UserDeltaPayload
	if err := json.Unmarshal(frames[0].Payload, &delta); err != nil || delta.Action != protocol.UserDeltaUpsert {
		t.Fatal("增量授权异常")
	}
	if !policy.ExpiresAt.Equal(expiry) || !delta.User.ExpiresAt.Equal(expiry) {
		t.Fatal("全量配置与增量授权必须保留相同的到期时刻")
	}
	tracker := core.NewTrafficTracker()
	enf := core.NewPolicyEnforcer(tracker)
	enf.SyncUsers(cfg.Users, nil)
	tracker.Counter(user.ID, 1).AddDown(800)
	tracker.Counter(user.ID, 3).AddUp(1000)
	// --- 合并后的 50 * 0.29 计 15 字节，另一个入站计 74 字节 ---
	tracker.Counter(user.ID, 2).AddDown(25)
	tracker.CounterFor(user.ID, 2, true).AddDown(25)
	tracker.Counter(user.ID, 3).AddDown(37)
	if enf.ShouldFlushQuotaEarly() {
		t.Fatal("免费流量或非计费方向触发提前上报")
	}
	enf.UpsertUser(delta.User)
	if enf.ShouldFlushQuotaEarly() {
		t.Fatal("增量配置与全量配置的计费判断不同")
	}
	pending, proxy, chain := tracker.SnapshotBillingDelta()
	if len(pending) != 3 || proxy != 1862 || chain != 25 {
		t.Fatal("检查提前上报时消耗了计费快照")
	}
	report := protocol.TrafficReportPayload{NodeID: node.ID, XrayBootID: "meter", BatchID: "one", Seq: 1}
	for _, d := range pending {
		report.UserDeltas = append(report.UserDeltas, protocol.UserTrafficDelta(d))
	}
	for _, replay := range []bool{false, true} {
		res, err := st.IngestTrafficReport(t.Context(), report, time.Now())
		if err != nil || res.Duplicate != replay || res.QuotaRemaining[user.ID] != 6 || res.QuotaBilled[user.ID] != 11 {
			t.Fatalf("计费回执异常 %v", err)
		}
		enf.UpdateQuotaBalances(res.QuotaRemaining, res.QuotaBilled)
	}
	tracker.Counter(user.ID, 3).AddDown(5)
	if enf.ShouldFlushQuotaEarly() {
		t.Fatal("只待扣 10 字节，未达到 11 字节余额")
	}
	tracker.Counter(user.ID, 3).AddDown(1)
	if !enf.ShouldFlushQuotaEarly() {
		t.Fatal("待扣 12 字节，未及时触发上报")
	}
	enf.UpdateQuotaBalances(nil, nil)
	if enf.ShouldFlushQuotaEarly() {
		t.Fatal("回执移除额度后仍在提前上报")
	}

	// --- 服务器免费但入站单独收费，旧版阈值为零，不能丢弃新版余额 ---
	if err := st.DB().Model(&node).Update("traffic_multiplier", 0).Error; err != nil {
		t.Fatal(err)
	}
	cfg, err = BuildNodeConfig(t.Context(), st, node.ID)
	if err != nil || len(cfg.Users) != 1 || cfg.Users[0].QuotaRemainingBytes != 0 || cfg.Users[0].QuotaBilledBytes != 11 {
		t.Fatalf("免费服务器余额异常 %v", err)
	}
	enf.SyncUsers(cfg.Users, nil)
	res, err := st.IngestTrafficReport(t.Context(), report, time.Now())
	if err != nil || !res.Duplicate {
		t.Fatalf("免费服务器重复回执异常 %v", err)
	}
	wire, err := json.Marshal(protocol.TrafficAckPayload{QuotaRemaining: res.QuotaRemaining, QuotaBilled: res.QuotaBilled})
	if err != nil {
		t.Fatal(err)
	}
	var ack protocol.TrafficAckPayload
	if err := json.Unmarshal(wire, &ack); err != nil || ack.QuotaRemaining[user.ID] != 0 || ack.QuotaBilled[user.ID] != 11 {
		t.Fatalf("旧阈值省略时应保留计费余额 %v", err)
	}
	enf.UpdateQuotaBalances(ack.QuotaRemaining, ack.QuotaBilled)
	tracker.Counter(user.ID, 2).AddDown(36)
	if enf.ShouldFlushQuotaEarly() {
		t.Fatal("默认免费入站不应占用余额")
	}
	tracker.Counter(user.ID, 2).AddDown(1)
	if !enf.ShouldFlushQuotaEarly() {
		t.Fatal("免费服务器的收费入站未提前上报")
	}

	// --- 切换为小数倍率后，全量、增量和重放回执应同时保留两种余额 ---
	if err := st.DB().Model(&node).Update("traffic_multiplier", 0.56).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&user).Update("traffic_used_bytes", 93).Error; err != nil {
		t.Fatal(err)
	}
	cfg, err = BuildNodeConfig(t.Context(), st, node.ID)
	if err != nil || len(cfg.Users) != 1 {
		t.Fatalf("小数倍率全量配置异常 %v", err)
	}
	frames, err = h.buildCurrentUserDelta(t.Context(), &agentConn{nodeID: node.ID}, user.ID, user.UUID, false)
	var updated protocol.UserDeltaPayload
	if err != nil || len(frames) != 1 || json.Unmarshal(frames[0].Payload, &updated) != nil || updated.Action != protocol.UserDeltaUpsert {
		t.Fatalf("小数倍率用户增量异常 %v", err)
	}
	res, err = st.IngestTrafficReport(t.Context(), report, time.Now())
	if err != nil || !res.Duplicate || res.QuotaRemaining[user.ID] != 13 || res.QuotaBilled[user.ID] != 7 {
		t.Fatalf("重放应保留 7 字节余额和 13 字节原始阈值 %v", err)
	}
	for _, p := range []protocol.UserPolicy{cfg.Users[0], updated.User} {
		if p.QuotaRemainingBytes != res.QuotaRemaining[user.ID] || p.QuotaBilledBytes != res.QuotaBilled[user.ID] {
			t.Fatal("配置和回执的额度换算不一致")
		}
	}

	// --- 额度耗尽时增量会回退为全量，兼容旧节点的内联规则 ---
	create(&store.User{Username: "another", UUID: t.Name() + "-2", SubToken: t.Name() + "-2", PlanID: plan.ID})
	if err := st.DB().Model(&user).Update("traffic_used_bytes", 100).Error; err != nil {
		t.Fatal(err)
	}
	for _, shared := range []bool{false, true} {
		ac := &agentConn{nodeID: node.ID, quotaGroups: shared}
		h.agents = map[uint]*agentConn{node.ID: ac}
		frames, err := h.buildCurrentUserDelta(t.Context(), ac, user.ID, user.UUID, false)
		if err != nil || len(frames) != 1 || frames[0].Type != protocol.MsgConfigSync {
			t.Fatalf("未回退到全量配置 %v", err)
		}
		raw := frames[0].Payload
		if bytes.Contains(raw, []byte(`"quota_groups"`)) != shared || bytes.Contains(raw, []byte(`"quota_rule"`)) == shared {
			t.Fatal("未按节点支持的格式发送规则")
		}
		var full protocol.ConfigSyncPayload
		if err := json.Unmarshal(raw, &full); err != nil || len(full.Users) != 2 {
			t.Fatalf("全量回退解析异常 %v", err)
		}
		for _, u := range full.Users {
			if u.QuotaRule == nil || u.QuotaRule.Inbounds[2] != 0.29 || (u.QuotaRemainingBytes < 0) != (u.UserID == user.ID) {
				t.Fatal("合并规则后用户余额或倍率异常")
			}
		}
	}
}

func TestOfflineQuotaMeterModes(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		rule                  *protocol.QuotaRule
		raw, billed, up, down int64
	}{
		{"仅上传", &protocol.QuotaRule{Mode: "up_only", Multiplier: 1}, 10, 0, 9, 100},
		{"双倍", &protocol.QuotaRule{Mode: "double_2x", Multiplier: 1}, 5, 10, 2, 2},
		{"旧版按原始流量", nil, 5, 10, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := core.NewTrafficTracker()
			enf := core.NewPolicyEnforcer(tracker)
			enf.UpsertUser(protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true,
				QuotaRule: tc.rule, QuotaRemainingBytes: tc.raw, QuotaBilledBytes: tc.billed})
			c := tracker.Counter(1, 7)
			c.AddUp(tc.up)
			c.AddDown(tc.down)
			if enf.ShouldFlushQuotaEarly() {
				t.Fatal("尚未达到上报阈值")
			}
			c.AddUp(1)
			if !enf.ShouldFlushQuotaEarly() {
				t.Fatal("达到阈值后未触发上报")
			}
		})
	}
}
