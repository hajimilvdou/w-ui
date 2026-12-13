package brutal

import (
	"context"
	"errors"
	"maps"
	"testing"

	"w-ui/pkg/protocol"
)

// --- 只用内存映射模拟实际运行的转发，不创建任何套接字 ---
func TestOfflinePortRollback(t *testing.T) {
	coreErr := errors.New("模拟重载失败")
	restoreErr := errors.New("模拟恢复失败")
	before := map[string]protocol.CustomBrutalPort{
		"first":     {ID: "first", Enabled: true, ListenPort: 15001, TargetAddr: "old.invalid:443", RateMbps: 17, ProxyProtocol: true},
		"second":    {ID: "second", Enabled: true, ListenPort: 15002, TargetAddr: "second.invalid:443"},
		"udp":       {ID: "udp", Enabled: true, ListenPort: 15003},
		"unrelated": {ID: "unrelated", Enabled: true, ListenPort: 15004},
	}
	next := []protocol.InboundRuntimeSpec{
		{Protocol: "http", ListenPort: 15001},
		{Protocol: "vless", ListenPort: 15001},
		{Protocol: "socks5", ListenPort: 15002},
		{Protocol: "hysteria2", ListenPort: 15003},
		{Protocol: "http", ListenPort: 15005},
	}
	for _, tc := range []struct {
		name           string
		core, rollback error
		shutdown       bool
	}{
		{"成功移交", nil, nil, false},
		{"恢复原规则", coreErr, nil, false},
		{"保留两项错误", coreErr, restoreErr, false},
		{"停机不重开", coreErr, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			active := maps.Clone(before)
			var released, restarted, restored int
			err := withPortHandoff(ctx, next, active, func(key string) {
				released++
				delete(active, key)
			}, func() error {
				restarted++
				if released != 2 || len(active) != 2 || active["udp"] != before["udp"] || active["unrelated"] != before["unrelated"] {
					t.Fatal("误停无关转发或重复暂停同一端口")
				}
				if tc.shutdown {
					cancel()
				}
				return tc.core
			}, func(paused map[string]protocol.CustomBrutalPort) error {
				restored++
				if restarted != 1 || len(paused) != 2 || paused["first"] != before["first"] || paused["second"] != before["second"] {
					t.Fatal("恢复的规则与此前生效配置不符")
				}
				if tc.rollback == nil {
					maps.Copy(active, paused)
				}
				return tc.rollback
			})
			wantRestore := tc.core != nil && !tc.shutdown
			if restarted != 1 || restored > 1 || (restored == 1) != wantRestore || errors.Is(err, coreErr) != (tc.core != nil) || errors.Is(err, restoreErr) != (tc.rollback != nil) {
				t.Fatalf("重载=%d 恢复=%d 错误=%v", restarted, restored, err)
			}
			if wantRestore && tc.rollback == nil && !maps.Equal(active, before) {
				t.Fatal("恢复后规则不完整")
			}
		})
	}
}

func TestOfflinePortHandoffNoChanges(t *testing.T) {
	active := map[string]protocol.CustomBrutalPort{"keep": {ListenPort: 15001}}
	next := []protocol.InboundRuntimeSpec{{Protocol: "ss", ListenPort: 15001, SettingsJSON: []byte(`{"network":"udp"}`)}}
	failed := errors.New("模拟失败")
	// --- 不需要让出端口时两个回调均不得触发 ---
	if err := withPortHandoff(t.Context(), next, active, nil, func() error { return failed }, nil); !errors.Is(err, failed) {
		t.Fatalf("遗漏内核错误: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := withPortHandoff(ctx, next, active, nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("取消后不应开始移交")
	}
}
