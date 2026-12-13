package protocol

import (
	"errors"
	"strings"
	"testing"
)

func TestCustomTCPEmptyTarget(t *testing.T) {
	cfg := NodeBrutalConfig{CustomPorts: []CustomBrutalPort{{Enabled: true, ListenPort: 15001, TargetAddr: " "}}}
	if err := cfg.ValidateCustomTCPPorts(nil); !errors.Is(err, ErrCustomTCPConflict) {
		t.Fatal("空转发目标不能静默跳过")
	}
	cfg.CustomPorts[0].Enabled = false
	if err := cfg.ValidateCustomTCPPorts(nil); err != nil {
		t.Fatal(err)
	}
}

func TestCustomTCPTarget(t *testing.T) {
	cfg := NodeBrutalConfig{CustomPorts: []CustomBrutalPort{{Enabled: true, ListenPort: 15001}}}
	for _, target := range []string{"localhost:1", "api_v2.internal.:65535", "[2001:db8::1]:443", "[fe80::1%eth0]:80"} {
		cfg.CustomPorts[0].TargetAddr = target
		if err := cfg.ValidateCustomTCPPorts(nil); err != nil {
			t.Errorf("误拒绝 %q: %v", target, err)
		}
	}
	for _, target := range []string{
		":443", "entry:0", "entry:65536", "entry:+80", "entry:abc", "entry: 80",
		"bad host:80", "host/path:80", "user@entry:80", "entry..invalid:80",
		"[entry]:443", "[bad::host]:443", "2001:db8::1:443", "[fe80::1%eth 0]:80",
		"entry\x00:443", "-service:443", strings.Repeat("x", 64) + ":443",
	} {
		cfg.CustomPorts[0].TargetAddr = target
		err := cfg.ValidateCustomTCPPorts(nil)
		if !errors.Is(err, ErrCustomTCPConflict) || strings.Contains(err.Error(), target) {
			t.Errorf("无效目标 %q 未被拒绝或被回显: %v", target, err)
		}
	}
}

func TestCustomTCPPorts(t *testing.T) {
	custom := CustomBrutalPort{Enabled: true, ListenPort: 15001, TargetAddr: "service.invalid:443"}
	for _, tc := range []struct {
		name, proto, settings string
		conflict              bool
	}{
		{"TCP 默认", "vless", "{}", true},
		{"双协议", "ss2022", "{}", true},
		{"纯 UDP", "shadowsocks", `{"network":"udp"}`, false},
		{"额外的 TCP 接管", "ss", `{"network":"udp","tcpBrutal":{"enabled":true}}`, true},
		{"QUIC 入站", "hysteria2", "{}", false},
		{"SOCKS 仍有 TCP", "socks5", `{"udp":true}`, true},
		{"UDP 传输", "vmess", `{"streamSettings":{"network":"kcp"}}`, false},
		{"TCP 接管占用", "vmess", `{"streamSettings":{"network":"kcp"},"tcpBrutal":{"enabled":true}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ConfigSyncPayload{Inbounds: []InboundRuntimeSpec{{Tag: "entry", Protocol: tc.proto, ListenPort: 15001, SettingsJSON: []byte(tc.settings)}},
				BrutalConfig: &NodeBrutalConfig{CustomPorts: []CustomBrutalPort{custom}}}
			err := cfg.ValidateListenerPorts()
			if errors.Is(err, ErrCustomTCPConflict) != tc.conflict || (err != nil && (!strings.Contains(err.Error(), "entry") || strings.Contains(err.Error(), custom.TargetAddr))) {
				t.Fatalf("冲突结果或提示异常: %v", err)
			}
			cfg.MonitorOnly = true
			if err := cfg.ValidateListenerPorts(); err != nil {
				t.Fatal(err)
			}
			cfg.MonitorOnly = false
			cfg.BrutalConfig.CustomPorts[0].Enabled = false
			if err := cfg.ValidateListenerPorts(); err != nil {
				t.Fatal(err)
			}
		})
	}
	other := custom
	other.ListenPort++
	other.ID = " " + custom.EffectiveID(0) + " "
	cfg := NodeBrutalConfig{CustomPorts: []CustomBrutalPort{custom, other}}
	if err := cfg.ValidateCustomTCPPorts(nil); !errors.Is(err, ErrCustomTCPConflict) {
		t.Fatal("未拦截自动编号冲突")
	}
	cfg.CustomPorts[1].ID = "unique"
	cfg.CustomPorts[1].ListenPort = custom.ListenPort
	if err := cfg.ValidateCustomTCPPorts(nil); !errors.Is(err, ErrCustomTCPConflict) {
		t.Fatal("未拦截重复监听")
	}
	if cfg.CustomPorts[0].ID != "" {
		t.Fatal("校验改写了原始编号")
	}
}
