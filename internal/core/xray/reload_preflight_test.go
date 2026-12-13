package xray

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"w-ui/internal/agent/brutal"
	"w-ui/pkg/protocol"
)

// --- 端口移交只记录调用，不执行重启、不创建监听器 ---
func offlinePreflight(t *testing.T, cfg *protocol.ConfigSyncPayload, takeover bool) (bool, error) {
	t.Helper()
	e := NewEngine()
	if takeover {
		e.SetBrutalController(new(brutal.Controller))
	}
	old := &protocol.ConfigSyncPayload{Version: 1}
	e.lastCfg = old
	bridge := newLandingBridge(t.Context(), t.Name())
	defer bridge.Close()
	e.anytlsMgr.bridges = []*landingBridge{bridge}
	called := false
	stop := errors.New("预检通过，测试在移交前退出")
	err := e.ReloadWithPortHandoff(t.Context(), cfg, func(context.Context, []protocol.InboundRuntimeSpec, func() error) error {
		called = true
		return stop
	})
	if e.lastCfg != old || bridge.ctx.Err() != nil || called != errors.Is(err, stop) {
		t.Fatal("预检或移交中止后丢失旧配置或桥接")
	}
	return called, err
}

func TestOfflineConfigSwitchLandingPreflight(t *testing.T) {
	entry := protocol.InboundRuntimeSpec{Protocol: "anytls", Tag: "entry", ListenPort: 15001, EntryIPMode: protocol.IPModeV4Only}
	for _, tc := range []struct {
		name, format string
	}{
		{" AnyTLS ", `{"password":%q,"certSha256":%q}`},
		{"TROJAN", `{"settings":{"servers":[{"password":%q}]},"streamSettings":{"tlsSettings":{"pinnedPeerCertSha256":%q}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := func(pin string) string { return fmt.Sprintf(tc.format, t.Name(), pin) }
			for _, check := range []struct {
				host, raw string
				want      error
			}{
				{"node.invalid", settings(""), nil},
				{"node.invalid", settings("invalid"), errLandingPin},
				{"node.invalid", "{}", errLandingSettings},
				{"bad host", settings(""), errLandingSettings},
			} {
				ch := protocol.ChainOutboundSpec{Protocol: tc.name, TransitInboundTag: entry.Tag, OutboundTag: "chain", TargetHost: check.host, TargetPort: 443, SettingsJSON: []byte(check.raw)}
				cfg := &protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{entry}, ChainOutbounds: []protocol.ChainOutboundSpec{ch}}
				called, err := offlinePreflight(t, cfg, false)
				if called != (check.want == nil) || (check.want != nil && !errors.Is(err, check.want)) {
					t.Fatalf("移交=%t，预检错误 %v，期望 %v", called, err, check.want)
				}
				if err != nil && strings.Contains(err.Error(), t.Name()) {
					t.Fatal("错误包含了落地配置中的认证信息")
				}
				if got := cfg.ChainOutbounds[0]; got.Protocol != tc.name || string(got.SettingsJSON) != check.raw {
					t.Fatal("预检修改了原始链路")
				}
			}
		})
	}
}

func TestOfflineConfigSwitchDuplicateInbound(t *testing.T) {
	first := protocol.InboundRuntimeSpec{Protocol: "anytls", Tag: "entry__udp", ListenPort: 15001, EntryIPMode: protocol.IPModeV4Only}
	second := first
	second.ListenPort++
	cfg := &protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{first, second}}
	if called, err := offlinePreflight(t, cfg, false); called || err == nil || !strings.Contains(err.Error(), first.Tag) {
		t.Fatalf("重复入站标签未在端口移交前拦截: %v", err)
	}
	// --- SS 的 UDP 伴随入站只在启用 TCP 接管时生成 ---
	second.Tag = "entry"
	second.Protocol = "ss"
	second.SettingsJSON = []byte(`{"method":"aes-128-gcm","network":"tcp,udp","tcpBrutal":{"enabled":true}}`)
	cfg.Inbounds[1] = second
	cfg.Users = []protocol.UserPolicy{{UserID: 1, Enabled: true, UUID: t.Name()}}
	if called, err := offlinePreflight(t, cfg, true); called || err == nil || !strings.Contains(err.Error(), first.Tag) {
		t.Fatalf("伴随入站的标签冲突未在预检阶段拦截: %v", err)
	}
	if called, err := offlinePreflight(t, cfg, false); !called {
		t.Fatalf("未启用接管时不应保留伴随标签: %v", err)
	}
	cfg.Inbounds[0].Tag = "standalone"
	if called, err := offlinePreflight(t, cfg, true); !called {
		t.Fatalf("合法的 TCP 和 UDP 组合未通过预检: %v", err)
	}
	if len(cfg.Inbounds) != 2 || cfg.Inbounds[1].ListenPort != second.ListenPort ||
		string(cfg.Inbounds[1].SettingsJSON) != string(second.SettingsJSON) {
		t.Fatal("预检将接管配置写回了原始入站")
	}
}
