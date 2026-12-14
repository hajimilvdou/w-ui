package xray

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"w-ui/pkg/protocol"
)

func TestOfflineProxyTopologyMatchesNilVsEmptyChains(t *testing.T) {
	inb := []protocol.InboundRuntimeSpec{{
		InboundID: 1, Tag: "vless-443", Protocol: "vless", ListenPort: 443,
		EntryIPMode: protocol.IPModeDualPreferV4, ExitIPMode: protocol.IPModeDualPreferV4,
		SettingsJSON: json.RawMessage(`{"flow":"xtls-rprx-vision"}`),
	}}
	a := &protocol.ConfigSyncPayload{Inbounds: inb, ChainOutbounds: nil}
	b := &protocol.ConfigSyncPayload{Inbounds: inb, ChainOutbounds: []protocol.ChainOutboundSpec{}}
	if !proxyTopologyMatches(a, b) {
		t.Fatal("nil 与空切片 ChainOutbounds 语义相同，不应误判拓扑变更触发全量重启")
	}

	c := &protocol.ConfigSyncPayload{
		Inbounds: inb,
		ChainOutbounds: []protocol.ChainOutboundSpec{{
			RouteID: 1, TransitInboundTag: "vless-443", OutboundTag: "chain-1",
			Protocol: "socks", TargetHost: "1.2.3.4", TargetPort: 1080,
			SettingsJSON: json.RawMessage(`{"a":1}`),
		}},
	}
	d := &protocol.ConfigSyncPayload{
		Inbounds: inb,
		ChainOutbounds: []protocol.ChainOutboundSpec{{
			RouteID: 1, TransitInboundTag: "vless-443", OutboundTag: "chain-1",
			Protocol: "socks", TargetHost: "1.2.3.4", TargetPort: 1081,
			SettingsJSON: json.RawMessage(`{"a":1}`),
		}},
	}
	if proxyTopologyMatches(c, d) {
		t.Fatal("链路目标端口不同应判定拓扑变化")
	}
}

func TestOfflineBuildMemoryUserAccountParity(t *testing.T) {
	u := protocol.UserPolicy{UserID: 7, UUID: "11111111-2222-3333-4444-555555555555", Enabled: true}
	cases := []protocol.InboundRuntimeSpec{
		{Protocol: "vless", SettingsJSON: json.RawMessage(`{"flow":"xtls-rprx-vision","tlsCertPem":"big"}`)},
		{Protocol: "trojan", SettingsJSON: json.RawMessage(`{"tlsCertPem":"big"}`)},
		{Protocol: "vmess", SettingsJSON: json.RawMessage(`{}`)},
		{Protocol: "hysteria2", SettingsJSON: json.RawMessage(`{}`)},
		{Protocol: "ss2022", SettingsJSON: json.RawMessage(`{"method":"2022-blake3-aes-256-gcm"}`)},
		{Protocol: "ss", SettingsJSON: json.RawMessage(`{"method":"chacha20-poly1305"}`)},
		{Protocol: "ss", SettingsJSON: nil},
	}
	for _, sp := range cases {
		mem, err := buildMemoryUser(sp, u)
		if err != nil || mem == nil || mem.Email != u.UUID {
			t.Fatalf("protocol=%s 构建失败: mem=%v err=%v", sp.Protocol, mem, err)
		}
	}
}

func BenchmarkOfflineHotUserBuildAndTopology(b *testing.B) {
	bigCert := strings.Repeat("A", 3072)
	vlessSpec := protocol.InboundRuntimeSpec{
		InboundID: 1, Tag: "vless-443", Protocol: "vless", ListenPort: 443,
		SettingsJSON: json.RawMessage(fmt.Sprintf(`{"flow":"xtls-rprx-vision","tlsCertPem":%q,"tlsKeyPem":%q}`, bigCert, bigCert)),
	}
	trojanSpec := protocol.InboundRuntimeSpec{
		InboundID: 2, Tag: "trojan-443", Protocol: "trojan", ListenPort: 8443,
		SettingsJSON: json.RawMessage(fmt.Sprintf(`{"tlsCertPem":%q,"tlsKeyPem":%q}`, bigCert, bigCert)),
	}
	users := make([]protocol.UserPolicy, 500)
	for i := range users {
		users[i] = protocol.UserPolicy{
			UserID:  uint(i + 1),
			UUID:    fmt.Sprintf("11111111-2222-3333-4444-%012d", i+1),
			Enabled: true,
		}
	}

	b.Run("build_500_vless", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := benchmarkBuildBatch(vlessSpec, users); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("build_500_trojan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := benchmarkBuildBatch(trojanSpec, users); err != nil {
				b.Fatal(err)
			}
		}
	})

	cfgA := &protocol.ConfigSyncPayload{
		Inbounds: []protocol.InboundRuntimeSpec{vlessSpec, trojanSpec},
		ChainOutbounds: []protocol.ChainOutboundSpec{{
			RouteID: 1, TransitInboundTag: "vless-443", OutboundTag: "chain-1",
			Protocol: "socks", TargetHost: "1.2.3.4", TargetPort: 1080,
			SettingsJSON: json.RawMessage(`{"settings":{"servers":[{"address":"1.2.3.4","port":1080}]}}`),
		}},
	}
	cfgB := cloneProxyConfig(cfgA)
	b.Run("topology_match", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !proxyTopologyMatches(cfgA, cfgB) {
				b.Fatal("expected match")
			}
		}
	})
}

func benchmarkBuildBatch(sp protocol.InboundRuntimeSpec, users []protocol.UserPolicy) error {
	spec := parseInboundAccountSpec(sp)
	for i := range users {
		if _, err := spec.buildMemoryUser(users[i]); err != nil {
			return err
		}
	}
	return nil
}
