package hub

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/billing"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func queryAuthorizedUsers(db *gorm.DB) *gorm.DB {
	return db.Select(
		"id", "username", "uuid", "enabled", "expire_at", "plan_id",
		"traffic_used_bytes", "traffic_limit_override", "speed_limit_override",
	).Preload("Plan", func(tx *gorm.DB) *gorm.DB {
		return tx.Select(
			"id", "traffic_limit_bytes", "traffic_calc_mode",
			"speed_limit_kbps", "max_connections", "max_online_ips", "over_limit_action",
			"node_tags_json", "node_overrides_json", "enforce_rules", "auto_throttle_rules_json", "forward_quota_json",
		)
	})
}

// RealityKeyPair holds X25519 keys encoded in Xray-core's raw URL-safe base64 format plus a random ShortID.
type RealityKeyPair struct {
	PrivateKey string `json:"private_key"`
	PublicKey  string `json:"public_key"`
	ShortID    string `json:"short_id"`
}

// GenerateRealityKeyPair generates a valid X25519 key pair and 8-char hex shortId compatible with Xray-core REALITY.
func GenerateRealityKeyPair() (*RealityKeyPair, error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	sid := make([]byte, 4)
	_, _ = rand.Read(sid)
	return &RealityKeyPair{
		PrivateKey: base64.RawURLEncoding.EncodeToString(priv.Bytes()),
		PublicKey:  base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		ShortID:    hex.EncodeToString(sid),
	}, nil
}

// GenerateSS2022Key generates a base64-encoded 16-byte (aes-128) or 32-byte (aes-256) SS2022 PSK.
func GenerateSS2022Key(bits int) (string, error) {
	size := 16
	if bits == 256 {
		size = 32
	}
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// --- 全量与增量共用相同的计费参数，普通双向一倍计费无需附加规则 ---
func nodeQuotaRule(plan *store.Plan, acl *store.PlanNodePolicy, mult float64, inbounds []store.Inbound) *protocol.QuotaRule {
	if acl == nil {
		return nil
	}
	mult = billing.NodeMultiplier(mult)
	rule := &protocol.QuotaRule{Mode: plan.TrafficCalcMode, Multiplier: mult}
	hasLineQuota := false
	if len(acl.Items) > 0 {
		for _, inb := range inbounds {
			item := acl.Items[fmt.Sprintf("inb:%d", inb.ID)]
			hasLineQuota = hasLineQuota || acl.Rules != nil && item.QuotaGB > 0
			rate := item.Multiplier
			if rate == nil || *rate < 0 || *rate == mult {
				continue
			}
			if rule.Inbounds == nil {
				rule.Inbounds = make(map[uint]float64)
			}
			rule.Inbounds[inb.ID] = *rate
		}
	}
	// --- 全免费时仅单线额度需要显式零倍率，否则节点会按默认一倍提前上报 ---
	if len(rule.Inbounds) == 0 {
		if mult == 0 && !hasLineQuota {
			return nil
		}
		if mult == 1 && (rule.Mode == "both" || rule.Mode == "") {
			return nil
		}
	}
	return rule
}

// --- 全量与增量共用账号策略。节点断开主控后仍能按最后同步的到期时间停止访问 ---
func userPolicy(u *store.User, enabled bool) protocol.UserPolicy {
	policy := protocol.UserPolicy{
		UserID:          u.ID,
		Username:        u.Username,
		UUID:            u.UUID,
		Password:        deriveSS2022UserKey(u.UUID),
		SpeedLimitKbps:  u.EffectiveSpeedLimitKbps(),
		MaxConnections:  u.Plan.MaxConnections,
		MaxOnlineIPs:    u.Plan.MaxOnlineIPs,
		OverLimitAction: u.Plan.OverLimitAction,
		Enabled:         enabled,
	}
	if u.ExpireAt != nil {
		policy.ExpiresAt = u.ExpireAt.UTC()
	}
	return policy
}

func setQuotaThreshold(policy *protocol.UserPolicy, u *store.User, scale billing.QuotaScale, rule *protocol.QuotaRule, now time.Time) {
	policy.QuotaRemainingBytes = u.QuotaThreshold(scale, now)
	if rule != nil && (u.EffectiveTrafficLimit() > 0 || policy.Limits != nil) {
		policy.QuotaRule = rule
		policy.QuotaBilledBytes = u.QuotaBalanceAdjustment(policy.QuotaRemainingBytes)
	}
}

// BuildNodeConfig 从同一份数据库快照编译节点配置，释放读连接后再补齐 TLS 参数。
func BuildNodeConfig(ctx context.Context, st *store.Store, nodeID uint) (*protocol.ConfigSyncPayload, error) {
	rawReadDB := st.ReadDB()
	if rawReadDB == nil {
		return nil, fmt.Errorf("load node %d: database unavailable", nodeID)
	}
	var snapshot nodeConfigSnapshot
	if err := rawReadDB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return snapshot.load(tx, nodeID)
	}); err != nil {
		return nil, err
	}
	node := snapshot.node
	var probeSpecs []protocol.ProbeTargetSpec
	if snapshot.probeEnabled {
		probeSpecs = ResolveNodeProbeTargets(node, snapshot.targets)
	}

	telSec := node.TelemetrySec
	if telSec <= 0 {
		if !snapshot.probeEnabled {
			// Pure proxy mode: lightweight 10s heartbeat for admin status without probe overhead.
			telSec = 10
		} else {
			if raw := snapshot.probeInterval; raw != "" {
				var parsed int
				if _, serr := fmt.Sscanf(raw, "%d", &parsed); serr == nil && parsed > 0 {
					telSec = parsed
				}
			}
			if telSec <= 0 {
				telSec = 2
			}
		}
	}
	if telSec > 60 {
		telSec = 60
	}
	repSec := node.ReportSec
	if repSec <= 0 {
		repSec = 30
	}
	if repSec < 10 {
		repSec = 10
	}

	cfg := &protocol.ConfigSyncPayload{
		Version:      node.ConfigVersion,
		NodeID:       node.ID,
		NICInterface: node.NICInterface,
		MonitorOnly:  node.MonitorOnly,
		AutoFirewall: node.ManagesPorts(snapshot.autoFirewall),
		TelemetrySec: telSec,
		ReportSec:    repSec,
		ProbeTargets: probeSpecs,
	}
	if node.MonitorOnly {
		return cfg, nil
	}
	cfg.BrutalConfig = protocol.ParseNodeBrutalConfig(node.BrutalConfigJSON)

	now := time.Now().UTC()
	inbounds, users := snapshot.inbounds, snapshot.users
	landingBridgeInbs := make(map[uint]bool)
	for _, ch := range snapshot.incoming {
		ct := strings.ToLower(strings.TrimSpace(ch.ChainType))
		if (ct == "" || ct == "node_to_node") && !strings.EqualFold(ch.DeliveryMode, "client_dialer") {
			landingBridgeInbs[ch.LandingInboundID] = true
		}
	}

	// Build user policies, blocked flags, and precompiled per-plan ACLs once outside the O(M*U) loop.
	// Quota-only blocks keep Enabled=true and inbound credentials intact so PolicyEnforcer drops traffic
	// immediately and later TrafficAck unblocks without requiring a full ConfigSync or Xray reload.
	userPolicies := make([]protocol.UserPolicy, 0, len(users)+1)
	// --- 槽位 0 保留给停用用户。其余槽位只在本次配置构建中有效 ---
	type planProjection struct {
		slot    int
		acl     *store.PlanNodePolicy
		limits  *protocol.PlanLimits
		rule    *protocol.QuotaRule
		members int
	}
	userSlots := make([]int, len(users))
	plans := make(map[uint]*planProjection, 8)
	blocked := make([]string, 0)
	scale := billing.NewQuotaScale(node.TrafficMultiplier)
	for i := range users {
		u := &users[i]
		proxyEnabled := u.ProxyEnabledAt(now)
		var rule *protocol.QuotaRule
		var limits *protocol.PlanLimits
		if proxyEnabled {
			// --- 每个套餐只编译一次，损坏的权限仅封停该套餐，不影响其他用户 ---
			plan, cached := plans[u.PlanID]
			if !cached {
				acl, err := u.NodePolicy()
				if err != nil {
					acl = nil
				} else {
					acl.Rules.BindChains(snapshot.entries)
				}
				plan = &planProjection{
					slot: len(plans) + 1, acl: acl, limits: acl.NodeLimits(inbounds),
					rule: nodeQuotaRule(&u.Plan, acl, node.TrafficMultiplier, inbounds),
				}
				plans[u.PlanID] = plan
			}
			proxyEnabled = plan.acl != nil
			if proxyEnabled {
				userSlots[i] = plan.slot
				plan.members++
				rule, limits = plan.rule, plan.limits
			}
		}
		if !proxyEnabled || u.IsBlockedAt(now) {
			blocked = append(blocked, u.UUID)
		}
		policy := userPolicy(u, proxyEnabled)
		policy.Limits, policy.LineUsed = limits, snapshot.lineUsed[u.ID]
		setQuotaThreshold(&policy, u, scale, rule, now)
		userPolicies = append(userPolicies, policy)
	}
	if len(landingBridgeInbs) > 0 {
		bridgeUUID := deriveChainBridgeUUID(node.Secret, node.ID)
		userPolicies = append(userPolicies, protocol.UserPolicy{
			UserID:   0,
			Username: "__wui_chain_bridge__",
			UUID:     bridgeUUID,
			Password: deriveSS2022UserKey(bridgeUUID),
			Enabled:  true,
		})
	}

	// Map each inbound to its authorized users based on Plan explicit node selection or NodeTagsJSON.
	nodeNameLower := strings.ToLower(node.Name)
	inbSpecs := make([]protocol.InboundRuntimeSpec, 0, len(inbounds))
	// --- 以完整套餐授权组合复用只读列表，末位单独记录桥接用户 ---
	mask := make([]byte, len(plans)+2)
	lists := make(map[string][]uint)
	for i := range inbounds {
		if err := ensurePersistedInboundTLS(ctx, st, &inbounds[i]); err != nil {
			return nil, err
		}
		inb := inbounds[i]
		inbTagsLower := store.LowerNodeTags(inb.TagsJSON)

		clear(mask)
		members := 0
		for _, plan := range plans {
			if plan.acl.AllowsInbound(inb.ID, inbTagsLower, nodeNameLower) {
				mask[plan.slot] = 1
				members += plan.members
			}
		}
		bridge := landingBridgeInbs[inb.ID]
		if bridge {
			mask[len(mask)-1] = 1
			members++
		}
		allowedUIDs, cached := lists[string(mask)]
		if !cached {
			// 空列表必须显式编码为 []，nil 在旧协议中表示允许全部启用用户。
			allowedUIDs = make([]uint, 0, members)
			for j, slot := range userSlots {
				if mask[slot] != 0 {
					allowedUIDs = append(allowedUIDs, users[j].ID)
				}
			}
			if bridge {
				allowedUIDs = append(allowedUIDs, 0)
			}
			lists[string(mask)] = allowedUIDs
		}

		entryMode := protocol.IPStackMode(inb.EntryIPMode)
		if entryMode == "" {
			entryMode = protocol.IPModeDualPreferV4
		}
		exitMode := protocol.IPStackMode(inb.ExitIPMode)
		if exitMode == "" {
			exitMode = protocol.IPModeDualPreferV4
		}

		inbSpecs = append(inbSpecs, protocol.InboundRuntimeSpec{
			InboundID:    inb.ID,
			Tag:          inb.Tag,
			Protocol:     inb.Protocol,
			ListenPort:   inb.ListenPort,
			PortHopRange: inb.PortHopRange,
			TLSMode:      inb.TLSMode,
			SNIOrDomain:  inb.SNIOrDomain,
			EntryIPMode:  entryMode,
			ExitIPMode:   exitMode,
			SettingsJSON: json.RawMessage(inb.SettingsJSON),
			UserIDs:      allowedUIDs,
		})
	}

	for _, landing := range snapshot.landingInbounds {
		if landing != nil && landing.Enabled && landing.NodeID != nodeID {
			if err := ensurePersistedInboundTLS(ctx, st, landing); err != nil {
				return nil, err
			}
		}
	}

	// Build server-side Xray chain outbounds (node_to_node / node_to_socks5 / node_to_http).
	// Chains configured as client_dialer are rendered purely in subscriptions via dialer-proxy/detour.
	chainSpecs := make([]protocol.ChainOutboundSpec, 0, len(snapshot.chains))
	for _, ch := range snapshot.chains {
		if strings.EqualFold(ch.DeliveryMode, "client_dialer") {
			continue
		}
		transitInb := snapshot.local[ch.TransitInboundID]
		if transitInb == nil {
			continue
		}
		chainType := strings.ToLower(strings.TrimSpace(ch.ChainType))
		if chainType == "" {
			chainType = "node_to_node"
		}

		switch chainType {
		case "node_to_socks5", "node_to_http":
			if strings.TrimSpace(ch.ExitHost) == "" || ch.ExitPort < 1 || ch.ExitPort > 65535 {
				return nil, fmt.Errorf("链路 %d 的外部落地配置无效", ch.ID)
			}
			outProto := "socks"
			if chainType == "node_to_http" {
				outProto = "http"
			}
			outSettings := buildExternalProxyOutboundSettings(ch.ExitHost, ch.ExitPort, ch.ExitUsername, ch.ExitPassword)
			chainSpecs = append(chainSpecs, protocol.ChainOutboundSpec{
				RouteID:           ch.ID,
				TransitInboundTag: transitInb.Tag,
				OutboundTag:       fmt.Sprintf("chain-route-%d", ch.ID),
				Protocol:          outProto,
				TargetHost:        ch.ExitHost,
				TargetPort:        ch.ExitPort,
				SettingsJSON:      outSettings,
			})

		case "node_to_node":
			landingNode := snapshot.landingNodes[ch.LandingNodeID]
			landingInb := snapshot.landingInbounds[ch.LandingInboundID]
			if landingNode == nil || landingInb == nil || !landingInb.Enabled || landingInb.NodeID != ch.LandingNodeID {
				return nil, fmt.Errorf("链路 %d 的落地入站不可用", ch.ID)
			}
			targetHost := landingNode.LandingHost()
			bridgeUUID := deriveChainBridgeUUID(landingNode.Secret, landingNode.ID)
			outSettings := buildLandingOutboundSettings(*landingInb, targetHost, bridgeUUID)
			chainSpecs = append(chainSpecs, protocol.ChainOutboundSpec{
				RouteID:           ch.ID,
				TransitInboundTag: transitInb.Tag,
				OutboundTag:       fmt.Sprintf("chain-route-%d", ch.ID),
				Protocol:          landingInb.Protocol,
				TargetHost:        targetHost,
				TargetPort:        landingInb.ListenPort,
				SettingsJSON:      outSettings,
			})

		default:
			return nil, fmt.Errorf("链路 %d 的类型 %q 不受支持", ch.ID, ch.ChainType)
		}
	}

	cfg.Inbounds = inbSpecs
	cfg.ChainOutbounds = chainSpecs
	cfg.Users = userPolicies
	cfg.BlockedUsers = blocked
	return cfg, nil
}

// NodeCustomTarget defines an optional per-node latency target override stored in Node.CustomTargetsJSON.
type NodeCustomTarget struct {
	TargetID    uint   `json:"target_id,omitempty"`
	Name        string `json:"name"`
	HostPort    string `json:"host_port"`
	ProbeType   string `json:"probe_type,omitempty"` // "" | tcping | icmp
	IntervalSec int    `json:"interval_sec,omitempty"`
}

const firstAllocatedCustomTargetID uint = 1 << 31

func customTargetKey(t NodeCustomTarget) [3]string {
	method := "tcping"
	if strings.EqualFold(strings.TrimSpace(t.ProbeType), "icmp") {
		method = "icmp"
	}
	return [3]string{strings.TrimSpace(t.Name), strings.TrimSpace(t.HostPort), method}
}

func customTargetID(node store.Node, index int, target NodeCustomTarget) uint {
	if node.CustomTargetNextID != 0 && target.TargetID != 0 {
		return target.TargetID
	}
	return uint(100000 + index + 1)
}

// NormalizeNodeCustomTargets preserves stable TargetIDs for existing custom targets across reordering/renames
// and allocates monotonically increasing high-bit IDs for new or endpoint-changed targets.
func NormalizeNodeCustomTargets(node store.Node, raw string) (string, uint, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", node.CustomTargetNextID, nil
	}
	var targets []NodeCustomTarget
	if err := json.Unmarshal([]byte(raw), &targets); err != nil {
		return "", 0, fmt.Errorf("自定义测点列表格式无效: %w", err)
	}
	if targets == nil {
		return "", 0, fmt.Errorf("自定义测点列表必须是数组，清空请提交空数组或空字符串")
	}

	var old []NodeCustomTarget
	if err := json.Unmarshal([]byte(node.CustomTargetsJSON), &old); err != nil {
		old = nil
	}
	type oldTargetEntry struct {
		id       uint
		key      [3]string
		endpoint [2]string
	}
	oldEntries := make([]oldTargetEntry, 0, len(old))
	oldByID := make(map[uint]int, len(old))
	nextID := max(node.CustomTargetNextID, firstAllocatedCustomTargetID)
	for i, target := range old {
		key := customTargetKey(target)
		if key[0] == "" || key[1] == "" {
			continue
		}
		id := customTargetID(node, i, target)
		if id >= nextID {
			nextID = id + 1
		}
		idx := len(oldEntries)
		oldEntries = append(oldEntries, oldTargetEntry{
			id:       id,
			key:      key,
			endpoint: [2]string{key[1], key[2]},
		})
		if _, exists := oldByID[id]; !exists {
			oldByID[id] = idx
		}
	}

	// --- 整组线路覆盖保存，跳过任何一行都会误删原配置 ---
	for i := range targets {
		target := &targets[i]
		key := customTargetKey(*target)
		if key[0] == "" || key[1] == "" {
			return "", 0, fmt.Errorf("请填写第 %d 条线路的名称和地址，或移除该行", i+1)
		}
		target.Name, target.HostPort, target.ProbeType = key[0], key[1], key[2]
		if target.IntervalSec < 0 {
			target.IntervalSec = 0
		}
	}

	usedOld := make([]bool, len(oldEntries))
	assigned := make([]bool, len(targets))

	// Pass 1: honor explicit target_id only when it belongs to this node and keeps the same (host_port, probe_type).
	for i := range targets {
		if targets[i].TargetID == 0 {
			continue
		}
		ep := [2]string{targets[i].HostPort, targets[i].ProbeType}
		if idx, ok := oldByID[targets[i].TargetID]; ok && !usedOld[idx] && oldEntries[idx].endpoint == ep {
			targets[i].TargetID = oldEntries[idx].id
			usedOld[idx] = true
			assigned[i] = true
		} else {
			targets[i].TargetID = 0
		}
	}

	// Pass 2: match remaining entries by exact (name, host_port, probe_type).
	for i := range targets {
		if assigned[i] {
			continue
		}
		key := [3]string{targets[i].Name, targets[i].HostPort, targets[i].ProbeType}
		for idx := range oldEntries {
			if !usedOld[idx] && oldEntries[idx].key == key {
				targets[i].TargetID = oldEntries[idx].id
				usedOld[idx] = true
				assigned[i] = true
				break
			}
		}
	}

	// Pass 3: match remaining renames when (host_port, probe_type) is uniquely unpaired on both sides.
	unusedOldCount := make(map[[2]string]int)
	unusedOldIdx := make(map[[2]string]int)
	for idx, entry := range oldEntries {
		if !usedOld[idx] {
			unusedOldCount[entry.endpoint]++
			unusedOldIdx[entry.endpoint] = idx
		}
	}
	unassignedNewCount := make(map[[2]string]int)
	for i := range targets {
		if !assigned[i] {
			ep := [2]string{targets[i].HostPort, targets[i].ProbeType}
			unassignedNewCount[ep]++
		}
	}
	for i := range targets {
		if assigned[i] {
			continue
		}
		ep := [2]string{targets[i].HostPort, targets[i].ProbeType}
		if unusedOldCount[ep] == 1 && unassignedNewCount[ep] == 1 {
			idx := unusedOldIdx[ep]
			if !usedOld[idx] {
				targets[i].TargetID = oldEntries[idx].id
				usedOld[idx] = true
				assigned[i] = true
			}
		}
	}

	// Pass 4: allocate fresh monotonic high-bit IDs for new or endpoint-changed targets.
	for i := range targets {
		if !assigned[i] {
			targets[i].TargetID = nextID
			nextID++
		}
	}

	encoded, err := json.Marshal(targets)
	return string(encoded), nextID, err
}

// ResolveNodeProbeTargets returns the single authoritative ordered list of latency targets
// for one node (applying per-node CustomTargetsJSON override and PingMode override).
func ResolveNodeProbeTargets(node store.Node, globalEnabled []store.ProbeTarget) []protocol.ProbeTargetSpec {
	overrideMode := strings.ToLower(strings.TrimSpace(node.PingMode))
	if overrideMode != "tcping" && overrideMode != "icmp" {
		overrideMode = ""
	}

	rawCustom := strings.TrimSpace(node.CustomTargetsJSON)
	if rawCustom != "" && rawCustom != "[]" {
		var custom []NodeCustomTarget
		if err := json.Unmarshal([]byte(rawCustom), &custom); err == nil && len(custom) > 0 {
			out := make([]protocol.ProbeTargetSpec, 0, len(custom))
			for idx, c := range custom {
				name := strings.TrimSpace(c.Name)
				hp := strings.TrimSpace(c.HostPort)
				if name == "" || hp == "" {
					continue
				}
				pt := strings.ToLower(strings.TrimSpace(c.ProbeType))
				if overrideMode != "" {
					pt = overrideMode
				}
				if pt != "icmp" {
					pt = "tcping"
				}
				iv := c.IntervalSec
				if iv <= 0 {
					iv = 30
				}
				out = append(out, protocol.ProbeTargetSpec{
					TargetID:    customTargetID(node, idx, c),
					Name:        name,
					HostPort:    hp,
					ProbeType:   pt,
					IntervalSec: iv,
				})
			}
			if len(out) > 0 {
				return out
			}
		}
	}

	probeSpecs := make([]protocol.ProbeTargetSpec, 0, len(globalEnabled))
	for _, t := range globalEnabled {
		pt := strings.ToLower(strings.TrimSpace(t.ProbeType))
		if overrideMode != "" {
			pt = overrideMode
		}
		if pt != "icmp" {
			pt = "tcping"
		}
		iv := t.IntervalSec
		if iv <= 0 {
			iv = 30
		}
		probeSpecs = append(probeSpecs, protocol.ProbeTargetSpec{
			TargetID:    t.ID,
			Name:        t.Name,
			HostPort:    t.HostPort,
			ProbeType:   pt,
			IntervalSec: iv,
		})
	}
	return probeSpecs
}

// PlanAllowsInbound is the single authoritative check for whether a Plan grants access
// to a specific self-hosted Inbound, honoring explicit_selection/selected_keys first and
// falling back to legacy NodeTagsJSON when explicit selection is not active.
func PlanAllowsInbound(plan store.Plan, inb store.Inbound, nodeName string) bool {
	acl, err := plan.NodePolicy()
	return err == nil && acl.AllowsInbound(inb.ID, store.LowerNodeTags(inb.TagsJSON), strings.ToLower(nodeName))
}

func deriveSS2022UserKey(userUUID string) string {
	return protocol.DeriveSS2022UserKey(userUUID, "128")
}

// deriveChainBridgeUUID creates a deterministic valid RFC-4122 UUID for server-to-server chain auth
// so node_to_node chains operate independently of individual end-user states and never double-bill.
func deriveChainBridgeUUID(nodeSecret string, nodeID uint) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("wui-chain-bridge:%d:%s", nodeID, nodeSecret)))
	sum[6] = (sum[6] & 0x0f) | 0x40
	sum[8] = (sum[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func buildExternalProxyOutboundSettings(host string, port int, username, password string) json.RawMessage {
	srv := map[string]any{
		"address": strings.TrimSpace(host),
		"port":    port,
	}
	// --- 认证字段逐字保留，与客户端链路的订阅输出一致 ---
	if username != "" || password != "" {
		srv["users"] = []map[string]any{
			{
				"user": username,
				"pass": password,
			},
		}
	}
	out := map[string]any{
		"settings": map[string]any{
			"servers": []map[string]any{srv},
		},
	}
	b, _ := json.Marshal(out)
	return b
}

func ensurePersistedInboundTLS(ctx context.Context, st *store.Store, inb *store.Inbound) error {
	next := *inb
	changed, err := EnsureInboundAutoTLS(&next, false)
	if err != nil {
		return fmt.Errorf("入站 %d 的 TLS 配置无效: %w", inb.ID, err)
	}
	if !changed {
		return nil
	}
	res := st.DB().WithContext(ctx).Model(&store.Inbound{}).
		Where("id = ? AND protocol = ? AND tls_mode = ? AND sni_or_domain = ? AND settings_json = ?",
			inb.ID, inb.Protocol, inb.TLSMode, inb.SNIOrDomain, inb.SettingsJSON).
		Update("settings_json", next.SettingsJSON)
	if res.Error != nil {
		return fmt.Errorf("保存入站 %d 的 TLS 参数: %w", inb.ID, res.Error)
	}
	if res.RowsAffected != 1 {
		return fmt.Errorf("入站 %d 在生成 TLS 参数期间被修改，请重新同步", inb.ID)
	}
	*inb = next
	return nil
}

// EnsureInboundAutoTLS 补全缺失的 TLS 或 REALITY 参数，只有成功编码后才更新原配置。
func EnsureInboundAutoTLS(inb *store.Inbound, forceRegen bool) (bool, error) {
	protoLower := strings.ToLower(strings.TrimSpace(inb.Protocol))
	tlsLower := strings.ToLower(strings.TrimSpace(inb.TLSMode))
	needsTLS := tlsLower == "tls" || protoLower == "anytls" || strings.HasPrefix(protoLower, "hysteria")
	if tlsLower != "reality" && !needsTLS {
		return false, nil
	}

	// --- 先确认配置完整，避免补证书时把无效的监听限制替换成默认值 ---
	extra, err := protocol.DecodeInboundSettings([]byte(inb.SettingsJSON))
	if err != nil {
		return false, err
	}
	if tlsLower == "reality" {
		hasPriv := strings.TrimSpace(stringVal(extra["privateKey"])) != "" ||
			strings.TrimSpace(stringVal(extra["private_key"])) != ""
		if !hasPriv {
			if ss, ok := extra["streamSettings"].(map[string]any); ok {
				if rs, ok := ss["realitySettings"].(map[string]any); ok {
					if strings.TrimSpace(stringVal(rs["privateKey"])) != "" {
						hasPriv = true
					}
				}
			}
		}
		// Never rotate an existing REALITY X25519 keypair on SNI edits (forceRegen is only for self-signed TLS certs).
		if hasPriv {
			return false, nil
		}
		kp, err := GenerateRealityKeyPair()
		if err != nil {
			return false, err
		}
		extra["privateKey"] = kp.PrivateKey
		extra["publicKey"] = kp.PublicKey
		if strings.TrimSpace(stringVal(extra["shortId"])) == "" {
			extra["shortId"] = kp.ShortID
		}
		return saveInboundSettings(inb, extra)
	}

	certSource := strings.ToLower(strings.TrimSpace(stringVal(extra["tlsCertSource"])))
	cert, err := protocol.ResolveInboundCertificate(protoLower, extra)
	if err != nil {
		return false, err
	}
	// --- 仅在更换域名时轮换自动生成的证书。手动证书和旧版未标来源的 PEM 保留原密钥 ---
	auto, hasAuto := extra["autoTlsCert"].(bool)
	managed := certSource == "self_signed" || (certSource == "" && auto)
	if cert.Nested || cert.CertFile != "" || (cert.SHA256 != "" && (!managed || !forceRegen)) {
		changed := false
		if cert.SHA256 != "" && stringVal(extra["certSha256"]) != cert.SHA256 {
			extra["certSha256"] = cert.SHA256
			changed = true
		}
		if (certSource == "acme" || certSource == "custom") && (!hasAuto || auto) {
			extra["autoTlsCert"] = false
			changed = true
		}
		if !changed {
			return false, nil
		}
		return saveInboundSettings(inb, extra)
	}

	sni := strings.TrimSpace(inb.SNIOrDomain)
	if sni == "" {
		sni = "www.bing.com"
	}
	certPEM, keyPEM, shaHex, err := protocol.GenerateSelfSignedCertPEM(sni)
	if err != nil {
		return false, err
	}
	extra["tlsCertPem"] = certPEM
	extra["tlsKeyPem"] = keyPEM
	extra["certSha256"] = shaHex
	extra["autoTlsCert"] = true
	if certSource == "" {
		extra["tlsCertSource"] = "self_signed"
	}
	return saveInboundSettings(inb, extra)
}

func saveInboundSettings(inb *store.Inbound, extra map[string]any) (bool, error) {
	data, err := json.Marshal(extra)
	if err != nil {
		return false, fmt.Errorf("编码入站设置: %w", err)
	}
	// --- 生成的字段不能与历史配置中的同名字段冲突 ---
	spec := protocol.InboundRuntimeSpec{SettingsJSON: data}
	if err := spec.ValidateEntryListen(); err != nil {
		return false, err
	}
	inb.SettingsJSON = string(data)
	return true, nil
}

func stringVal(v any) string {
	s, _ := v.(string)
	return s
}

func buildLandingOutboundSettings(landing store.Inbound, targetHost string, clientUUID string) json.RawMessage {
	if strings.TrimSpace(clientUUID) == "" {
		clientUUID = "00000000-0000-0000-0000-000000000001"
	}
	extra := map[string]any{}
	_ = json.Unmarshal([]byte(landing.SettingsJSON), &extra)

	protoLower := strings.ToLower(strings.TrimSpace(landing.Protocol))
	certPin := strings.TrimSpace(stringVal(extra["certSha256"]))
	sni := strings.TrimSpace(landing.SNIOrDomain)
	if sni == "" {
		sni = "www.bing.com"
	}

	// AnyTLS landing outbound (handled via local loopback sing-anytls bridge on transit Agent)
	if protoLower == "anytls" {
		out := map[string]any{
			"password":   clientUUID,
			"sni":        sni,
			"certSha256": certPin,
		}
		b, _ := json.Marshal(out)
		return b
	}

	// Direct SOCKS5 / HTTP landing outbound
	if protoLower == "socks5" || protoLower == "socks" || protoLower == "http" {
		return buildExternalProxyOutboundSettings(targetHost, landing.ListenPort, clientUUID, protocol.DeriveProxyPassword(clientUUID))
	}

	// SS2022 / Classic Shadowsocks landing outbound
	if strings.HasPrefix(protoLower, "ss") || protoLower == "shadowsocks" {
		method := stringVal(extra["method"])
		if method == "" {
			method = "2022-blake3-aes-128-gcm"
		}
		var pwd string
		if strings.HasPrefix(strings.ToLower(method), "2022-") {
			srvPwd := stringVal(extra["password"])
			if srvPwd == "" {
				srvPwd = stringVal(extra["serverKey"])
			}
			pwd = srvPwd
			if srvPwd != "" {
				pwd = srvPwd + ":" + protocol.DeriveSS2022UserKey(clientUUID, method)
			}
		} else {
			pwd = protocol.DeriveProxyPassword(clientUUID)
		}
		out := map[string]any{
			"settings": map[string]any{
				"servers": []map[string]any{
					{
						"address":  targetHost,
						"port":     landing.ListenPort,
						"method":   method,
						"password": pwd,
					},
				},
			},
		}
		b, _ := json.Marshal(out)
		return b
	}

	// Hysteria2 landing outbound (with pinnedPeerCertSha256 for Xray 26+ & optional Salamander obfs)
	if strings.HasPrefix(protoLower, "hysteria") {
		tlsSettings := map[string]any{
			"serverName": sni,
			"alpn":       []string{"h3"},
		}
		if certPin != "" {
			tlsSettings["pinnedPeerCertSha256"] = certPin
		}
		ss := map[string]any{
			"network":  "hysteria",
			"security": "tls",
			"hysteriaSettings": map[string]any{
				"version": 2,
				"auth":    clientUUID,
			},
			"tlsSettings": tlsSettings,
		}
		obfsPwd := stringVal(extra["obfsPassword"])
		if obfsPwd == "" {
			obfsPwd = stringVal(extra["obfs_password"])
		}
		if obfsPwd != "" {
			ss["finalmask"] = map[string]any{
				"udp": []map[string]any{
					{
						"type":     "salamander",
						"settings": map[string]any{"password": obfsPwd},
					},
				},
			}
		}
		out := map[string]any{
			"settings": map[string]any{
				"version": 2,
				"address": targetHost,
				"port":    landing.ListenPort,
			},
			"streamSettings": ss,
		}
		b, _ := json.Marshal(out)
		return b
	}

	// Build shared client streamSettings for VLESS / Trojan / VMess
	clientSS := buildClientStreamSettings(landing, extra, certPin)

	// Trojan landing outbound
	if protoLower == "trojan" {
		out := map[string]any{
			"settings": map[string]any{
				"servers": []map[string]any{
					{
						"address":  targetHost,
						"port":     landing.ListenPort,
						"password": clientUUID,
					},
				},
			},
			"streamSettings": clientSS,
		}
		b, _ := json.Marshal(out)
		return b
	}

	// VMess (AEAD) landing outbound
	if protoLower == "vmess" {
		out := map[string]any{
			"settings": map[string]any{
				"vnext": []map[string]any{
					{
						"address": targetHost,
						"port":    landing.ListenPort,
						"users": []map[string]any{
							{
								"id":       clientUUID,
								"security": "auto",
							},
						},
					},
				},
			},
			"streamSettings": clientSS,
		}
		b, _ := json.Marshal(out)
		return b
	}

	// Default: VLESS landing outbound (TCP/Vision/XHTTP/WS/gRPC/HTTPUpgrade + REALITY/TLS)
	userObj := map[string]any{"id": clientUUID, "encryption": "none"}
	if flow, ok := extra["flow"].(string); ok && flow != "" {
		userObj["flow"] = flow
	}
	out := map[string]any{
		"settings": map[string]any{
			"vnext": []map[string]any{
				{
					"address": targetHost,
					"port":    landing.ListenPort,
					"users":   []map[string]any{userObj},
				},
			},
		},
		"streamSettings": clientSS,
	}
	b, _ := json.Marshal(out)
	return b
}

func buildClientStreamSettings(landing store.Inbound, extra map[string]any, certPin string) map[string]any {
	netName := "tcp"
	var origSS map[string]any
	if ss, ok := extra["streamSettings"].(map[string]any); ok {
		origSS = ss
		if n, ok := ss["network"].(string); ok && n != "" {
			netName = strings.ToLower(n)
		}
	}
	clientSS := map[string]any{"network": netName}
	if origSS != nil {
		switch netName {
		case "xhttp":
			if xs, ok := origSS["xhttpSettings"]; ok {
				clientSS["xhttpSettings"] = xs
			} else if p, ok := origSS["path"].(string); ok && p != "" {
				clientSS["xhttpSettings"] = map[string]any{"path": p}
			}
		case "ws":
			if ws, ok := origSS["wsSettings"]; ok {
				clientSS["wsSettings"] = ws
			} else if p, ok := origSS["path"].(string); ok && p != "" {
				clientSS["wsSettings"] = map[string]any{"path": p}
			}
		case "httpupgrade":
			if hu, ok := origSS["httpupgradeSettings"]; ok {
				clientSS["httpupgradeSettings"] = hu
			} else if p, ok := origSS["path"].(string); ok && p != "" {
				clientSS["httpupgradeSettings"] = map[string]any{"path": p}
			}
		case "grpc":
			if gr, ok := origSS["grpcSettings"]; ok {
				clientSS["grpcSettings"] = gr
			}
		}
	}
	switch strings.ToLower(landing.TLSMode) {
	case "reality":
		pubKey := stringVal(extra["publicKey"])
		sid := stringVal(extra["shortId"])
		if sid == "" {
			if sids, ok := extra["shortIds"].([]any); ok && len(sids) > 0 {
				sid = stringVal(sids[0])
			}
		}
		clientSS["security"] = "reality"
		clientSS["realitySettings"] = map[string]any{
			"serverName":  landing.SNIOrDomain,
			"fingerprint": "chrome",
			"publicKey":   pubKey,
			"shortId":     sid,
		}
	case "tls":
		clientSS["security"] = "tls"
		ts := map[string]any{
			"serverName": landing.SNIOrDomain,
		}
		if certPin != "" {
			ts["pinnedPeerCertSha256"] = certPin
		}
		clientSS["tlsSettings"] = ts
	}
	return clientSS
}
