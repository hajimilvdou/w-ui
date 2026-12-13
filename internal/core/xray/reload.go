package xray

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"w-ui/pkg/protocol"
)

// Reload 先验证新配置，启动失败时恢复切换前的配置和出口能力。
func (e *Engine) Reload(ctx context.Context, cfg *protocol.ConfigSyncPayload) error {
	return e.ReloadWithPortHandoff(ctx, cfg, nil)
}

// PortHandoff 在内核预检成功后让出需要的端口，并在重启失败时恢复它们。
type PortHandoff func(context.Context, []protocol.InboundRuntimeSpec, func() error) error

// ReloadWithPortHandoff 在同一把内核锁内进行预检、端口移交和实例切换。
func (e *Engine) ReloadWithPortHandoff(ctx context.Context, cfg *protocol.ConfigSyncPayload, handoff PortHandoff) error {
	var changes policyChanges
	e.mu.Lock()
	defer e.finishSwitch(&changes)
	return e.reloadLocked(ctx, cfg, e.egress, &changes, handoff)
}

// ApplyEgressCapabilities 按当前生效的配置调整出口。未运行时只记录能力，不启动实例。
func (e *Engine) ApplyEgressCapabilities(ctx context.Context, next EgressCapabilities) error {
	if !next.HasIPv4 && !next.HasIPv6 {
		return nil
	}
	e.mu.Lock()
	if ctx != nil && ctx.Err() != nil {
		e.mu.Unlock()
		return ctx.Err()
	}
	if e.instance == nil {
		e.egress = next
		e.mu.Unlock()
		return nil
	}
	var changes policyChanges
	defer e.finishSwitch(&changes)
	if next == e.egress {
		return nil
	}
	if e.lastCfg == nil || e.aclNeedsReload {
		return errors.New("代理配置待完整同步，暂不能切换出口")
	}
	if !egressRoutesChanged(e.lastCfg, e.egress, next) {
		e.egress = next
		return nil
	}
	// --- 磁盘快照可能尚未写入最近的额度和授权，必须在锁内取当前配置 ---
	return e.reloadLocked(ctx, e.lastCfg, next, &changes, nil)
}

func egressRoutesChanged(cfg *protocol.ConfigSyncPayload, prev, next EgressCapabilities) bool {
	chained := make(map[string]struct{}, len(cfg.ChainOutbounds))
	for _, ch := range cfg.ChainOutbounds {
		chained[ch.TransitInboundTag] = struct{}{}
	}
	for _, spec := range cfg.Inbounds {
		if _, ok := chained[spec.Tag]; ok {
			continue
		}
		if ExitOutboundTagWithEgress(spec.ExitIPMode, prev) != ExitOutboundTagWithEgress(spec.ExitIPMode, next) {
			return true
		}
	}
	return false
}

func (e *Engine) reloadLocked(ctx context.Context, cfg *protocol.ConfigSyncPayload, next EgressCapabilities, changes *policyChanges, handoff PortHandoff) error {
	if cfg == nil {
		return errors.New("nil ConfigSyncPayload")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.preflightConfig(cfg, next); err != nil {
		return fmt.Errorf("pre-validate config before reload: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	restart := func() error {
		return e.restartLocked(ctx, cfg, next, func(candidate *protocol.ConfigSyncPayload) error {
			return e.startLocked(ctx, candidate, changes)
		})
	}
	if handoff != nil {
		return handoff(ctx, cfg.Inbounds, restart)
	}
	return restart()
}

// --- 停旧实例前复用落地解析器。动态桥接地址还不存在，只有原生出站交给 Xray 编译 ---
func (e *Engine) preflightConfig(cfg *protocol.ConfigSyncPayload, next EgressCapabilities) error {
	preCfg := *cfg
	preCfg.ChainOutbounds = make([]protocol.ChainOutboundSpec, 0, len(cfg.ChainOutbounds))
	for _, ch := range cfg.ChainOutbounds {
		var err error
		switch strings.ToLower(strings.TrimSpace(ch.Protocol)) {
		case "anytls":
			_, _, err = parseAnyTLSLanding(ch)
		case "trojan":
			_, _, err = parseTrojanLanding(ch)
		default:
			preCfg.ChainOutbounds = append(preCfg.ChainOutbounds, ch)
		}
		if err != nil {
			return fmt.Errorf("链式出站 %q: %w", ch.OutboundTag, err)
		}
	}
	preview := &preCfg
	if e.brutalMgr.Controller() != nil {
		var err error
		preview, _, err = prepareBrutalInbounds(preview, nil)
		if err != nil {
			return err
		}
	}
	_, err := CompileConfigWithEgress(preview, next)
	return err
}

// --- 先恢复出口能力再回滚，失败的探测结果不能阻止下次重试 ---
func (e *Engine) restartLocked(ctx context.Context, cfg *protocol.ConfigSyncPayload, next EgressCapabilities, start func(*protocol.ConfigSyncPayload) error) error {
	// --- 等待端口移交期间可能已取消，此时仍可保留完整的旧实例 ---
	if err := ctx.Err(); err != nil {
		return err
	}
	prev, old := e.lastCfg, e.egress
	err := e.stopLocked()
	if err != nil {
		err = fmt.Errorf("停止旧代理实例: %w", err)
	} else if ctx.Err() == nil {
		e.egress = next
		if err = start(cfg); err == nil {
			return nil
		}
		e.egress = old
	}
	// --- 使用节点生命周期。停机期间不再回滚开端口，同时保留原始失败原因 ---
	if canceled := ctx.Err(); canceled != nil {
		if err == nil {
			return canceled
		}
		if errors.Is(err, canceled) {
			return err
		}
		return errors.Join(err, canceled)
	}
	if prev != nil {
		if rbErr := start(prev); rbErr != nil {
			return errors.Join(err, fmt.Errorf("rollback previous config: %w", rbErr))
		}
	}
	return err
}
