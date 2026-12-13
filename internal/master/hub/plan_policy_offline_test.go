package hub

import (
	"encoding/json"
	"slices"
	"testing"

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
		frames, err := h.buildCurrentUserDelta(t.Context(), &agentConn{nodeID: node.ID}, b.ID, b.UUID)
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
