package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	xprotocol "github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/serial"
	xcore "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/inbound"
	"github.com/xtls/xray-core/proxy"
	hysteriaAccount "github.com/xtls/xray-core/proxy/hysteria/account"
	"github.com/xtls/xray-core/proxy/shadowsocks"
	"github.com/xtls/xray-core/proxy/shadowsocks_2022"
	"github.com/xtls/xray-core/proxy/trojan"
	"github.com/xtls/xray-core/proxy/vless"
	"github.com/xtls/xray-core/proxy/vmess"
	"google.golang.org/protobuf/types/known/emptypb"

	"w-ui/internal/agent/brutal"
	"w-ui/internal/core"
	"w-ui/pkg/protocol"
)

// Engine implements core.CoreEngine by embedding Xray-core + official sing-anytls in-process
// with WuiDispatcher and PolicyEnforcer hooked directly into the connection dispatch path.
type Engine struct {
	mu        sync.Mutex
	instance  *xcore.Instance
	runCancel context.CancelFunc
	lastCfg   *protocol.ConfigSyncPayload
	bootID    string

	anytlsMgr           *anytlsManager
	trojanMgr           *trojanChainManager
	brutalMgr           *brutalInboundManager
	tracker             *core.TrafficTracker
	enforcer            *core.PolicyEnforcer
	inbMeta             map[string]protocol.InboundRuntimeSpec
	companionTags       map[string][]string
	appliedInboundUsers map[string]map[string]struct{}
	aclNeedsReload      bool
	egress              EgressCapabilities
	lastSample          time.Time
}

// NewEngine constructs an embedded Xray-core + AnyTLS Engine ready to Start.
func NewEngine() *Engine {
	tracker := core.NewTrafficTracker()
	return &Engine{
		anytlsMgr:           newAnyTLSManager(),
		trojanMgr:           newTrojanChainManager(),
		brutalMgr:           newBrutalInboundManager(),
		tracker:             tracker,
		enforcer:            core.NewPolicyEnforcer(tracker),
		inbMeta:             make(map[string]protocol.InboundRuntimeSpec),
		companionTags:       make(map[string][]string),
		appliedInboundUsers: make(map[string]map[string]struct{}),
		egress:              EgressCapabilities{HasIPv4: true, HasIPv6: true},
		lastSample:          time.Now(),
	}
}

// SetBrutalController injects the shared TCP Brutal v2 / Skyline controller into both
// AnyTLS direct listeners and Xray transparent port-takeover wrappers.
func (e *Engine) SetBrutalController(ctrl *brutal.Controller) {
	e.anytlsMgr.SetBrutalController(ctrl)
	e.brutalMgr.SetController(ctrl)
}

// SetEgressCapabilities records real probed VPS IPv4/IPv6 reachability for dual_prefer_* failover.
// Returns true if the probed capabilities changed compared to the previous value.
func (e *Engine) SetEgressCapabilities(hasIPv4, hasIPv6 bool) bool {
	e.mu.Lock()
	next := EgressCapabilities{HasIPv4: hasIPv4, HasIPv6: hasIPv6}
	changed := e.egress != next
	e.egress = next
	e.mu.Unlock()
	return changed
}

// Start compiles cfg, injects WuiDispatcher via native Xray DI, and starts embedded Xray-core & AnyTLS listeners.
func (e *Engine) Start(ctx context.Context, cfg *protocol.ConfigSyncPayload) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.startLocked(ctx, cfg)
}

// Reload gracefully swaps the embedded Xray-core & AnyTLS instances with an updated configuration.
// It validates the new configuration before tearing down the running instance and attempts rollback on bind error.
func (e *Engine) Reload(ctx context.Context, cfg *protocol.ConfigSyncPayload) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cfg == nil {
		return fmt.Errorf("nil ConfigSyncPayload")
	}

	// Pre-validate Xray JSON/protobuf compilation before stopping the active proxy instance.
	// Skip AnyTLS/Trojan chains during pre-validation (they are rewritten to loopback SOCKS5 during startLocked).
	preCfg := *cfg
	preChains := make([]protocol.ChainOutboundSpec, 0, len(cfg.ChainOutbounds))
	for _, ch := range cfg.ChainOutbounds {
		p := strings.ToLower(strings.TrimSpace(ch.Protocol))
		if p != "anytls" && p != "trojan" {
			preChains = append(preChains, ch)
		}
	}
	preCfg.ChainOutbounds = preChains
	if _, err := CompileConfigWithEgress(&preCfg, e.egress); err != nil {
		return fmt.Errorf("pre-validate config before reload: %w", err)
	}

	prevCfg := e.lastCfg
	e.stopLocked()

	if err := e.startLocked(ctx, cfg); err != nil {
		if prevCfg != nil {
			if rbErr := e.startLocked(ctx, prevCfg); rbErr != nil {
				return errors.Join(err, fmt.Errorf("rollback previous config: %w", rbErr))
			}
		}
		return err
	}
	return nil
}

// Stop shuts down embedded AnyTLS listeners and the Xray-core instance.
func (e *Engine) Stop() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopLocked()
}

func (e *Engine) stopLocked() error {
	if e.runCancel != nil {
		e.runCancel()
		e.runCancel = nil
	}
	e.brutalMgr.Stop()
	e.anytlsMgr.Stop()
	e.trojanMgr.Stop()
	if e.instance == nil {
		return nil
	}
	err := e.instance.Close()
	e.instance = nil
	return err
}

func (e *Engine) startLocked(ctx context.Context, cfg *protocol.ConfigSyncPayload) error {
	if cfg == nil {
		return fmt.Errorf("nil ConfigSyncPayload")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, runCancel := context.WithCancel(ctx)

	// Prepare loopback bridges for any chain whose landing hop uses AnyTLS or Trojan.
	rewrittenChains, err := e.anytlsMgr.PrepareChainBridges(runCtx, cfg.ChainOutbounds)
	if err != nil {
		runCancel()
		return err
	}
	rewrittenChains, err = e.trojanMgr.PrepareChainBridges(runCtx, rewrittenChains)
	if err != nil {
		e.anytlsMgr.Stop()
		runCancel()
		return err
	}
	xrayCfg := *cfg
	xrayCfg.ChainOutbounds = rewrittenChains

	// Prepare transparent zero-copy TCP Brutal / Skyline listeners for flagged Xray TCP inbounds.
	brutalCfg, plannedBrutal, err := e.brutalMgr.PrepareInbounds(&xrayCfg)
	if err != nil {
		e.anytlsMgr.Stop()
		e.trojanMgr.Stop()
		runCancel()
		return err
	}

	compiled, err := CompileConfigWithEgress(brutalCfg, e.egress)
	if err != nil {
		e.anytlsMgr.Stop()
		e.trojanMgr.Stop()
		runCancel()
		return err
	}

	// Sync policy enforcer BEFORE accepting traffic so limits and blocked_clients are active immediately.
	e.enforcer.SyncUsers(cfg.Users, cfg.BlockedUsers)

	// Replace Xray's DefaultDispatcher config with WuiDispatcher so router, dns, and all inbounds
	// resolve WuiDispatcher natively via core.RequireFeatures.
	pb := compiled.ProtoConfig
	replaced := false
	for i, app := range pb.App {
		if strings.HasSuffix(app.Type, "dispatcher.Config") {
			pb.App[i] = serial.ToTypedMessage(&emptypb.Empty{})
			replaced = true
		}
	}
	if !replaced {
		pb.App = append(pb.App, serial.ToTypedMessage(&emptypb.Empty{}))
	}

	ctxWithParams := context.WithValue(runCtx, wuiDispatcherCtxKey{}, &wuiDispatcherParams{
		enforcer: e.enforcer,
		tagMeta:  compiled.TagMeta,
	})

	inst, err := xcore.NewWithContext(ctxWithParams, pb)
	if err != nil {
		e.anytlsMgr.Stop()
		e.trojanMgr.Stop()
		runCancel()
		return fmt.Errorf("create xray instance: %w", err)
	}

	if err := inst.Start(); err != nil {
		_ = inst.Close()
		e.anytlsMgr.Stop()
		e.trojanMgr.Stop()
		runCancel()
		return fmt.Errorf("start xray instance: %w", err)
	}

	// Start public transparent TCP Brutal / Skyline listeners forwarding into Xray loopback ports.
	if err := e.brutalMgr.StartPlanned(runCtx, plannedBrutal); err != nil {
		_ = inst.Close()
		e.anytlsMgr.Stop()
		e.trojanMgr.Stop()
		runCancel()
		return err
	}

	// Start in-process AnyTLS inbounds backed by inst's WuiDispatcher + Freedom/Chain outbounds.
	if err := e.anytlsMgr.StartInbounds(runCtx, cfg, inst); err != nil {
		e.brutalMgr.Stop()
		_ = inst.Close()
		e.anytlsMgr.Stop()
		e.trojanMgr.Stop()
		runCancel()
		return err
	}

	e.instance = inst
	e.runCancel = runCancel
	e.lastCfg = cloneProxyConfig(cfg)
	e.bootID = uuid.NewString()
	e.inbMeta = make(map[string]protocol.InboundRuntimeSpec, len(cfg.Inbounds))
	e.companionTags = make(map[string][]string)
	e.appliedInboundUsers = make(map[string]map[string]struct{}, len(cfg.Inbounds))
	e.aclNeedsReload = false

	activeByID := activeUserMap(cfg)
	for _, spec := range cfg.Inbounds {
		e.inbMeta[spec.Tag] = spec
		applied := make(map[string]struct{})
		for _, u := range resolveInboundUsers(spec.UserIDs, activeByID, cfg.Users) {
			if u.UUID != "" {
				applied[u.UUID] = struct{}{}
			}
		}
		e.appliedInboundUsers[spec.Tag] = applied
	}
	// Record companion UDP inbound tags synthesized by brutalMgr.PrepareInbounds (e.g. "<tag>__udp").
	for _, bspec := range brutalCfg.Inbounds {
		if strings.HasSuffix(bspec.Tag, "__udp") {
			baseTag := strings.TrimSuffix(bspec.Tag, "__udp")
			if _, ok := e.inbMeta[baseTag]; ok {
				e.companionTags[baseTag] = append(e.companionTags[baseTag], bspec.Tag)
			}
		}
	}
	return nil
}

func (e *Engine) targetHandlerTagsLocked(baseTag string) []string {
	comps := e.companionTags[baseTag]
	if len(comps) == 0 {
		return []string{baseTag}
	}
	out := make([]string, 0, 1+len(comps))
	out = append(out, baseTag)
	out = append(out, comps...)
	return out
}

// AddUser 增量更新入站用户，单纯的策略调整无需重建入站账号。
func (e *Engine) AddUser(inboundTags []string, u protocol.UserPolicy) error {
	return e.ApplyUserDelta(protocol.UserDeltaPayload{Action: protocol.UserDeltaUpsert, InboundTags: inboundTags, User: u})
}

// ApplyUserDelta 在同一把引擎锁内核对归属和应用增量，冲突时交给主控补发完整配置。
func (e *Engine) ApplyUserDelta(delta protocol.UserDeltaPayload) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	u := delta.User
	// --- 按 ID 移除的旧接口可以省略 UUID，其余操作必须指向同一用户 ---
	if u.UserID == 0 || (u.UUID == "" && delta.Action != protocol.UserDeltaRemove) {
		return errors.New("增量缺少用户标识")
	}
	if u.UUID != "" {
		if err := e.enforcer.CheckUserIdentity(u.UserID, u.UUID); err != nil {
			return err
		}
	}
	switch delta.Action {
	case protocol.UserDeltaUpsert:
		return e.addUserLocked(delta.InboundTags, u)
	case protocol.UserDeltaBlock:
		if delta.QuotaOnly {
			e.BlockQuotaUser(u.UUID)
			return nil
		}
		fallthrough
	case protocol.UserDeltaRemove:
		return e.removeUserLocked(delta.InboundTags, u.UserID, u.UUID)
	default:
		return errors.New("不支持的用户增量操作")
	}
}

func (e *Engine) addUserLocked(inboundTags []string, u protocol.UserPolicy) error {
	// --- 禁用立即生效，启用则等所有入站处理成功 ---
	if !u.Enabled {
		e.enforcer.UpsertUser(u)
		return e.updateMembershipLocked(inboundTags, u)
	}
	if err := e.updateMembershipLocked(inboundTags, u); err != nil {
		return err
	}
	e.enforcer.UpsertUser(u)
	return nil
}

// userManagersLocked 先确认主入站和附属入站都可更新，再执行变更。
func (e *Engine) userManagersLocked(ctx context.Context, ibm inbound.Manager, tag string) ([]proxy.UserManager, error) {
	if ibm == nil {
		return nil, errors.New("找不到 Xray 入站管理器")
	}
	tags := e.targetHandlerTagsLocked(tag)
	managers := make([]proxy.UserManager, 0, len(tags))
	for _, handlerTag := range tags {
		handler, err := ibm.GetHandler(ctx, handlerTag)
		if err != nil {
			return nil, err
		}
		inb, ok := handler.(proxy.GetInbound)
		if !ok {
			return nil, fmt.Errorf("handler %s 无入站对象", handlerTag)
		}
		manager, ok := inb.GetInbound().(proxy.UserManager)
		if !ok {
			return nil, fmt.Errorf("handler %s 不支持动态改权", handlerTag)
		}
		managers = append(managers, manager)
	}
	return managers, nil
}

func (e *Engine) updateMembershipLocked(tags []string, u protocol.UserPolicy) error {
	if e.instance == nil {
		return nil
	}
	if e.aclNeedsReload {
		return errors.New("入站用户状态待完整加载")
	}
	if len(tags) == 0 {
		tags = slices.Collect(maps.Keys(e.inbMeta))
	}
	ibm, _ := e.instance.GetFeature(inbound.ManagerType()).(inbound.Manager)
	var errs []error
	for _, tag := range tags {
		if err := e.updateInboundUserLocked(ibm, tag, u); err != nil {
			// --- 部分处理器可能已应用变更，后续必须完整加载才能重新确认状态 ---
			e.aclNeedsReload = true
			errs = append(errs, fmt.Errorf("更新入站 %s 用户失败: %w", tag, err))
		}
	}
	return errors.Join(errs...)
}

func staticAuthProtocol(p string) bool {
	return p == "socks5" || p == "socks" || p == "http"
}

// applyManagerChange 让单用户增量和完整配置差异共用同一条执行路径。
func applyManagerChange(ctx context.Context, managers []proxy.UserManager, spec protocol.InboundRuntimeSpec, u protocol.UserPolicy) error {
	var mem *xprotocol.MemoryUser
	var err error
	if u.Enabled {
		mem, err = buildMemoryUser(spec, u)
		if err != nil {
			return err
		}
	}
	for _, manager := range managers {
		if u.Enabled {
			err = manager.AddUser(ctx, mem)
		} else {
			err = manager.RemoveUser(ctx, u.UUID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) updateInboundUserLocked(ibm inbound.Manager, tag string, u protocol.UserPolicy) error {
	spec, ok := e.inbMeta[tag]
	if !ok {
		return errors.New("入站不存在")
	}
	p := strings.ToLower(strings.TrimSpace(spec.Protocol))
	if staticAuthProtocol(p) {
		return nil // 静态账号由后续完整配置同步。
	}
	applied := e.appliedInboundUsers[tag]
	if _, present := applied[u.UUID]; present == u.Enabled {
		return nil
	}

	if p == "anytls" {
		applied = maps.Clone(applied)
	} else {
		ctx := context.Background()
		managers, err := e.userManagersLocked(ctx, ibm, tag)
		if err != nil {
			return err
		}
		if err := applyManagerChange(ctx, managers, spec, u); err != nil {
			return err
		}
	}
	if applied == nil {
		applied = make(map[string]struct{})
	}
	if u.Enabled {
		applied[u.UUID] = struct{}{}
	} else {
		delete(applied, u.UUID)
	}
	if p == "anytls" {
		if err := e.anytlsMgr.syncUserSet(tag, applied); err != nil {
			return err
		}
	}
	e.appliedInboundUsers[tag] = applied
	return nil
}

// RemoveUser hot-removes a user and immediately terminates their active connections.
func (e *Engine) RemoveUser(inboundTags []string, userID uint) error {
	return e.RemoveUserByUUID(inboundTags, userID, "")
}

// RemoveUserByUUID hot-removes a user by ID with an optional UUID fallback if already evicted from PolicyEnforcer.
// When inboundTags is empty, the user is globally removed from PolicyEnforcer and all inbounds.
// When inboundTags is non-empty, ONLY sessions on those specific inbounds are terminated so active
// connections on other plan-allowed inbounds remain completely uninterrupted.
func (e *Engine) RemoveUserByUUID(inboundTags []string, userID uint, fallbackUUID string) error {
	return e.ApplyUserDelta(protocol.UserDeltaPayload{
		Action: protocol.UserDeltaRemove, InboundTags: inboundTags,
		User: protocol.UserPolicy{UserID: userID, UUID: strings.TrimSpace(fallbackUUID)},
	})
}

func (e *Engine) removeUserLocked(inboundTags []string, userID uint, fallbackUUID string) error {
	var userUUID string
	if len(inboundTags) == 0 {
		userUUID = e.enforcer.RemoveUser(userID)
	} else {
		inboundIDs := make(map[uint]struct{}, len(inboundTags))
		for _, tag := range inboundTags {
			if sp, ok := e.inbMeta[tag]; ok && sp.InboundID > 0 {
				inboundIDs[sp.InboundID] = struct{}{}
			}
		}
		userUUID = e.enforcer.KickUserInbounds(userID, inboundIDs)
	}
	if userUUID == "" {
		userUUID = fallbackUUID
	}
	if userUUID == "" {
		return nil
	}
	return e.updateMembershipLocked(inboundTags, protocol.UserPolicy{UserID: userID, UUID: userUUID})
}

// BlockQuotaUser enforces a quota-only block in PolicyEnforcer without revoking inbound credentials.
func (e *Engine) BlockQuotaUser(key string) {
	e.enforcer.BlockQuotaUser(key)
}

// SetBlockedUsers updates the authoritative blocked_clients set and kicks active sessions immediately.
func (e *Engine) SetBlockedUsers(blockedKeys []string) {
	e.enforcer.SetBlockedUUIDs(blockedKeys)
}

// ApplyQuotaAck 同步运行中的余额和回滚快照；仅在阻断状态变化或上次落盘失败时请求写盘。
func (e *Engine) ApplyQuotaAck(ack *protocol.TrafficAckPayload, force bool) *protocol.ConfigSyncPayload {
	blockedKeys := ack.BlockedClients
	e.SetBlockedUsers(blockedKeys)
	e.enforcer.UpdateQuotaBalances(ack.QuotaRemaining, ack.QuotaBilled)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.instance == nil || e.lastCfg == nil {
		return nil
	}

	blockedSet := make(map[string]struct{}, len(blockedKeys))
	for _, key := range blockedKeys {
		if key != "" {
			blockedSet[key] = struct{}{}
		}
	}

	nextSet := make(map[string]struct{}, len(blockedSet))
	for key := range blockedSet {
		nextSet[key] = struct{}{}
	}
	quotaChanged := false
	for i := range e.lastCfg.Users {
		u := &e.lastCfg.Users[i]
		if !u.Enabled {
			if u.UUID != "" {
				nextSet[u.UUID] = struct{}{}
			}
			continue
		}
		previous := u.QuotaRemainingBytes
		u.QuotaRemainingBytes = ack.QuotaRemaining[u.UserID]
		u.QuotaBilledBytes = ack.QuotaBilled[u.UserID]
		if _, isBlocked := blockedSet[u.UUID]; isBlocked {
			u.QuotaRemainingBytes = -1
			u.QuotaBilledBytes = 0
		}
		quotaChanged = quotaChanged || (previous < 0) != (u.QuotaRemainingBytes < 0)
	}

	nextBlocked := make([]string, 0, len(nextSet))
	for key := range nextSet {
		nextBlocked = append(nextBlocked, key)
	}
	slices.Sort(nextBlocked)

	prevSet := make(map[string]struct{}, len(e.lastCfg.BlockedUsers))
	for _, key := range e.lastCfg.BlockedUsers {
		if key != "" {
			prevSet[key] = struct{}{}
		}
	}
	prevBlocked := make([]string, 0, len(prevSet))
	for key := range prevSet {
		prevBlocked = append(prevBlocked, key)
	}
	slices.Sort(prevBlocked)

	if !force && !quotaChanged && slices.Equal(prevBlocked, nextBlocked) {
		return nil
	}
	e.lastCfg.BlockedUsers = nextBlocked
	return cloneProxyConfig(e.lastCfg)
}

// RememberAppliedConfig updates the stored rollback/snapshot config when a ConfigSync skipped
// proxy reload because only non-proxy fields (e.g. Version, ProbeTargets, BrutalConfig) changed.
func (e *Engine) RememberAppliedConfig(cfg *protocol.ConfigSyncPayload) {
	if cfg == nil {
		return
	}
	e.mu.Lock()
	if e.instance != nil {
		e.lastCfg = cloneProxyConfig(cfg)
	}
	e.mu.Unlock()
}

// IsUserBlocked reports whether key is currently in the authoritative blocked_clients set.
func (e *Engine) IsUserBlocked(key string) bool {
	return e.enforcer.IsBlockedUUID(key)
}

// ShouldFlushQuotaEarly reports whether any quota-limited user reached their local threshold.
func (e *Engine) ShouldFlushQuotaEarly() bool {
	return e.enforcer.ShouldFlushQuotaEarly()
}

// ApplyConfigHot applies user/policy/ACL changes in-place without restarting Xray or dropping
// active connections whenever listener structure and chain outbounds are unchanged.
// Returns (true, nil) when applied hot, or (false, nil) if a full Reload is required.
func (e *Engine) ApplyConfigHot(ctx context.Context, cfg *protocol.ConfigSyncPayload) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.instance == nil || e.lastCfg == nil || cfg == nil || e.aclNeedsReload {
		return false, nil
	}
	if !proxyTopologyMatches(e.lastCfg, cfg) {
		return false, nil
	}

	newActive := activeUserMap(cfg)

	// Static-auth inbounds (socks5 / http) lack proxy.UserManager; if their authorized UUID set changed
	// compared to the live applied set, fall back to full Reload.
	for _, newInb := range cfg.Inbounds {
		p := strings.ToLower(strings.TrimSpace(newInb.Protocol))
		if !staticAuthProtocol(p) {
			continue
		}
		newList := resolveInboundUsers(newInb.UserIDs, newActive, cfg.Users)
		if !sameAppliedUUIDSet(e.appliedInboundUsers[newInb.Tag], newList) {
			return false, nil
		}
	}

	fallback := func(tag string, err error) (bool, error) {
		e.aclNeedsReload = true
		log.Printf("[xray] 入站 %s 热更新失败，改用完整加载: %v", tag, err)
		return false, nil
	}

	// 1. Apply exact per-inbound UserManager / AnyTLS ACL diffs against authoritative appliedInboundUsers
	//    so prior AddUser / RemoveUserByUUID deltas never cause stale diff misses or lockouts.
	ibm, _ := e.instance.GetFeature(inbound.ManagerType()).(inbound.Manager)
	if ctx == nil {
		ctx = context.Background()
	}
	for _, newInb := range cfg.Inbounds {
		p := strings.ToLower(strings.TrimSpace(newInb.Protocol))
		if staticAuthProtocol(p) {
			continue
		}
		newList := resolveInboundUsers(newInb.UserIDs, newActive, cfg.Users)
		oldSet := e.appliedInboundUsers[newInb.Tag]
		if sameAppliedUUIDSet(oldSet, newList) {
			continue
		}
		nextSet := make(map[string]struct{}, len(newList))
		for _, u := range newList {
			if u.UUID != "" {
				nextSet[u.UUID] = struct{}{}
			}
		}
		if p == "anytls" {
			if !e.anytlsMgr.SyncInboundUsers(newInb.Tag, newList) {
				return fallback(newInb.Tag, errors.New("找不到 AnyTLS 入站或重建失败"))
			}
			e.appliedInboundUsers[newInb.Tag] = nextSet
			continue
		}
		managers, err := e.userManagersLocked(ctx, ibm, newInb.Tag)
		if err != nil {
			return fallback(newInb.Tag, err)
		}

		for key := range oldSet {
			if _, keep := nextSet[key]; keep {
				continue
			}
			if err := applyManagerChange(ctx, managers, newInb, protocol.UserPolicy{UUID: key}); err != nil {
				return fallback(newInb.Tag, err)
			}
		}
		// --- 只为新增账号去重，同一用户重复出现在列表中也只添加一次 ---
		additions := make(map[string]protocol.UserPolicy)
		for _, user := range newList {
			if _, exists := oldSet[user.UUID]; exists || user.UUID == "" {
				continue
			}
			additions[user.UUID] = user
		}
		for _, user := range additions {
			if err := applyManagerChange(ctx, managers, newInb, user); err != nil {
				return fallback(newInb.Tag, err)
			}
		}
		e.appliedInboundUsers[newInb.Tag] = nextSet
	}

	// 2. Hot-update PolicyEnforcer after all inbound user managers succeed (updates speed limits,
	//    max_connections, max_online_ips, over_limit_action, quota_remaining_bytes, and kicks blocked users).
	e.enforcer.SyncUsers(cfg.Users, cfg.BlockedUsers)
	e.lastCfg = cloneProxyConfig(cfg)
	return true, nil
}

func sameAppliedUUIDSet(applied map[string]struct{}, next []protocol.UserPolicy) bool {
	if len(applied) != len(next) {
		return false
	}
	for _, u := range next {
		if _, ok := applied[u.UUID]; !ok {
			return false
		}
	}
	return true
}

// UpdateRollbackUsers 记录已生效的用户增量并返回离线快照副本。
func (e *Engine) UpdateRollbackUsers(update func(*protocol.ConfigSyncPayload)) *protocol.ConfigSyncPayload {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.instance == nil || e.lastCfg == nil {
		return nil
	}
	next := cloneProxyConfig(e.lastCfg)
	// --- 旧版全员入站只展开一次，现代显式列表不需要构建用户索引 ---
	var legacyIDs []uint
	for i := range next.Inbounds {
		if next.Inbounds[i].UserIDs == nil {
			if legacyIDs == nil {
				legacyIDs = make([]uint, 0, len(next.Users))
				for _, user := range next.Users {
					if user.Enabled {
						legacyIDs = append(legacyIDs, user.UserID)
					}
				}
			}
			next.Inbounds[i].UserIDs = slices.Clone(legacyIDs)
		}
	}
	update(next)
	e.lastCfg = next
	return cloneProxyConfig(next)
}

func cloneProxyConfig(cfg *protocol.ConfigSyncPayload) *protocol.ConfigSyncPayload {
	if cfg == nil {
		return nil
	}
	cp := *cfg
	cp.Inbounds = slices.Clone(cfg.Inbounds)
	for i := range cp.Inbounds {
		cp.Inbounds[i].UserIDs = slices.Clone(cfg.Inbounds[i].UserIDs)
		cp.Inbounds[i].SettingsJSON = slices.Clone(cfg.Inbounds[i].SettingsJSON)
	}
	cp.ChainOutbounds = slices.Clone(cfg.ChainOutbounds)
	for i := range cp.ChainOutbounds {
		cp.ChainOutbounds[i].SettingsJSON = slices.Clone(cfg.ChainOutbounds[i].SettingsJSON)
	}
	cp.Users = protocol.CloneUserPolicies(cfg.Users)
	cp.BlockedUsers = slices.Clone(cfg.BlockedUsers)
	cp.ProbeTargets = slices.Clone(cfg.ProbeTargets)
	if cfg.BrutalConfig != nil {
		cp.BrutalConfig = new(cfg.BrutalConfig.Clone())
	}
	return &cp
}

func proxyTopologyMatches(a, b *protocol.ConfigSyncPayload) bool {
	if a.MonitorOnly != b.MonitorOnly || len(a.Inbounds) != len(b.Inbounds) || len(a.ChainOutbounds) != len(b.ChainOutbounds) {
		return false
	}
	ca, _ := json.Marshal(a.ChainOutbounds)
	cb, _ := json.Marshal(b.ChainOutbounds)
	if !bytes.Equal(ca, cb) {
		return false
	}
	for i := range a.Inbounds {
		ia, ib := a.Inbounds[i], b.Inbounds[i]
		if ia.InboundID != ib.InboundID ||
			ia.Tag != ib.Tag ||
			ia.Protocol != ib.Protocol ||
			ia.ListenPort != ib.ListenPort ||
			ia.PortHopRange != ib.PortHopRange ||
			ia.TLSMode != ib.TLSMode ||
			ia.SNIOrDomain != ib.SNIOrDomain ||
			ia.EntryIPMode != ib.EntryIPMode ||
			ia.ExitIPMode != ib.ExitIPMode ||
			!bytes.Equal(ia.SettingsJSON, ib.SettingsJSON) {
			return false
		}
	}
	return true
}

func activeUserMap(cfg *protocol.ConfigSyncPayload) map[uint]protocol.UserPolicy {
	m := make(map[uint]protocol.UserPolicy, len(cfg.Users))
	for _, u := range cfg.Users {
		if u.Enabled && u.UUID != "" {
			m[u.UserID] = u
		}
	}
	return m
}

func sameInboundUserUUIDs(a, b []protocol.UserPolicy) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, u := range a {
		seen[u.UUID]++
	}
	for _, u := range b {
		if seen[u.UUID] == 0 {
			return false
		}
		seen[u.UUID]--
	}
	return true
}

// SnapshotTrafficDelta atomically drains accumulated per-user billing deltas.
func (e *Engine) SnapshotTrafficDelta() []core.TrafficDelta {
	deltas, _, _ := e.tracker.SnapshotBillingDelta()
	return deltas
}

// SnapshotFullBilling drains per-user deltas along with L2 proxy and chain node-wide totals.
func (e *Engine) SnapshotFullBilling() (bootID string, deltas []core.TrafficDelta, proxyBytes, chainBytes int64) {
	e.mu.Lock()
	bootID = e.bootID
	e.mu.Unlock()
	deltas, proxyBytes, chainBytes = e.tracker.SnapshotBillingDelta()
	return bootID, deltas, proxyBytes, chainBytes
}

// ActiveStats returns current active connections, online user count, and optional live per-user speeds.
func (e *Engine) ActiveStats(includeUserSpeeds bool) core.RuntimeStats {
	e.mu.Lock()
	bootID := e.bootID
	var speeds map[uint][2]int64
	if includeUserSpeeds {
		// --- 时间窗口与流量基线一起推进，防止重连时两次采样顺序颠倒 ---
		now := time.Now()
		speeds = e.tracker.SampleUserSpeeds(now.Sub(e.lastSample).Seconds())
		e.lastSample = now
	}
	e.mu.Unlock()

	totalConns, onlineUsers, perUser := e.enforcer.ActiveSummary()
	stats := core.RuntimeStats{
		XrayBootID:  bootID,
		ActiveConns: totalConns,
		OnlineUsers: onlineUsers,
	}

	if includeUserSpeeds {
		// --- 已断开的用户可能仍有本轮流量，复用本次统计的独立结果表 ---
		for uid := range speeds {
			if _, ok := perUser[uid]; !ok {
				perUser[uid] = [2]int{}
			}
		}
		stats.UserSpeeds = make([]protocol.UserLiveSpeed, 0, len(perUser))
		for uid, pu := range perUser {
			sp := speeds[uid]
			stats.UserSpeeds = append(stats.UserSpeeds, protocol.UserLiveSpeed{
				UserID:      uid,
				UpBps:       sp[0],
				DownBps:     sp[1],
				ActiveConns: pu[0],
				OnlineIPs:   pu[1],
			})
		}
	}
	return stats
}

func buildMemoryUser(sp protocol.InboundRuntimeSpec, u protocol.UserPolicy) (*xprotocol.MemoryUser, error) {
	extra := map[string]any{}
	if len(sp.SettingsJSON) > 0 {
		_ = json.Unmarshal(sp.SettingsJSON, &extra)
	}
	var acct serial.TypedMessage
	switch strings.ToLower(strings.TrimSpace(sp.Protocol)) {
	case "vless":
		flow, _ := extra["flow"].(string)
		a := &vless.Account{Id: u.UUID, Flow: flow}
		acct = *serial.ToTypedMessage(a)
	case "trojan":
		a := &trojan.Account{Password: u.UUID}
		acct = *serial.ToTypedMessage(a)
	case "vmess":
		a := &vmess.Account{
			Id: u.UUID,
			SecuritySettings: &xprotocol.SecurityConfig{
				Type: xprotocol.SecurityType_AUTO,
			},
		}
		acct = *serial.ToTypedMessage(a)
	case "hysteria2", "hysteria":
		a := &hysteriaAccount.Account{Auth: u.UUID}
		acct = *serial.ToTypedMessage(a)
	case "ss2022", "shadowsocks2022", "shadowsocks", "ss":
		method, _ := extra["method"].(string)
		if method == "" {
			method = "2022-blake3-aes-128-gcm"
		}
		if strings.HasPrefix(strings.ToLower(method), "2022-") {
			key := protocol.DeriveSS2022UserKey(u.UUID, method)
			a := &shadowsocks_2022.Account{Key: key}
			acct = *serial.ToTypedMessage(a)
		} else {
			a := &shadowsocks.Account{
				Password:   protocol.DeriveProxyPassword(u.UUID),
				CipherType: ssCipherFromString(method),
			}
			acct = *serial.ToTypedMessage(a)
		}
	default:
		return nil, fmt.Errorf("unsupported hot user protocol %q", sp.Protocol)
	}
	pu := &xprotocol.User{
		Level:   0,
		Email:   u.UUID,
		Account: &acct,
	}
	return pu.ToMemoryUser()
}

func ssCipherFromString(method string) shadowsocks.CipherType {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case "aes-128-gcm", "aead_aes_128_gcm":
		return shadowsocks.CipherType_AES_128_GCM
	case "aes-256-gcm", "aead_aes_256_gcm":
		return shadowsocks.CipherType_AES_256_GCM
	case "chacha20-poly1305", "chacha20-ietf-poly1305", "aead_chacha20_poly1305":
		return shadowsocks.CipherType_CHACHA20_POLY1305
	case "xchacha20-poly1305", "xchacha20-ietf-poly1305":
		return shadowsocks.CipherType_XCHACHA20_POLY1305
	default:
		return shadowsocks.CipherType_AES_256_GCM
	}
}

var _ core.CoreEngine = (*Engine)(nil)
