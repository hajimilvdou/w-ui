package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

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

func (h *SubHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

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

	if !strings.EqualFold(h.store.GetSetting(ctx, store.SettingSubGlobalEnabled, "true"), "true") ||
		(strings.EqualFold(h.store.GetSetting(ctx, store.SettingSubForceHTTPS, "false"), "true") &&
			!gateway.RequestIsHTTPS(r)) {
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
	opts := sub.RenderOptions{Format: sub.SniffClientFormat(queryFmt, r.UserAgent()), AppendMultLabel: true}
	nodes, err := loadUserNodes(ctx, h.store, &user, func(tx *gorm.DB) error {
		if err := tx.Preload("Plan").First(&user, "sub_token = ?", token).Error; err != nil {
			return err
		}
		if !user.Enabled || !user.SubEnabled {
			return gorm.ErrRecordNotFound
		}
		return applySubscriptionTemplate(tx, &user, &opts, queryFmt, r.UserAgent())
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
	if err != nil {
		http.Error(w, "render subscription failed", http.StatusInternalServerError)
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
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

type planNodeOverrideItem struct {
	Alias      string   `json:"alias"`
	Multiplier *float64 `json:"multiplier"`
	SpeedMbps  int      `json:"speed_mbps"`
	MaxConns   int      `json:"max_conns"`
	QuotaGB    float64  `json:"quota_gb"`
}

type planNodeOverridesDoc struct {
	ExplicitSelection *bool                           `json:"explicit_selection"`
	SelectedKeys      []string                        `json:"selected_keys"`
	Items             map[string]planNodeOverrideItem `json:"items"`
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

// --- 用户中心和管理端导出共用读取路径，仅用户中心需要可见模板列表 ---
func loadUserNodesByID(ctx context.Context, st *store.Store, id uint, user *store.User, templates *[]store.SubTemplate) ([]sub.ProxyNodeIR, error) {
	return loadUserNodes(ctx, st, user, func(tx *gorm.DB) error {
		if err := tx.Preload("Plan").First(user, id).Error; err != nil {
			return err
		}
		if templates == nil {
			return nil
		}
		return tx.Select("id", "name", "client_family").Where("user_visible = ?", true).Order("id asc").Find(templates).Error
	})
}

func writeSubscriptionReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		writeErr(w, http.StatusNotFound, "user not found")
		return
	}
	writeErr(w, http.StatusServiceUnavailable, "订阅数据暂时不可用，请稍后重试")
}

// --- 小范围选择先由数据库过滤，大列表沿用内存筛选，避免超过参数上限 ---
func selectedRows(db *gorm.DB, ids []uint) *gorm.DB {
	const maxFilterIDs = 500
	if len(ids) > 0 && len(ids) <= maxFilterIDs {
		return db.Where("id IN ?", ids)
	}
	return db
}

func buildUserNodesIR(rdb *gorm.DB, user *store.User) ([]sub.ProxyNodeIR, error) {
	var overrides planNodeOverridesDoc
	if strings.TrimSpace(user.Plan.NodeOverridesJSON) != "" {
		_ = json.Unmarshal([]byte(user.Plan.NodeOverridesJSON), &overrides)
	}
	explicit := len(overrides.SelectedKeys) > 0
	if overrides.ExplicitSelection != nil {
		explicit = *overrides.ExplicitSelection
	}
	var inboundIDs []uint
	selectedSources := make(map[uint]bool)
	selectedSet := make(map[string]bool, len(overrides.SelectedKeys))
	if explicit {
		for _, key := range overrides.SelectedKeys {
			if selectedSet[key] {
				continue
			}
			selectedSet[key] = true
			var id uint
			var idx int
			if strings.HasPrefix(key, "inb:") {
				if _, err := fmt.Sscanf(key, "inb:%d", &id); err == nil {
					inboundIDs = append(inboundIDs, id)
				}
			} else if _, err := fmt.Sscanf(key, "ext:%d:%d", &id, &idx); err == nil {
				selectedSources[id] = true
			}
		}
	}

	var inbounds []store.Inbound
	var chains []store.ChainRoute
	var dbNodes []store.Node
	if !explicit || len(inboundIDs) != 0 {
		q := selectedRows(rdb.Where("enabled = ?", true), inboundIDs)
		if err := q.Order("sort_order asc, id asc").Find(&inbounds).Error; err != nil {
			return nil, fmt.Errorf("读取订阅入站: %w", err)
		}
		if len(inbounds) != 0 {
			nodeIDs := make([]uint, 0, len(inbounds))
			for i := range inbounds {
				nodeIDs = append(nodeIDs, inbounds[i].NodeID)
			}
			if err := selectedRows(rdb, nodeIDs).Select("ID", "Name", "PublicHost", "PublicIPv4", "PublicIPv6", "TrafficMultiplier").
				Find(&dbNodes).Error; err != nil {
				return nil, fmt.Errorf("读取订阅节点: %w", err)
			}
			if err := rdb.Where("enabled = ?", true).Order("id asc").Find(&chains).Error; err != nil {
				return nil, fmt.Errorf("读取订阅链路: %w", err)
			}
		}
	}
	nodeByID := make(map[uint]*store.Node, len(dbNodes))
	for i := range dbNodes {
		nodeByID[dbNodes[i].ID] = &dbNodes[i]
	}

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

	var planTags []string
	if strings.TrimSpace(user.Plan.NodeTagsJSON) != "" && user.Plan.NodeTagsJSON != "[]" {
		_ = json.Unmarshal([]byte(user.Plan.NodeTagsJSON), &planTags)
	}
	planTagSet := buildLowerTagSet(planTags)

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

	// Prebuild all candidate IRs keyed by stable key ("inb:<id>" or "ext:<subId>:<idx>").
	irByKey := make(map[string]sub.ProxyNodeIR, len(inbounds))
	inboundKey := func(id uint) string { return fmt.Sprintf("inb:%d", id) }
	defaultOrderKeys := make([]string, 0, len(inbounds))

	matchesTaggedItem := func(tagsJSON, name string) bool {
		var tags []string
		if len(planTagSet) > 0 && strings.TrimSpace(tagsJSON) != "" && tagsJSON != "[]" {
			_ = json.Unmarshal([]byte(tagsJSON), &tags)
		}
		return matchesPlanTagSet(planTagSet, tags, name)
	}

	for _, inb := range inbounds {
		srv, ok := nodeByID[inb.NodeID]
		if !ok {
			continue
		}
		key := inboundKey(inb.ID)
		allowed := selectedSet[key]
		if !explicit {
			allowed = matchesTaggedItem(inb.TagsJSON, srv.Name)
		}
		if !allowed {
			continue
		}

		ir := inboundToNodeIR(srv, inb, user)
		if ch, isChained := serverChainByTransit[inb.ID]; isChained && strings.TrimSpace(ch.Name) != "" {
			ir.Name = ch.Name
		}
		irByKey[key] = applyOverride(key, ir)
		if !explicit && !hiddenLandingInb[inb.ID] {
			defaultOrderKeys = append(defaultOrderKeys, key)
		}
	}

	// Prebuild only authorized external nodes; skip reading/parsing unneeded external subs.
	if !explicit || len(selectedSources) > 0 {
		var extSubs []store.ExternalSub
		q := rdb.Where("enabled = ?", true).Order("id asc")
		if explicit {
			sourceIDs := make([]uint, 0, len(selectedSources))
			for id := range selectedSources {
				sourceIDs = append(sourceIDs, id)
			}
			q = selectedRows(q, sourceIDs)
		}
		if err := q.Select("ID", "Name", "TagsJSON", "ParsedNodesJSON").Find(&extSubs).Error; err != nil {
			return nil, fmt.Errorf("读取外部订阅: %w", err)
		}
		for _, es := range extSubs {
			if explicit {
				if !selectedSources[es.ID] {
					continue
				}
			} else if !matchesTaggedItem(es.TagsJSON, es.Name) {
				continue
			}

			var parsed []sub.ProxyNodeIR
			if err := json.Unmarshal([]byte(es.ParsedNodesJSON), &parsed); err != nil {
				continue
			}
			for idx, item := range parsed {
				key := fmt.Sprintf("ext:%d:%d", es.ID, idx)
				if explicit && !selectedSet[key] {
					continue
				}
				irByKey[key] = applyOverride(key, item)
				if !explicit {
					defaultOrderKeys = append(defaultOrderKeys, key)
				}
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
		if !strings.EqualFold(ch.DeliveryMode, "client_dialer") {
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
				Username:    strings.TrimSpace(ch.ExitUsername),
				Password:    strings.TrimSpace(ch.ExitPassword),
				DialerProxy: transitIR.Name,
				Multiplier:  transitIR.Multiplier,
			})
		default: // node_to_node client_dialer
			landingIR, ok := irByKey[inboundKey(ch.LandingInboundID)]
			if !ok {
				continue
			}
			landingIR.ID = fmt.Sprintf("chain-%d", ch.ID)
			landingIR.Name = ch.Name
			landingIR.DialerProxy = transitIR.Name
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

// --- 纯链接格式不使用模板，其他格式优先使用用户指定的同类模板 ---
func applySubscriptionTemplate(tx *gorm.DB, user *store.User, opts *sub.RenderOptions, queryFmt, userAgent string) error {
	if opts.Format == sub.FormatURI {
		return nil
	}
	family := "clash"
	qLow := strings.ToLower(strings.TrimSpace(queryFmt))
	uaLow := strings.ToLower(userAgent)
	switch {
	case qLow == "loon" || strings.Contains(uaLow, "loon"):
		family = "loon"
	case qLow == "qx" || qLow == "quantumultx" || strings.Contains(uaLow, "quantumult"):
		family = "quantumultx"
	case opts.Format == sub.FormatSingBox:
		family = "singbox"
	case opts.Format == sub.FormatSurge:
		family = "surge"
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
	content, err := decodeTemplateContent([]byte(tpl.GroupsSpecJSON), []byte(tpl.CustomRulesJSON))
	if err != nil {
		return fmt.Errorf("订阅模板 %d 配置无效: %w", tpl.ID, err)
	}
	opts.Groups, opts.CustomRules = content.Groups, content.CustomRules
	if tpl.RuleSource != "" {
		opts.RuleSource = tpl.RuleSource
	}
	if tpl.CDNMirror != "" {
		opts.CDNMirror = tpl.CDNMirror
	}
	return nil
}

// --- 仅在模板不存在时回退，读取失败交给客户端稍后重试 ---
func findSubscriptionTemplate(tx *gorm.DB, user *store.User, family string) (*store.SubTemplate, error) {
	var perClient map[string]uint
	if err := json.Unmarshal([]byte(user.Plan.ClientTemplatesJSON), &perClient); err != nil {
		perClient = nil
	}
	query := tx.Select("ID", "ClientFamily", "GroupsSpecJSON", "CustomRulesJSON", "RuleSource", "CDNMirror").Session(&gorm.Session{})
	for i, id := range []uint{user.PreferredTemplateID, perClient[family], user.Plan.DefaultTemplateID} {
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
		if pref := strings.TrimSpace(tpl.ClientFamily); i == 0 && pref != "" && !strings.EqualFold(pref, family) {
			continue
		}
		return &tpl, nil
	}
	var tpl store.SubTemplate
	err := query.Where("client_family = ?", family).First(&tpl).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = query.First(&tpl).Error
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &tpl, err
}

func buildLowerTagSet(tags []string) map[string]struct{} {
	if len(tags) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(tags))
	for _, t := range tags {
		set[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	return set
}

func matchesPlanTagSet(allowed map[string]struct{}, itemTags []string, fallbackName string) bool {
	if len(allowed) == 0 {
		return true
	}
	if _, ok := allowed[strings.ToLower(fallbackName)]; ok {
		return true
	}
	for _, t := range itemTags {
		if _, ok := allowed[strings.ToLower(strings.TrimSpace(t))]; ok {
			return true
		}
	}
	return false
}

func matchesPlanTags(planTags, itemTags []string, fallbackName string) bool {
	return matchesPlanTagSet(buildLowerTagSet(planTags), itemTags, fallbackName)
}
