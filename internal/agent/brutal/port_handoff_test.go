package brutal

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"syscall"
	"testing"

	"w-ui/pkg/protocol"
)

func TestOfflinePortBatch(t *testing.T) {
	rules := map[string]protocol.CustomBrutalPort{
		"ok":     {ListenPort: 15001},
		"retry":  {ListenPort: 15002},
		"busy":   {ListenPort: 15003},
		"denied": {ListenPort: 15004},
	}
	denied := errors.New("模拟失败 private.invalid")
	calls := make(map[string]int)
	err := applyPortBatch(t.Context(), rules, func(key string, _ protocol.CustomBrutalPort) error {
		calls[key]++
		switch key {
		case "retry":
			if calls[key] > 1 {
				return nil
			}
			fallthrough
		case "busy":
			return fmt.Errorf("模拟监听: %w", syscall.EADDRINUSE)
		case "denied":
			return denied
		}
		return nil
	})
	if !maps.Equal(calls, map[string]int{"retry": 2, "busy": 2, "denied": 1, "ok": 1}) {
		t.Fatalf("重试范围错误: %v", calls)
	}
	if !errors.Is(err, denied) || !errors.Is(err, syscall.EADDRINUSE) ||
		!strings.Contains(err.Error(), "[15003 15004]") || strings.Contains(err.Error(), "private.invalid") {
		t.Fatalf("错误汇总不完整或泄露了目标: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	attempts := 0
	err = applyPortBatch(ctx, rules, func(string, protocol.CustomBrutalPort) error {
		attempts++
		cancel()
		return syscall.EADDRINUSE
	})
	if attempts != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("停机后仍重试: %d %v", attempts, err)
	}
}

func TestOfflinePortBatchLimit(t *testing.T) {
	rules := make(map[string]protocol.CustomBrutalPort)
	for i := range 100 {
		rules[fmt.Sprint(i)] = protocol.CustomBrutalPort{ListenPort: 15000 + i}
	}
	err := applyPortBatch(t.Context(), rules, func(string, protocol.CustomBrutalPort) error { return syscall.EACCES })
	if !errors.Is(err, syscall.EACCES) || len(err.Error()) > 160 || !strings.Contains(err.Error(), "共 100 个") {
		t.Fatalf("批量回执长度或失败总数不符: %v", err)
	}
}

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

func TestOfflinePortHandoffCancelDuringRelease(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	active := map[string]protocol.CustomBrutalPort{
		"one": {ListenPort: 15001},
		"two": {ListenPort: 15002},
	}
	next := []protocol.InboundRuntimeSpec{
		{Protocol: "http", ListenPort: 15001},
		{Protocol: "http", ListenPort: 15002},
	}
	err := withPortHandoff(ctx, next, active, func(key string) {
		delete(active, key)
		cancel()
	}, func() error {
		t.Fatal("停机后仍尝试重启内核")
		return nil
	}, func(map[string]protocol.CustomBrutalPort) error {
		t.Fatal("停机后不应重新打开旧端口")
		return nil
	})
	if !errors.Is(err, context.Canceled) || len(active) != 1 || active["two"].ListenPort != 15002 {
		t.Fatalf("取消后未及时停止移交: %v", err)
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
