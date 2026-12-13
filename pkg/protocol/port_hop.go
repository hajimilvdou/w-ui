package protocol

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrPortHopRange 可直接返回给面板，不回显用户输入的原始内容。
var ErrPortHopRange = errors.New("跳跃端口范围应为 1 到 65535 之间的两个递增整数，例如 20000-29999，留空可关闭")

// ErrPortHopTarget 表示跳跃规则指向的入站监听端口无效。
var ErrPortHopTarget = errors.New("跳跃目标端口必须在 1 到 65535 之间")

// ParsePortHopRange 解析非空的十进制端口区间，允许分隔符两侧有空格。
func ParsePortHopRange(spec string) (int, int, error) {
	left, right, ok := strings.Cut(spec, "-")
	if !ok {
		return 0, 0, ErrPortHopRange
	}
	start, err := strconv.ParseUint(strings.TrimSpace(left), 10, 16)
	if err != nil || start == 0 {
		return 0, 0, ErrPortHopRange
	}
	end, err := strconv.ParseUint(strings.TrimSpace(right), 10, 16)
	if err != nil || start >= end {
		return 0, 0, ErrPortHopRange
	}
	return int(start), int(end), nil
}

// PortHopPorts 返回生效的跳跃端口区间。零值表示此入站无需跳跃规则。
func (inb *InboundRuntimeSpec) PortHopPorts() (int, int, error) {
	if strings.TrimSpace(inb.PortHopRange) == "" {
		return 0, 0, nil
	}
	switch strings.ToLower(strings.TrimSpace(inb.Protocol)) {
	case "hysteria", "hysteria2":
	default:
		return 0, 0, nil
	}
	start, end, err := ParsePortHopRange(inb.PortHopRange)
	if err != nil {
		return 0, 0, fmt.Errorf("入站 %q 的%w", inb.Tag, err)
	}
	if inb.ListenPort < 1 || inb.ListenPort > 65535 {
		return 0, 0, fmt.Errorf("入站 %q 的%w", inb.Tag, ErrPortHopTarget)
	}
	return start, end, nil
}

// ValidatePortHopping 在下发、应用和恢复之前检查整批入站，避免部分生效。
func (cfg *ConfigSyncPayload) ValidatePortHopping() error {
	if cfg.MonitorOnly {
		return nil
	}
	for i := range cfg.Inbounds {
		if _, _, err := cfg.Inbounds[i].PortHopPorts(); err != nil {
			return err
		}
	}
	return nil
}
