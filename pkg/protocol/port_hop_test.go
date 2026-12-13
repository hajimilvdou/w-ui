package protocol

import (
	"errors"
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
