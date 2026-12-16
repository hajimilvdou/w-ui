package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
	"w-ui/pkg/protocol"
)

// SubHandler serves GET /s/<32-char-token> with UA-adaptive multi-client rendering,
// dual-stack IPv4/IPv6 entry failover, external subscription mixing, and silent 404 camouflage.
type SubHandler struct {
	store    *store.Store
	auth     *AuthService
	httpsRT  *gateway.HTTPSRuntime
	subIPMgr *SubIPCertManager
}

func NewSubHandler(st *store.Store, auth *AuthService) *SubHandler {
	return &SubHandler{store: st, auth: auth}
}

// SetSubIPCert attaches HTTPSRuntime and SubIPCertManager so rendered managed-config URLs prefer encrypted HTTPS.
func (h *SubHandler) SetSubIPCert(httpsRT *gateway.HTTPSRuntime, subIPMgr *SubIPCertManager) {
	h.httpsRT = httpsRT
	h.subIPMgr = subIPMgr
}

// --- 订阅凭据随账号到期失效。临时额度封锁由节点执行，恢复后无需重新导入 ---
func canPullSubscription(user *store.User, now time.Time) bool {
	return user.SubEnabled && user.ProxyEnabledAt(now)
}

func subscriptionServiceEnabled(ctx context.Context, st *store.Store) bool {
	return strings.EqualFold(st.GetSetting(ctx, store.SettingSubGlobalEnabled, "true"), "true")
}

func subscriptionRequiresHTTPS(ctx context.Context, st *store.Store) bool {
	return strings.EqualFold(st.GetSetting(ctx, store.SettingSubForceHTTPS, "false"), "true")
}

func subscriptionTransportAllowed(ctx context.Context, st *store.Store, https bool) bool {
	return subscriptionServiceEnabled(ctx, st) && (https || !subscriptionRequiresHTTPS(ctx, st))
}

func (h *SubHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")

	token := strings.TrimPrefix(r.URL.Path, "/s/")
	token = strings.Trim(token, "/")
	if len(token) < 8 || strings.Contains(token, "/") {
		gateway.Silent404(w)
		return
	}

	queryFmt := r.URL.Query().Get("t")
	if queryFmt == "" {
		queryFmt = r.URL.Query().Get("target")
	}

	release := h.store.HoldUserPortalState()
	defer release()

	if !subscriptionTransportAllowed(ctx, h.store, gateway.RequestIsHTTPS(r)) {
		release()
		gateway.Silent404(w)
		return
	}

	if !h.auth.AllowSubscriptionPull(ctx, r) {
		release()
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}

	// Optional anti-browser direct access guard.
	if strings.EqualFold(h.store.GetSetting(ctx, store.SettingSubBlockBrowser, "false"), "true") {
		if queryFmt == "" && sub.IsBrowserUA(r.UserAgent()) {
			release()
			gateway.Silent404(w)
			return
		}
	}

	var user store.User
	format, family := sub.ResolveClientTarget(queryFmt, r.UserAgent())
	opts := sub.RenderOptions{Format: format, AppendMultLabel: true}
	nodes, err := loadUserNodes(ctx, h.store, &user, func(tx *gorm.DB) error {
		if err := tx.Preload("Plan").First(&user, "sub_token = ?", token).Error; err != nil {
			return err
		}
		if !canPullSubscription(&user, time.Now()) {
			return gorm.ErrRecordNotFound
		}
		return applySubscriptionTemplate(tx, &user, &opts, family)
	})
	if err != nil {
		release()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			gateway.Silent404(w)
		} else {
			http.Error(w, "subscription temporarily unavailable", http.StatusServiceUnavailable)
		}
		return
	}

	opts.SkipValidCAPin = strings.EqualFold(h.store.GetSetting(ctx, store.SettingSubSkipValidCAPin, "true"), "true")
	opts.DisableHardenedSecurity = !strings.EqualFold(h.store.GetSetting(ctx, store.SettingSubHardenedSecurity, "true"), "true")
	opts.DisableBlockQUIC = !strings.EqualFold(h.store.GetSetting(ctx, store.SettingSubBlockQUIC, "true"), "true")
	if opts.Format == sub.FormatSurge {
		origin := ResolveSubscriptionOrigin(ctx, h.store, h.httpsRT, h.subIPMgr, r)
		opts.SubURL = fmt.Sprintf("%s/s/%s?t=surge", origin, token)
	}
	release()

	ct, body, err := sub.Render(nodes, opts)
	if errors.Is(err, sub.ErrNoGroupMembers) {
		http.Error(w, "subscription temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.Error(w, "render subscription failed", http.StatusInternalServerError)
		return
	}

	entries := wizardClashEntries(r.Header.Get("X-WUI-Wizard"), user.Plan.NodeTagsJSON, nodes, opts, body)
	// --- 大订阅渲染可能跨过有效期边界，写入响应前再核对一次 ---
	if user.ExpiredAt(time.Now()) || !subscriptionTransportAllowed(ctx, h.store, gateway.RequestIsHTTPS(r)) {
		gateway.Silent404(w)
		return
	}

	// Standard Subscription-Userinfo header so Clash / Shadowrocket / sing-box show quota & expiry.
	var expireUnix int64
	if user.ExpireAt != nil {
		expireUnix = user.ExpireAt.UTC().Unix()
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Subscription-Userinfo", sub.SubscriptionUserinfoHeader(0, user.TrafficUsedBytes, user.EffectiveTrafficLimit(), expireUnix))
	w.Header().Set("Profile-Update-Interval", "12")
	if entries != "" {
		w.Header().Set("X-WUI-Clash-Entries", entries)
		w.Header().Set("X-WUI-Clash-Bytes", strconv.Itoa(len(body)))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// --- 只有当前向导任务才核对 YAML。回执不包含用户、服务器、入站编号或地址 ---
func wizardClashEntries(run, tags string, nodes []sub.ProxyNodeIR, opts sub.RenderOptions, body []byte) string {
	if run == "" || opts.Format != sub.FormatClash || !wizardTag.MatchString(run) || tags != `["`+run+`"]` {
		return ""
	}
	verified := sub.VerifiedClashKeys(body, nodes, opts)
	var entries []string
	for _, node := range nodes {
		if !verified[node.NodeKey] || !strings.HasPrefix(node.NodeKey, "inb:") || node.ID != "inb-"+run+"-"+node.Protocol {
			continue
		}
		switch node.Protocol {
		case "vless", "vmess", "anytls", "hysteria2", "trojan", "ss", "ss2022", "socks5", "http":
			entries = append(entries, node.Protocol+":"+strconv.Itoa(node.Port))
		}
	}
	return strings.Join(entries, ",")
}

// BuildUserNodesIR compiles all authorized self-hosted Xray inbounds, synthesized ChainRoutes
// (both server-side Xray single-node chains and client-side dialer-proxy/detour chains),
// and mixed external nodes for a user, honoring per-plan explicit node selection, ordering, aliases, and multipliers.
func BuildUserNodesIR(ctx context.Context, st *store.Store, user *store.User) []sub.ProxyNodeIR {
	nodes, err := loadUserNodes(ctx, st, user, nil)
	if err != nil {
		return nil
	}
	return nodes
}

// --- 同一读事务内加载用户、模板和节点，渲染前释放连接 ---
func loadUserNodes(ctx context.Context, st *store.Store, user *store.User, prepare func(*gorm.DB) error) ([]sub.ProxyNodeIR, error) {
	var nodes []sub.ProxyNodeIR
	err := st.ReadDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if prepare != nil {
			if err := prepare(tx); err != nil {
				return err
			}
		}
		var err error
		nodes, err = buildUserNodesIR(tx, user)
		return err
	})
	if err != nil {
		return nil, err
	}
	return nodes, nil
}

func writeSubscriptionReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		writeErr(w, http.StatusNotFound, "user not found")
		return
	}
	writeErr(w, http.StatusServiceUnavailable, "订阅数据暂时不可用，请稍后重试")
}

// --- 去重并按参数上限分块查询，超过 500 个 ID 时仍只读取已选记录 ---
const maxSelectedFilterIDs = 500

func uniqueUintIDs(ids []uint) []uint {
	if len(ids) <= 1 {
		return ids
	}
	seen := make(map[uint]struct{}, len(ids))
	out := make([]uint, 0, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func findSelectedRows[T any](base func() *gorm.DB, ids []uint, dst *[]T) error {
	if len(ids) == 0 {
		return base().Find(dst).Error
	}
	if len(ids) <= maxSelectedFilterIDs {
		return base().Where("id IN ?", ids).Find(dst).Error
	}
	out := make([]T, 0, len(ids))
	for chunk := range slices.Chunk(ids, maxSelectedFilterIDs) {
		var batch []T
		if err := base().Where("id IN ?", chunk).Find(&batch).Error; err != nil {
			return err
		}
		out = append(out, batch...)
	}
	*dst = out
	return nil
}

func buildUserNodesIR(rdb *gorm.DB, user *store.User) ([]sub.ProxyNodeIR, error) {
	nodes, err := selectUserNodes(rdb, user)
	if err != nil {
		return nil, err
	}
	return sub.ResolveDialers(nodes), nil
}

// --- 只收集已获授权的线路。保留缺前置的候选项，方便交付页解释跳过原因 ---
func selectUserNodes(rdb *gorm.DB, user *store.User) ([]sub.ProxyNodeIR, error) {
	overrides, err := user.NodePolicy()
	if err != nil {
		return nil, err
	}
	explicit := overrides.Explicit
	selectedSources := overrides.SourceIDs
	var inboundIDs []uint
	if explicit {
		inboundIDs = make([]uint, 0, len(overrides.InboundIDs))
		for id := range overrides.InboundIDs {
			inboundIDs = append(inboundIDs, id)
		}
	}

	var inbounds []store.Inbound
	var chains []store.ChainRoute
	var dbNodes []store.Node
	if !explicit || len(inboundIDs) != 0 {
		if err := findSelectedRows(func() *gorm.DB {
			return rdb.Where("enabled = ?", true).Order("sort_order asc, id asc")
		}, inboundIDs, &inbounds); err != nil {
			return nil, fmt.Errorf("读取订阅入站: %w", err)
		}
		if len(inboundIDs) > maxSelectedFilterIDs && len(inbounds) > 1 {
			slices.SortFunc(inbounds, func(a, b store.Inbound) int {
				if a.SortOrder != b.SortOrder {
					if a.SortOrder < b.SortOrder {
						return -1
					}
					return 1
				}
				if a.ID < b.ID {
					return -1
				}
				if a.ID > b.ID {
					return 1
				}
				return 0
			})
		}
		if len(inbounds) != 0 {
			rawNodeIDs := make([]uint, 0, len(inbounds))
			for i := range inbounds {
				rawNodeIDs = append(rawNodeIDs, inbounds[i].NodeID)
			}
			nodeIDs := uniqueUintIDs(rawNodeIDs)
			if err := findSelectedRows(func() *gorm.DB {
				return rdb.Select("ID", "Name", "PublicHost", "PublicIPv4", "PublicIPv6", "TrafficMultiplier")
			}, nodeIDs, &dbNodes); err != nil {
				return nil, fmt.Errorf("读取订阅节点: %w", err)
			}
			if err := rdb.Where("enabled = ?", true).Order("id asc").Find(&chains).Error; err != nil {
				return nil, fmt.Errorf("读取订阅链路: %w", err)
			}
		}
	}
	// Prebuild only authorized external nodes; skip reading/parsing unneeded external subs.
	var extSubs []store.ExternalSub
	if !explicit || len(selectedSources) > 0 {
		var sourceIDs []uint
		if explicit {
			sourceIDs = make([]uint, 0, len(selectedSources))
			for id := range selectedSources {
				sourceIDs = append(sourceIDs, id)
			}
		}
		if err := findSelectedRows(func() *gorm.DB {
			return rdb.Where("enabled = ?", true).Order("id asc").Select("ID", "Name", "TagsJSON", "ParsedNodesJSON")
		}, sourceIDs, &extSubs); err != nil {
			return nil, fmt.Errorf("读取外部订阅: %w", err)
		}
		if len(sourceIDs) > maxSelectedFilterIDs && len(extSubs) > 1 {
			slices.SortFunc(extSubs, func(a, b store.ExternalSub) int {
				if a.ID < b.ID {
					return -1
				}
				if a.ID > b.ID {
					return 1
				}
				return 0
			})
		}
	}
	return projectUserNodes(user, overrides, inbounds, chains, dbNodes, extSubs)
}

// --- 订阅、账号诊断和服务器影响分析共用线路筛选，批量分析只加载一次目录 ---
func projectUserNodes(user *store.User, overrides *store.PlanNodePolicy, inbounds []store.Inbound, chains []store.ChainRoute, dbNodes []store.Node, extSubs []store.ExternalSub) ([]sub.ProxyNodeIR, error) {
	explicit, selectedSources := overrides.Explicit, overrides.SourceIDs
	nodeByID := make(map[uint]*store.Node, len(dbNodes))
	for i := range dbNodes {
		nodeByID[dbNodes[i].ID] = &dbNodes[i]
	}

	overrides.Rules.BindChains(chains)
	serverChainByTransit := make(map[uint]store.ChainRoute)
	hiddenLandingInb := make(map[uint]bool)
	for _, ch := range chains {
		if !strings.EqualFold(ch.DeliveryMode, "client_dialer") {
			serverChainByTransit[ch.TransitInboundID] = ch
		}
		if ch.HideLandingNode && ch.LandingInboundID > 0 {
			hiddenLandingInb[ch.LandingInboundID] = true
		}
	}

	applyOverride := func(key string, ir sub.ProxyNodeIR) sub.ProxyNodeIR {
		if item, ok := overrides.Items[key]; ok {
			if user.Plan.UsePlanNodeNames && strings.TrimSpace(item.Alias) != "" {
				ir.Name = strings.TrimSpace(item.Alias)
			}
			if item.Multiplier != nil && *item.Multiplier >= 0 {
				ir.Multiplier = *item.Multiplier
			}
		}
		return ir
	}

	// --- 套餐编辑器与订阅输出必须使用同一套节点引用 ---
	irByKey := make(map[string]sub.ProxyNodeIR, len(inbounds))
	inboundKey := func(id uint) string { return fmt.Sprintf("inb:%d", id) }
	defaultOrderKeys := make([]string, 0, len(inbounds))

	for _, inb := range inbounds {
		srv, ok := nodeByID[inb.NodeID]
		if !ok {
			continue
		}
		key := inboundKey(inb.ID)
		if !overrides.AllowsInbound(inb.ID, store.LowerNodeTags(inb.TagsJSON), strings.ToLower(srv.Name)) {
			continue
		}

		ir := inboundToNodeIR(srv, inb, user)
		ir.NodeKey = key
		if ch, isChained := serverChainByTransit[inb.ID]; isChained && strings.TrimSpace(ch.Name) != "" {
			ir.Name = ch.Name
		}
		irByKey[key] = applyOverride(key, ir)
		if !explicit && !hiddenLandingInb[inb.ID] {
			defaultOrderKeys = append(defaultOrderKeys, key)
		}
	}

	for _, es := range extSubs {
		if explicit {
			if !selectedSources[es.ID] {
				continue
			}
		} else if !overrides.MatchesTags(es.TagsJSON, es.Name) {
			continue
		}

		parsed, err := resolvedExternalNodes(es.ID, es.ParsedNodesJSON)
		if err != nil {
			return nil, fmt.Errorf("解析外部订阅 %d: %w", es.ID, err)
		}
		for _, item := range parsed {
			key := item.NodeKey
			if explicit && !overrides.ExternalKeys[key] {
				continue
			}
			item.CatalogRef = ""
			item.IsExternal = true
			irByKey[key] = applyOverride(key, item)
			if !explicit {
				defaultOrderKeys = append(defaultOrderKeys, key)
			}
		}
	}

	out := make([]sub.ProxyNodeIR, 0, len(irByKey)+len(chains))
	order := defaultOrderKeys
	if explicit {
		order = overrides.SelectedKeys
	}
	for _, key := range order {
		if ir, ok := irByKey[key]; ok {
			out = append(out, ir)
		}
	}

	// Emit client-side dialer-proxy / detour synthesized nodes (Clash/Mihomo dialer-proxy & sing-box detour).
	// Strictly require Plan authorization on transit (and landing) inbound so unauthorized chains are never leaked.
	for _, ch := range chains {
		if !strings.EqualFold(ch.DeliveryMode, "client_dialer") || !overrides.Rules.AllowsChain(ch.ID) {
			continue
		}
		// --- 候选表只含套餐已选节点，默认排序下还需跳过隐藏的中转入口 ---
		transitIR, ok := irByKey[inboundKey(ch.TransitInboundID)]
		if !ok || (!explicit && hiddenLandingInb[ch.TransitInboundID]) {
			continue
		}
		chainType := strings.ToLower(strings.TrimSpace(ch.ChainType))
		if chainType == "" {
			chainType = "node_to_node"
		}
		switch chainType {
		case "node_to_socks5", "node_to_http":
			if strings.TrimSpace(ch.ExitHost) == "" || ch.ExitPort <= 0 {
				continue
			}
			pType := "socks5"
			if chainType == "node_to_http" {
				pType = "http"
			}
			out = append(out, sub.ProxyNodeIR{
				ID:          fmt.Sprintf("chain-%d", ch.ID),
				Name:        ch.Name,
				Protocol:    pType,
				Server:      strings.TrimSpace(ch.ExitHost),
				Port:        ch.ExitPort,
				Username:    ch.ExitUsername,
				Password:    ch.ExitPassword,
				DialerProxy: transitIR.Name,
				DialerKey:   transitIR.NodeKey,
				Multiplier:  transitIR.Multiplier,
			})
		default: // node_to_node client_dialer
			landingIR, ok := irByKey[inboundKey(ch.LandingInboundID)]
			if !ok {
				continue
			}
			landingIR.ID = fmt.Sprintf("chain-%d", ch.ID)
			landingIR.NodeKey = ""
			landingIR.Name = ch.Name
			landingIR.DialerProxy = transitIR.Name
			landingIR.DialerKey = transitIR.NodeKey
			out = append(out, landingIR)
		}
	}

	return out, nil
}

func inboundToNodeIR(srv *store.Node, inb store.Inbound, user *store.User) sub.ProxyNodeIR {
	extra := map[string]any{}
	_ = json.Unmarshal([]byte(inb.SettingsJSON), &extra)

	protoLower := strings.ToLower(strings.TrimSpace(inb.Protocol))
	if protoLower == "vless-reality" || protoLower == "vless_reality" || protoLower == "vless-vision" {
		protoLower = "vless"
	}
	certSource := strings.ToLower(strings.TrimSpace(func() string {
		s, _ := extra["tlsCertSource"].(string)
		return s
	}()))
	autoCert, _ := extra["autoTlsCert"].(bool)
	certPin, _ := extra["certSha256"].(string)
	isValidCA := (certSource == "acme" || certSource == "custom") || (inb.TLSMode == "tls" && !autoCert && certSource != "self_signed")

	ir := sub.ProxyNodeIR{
		ID:             "inb-" + strings.TrimSpace(inb.Tag),
		Name:           inb.Name,
		Protocol:       protoLower,
		Server:         srv.PublicHost,
		ServerIPv4:     srv.PublicIPv4,
		ServerIPv6:     srv.PublicIPv6,
		EntryIPMode:    protocol.IPStackMode(inb.EntryIPMode),
		Port:           inb.ListenPort,
		PortHopRange:   inb.PortHopRange,
		UUID:           user.UUID,
		TLS:            inb.TLSMode == "tls" || inb.TLSMode == "reality",
		SNI:            inb.SNIOrDomain,
		Fingerprint:    "chrome",
		PinSHA256:      certPin,
		IsValidCACert:  inb.TLSMode == "tls" && isValidCA,
		SkipCertVerify: inb.TLSMode == "tls" && !isValidCA,
		Multiplier:     srv.TrafficMultiplier,
	}
	if flow, ok := extra["flow"].(string); ok {
		ir.Flow = flow
	}
	if method, ok := extra["method"].(string); ok {
		ir.Method = method
	}
	if host, ok := extra["host"].(string); ok && host != "" {
		ir.Host = host
	}
	if pub, ok := extra["publicKey"].(string); ok {
		ir.RealityPubKey = pub
	}
	if sid, ok := extra["shortId"].(string); ok && sid != "" {
		ir.RealityShortID = sid
	} else if sids, ok := extra["shortIds"].([]any); ok && len(sids) > 0 {
		if first, ok := sids[0].(string); ok {
			ir.RealityShortID = first
		}
	}
	if rawAlpn, ok := extra["alpn"].([]any); ok && len(rawAlpn) > 0 {
		for _, item := range rawAlpn {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				ir.ALPN = append(ir.ALPN, strings.TrimSpace(s))
			}
		}
	}
	if ss, ok := extra["streamSettings"].(map[string]any); ok {
		if netName, ok := ss["network"].(string); ok {
			ir.Network = strings.ToLower(netName)
		}
		if p, ok := ss["path"].(string); ok && p != "" {
			ir.Path = p
		}
		if h, ok := ss["host"].(string); ok && h != "" {
			ir.Host = h
		}
		if xhttp, ok := ss["xhttpSettings"].(map[string]any); ok {
			if p, ok := xhttp["path"].(string); ok && p != "" {
				ir.Path = p
			}
			if h, ok := xhttp["host"].(string); ok && h != "" {
				ir.Host = h
			}
		}
		if ws, ok := ss["wsSettings"].(map[string]any); ok {
			if p, ok := ws["path"].(string); ok && p != "" {
				ir.Path = p
			}
			if h, ok := ws["host"].(string); ok && h != "" {
				ir.Host = h
			}
		}
		if hu, ok := ss["httpupgradeSettings"].(map[string]any); ok {
			if p, ok := hu["path"].(string); ok && p != "" {
				ir.Path = p
			}
			if h, ok := hu["host"].(string); ok && h != "" {
				ir.Host = h
			}
		}
		if gr, ok := ss["grpcSettings"].(map[string]any); ok {
			if sn, ok := gr["serviceName"].(string); ok && sn != "" {
				ir.ServiceName = sn
			}
		}
		if rs, ok := ss["realitySettings"].(map[string]any); ok {
			if ir.RealityPubKey == "" {
				if pub, ok := rs["publicKey"].(string); ok {
					ir.RealityPubKey = pub
				}
			}
			if ir.RealityShortID == "" {
				if sids, ok := rs["shortIds"].([]any); ok && len(sids) > 0 {
					if first, ok := sids[0].(string); ok {
						ir.RealityShortID = first
					}
				}
			}
		}
	}

	switch protoLower {
	case "anytls":
		ir.Password = user.UUID
		ir.TLS = true
		if len(ir.ALPN) == 0 {
			ir.ALPN = []string{"h2", "http/1.1"}
		}
		if ir.SNI == "" {
			ir.SNI = "www.bing.com"
		}
		if !isValidCA && (autoCert || certPin != "") {
			ir.IsValidCACert = false
			ir.SkipCertVerify = true
		} else if isValidCA {
			ir.IsValidCACert = true
			ir.SkipCertVerify = false
		}

	case "trojan":
		ir.Password = user.UUID
		if inb.TLSMode == "tls" {
			ir.IsValidCACert = isValidCA
			ir.SkipCertVerify = !isValidCA
		}

	case "vmess":
		ir.UUID = user.UUID
		ir.Security = "auto"
		ir.AlterID = 0
		if inb.TLSMode == "tls" {
			ir.IsValidCACert = isValidCA
			ir.SkipCertVerify = !isValidCA
		}

	case "hysteria2", "hysteria":
		ir.Protocol = "hysteria2"
		ir.Password = user.UUID
		ir.TLS = true
		ir.IsValidCACert = isValidCA
		ir.SkipCertVerify = !isValidCA
		if ir.SNI == "" {
			ir.SNI = "www.bing.com"
		}
		// When using a real ACME domain certificate, allow connecting cleanly via the domain if server has no PublicHost.
		if isValidCA && ir.Server == "" && ir.SNI != "" && ir.SNI != "www.bing.com" {
			ir.Server = ir.SNI
		}
		if obfsPwd, ok := extra["obfsPassword"].(string); ok && strings.TrimSpace(obfsPwd) != "" {
			ir.Obfs = "salamander"
			ir.ObfsPassword = strings.TrimSpace(obfsPwd)
		} else if obfsPwd, ok := extra["obfs_password"].(string); ok && strings.TrimSpace(obfsPwd) != "" {
			ir.Obfs = "salamander"
			ir.ObfsPassword = strings.TrimSpace(obfsPwd)
		}
		if v, ok := extra["upMbps"].(float64); ok && v > 0 {
			ir.UpMbps = int(v)
		} else if v, ok := extra["up_mbps"].(float64); ok && v > 0 {
			ir.UpMbps = int(v)
		}
		if v, ok := extra["downMbps"].(float64); ok && v > 0 {
			ir.DownMbps = int(v)
		} else if v, ok := extra["down_mbps"].(float64); ok && v > 0 {
			ir.DownMbps = int(v)
		}

	case "ss2022", "shadowsocks2022", "shadowsocks", "ss":
		if ir.Method == "" {
			ir.Method = "2022-blake3-aes-128-gcm"
		}
		if strings.HasPrefix(strings.ToLower(ir.Method), "2022-") {
			srvPwd, _ := extra["password"].(string)
			if srvPwd == "" {
				srvPwd, _ = extra["serverKey"].(string)
			}
			if srvPwd != "" {
				ir.Password = srvPwd + ":" + protocol.DeriveSS2022UserKey(user.UUID, ir.Method)
			}
		} else {
			ir.Protocol = "ss"
			ir.Password = protocol.DeriveProxyPassword(user.UUID)
		}

	case "socks5", "socks":
		ir.Protocol = "socks5"
		ir.Username = user.UUID
		ir.Password = protocol.DeriveProxyPassword(user.UUID)
		ir.TLS = false

	case "http":
		ir.Username = user.UUID
		ir.Password = protocol.DeriveProxyPassword(user.UUID)
		ir.TLS = false
	}
	return ir
}

// --- 纯链接不读取模板，模板类别与输出格式来自同一次识别 ---
func applySubscriptionTemplate(tx *gorm.DB, user *store.User, opts *sub.RenderOptions, family string) error {
	if opts.Format == sub.FormatURI {
		return nil
	}
	tpl, err := findSubscriptionTemplate(tx, user, family)
	if err != nil {
		return fmt.Errorf("读取订阅模板: %w", err)
	}
	opts.RuleSource = sub.RuleSourceMetaCubeX
	opts.CDNMirror = sub.MirrorFastlyJSDelivr
	if tpl == nil {
		return nil
	}
	content, err := decodeTemplateContent([]byte(tpl.GroupsSpecJSON), []byte(tpl.CustomRulesJSON), opts.Format)
	if err != nil {
		return fmt.Errorf("订阅模板 %d 配置无效: %w", tpl.ID, err)
	}
	opts.Groups, opts.CustomRules = content.Groups, content.CustomRules
	if tpl.RuleSource != "" {
		opts.RuleSource = tpl.RuleSource
	}
	if tpl.CDNMirror != "" {
		if err := sub.ValidateCDNMirror(tpl.CDNMirror); err != nil {
			return fmt.Errorf("订阅模板 %d 镜像配置无效: %w", tpl.ID, err)
		}
		opts.CDNMirror = tpl.CDNMirror
	}
	return nil
}

// --- 仅在模板不存在时回退，读取失败、映射损坏或当前客户端别名冲突时停止下发（不影响其他无冲突客户端） ---
func findSubscriptionTemplate(tx *gorm.DB, user *store.User, family string) (*store.SubTemplate, error) {
	canonFamily, _, _ := canonicalClientTemplateKey(family)
	perClient, conflicts, syntaxErr := parseClientTemplates(user.Plan.ClientTemplatesJSON)
	query := tx.Select("ID", "ClientFamily", "GroupsSpecJSON", "CustomRulesJSON", "RuleSource", "CDNMirror").Session(&gorm.Session{})
	// 1. 用户个人偏好（按规范化客户端类别匹配，兼容 sing-box / singbox 等写法）
	if user.PreferredTemplateID != 0 {
		var tpl store.SubTemplate
		err := query.First(&tpl, user.PreferredTemplateID).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		if err == nil {
			prefFamily, _, _ := canonicalClientTemplateKey(tpl.ClientFamily)
			if prefFamily == "" || prefFamily == canonFamily {
				return &tpl, nil
			}
		}
	}
	// 2. 套餐映射校验：坏 JSON 或当前请求客户端存在别名冲突时拒绝静默退回默认模板。
	if syntaxErr != nil {
		return nil, fmt.Errorf("套餐 %d 客户端模板配置损坏: %w", user.PlanID, syntaxErr)
	}
	if conflicts[canonFamily] {
		return nil, fmt.Errorf("套餐 %d 的 %s 客户端模板映射存在别名冲突", user.PlanID, canonFamily)
	}
	for _, id := range []uint{perClient[canonFamily], user.Plan.DefaultTemplateID} {
		if id == 0 {
			continue
		}
		var tpl store.SubTemplate
		err := query.First(&tpl, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &tpl, nil
	}
	// --- 自动回退选模：按规范化客户端类别优先（兼容 sing-box / singbox），再回退全表最小 ID ---
	return selectAutoFallbackTemplate(tx, canonFamily, 0)
}
