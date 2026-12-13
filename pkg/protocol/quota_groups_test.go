package protocol

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
)

// --- 只在内存构造全量帧，包含每个入站的显式用户列表 ---
func TestConfigQuotaFrameSize(t *testing.T) {
	const count = 3000
	rule := &QuotaRule{Mode: "down_only", Multiplier: 2, Inbounds: make(map[uint]float64)}
	cfg := ConfigSyncPayload{NodeID: 1, Version: 1}
	ids := make([]uint, count)
	for i := range ids {
		ids[i] = uint(i + 1)
		name := "member-" + strconv.Itoa(i+1)
		cfg.Users = append(cfg.Users, UserPolicy{UserID: ids[i], UUID: name, Username: name, Enabled: true,
			QuotaRule: rule, QuotaRemainingBytes: int64(i + 1), QuotaBilledBytes: int64(2*i + 2)})
	}
	addInbounds := func(total uint) {
		for id := uint(len(cfg.Inbounds) + 1); id <= total; id++ {
			rule.Inbounds[id] = 0.29
			cfg.Inbounds = append(cfg.Inbounds, InboundRuntimeSpec{InboundID: id, UserIDs: ids, SettingsJSON: json.RawMessage("{}")})
		}
	}
	addInbounds(100)
	frame := func(payload any) (*Envelope, int) {
		t.Helper()
		env, err := NewEnvelope(MsgConfigSync, "offline", payload)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		return env, len(wire)
	}
	_, before := frame(cfg)
	env, after := frame(cfg.WithQuotaGroups())
	t.Logf("逐用户发送 %d 字节，共享规则 %d 字节", before, after)
	if before <= 4<<20 {
		t.Fatal("测试数据未覆盖超过读取上限的情况")
	}
	if after >= 4<<20 || after >= before/2 {
		t.Fatal("共享规则未有效缩小全量消息")
	}
	var decoded ConfigSyncPayload
	if err := json.Unmarshal(env.Payload, &decoded); err != nil || !reflect.DeepEqual(cfg, decoded) {
		t.Fatalf("还原后配置不一致 %v", err)
	}
	if cfg.Users[0].QuotaRule != rule || decoded.Users[0].QuotaRule != decoded.Users[count-1].QuotaRule {
		t.Fatal("规则被改写或未共享")
	}
	// --- 两种分组同时启用，比较同一份配置的完整帧 ---
	compact, size := frame(cfg.ForAgent(true, true))
	t.Logf("共享规则与入站列表 %d 字节", size)
	if size >= after/2 {
		t.Fatal("重复授权列表仍占用过多空间")
	}
	var restored ConfigSyncPayload
	if err := json.Unmarshal(compact.Payload, &restored); err != nil || !reflect.DeepEqual(decoded, restored) {
		t.Fatalf("入站分组还原后配置变化 %v", err)
	}
	addInbounds(300)
	_, quotaOnly := frame(cfg.ForAgent(true, false))
	large, both := frame(cfg.ForAgent(true, true))
	t.Logf("300 入站共享前 %d 字节，共享后 %d 字节", quotaOnly, both)
	if quotaOnly <= 4<<20 || both >= 4<<20 {
		t.Fatal("未覆盖仅使用计费分组仍超出读取上限的情况")
	}
	if err := json.Unmarshal(large.Payload, &restored); err != nil || !reflect.DeepEqual(cfg, restored) {
		t.Fatalf("大配置还原失败 %v", err)
	}
}

func TestConfigQuotaGroups(t *testing.T) {
	a := &QuotaRule{Multiplier: 0, Inbounds: map[uint]float64{7: 1}}
	b := &QuotaRule{Multiplier: 1, Mode: "up_only"}
	cfg := ConfigSyncPayload{Version: 3}
	for i, rule := range []*QuotaRule{a, nil, b, b, a, {Multiplier: 0.5}, b} {
		cfg.Users = append(cfg.Users, UserPolicy{UserID: uint(i + 10), QuotaRule: rule, QuotaRemainingBytes: int64(i)})
	}
	compact := cfg.WithQuotaGroups()
	if len(compact.QuotaGroups) != 2 || compact.Users[5].QuotaRule == nil {
		t.Fatal("只有多用户规则需要分组")
	}
	for _, payload := range []any{cfg, compact} {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var restored ConfigSyncPayload
		if err := json.Unmarshal(raw, &restored); err != nil || !reflect.DeepEqual(cfg, restored) {
			t.Fatalf("混合规则还原失败 %v", err)
		}
	}
	cloned := CloneUserPolicies(cfg.Users)
	if !reflect.DeepEqual(cloned, cfg.Users) || cloned[0].QuotaRule != cloned[4].QuotaRule || cloned[0].QuotaRule == a {
		t.Fatal("快照未独立复制并共享规则")
	}
	cloned[0].QuotaRule.Inbounds[7] = 2
	if a.Inbounds[7] != 1 {
		t.Fatal("快照改动污染原始规则")
	}
}

func TestConfigQuotaInvalidGroups(t *testing.T) {
	for _, group := range []string{
		`null`, `{"rule":{},"positions":[null]}`,
		`{"positions":[1]}`, `{"rule":{}}`, `{"rule":{},"positions":[0]}`,
		`{"rule":{},"positions":[3]}`, `{"rule":{},"positions":[1,1]}`,
		`{"rule":{},"positions":[2]}`,
		`{"rule":{},"positions":[1]},{"rule":{},"positions":[1]}`,
	} {
		prev := ConfigSyncPayload{Version: 42}
		raw := `{"version":43,"users":[{},{"quota_rule":{}}],"quota_groups":[` + group + `]}`
		if err := json.Unmarshal([]byte(raw), &prev); err == nil || prev.Version != 42 || prev.Users != nil {
			t.Errorf("异常分组未被完整拒绝 %s", group)
		}
	}
}
