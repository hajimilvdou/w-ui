package store

import (
	"fmt"
	"strings"
	"testing"
)

func TestOfflinePlanNodePolicySelection(t *testing.T) {
	valid := Plan{
		ID:           1,
		NodeTagsJSON: `["JP", "SG"]`,
		NodeOverridesJSON: `{
			"explicit_selection": true,
			"selected_keys": ["inb:1", "ext:2:nodeA"],
			"items": {
				"inb:1": {"alias": "东京", "multiplier": 1.5},
				"ext:2:nodeA": {"multiplier": 0}
			}
		}`,
	}
	pol, err := valid.NodePolicy()
	if err != nil {
		t.Fatalf("合法策略应解析成功: %v", err)
	}
	if !pol.Explicit || !pol.InboundIDs[1] || !pol.ExternalKeys["ext:2:nodeA"] || !pol.SourceIDs[2] {
		t.Fatalf("策略字段解析错误: %+v", pol)
	}
	if pol.Items["inb:1"].Alias != "东京" || pol.Items["inb:1"].Multiplier == nil || *pol.Items["inb:1"].Multiplier != 1.5 {
		t.Fatalf("items 解析错误: %+v", pol.Items)
	}

	// 允许空对象与 items=null（保持既有契约）
	for _, raw := range []string{`{}`, `{"explicit_selection":false}`, `{"items":null}`} {
		p := Plan{ID: 2, NodeTagsJSON: `[]`, NodeOverridesJSON: raw}
		if _, err := p.NodePolicy(); err != nil {
			t.Fatalf("应接受 %s: %v", raw, err)
		}
	}

	// 严格拒绝重复键、未知键、null、未闭合、尾随数据与非法选键
	invalid := []string{
		`[]`,
		`null`,
		`123`,
		`{"explicit_selection":true`,
		`{"explicit_selection":true} trailing`,
		`{"explicit_selection":true},`,
		`{"explicit_selection":true}{}`,
		`{"explicit_selection":null}`,
		`{"selected_keys":null}`,
		`{"explicit_selection":true,"explicit_selection":false}`,
		`{"unknown_key":1}`,
		`{"selected_keys":["inb:01"]}`,
		`{"selected_keys":["inb:1:extra"]}`,
		`{"selected_keys":["ext:1:"]}`,
		`{"selected_keys":["ext:1:bad key"]}`,
		`{"items":{"inb:1":{broken}}}`,
	}
	for _, raw := range invalid {
		p := Plan{ID: 3, NodeTagsJSON: `[]`, NodeOverridesJSON: raw}
		if _, err := p.NodePolicy(); err == nil {
			t.Fatalf("非法策略 %q 应被拒绝", raw)
		}
	}
}

func BenchmarkOfflinePlanNodePolicy(b *testing.B) {
	var keys, items strings.Builder
	for i := 1; i <= 200; i++ {
		if i > 1 {
			keys.WriteByte(',')
			items.WriteByte(',')
		}
		fmt.Fprintf(&keys, `"inb:%d"`, i)
		fmt.Fprintf(&items, `"inb:%d":{"alias":"节点-%d","multiplier":%.2f,"max_conns":10}`, i, i, float64(i%4)*0.5)
	}
	plan := Plan{
		ID:                1,
		NodeTagsJSON:      `["JP","SG","US","HK"]`,
		NodeOverridesJSON: fmt.Sprintf(`{"explicit_selection":true,"selected_keys":[%s],"items":{%s}}`, keys.String(), items.String()),
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		pol, err := plan.NodePolicy()
		if err != nil || !pol.Explicit || len(pol.InboundIDs) != 200 {
			b.Fatalf("NodePolicy 失败: %v", err)
		}
	}
}
