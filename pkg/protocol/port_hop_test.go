package protocol

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

func TestPortHopRange(t *testing.T) {
	for _, raw := range []string{"1-65535", "  01 - 065535 "} {
		if a, b, err := ParsePortHopRange(raw); err != nil || a != 1 || b != 65535 {
			t.Errorf("合法边界解析失败 %q: %d-%d %v", raw, a, b, err)
		}
	}
	for _, raw := range []string{"", "-", "1", "0-2", "1-1", "3-2", "1-65536", "-2-3", "1-2-3", "1.0-2", "+1-2", "1-2x", "1-" + strings.Repeat("9", 80)} {
		if _, _, err := ParsePortHopRange(raw); !errors.Is(err, ErrPortHopRange) {
			t.Errorf("未拒绝错误范围 %q", raw)
		}
	}
}

func TestPortHopConflict(t *testing.T) {
	base := InboundRuntimeSpec{Tag: "base", Protocol: "hysteria2", ListenPort: 8443, PortHopRange: "20000-20010", EntryIPMode: IPModeV4Only}
	for _, tc := range []struct {
		name, proto, ports, settings string
		port                         int
		mode                         IPStackMode
		conflict                     bool
	}{
		{"共用端点", "hysteria", "20010-20020", "", 9443, IPModeDualPreferV6, true},
		{"范围包含", "hysteria2", "19999-20011", "", 9443, "", true},
		{"相邻范围", "hysteria2", "20011-20020", "", 9443, "", false},
		{"地址族分离", "hysteria2", "20000-20010", "", 9443, IPModeV6Only, false},
		{"覆盖监听端口", "hysteria2", "", "", 20000, "", true},
		{"反向覆盖", "hysteria2", "8442-8444", "", 9443, "", true},
		{"纯 TCP", "http", "", "", 20000, "", false},
		{"默认双协议", "ss2022", "", "{}", 20009, "", true},
		{"仅 TCP", "shadowsocks", "", `{"network":"tcp"}`, 20009, "", false},
		{"SOCKS 开启 UDP", "socks5", "", `{"udp":true}`, 20010, "", true},
		{"SOCKS 默认关闭 UDP", "socks", "", "{}", 20010, "", false},
		{"指定回环", "hysteria2", "", `{"listen":"::1"}`, 20001, "", false},
		{"切换到仅 IPv6", "ss", "", fmt.Sprintf(`{"listen":%q}`, netip.IPv4Unspecified().String()), 20001, IPModeV6Only, false},
		{"切换到仅 IPv4", "ss", "", `{"listen":"::"}`, 20001, IPModeV4Only, true},
		{"指定其他地址族", "ss", "", `{"listen":"2001:db8::1"}`, 20001, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := InboundRuntimeSpec{Tag: "peer", Protocol: tc.proto, ListenPort: tc.port, PortHopRange: tc.ports, EntryIPMode: tc.mode, SettingsJSON: []byte(tc.settings)}
			for _, list := range [][]InboundRuntimeSpec{{base, peer}, {peer, base}} {
				cfg := ConfigSyncPayload{Inbounds: list}
				err := cfg.ValidatePortHopping()
				if (err != nil) != tc.conflict || (err != nil && (!strings.Contains(err.Error(), "base") || !strings.Contains(err.Error(), "peer"))) {
					t.Fatalf("端口冲突判断或定位错误: %v", err)
				}
			}
		})
	}
	base.ListenPort = 20000
	cfg := ConfigSyncPayload{Inbounds: []InboundRuntimeSpec{base}}
	if err := cfg.ValidatePortHopping(); err != nil {
		t.Fatalf("同一入站允许覆盖自己的监听端口: %v", err)
	}
}

func TestPortHopConflictSortedFamilies(t *testing.T) {
	cfg := ConfigSyncPayload{Inbounds: []InboundRuntimeSpec{
		{Tag: "third", Protocol: "hysteria2", ListenPort: 8443, PortHopRange: "60000-65535"},
		{Tag: "first", Protocol: "hysteria", ListenPort: 8444, PortHopRange: "1-1000"},
		{Tag: "second", Protocol: "hysteria", ListenPort: 8445, PortHopRange: "2000-3000", EntryIPMode: IPModeV6Only},
		{Tag: "direct", Protocol: "hysteria2", ListenPort: 3000, EntryIPMode: IPModeV4Only},
	}}
	if err := cfg.ValidatePortHopping(); err != nil {
		t.Fatal(err)
	}
	cfg.Inbounds[3].EntryIPMode = IPModeDualPreferV4
	if err := cfg.ValidatePortHopping(); !errors.Is(err, ErrPortHopConflict) || !strings.Contains(err.Error(), "IPv6 UDP 3000") {
		t.Fatalf("未定位 IPv6 区间冲突: %v", err)
	}
	if cfg.Inbounds[0].Tag != "third" {
		t.Fatal("校验不能改变入站顺序")
	}
	cfg.MonitorOnly = true
	if err := cfg.ValidatePortHopping(); err != nil {
		t.Fatal("纯监控不应受无效代理规则影响")
	}
}

func TestPortHopEffectiveRule(t *testing.T) {
	spec := InboundRuntimeSpec{Tag: "test", Protocol: " HYSTERIA2 ", PortHopRange: "80-90"}
	for _, port := range []int{0, -1, 65536} {
		spec.ListenPort = port
		if _, _, err := spec.PortHopPorts(); !errors.Is(err, ErrPortHopTarget) {
			t.Errorf("未拒绝无效目标端口 %d", port)
		}
	}
	spec.ListenPort = 443
	if a, b, err := spec.PortHopPorts(); err != nil || a != 80 || b != 90 {
		t.Fatalf("入站端口区间解析错误 %v", err)
	}
	for _, ignored := range []InboundRuntimeSpec{
		{Protocol: "hysteria", PortHopRange: "  "},
		{Protocol: "http", PortHopRange: "unused"},
	} {
		if a, b, err := ignored.PortHopPorts(); err != nil || a != 0 || b != 0 {
			t.Fatal("未启用端口跳跃的入站不应生成规则")
		}
	}
}
