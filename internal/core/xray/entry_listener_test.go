package xray

import (
	"errors"
	"fmt"
	"net/netip"
	"testing"

	"github.com/xtls/xray-core/app/proxyman"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"

	"w-ui/pkg/protocol"
)

// --- 仅编译配置，不启动内核或探测本机双栈能力 ---
func TestOfflineEntryListener(t *testing.T) {
	v4 := netip.IPv4Unspecified().String()
	local := netip.AddrFrom4([4]byte{127, 0, 0, 1}).String()
	for _, tc := range []struct {
		mode                    protocol.IPStackMode
		override, network, host string
	}{
		{protocol.IPModeV6Only, v4, "tcp6", "::"},
		{protocol.IPModeV4Only, "::", "tcp4", v4},
		{protocol.IPModeV6Only, " localhost ", "tcp6", "::1"},
		{protocol.IPModeV4Only, "localhost", "tcp4", local},
		{protocol.IPModeV6Only, "2001:db8::1", "tcp6", "2001:db8::1"},
		{protocol.IPModeDualPreferV6, local, "tcp", local},
	} {
		network, host, err := entryListener(tc.mode, map[string]any{"listen": tc.override})
		if err != nil || network != tc.network || host != tc.host {
			t.Errorf("%s %q 得到 %s %q，错误 %v", tc.mode, tc.override, network, host, err)
		}
	}

	for _, name := range []string{"anytls", "http", "vmess"} {
		spec := protocol.InboundRuntimeSpec{Tag: name, Protocol: name, EntryIPMode: protocol.IPModeV4Only, ListenPort: 8443, SettingsJSON: []byte(`{"listen":"::1"}`)}
		cfg := &protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{spec}}
		if !errors.Is(cfg.ValidateListenerPorts(), protocol.ErrEntryListen) {
			t.Errorf("%s 应在下发前拒绝地址冲突", name)
		}
		if _, err := CompileConfig(cfg); !errors.Is(err, protocol.ErrEntryListen) {
			t.Errorf("%s 编译未拦截地址冲突 %v", name, err)
		}
	}
}

func TestOfflineEntryReceiver(t *testing.T) {
	for _, name := range []string{"http", "socks5", "vmess", "vless"} {
		t.Run(name, func(t *testing.T) {
			settings := fmt.Sprintf(`{"listen":%q,"streamSettings":{"sockopt":{"v6only":false,"tcpKeepAliveIdle":30}}}`, netip.IPv4Unspecified().String())
			spec := protocol.InboundRuntimeSpec{Tag: name, Protocol: name, EntryIPMode: protocol.IPModeV6Only, ListenPort: 8443, SettingsJSON: []byte(settings)}
			cfg, err := CompileConfig(&protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{spec}})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := cfg.ProtoConfig.Inbound[0].ReceiverSettings.GetInstance()
			if err != nil {
				t.Fatal(err)
			}
			receiver := raw.(*proxyman.ReceiverConfig)
			opts := receiver.GetStreamSettings().GetSocketSettings()
			if receiver.Listen.AsAddress() != xnet.AnyIPv6 || !opts.GetV6Only() || cfg.TagMeta[name].EntryIPMode != spec.EntryIPMode {
				t.Error("编译后未保留仅 IPv6 入口")
			}
			if (name == "vmess" || name == "vless") && opts.GetTcpKeepAliveIdle() != 30 {
				t.Error("原有套接字选项丢失")
			}
		})
	}
}

func TestOfflineEntryBrutal(t *testing.T) {
	spec := protocol.InboundRuntimeSpec{Tag: "entry", Protocol: "ss", EntryIPMode: protocol.IPModeV6Only, ListenPort: 8443, SettingsJSON: []byte(`{"tcpBrutal":{"enabled":true},"streamSettings":{"sockopt":{"v6only":true}}}`)}
	cfg, plans, err := prepareBrutalInbounds(&protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{spec}}, func() (int, error) { return 12345, nil })
	if err != nil || len(plans) != 1 || len(cfg.Inbounds) != 2 {
		t.Fatalf("无法生成接管计划 %v", err)
	}
	if plans[0].ListenNetwork != "tcp6" || plans[0].ListenAddr != "::" || cfg.Inbounds[0].EntryIPMode != spec.EntryIPMode || cfg.Inbounds[0].ListenPort != spec.ListenPort {
		t.Error("TCP 接管或 UDP 伴随入站未保留公网地址族")
	}
	tcp, err := buildInboundJSON(cfg.Inbounds[1], nil)
	if err != nil {
		t.Fatal(err)
	}
	opts := tcp["streamSettings"].(map[string]any)["sockopt"].(map[string]any)
	addr, err := netip.ParseAddr(tcp["listen"].(string))
	if err != nil || !addr.Is4() || !addr.IsLoopback() || opts["acceptProxyProtocol"] != true || opts["v6only"] == true {
		t.Error("接管后的内部回环通道配置错误")
	}
}

func TestOfflineEntryDispatch(t *testing.T) {
	for mode, wrong := range map[protocol.IPStackMode]xnet.Address{
		protocol.IPModeV4Only: xnet.AnyIPv6,
		protocol.IPModeV6Only: xnet.AnyIP,
	} {
		d := newWuiDispatcher(nil, nil, map[string]inboundMeta{"entry": {EntryIPMode: mode}})
		for _, local := range []xnet.Destination{xnet.TCPDestination(wrong, 443), xnet.UDPDestination(wrong, 443)} {
			inb := &session.Inbound{Tag: "entry", Local: local}
			ctx := session.ContextWithInbound(t.Context(), inb)
			if _, err := d.Dispatch(ctx, xnet.Destination{}); !errors.Is(err, protocol.ErrEntryListen) {
				t.Error("普通分发未拦截错误地址族")
			}
			if err := d.DispatchLink(ctx, xnet.Destination{}, nil); !errors.Is(err, protocol.ErrEntryListen) {
				t.Error("直接分发未拦截错误地址族")
			}
			inb.Source = local
			inb.Local.Address = xnet.AnyIP
			if mode == protocol.IPModeV6Only {
				inb.Local.Address = xnet.AnyIPv6
			}
			if _, err := d.lookupMeta(inb); err != nil {
				t.Error("不应按客户端地址拒绝合法入口")
			}
		}
	}
}
