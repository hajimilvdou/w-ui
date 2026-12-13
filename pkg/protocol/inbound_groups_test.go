package protocol

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestConfigInboundGroups(t *testing.T) {
	ids := []uint{7, 8, 0}
	cfg := ConfigSyncPayload{}
	for i, list := range [][]uint{ids, nil, ids[:2], {}, ids, ids[:2], {8, 7}} {
		cfg.Inbounds = append(cfg.Inbounds, InboundRuntimeSpec{InboundID: uint(i + 1), UserIDs: list, SettingsJSON: json.RawMessage("{}")})
	}
	original, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wire := cfg.ForAgent(false, true)
	if !reflect.DeepEqual(wire.InboundGroups, [][]int{{1, 5}, {3, 6}}) {
		t.Fatalf("分组不正确 %v", wire.InboundGroups)
	}
	data, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	// --- 缺省列表不能和空列表混用，引用位置不能编码成 null ---
	if bytes.Count(data, []byte(`"user_ids":[]`)) != 3 || bytes.Count(data, []byte(`"user_ids":null`)) != 1 {
		t.Fatal("空授权列表语义改变")
	}
	var got ConfigSyncPayload
	if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(cfg, got) {
		t.Fatalf("入站列表还原错误 %v", err)
	}
	for _, payload := range []any{cfg, got} {
		b, err := json.Marshal(payload)
		if err != nil || !bytes.Equal(b, original) {
			t.Fatal("原始配置被修改或快照缺少完整授权")
		}
	}
}

func TestConfigInboundInvalidGroups(t *testing.T) {
	for _, group := range []string{
		`null`, `[1]`, `[0,2]`, `[1,7]`, `[1,1]`, `[1,2,2]`,
		`[2,4]`, `[1,3]`, `[1,5]`, `[1,6]`, `[1,2],[2,4]`, `[1,2],[1,4]`,
	} {
		cfg := ConfigSyncPayload{Version: 8}
		raw := `{"version":9,"inbounds":[{"user_ids":[7]},{"user_ids":[]},{"user_ids":null},{"user_ids":[]},{"user_ids":[8]},{}],"inbound_user_groups":[` + group + `]}`
		if err := json.Unmarshal([]byte(raw), &cfg); err == nil || cfg.Version != 8 || cfg.Inbounds != nil {
			t.Errorf("异常分组未被完整拒绝 %s", group)
		}
	}
}
