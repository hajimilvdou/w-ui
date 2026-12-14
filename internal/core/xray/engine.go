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

// --- 策略立即生效，断开回调可能重入引擎，需等本次更新和可能的回滚都结束 ---
type policyChanges []func()

func (p *policyChanges) add(disconnect func()) {
	*p = append(*p, disconnect)
}

func (e *Engine) finishPolicyChanges(p *policyChanges) {
	e.mu.Unlock()
	for _, disconnect := range *p {
		disconnect()
	}
}

// --- 显式停用或启动与回滚均失败时，清理残留策略；已累计流量仍由 tracker 保存 ---
func (e *Engine) finishSwitch(changes *policyChanges) {
	if e.instance == nil {
		changes.add(e.enforcer.ApplyInboundConfig(&protocol.ConfigSyncPayload{}))
	}
	e.finishPolicyChanges(changes)
}

// Start compiles cfg, injects WuiDispatcher via native Xray DI, and starts embedded Xray-core & AnyTLS listeners.
func (e *Engine) Start(ctx context.Context, cfg *protocol.ConfigSyncPayload) error {
	var changes policyChanges
	e.mu.Lock()
	defer e.finishSwitch(&changes)
	// --- 已有实例时沿用重载流程，避免覆盖旧实例的取消句柄 ---
	if e.instance != nil {
		return e.reloadLocked(ctx, cfg, e.egress, &changes, nil)
	}
	return e.startLocked(ctx, cfg, &changes)
}

// Stop shuts down embedded AnyTLS listeners and the Xray-core instance.
func (e *Engine) Stop() error {
	var changes policyChanges
	e.mu.Lock()
	defer e.finishSwitch(&changes)
	return e.stopLocked()
}

func (e *Engine) stopLocked() error {
	// --- 只有正在运行的实例才有回滚资格，切到纯监控后不能恢复旧授权 ---
	e.lastCfg = nil
	clear(e.inbMeta)
	clear(e.companionTags)
	clear(e.appliedInboundUsers)
	e.aclNeedsReload = false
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

func (e *Engine) startLocked(ctx context.Context, cfg *protocol.ConfigSyncPayload, changes *policyChanges) (err error) {
	if cfg == nil {
		return fmt.Errorf("nil ConfigSyncPayload")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	runCtx, runCancel := context.WithCancel(ctx)
	// --- 在引擎锁内逐项登记资源。启动失败或节点停机时复用正常停止流程 ---
	e.runCancel = runCancel
	defer func() {
		if err == nil {
			err = runCtx.Err()
		}
		if err != nil {
			if closeErr := e.stopLocked(); closeErr != nil {
				err = errors.Join(err, fmt.Errorf("清理未完成的代理启动: %w", closeErr))
			}
		}
	}()

	// Prepare loopback bridges for any chain whose landing hop uses AnyTLS or Trojan.
	rewrittenChains, err := e.anytlsMgr.PrepareChainBridges(runCtx, cfg.ChainOutbounds)
	if err != nil {
		return err
	}
	rewrittenChains, err = e.trojanMgr.PrepareChainBridges(runCtx, rewrittenChains)
	if err != nil {
		return err
	}
	xrayCfg := *cfg
	xrayCfg.ChainOutbounds = rewrittenChains

	// Prepare transparent zero-copy TCP Brutal / Skyline listeners for flagged Xray TCP inbounds.
	brutalCfg, plannedBrutal, err := e.brutalMgr.PrepareInbounds(&xrayCfg)
	if err != nil {
		return err
	}

	compiled, err := CompileConfigWithEgress(brutalCfg, e.egress)
	if err != nil {
		return err
	}
	if err := runCtx.Err(); err != nil {
		return err
	}

	// Sync policy enforcer BEFORE accepting traffic so limits and blocked_clients are active immediately.
	changes.add(e.enforcer.ApplyInboundConfig(cfg))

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
		return fmt.Errorf("create xray instance: %w", err)
	}
	e.instance = inst
	if err := runCtx.Err(); err != nil {
		return err
	}
	if err := inst.Start(); err != nil {
		return fmt.Errorf("start xray instance: %w", err)
	}

	// Start public transparent TCP Brutal / Skyline listeners forwarding into Xray loopback ports.
	if err := e.brutalMgr.StartPlanned(runCtx, plannedBrutal.proxies); err != nil {
		return err
	}

	// Start in-process AnyTLS inbounds backed by inst's WuiDispatcher + Freedom/Chain outbounds.
	if err := e.anytlsMgr.StartInbounds(runCtx, compiled.anyTLSInbounds, cfg.Users, inst); err != nil {
		return err
	}
	if err := runCtx.Err(); err != nil {
		return err
	}

	e.lastCfg = cloneRollbackConfig(cfg, nil)
	e.bootID = uuid.NewString()
	e.recordInboundsLocked(e.lastCfg, plannedBrutal.companionTags)
	return nil
}

// --- 启动成功后统一发布主入站、伴随处理器和已生效的用户集合 ---
func (e *Engine) recordInboundsLocked(cfg *protocol.ConfigSyncPayload, companions map[string][]string) {
	e.inbMeta = make(map[string]protocol.InboundRuntimeSpec, len(cfg.Inbounds))
	e.companionTags = companions
	e.appliedInboundUsers = make(map[string]map[string]struct{}, len(cfg.Inbounds))
	e.aclNeedsReload = false

	users := indexInboundUsers(cfg.Users)
	for _, spec := range cfg.Inbounds {
		e.appliedInboundUsers[spec.Tag] = users.resolve(spec.UserIDs).uuids
		// --- 元数据只需协议和设置，避免热更新后仍持有启动时的旧名单 ---
		spec.UserIDs = nil
		e.inbMeta[spec.Tag] = spec
	}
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
	_, err := e.ApplyUserDeltaWithSnapshot(delta, nil)
	return err
}

// ApplyUserDeltaWithSnapshot 在同一临界区提交授权及回滚配置，防止出口切换读到旧权限。
// update 只修改传入的副本。撤权生效后即使入站清理报错，调用方也要保存返回的非空快照。
func (e *Engine) ApplyUserDeltaWithSnapshot(delta protocol.UserDeltaPayload, update func(*protocol.ConfigSyncPayload)) (*protocol.ConfigSyncPayload, error) {
	var changes policyChanges
	e.mu.Lock()
	defer e.finishPolicyChanges(&changes)
	if update != nil && (e.instance == nil || e.lastCfg == nil) {
		return nil, errors.New("代理运行配置尚未初始化")
	}
	// --- 主控增量必须能按原样恢复。预检所有目标，避免先改动同批的动态入站 ---
	if update != nil && delta.Action == protocol.UserDeltaUpsert && delta.User.Enabled {
		for _, tag := range e.membershipTagsLocked(delta.InboundTags) {
			p := strings.ToLower(strings.TrimSpace(e.inbMeta[tag].Protocol))
			if _, loaded := e.appliedInboundUsers[tag][delta.User.UUID]; !loaded && staticAuthProtocol(p) {
				return nil, fmt.Errorf("入站 %s 的静态账号需要完整配置同步", tag)
			}
		}
	}
	applied, err := e.applyUserDeltaLocked(delta, &changes)
	if !applied || update == nil {
		return nil, err
	}
	return e.updateRollbackUsersLocked(update), err
}

// --- 返回策略是否生效。入站清理失败仍需完整重载，不能据此恢复旧权限 ---
func (e *Engine) applyUserDeltaLocked(delta protocol.UserDeltaPayload, changes *policyChanges) (bool, error) {
	u := delta.User
	// --- 按 ID 移除的旧接口可以省略 UUID，其余操作必须指向同一用户 ---
	if u.UserID == 0 || (u.UUID == "" && delta.Action != protocol.UserDeltaRemove) {
		return false, errors.New("增量缺少用户标识")
	}
	if u.UUID != "" {
		if err := e.enforcer.CheckUserIdentity(u.UserID, u.UUID); err != nil {
			return false, err
		}
	}
	switch delta.Action {
	case protocol.UserDeltaUpsert:
		// --- 开通先确认入站就绪，停用则先撤销会话权限 ---
		if u.Enabled {
			if err := e.updateMembershipLocked(delta.InboundTags, u); err != nil {
				return false, err
			}
		}
		changes.add(e.enforcer.ApplyInboundUser(u, e.inboundIDsLocked(delta.InboundTags)))
		if !u.Enabled {
			return true, e.updateMembershipLocked(delta.InboundTags, u)
		}
		return true, nil
	case protocol.UserDeltaBlock:
		if delta.QuotaOnly {
			changes.add(e.enforcer.ApplyQuotaBlock(u.UUID))
			return true, nil
		}
		fallthrough
	case protocol.UserDeltaRemove:
		return true, e.removeUserLocked(delta.InboundTags, u.UserID, u.UUID, changes)
	default:
		return false, errors.New("不支持的用户增量操作")
	}
}

func (e *Engine) inboundIDsLocked(tags []string) map[uint]struct{} {
	if len(tags) == 0 {
		return nil
	}
	ids := make(map[uint]struct{}, len(tags))
	for _, tag := range tags {
		if spec, ok := e.inbMeta[tag]; ok {
			ids[spec.InboundID] = struct{}{}
		}
	}
	return ids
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

func (e *Engine) membershipTagsLocked(tags []string) []string {
	if len(tags) == 0 {
		return slices.Collect(maps.Keys(e.inbMeta))
	}
	return tags
}

func (e *Engine) updateMembershipLocked(tags []string, u protocol.UserPolicy) error {
	if e.instance == nil {
		return nil
	}
	if e.aclNeedsReload {
		return errors.New("入站用户状态待完整加载")
	}
	ibm, _ := e.instance.GetFeature(inbound.ManagerType()).(inbound.Manager)
	var errs []error
	for _, tag := range e.membershipTagsLocked(tags) {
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
	return applyManagerChangeWithSpec(ctx, managers, parseInboundAccountSpec(spec), u)
}

func applyManagerChangeWithSpec(ctx context.Context, managers []proxy.UserManager, acctSpec inboundAccountSpec, u protocol.UserPolicy) error {
	var mem *xprotocol.MemoryUser
	var err error
	if u.Enabled {
		mem, err = acctSpec.buildMemoryUser(u)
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

func (e *Engine) removeUserLocked(inboundTags []string, userID uint, fallbackUUID string, changes *policyChanges) error {
	userUUID, disconnect := e.enforcer.RevokeUser(userID, e.inboundIDsLocked(inboundTags))
	changes.add(disconnect)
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

// ApplyQuotaAck 同步余额和阻断状态，普通正余额变化不重写整份快照。
func (e *Engine) ApplyQuotaAck(ack *protocol.TrafficAckPayload, force bool) *protocol.ConfigSyncPayload {
	e.mu.Lock()
	cfg := e.lastCfg
	if e.instance == nil {
		cfg = nil
	}
	changed, disconnect := e.enforcer.ApplyQuotaAck(ack, cfg)
	var snap *protocol.ConfigSyncPayload
	if cfg != nil && (force || changed) {
		snap = cloneProxyConfig(cfg)
	}
	e.mu.Unlock()
	// --- 断开回调可能立即查询或更新引擎，不得持有引擎锁 ---
	disconnect()
	return snap
}

// RememberAppliedConfig 仅在实例仍正常运行时更新非代理字段，否则调用方需重新加载。
func (e *Engine) RememberAppliedConfig(cfg *protocol.ConfigSyncPayload) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cfg == nil || e.instance == nil || e.aclNeedsReload {
		return false
	}
	e.lastCfg = cloneRollbackConfig(cfg, nil)
	return true
}

// IsUserBlocked 检查主控阻断名单和节点本地到期状态。
func (e *Engine) IsUserBlocked(key string) bool {
	return e.enforcer.IsBlockedUUID(key)
}

// ShouldFlushQuotaEarly reports whether any quota-limited user reached their local threshold.
func (e *Engine) ShouldFlushQuotaEarly() bool {
	return e.enforcer.ShouldFlushQuotaEarly()
}

// ShouldFlushQuotaWithPending 同时检查本轮流量和等待主控确认的计费明细。
func (e *Engine) ShouldFlushQuotaWithPending(pending [][]protocol.UserTrafficDelta) bool {
	return e.enforcer.ShouldFlushQuotaWithPending(pending)
}

// ApplyConfigHot applies user/policy/ACL changes in-place without restarting Xray or dropping
// active connections whenever listener structure and chain outbounds are unchanged.
// Returns (true, nil) when applied hot, or (false, nil) if a full Reload is required.
func (e *Engine) ApplyConfigHot(ctx context.Context, cfg *protocol.ConfigSyncPayload) (bool, error) {
	var changes policyChanges
	e.mu.Lock()
	defer e.finishPolicyChanges(&changes)

	if e.instance == nil || e.lastCfg == nil || cfg == nil || e.aclNeedsReload {
		return false, nil
	}
	if !proxyTopologyMatches(e.lastCfg, cfg) {
		return false, nil
	}

	users := indexInboundUsers(cfg.Users)

	// Static-auth inbounds (socks5 / http) lack proxy.UserManager; if their authorized UUID set changed
	// compared to the live applied set, fall back to full Reload.
	for _, newInb := range cfg.Inbounds {
		p := strings.ToLower(strings.TrimSpace(newInb.Protocol))
		if !staticAuthProtocol(p) {
			continue
		}
		if !maps.Equal(e.appliedInboundUsers[newInb.Tag], users.resolve(newInb.UserIDs).uuids) {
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
		next := users.resolve(newInb.UserIDs)
		oldSet := e.appliedInboundUsers[newInb.Tag]
		if maps.Equal(oldSet, next.uuids) {
			continue
		}
		if p == "anytls" {
			if err := e.anytlsMgr.syncUserSet(newInb.Tag, next.uuids); err != nil {
				return fallback(newInb.Tag, err)
			}
			e.appliedInboundUsers[newInb.Tag] = next.uuids
			continue
		}
		managers, err := e.userManagersLocked(ctx, ibm, newInb.Tag)
		if err != nil {
			return fallback(newInb.Tag, err)
		}

		acctSpec := parseInboundAccountSpec(newInb)
		for key := range oldSet {
			if _, keep := next.uuids[key]; keep {
				continue
			}
			if err := applyManagerChangeWithSpec(ctx, managers, acctSpec, protocol.UserPolicy{UUID: key}); err != nil {
				return fallback(newInb.Tag, err)
			}
		}
		for _, user := range next.ordered {
			if _, exists := oldSet[user.UUID]; exists {
				continue
			}
			if err := applyManagerChangeWithSpec(ctx, managers, acctSpec, *user); err != nil {
				return fallback(newInb.Tag, err)
			}
		}
		e.appliedInboundUsers[newInb.Tag] = next.uuids
	}

	// 2. Hot-update PolicyEnforcer after all inbound user managers succeed (updates speed limits,
	//    max_connections, max_online_ips, over_limit_action, quota_remaining_bytes, and kicks blocked users).
	changes.add(e.enforcer.ApplyInboundConfig(cfg))
	e.lastCfg = cloneRollbackConfig(cfg, nil)
	return true, nil
}

// UpdateRollbackUsers 记录已生效的用户增量并返回离线快照副本。
func (e *Engine) UpdateRollbackUsers(update func(*protocol.ConfigSyncPayload)) *protocol.ConfigSyncPayload {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.updateRollbackUsersLocked(update)
}

func (e *Engine) updateRollbackUsersLocked(update func(*protocol.ConfigSyncPayload)) *protocol.ConfigSyncPayload {
	if e.instance == nil || e.lastCfg == nil {
		return nil
	}
	next := cloneProxyConfig(e.lastCfg)
	// --- 旧版全员入站只展开一次，现代显式列表不需要构建用户索引 ---
	var legacyIDs []uint
	for i := range next.Inbounds {
		if next.Inbounds[i].UserIDs == nil {
			if legacyIDs == nil {
				legacyIDs = core.EnabledUserIDs(next.Users)
			}
			next.Inbounds[i].UserIDs = slices.Clone(legacyIDs)
		}
	}
	update(next)
	// --- 可写副本直接交给调用方。缓存单独持有只读名单，避免回调保留的引用改写回滚状态 ---
	e.lastCfg = cloneRollbackConfig(next, e.lastCfg.Inbounds)
	return next
}

func cloneRollbackConfig(cfg *protocol.ConfigSyncPayload, previous []protocol.InboundRuntimeSpec) *protocol.ConfigSyncPayload {
	cp := cloneConfigFields(cfg)
	cp.Inbounds = protocol.CloneRollbackInbounds(cfg.Inbounds, previous)
	return cp
}

func cloneProxyConfig(cfg *protocol.ConfigSyncPayload) *protocol.ConfigSyncPayload {
	if cfg == nil {
		return nil
	}
	cp := cloneConfigFields(cfg)
	cp.Inbounds = slices.Clone(cfg.Inbounds)
	for i := range cp.Inbounds {
		cp.Inbounds[i].UserIDs = slices.Clone(cfg.Inbounds[i].UserIDs)
		cp.Inbounds[i].SettingsJSON = slices.Clone(cfg.Inbounds[i].SettingsJSON)
	}
	return cp
}

// --- 入站名单的复制策略由调用方选定，其余可变字段始终与输入隔离 ---
func cloneConfigFields(cfg *protocol.ConfigSyncPayload) *protocol.ConfigSyncPayload {
	cp := *cfg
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
	// --- 直接按字段比对链式出站，避免序列化分配，并防止 nil 与空切片误触发全量重启 ---
	for i := range a.ChainOutbounds {
		ca, cb := a.ChainOutbounds[i], b.ChainOutbounds[i]
		if ca.RouteID != cb.RouteID ||
			ca.TransitInboundTag != cb.TransitInboundTag ||
			ca.OutboundTag != cb.OutboundTag ||
			ca.Protocol != cb.Protocol ||
			ca.TargetHost != cb.TargetHost ||
			ca.TargetPort != cb.TargetPort ||
			!bytes.Equal(ca.SettingsJSON, cb.SettingsJSON) {
			return false
		}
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

// --- 热更新批量加人时按入站预解析账号参数，避免每用户重复解析整段含证书的 SettingsJSON ---
type inboundAccountSpec struct {
	rawProto string
	proto    string
	flow     string
	method   string
}

func parseInboundAccountSpec(sp protocol.InboundRuntimeSpec) inboundAccountSpec {
	spec := inboundAccountSpec{
		rawProto: sp.Protocol,
		proto:    strings.ToLower(strings.TrimSpace(sp.Protocol)),
	}
	switch spec.proto {
	case "vless", "ss2022", "shadowsocks2022", "shadowsocks", "ss":
		if len(sp.SettingsJSON) > 0 {
			var opts struct {
				Flow   string `json:"flow"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(sp.SettingsJSON, &opts)
			spec.flow = opts.Flow
			spec.method = opts.Method
		}
	}
	return spec
}

func buildMemoryUser(sp protocol.InboundRuntimeSpec, u protocol.UserPolicy) (*xprotocol.MemoryUser, error) {
	return parseInboundAccountSpec(sp).buildMemoryUser(u)
}

func (s inboundAccountSpec) buildMemoryUser(u protocol.UserPolicy) (*xprotocol.MemoryUser, error) {
	var acct serial.TypedMessage
	switch s.proto {
	case "vless":
		a := &vless.Account{Id: u.UUID, Flow: s.flow}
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
		method := s.method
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
		return nil, fmt.Errorf("unsupported hot user protocol %q", s.rawProto)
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
