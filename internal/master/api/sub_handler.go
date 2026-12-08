package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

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
	if err := h.store.ReadDB().WithContext(ctx).Preload("Plan").First(&user, "sub_token = ?", token).Error; err != nil {
		release()
		gateway.Silent404(w)
		return
	}
	if !user.Enabled || !user.SubEnabled {
		release()
		gateway.Silent404(w)
		return
	}

	nodes := BuildUserNodesIR(ctx, h.store, &user)
	format := sub.SniffClientFormat(queryFmt, r.UserAgent())
	groups, ruleSource, cdnMirror, customRules := resolveUserTemplateConfig(ctx, h.store, &user, format, queryFmt, r.UserAgent())

	skipValidCA := strings.EqualFold(h.store.GetSetting(ctx, store.SettingSubSkipValidCAPin, "true"), "true")
	hardenedSec := strings.EqualFold(h.store.GetSetting(ctx, store.SettingSubHardenedSecurity, "true"), "true")
	blockQUIC := strings.EqualFold(h.store.GetSetting(ctx, store.SettingSubBlockQUIC, "true"), "true")
	subOrigin := ResolveSubscriptionOrigin(ctx, h.store, h.httpsRT, h.subIPMgr, r)
	release()

	subURL := fmt.Sprintf("%s/s/%s", subOrigin, token)
	if format == sub.FormatSurge {
		subURL += "?t=surge"
	}
	ct, body, err := sub.Render(nodes, sub.RenderOptions{
		Format:                  format,
		SubURL:                  subURL,
		SkipValidCAPin:          skipValidCA,
		AppendMultLabel:         true,
		DisableHardenedSecurity: !hardenedSec,
		DisableBlockQUIC:        !blockQUIC,
		Groups:                  groups,
		RuleSource:              ruleSource,
		CDNMirror:               cdnMirror,
		CustomRules:             customRules,
	})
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
	rdb := st.ReadDB().WithContext(ctx)
	var dbNodes []store.Node
	_ = rdb.Find(&dbNodes).Error
	nodeByID := make(map[uint]store.Node, len(dbNodes))
	for _, n := range dbNodes {
		nodeByID[n.ID] = n
	}

	var inbounds []store.Inbound
	_ = rdb.Where("enabled = ?", true).Order("sort_order asc, id asc").Find(&inbounds).Error

	var chains []store.ChainRoute
	_ = rdb.Where("enabled = ?", true).Order("id asc").Find(&chains).Error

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

	var overrides planNodeOverridesDoc
	if strings.TrimSpace(user.Plan.NodeOverridesJSON) != "" {
		_ = json.Unmarshal([]byte(user.Plan.NodeOverridesJSON), &overrides)
	}
	explicit := false
	if overrides.ExplicitSelection != nil {
		explicit = *overrides.ExplicitSelection
	} else if len(overrides.SelectedKeys) > 0 {
		explicit = true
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

	// Prebuild all candidate IRs keyed by stable key ("inb:<id>" or "ext:<subId>:<idx>").
	irByKey := make(map[string]sub.ProxyNodeIR, len(inbounds))
	irByInbID := make(map[uint]sub.ProxyNodeIR, len(inbounds))
	authorizedInbIDs := make(map[uint]bool, len(inbounds))
	selectedSet := make(map[string]bool, len(overrides.SelectedKeys))
	for _, k := range overrides.SelectedKeys {
		selectedSet[k] = true
	}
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
		key := fmt.Sprintf("inb:%d", inb.ID)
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
		finalIR := applyOverride(key, ir)
		irByKey[key] = finalIR
		irByInbID[inb.ID] = finalIR
		authorizedInbIDs[inb.ID] = true
		if !explicit && !hiddenLandingInb[inb.ID] {
			defaultOrderKeys = append(defaultOrderKeys, key)
		}
	}

	// Prebuild only authorized external nodes; skip reading/parsing unneeded external subs.
	selectedSources := make(map[uint]bool)
	if explicit {
		for _, key := range overrides.SelectedKeys {
			var id uint
			var idx int
			if n, err := fmt.Sscanf(key, "ext:%d:%d", &id, &idx); err == nil && n == 2 {
				selectedSources[id] = true
			}
		}
	}
	if !explicit || len(selectedSources) > 0 {
		var extSubs []store.ExternalSub
		q := rdb.Where("enabled = ?", true).Order("id asc")
		if explicit {
			sourceIDs := make([]uint, 0, len(selectedSources))
			for id := range selectedSources {
				sourceIDs = append(sourceIDs, id)
			}
			q = q.Where("id IN ?", sourceIDs)
		}
		_ = q.Find(&extSubs).Error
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
	emittedInbID := make(map[uint]bool, len(inbounds))
	if explicit {
		for _, key := range overrides.SelectedKeys {
			if ir, ok := irByKey[key]; ok {
				out = append(out, ir)
				if strings.HasPrefix(key, "inb:") {
					var id uint
					if _, err := fmt.Sscanf(key, "inb:%d", &id); err == nil {
						emittedInbID[id] = true
					}
				}
			}
		}
	} else {
		for _, key := range defaultOrderKeys {
			if ir, ok := irByKey[key]; ok {
				out = append(out, ir)
				if strings.HasPrefix(key, "inb:") {
					var id uint
					if _, err := fmt.Sscanf(key, "inb:%d", &id); err == nil {
						emittedInbID[id] = true
					}
				}
			}
		}
	}

	// Emit client-side dialer-proxy / detour synthesized nodes (Clash/Mihomo dialer-proxy & sing-box detour).
	// Strictly require Plan authorization on transit (and landing) inbound so unauthorized chains are never leaked.
	for _, ch := range chains {
		if !strings.EqualFold(ch.DeliveryMode, "client_dialer") {
			continue
		}
		if !authorizedInbIDs[ch.TransitInboundID] || !emittedInbID[ch.TransitInboundID] {
			continue
		}
		transitIR, ok := irByInbID[ch.TransitInboundID]
		if !ok {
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
			if !authorizedInbIDs[ch.LandingInboundID] {
				continue
			}
			landingIR, ok := irByInbID[ch.LandingInboundID]
			if !ok {
				continue
			}
			landingIR.ID = fmt.Sprintf("chain-%d", ch.ID)
			landingIR.Name = ch.Name
			landingIR.DialerProxy = transitIR.Name
			out = append(out, landingIR)
		}
	}

	return out
}

func inboundToNodeIR(srv store.Node, inb store.Inbound, user *store.User) sub.ProxyNodeIR {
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

func resolveUserTemplateConfig(ctx context.Context, st *store.Store, user *store.User, format sub.ClientFormat, queryFmt, userAgent string) ([]sub.GroupSpec, string, string, []sub.CustomRuleProvider) {
	// Priority chain:
	// 1. User's own PreferredTemplateID (for Clash)
	// 2. Plan's per-client ClientTemplatesJSON[family]
	// 3. Plan's DefaultTemplateID
	// 4. System's earliest template of matching family -> fallback earliest template
	family := "clash"
	qLow := strings.ToLower(strings.TrimSpace(queryFmt))
	uaLow := strings.ToLower(userAgent)
	switch {
	case qLow == "loon" || strings.Contains(uaLow, "loon"):
		family = "loon"
	case qLow == "qx" || qLow == "quantumultx" || strings.Contains(uaLow, "quantumult"):
		family = "quantumultx"
	case format == sub.FormatSingBox:
		family = "singbox"
	case format == sub.FormatSurge:
		family = "surge"
	}

	rdb := st.ReadDB().WithContext(ctx)
	var tpl store.SubTemplate
	var err error
	hasTpl := false
	if user.PreferredTemplateID > 0 {
		var pref store.SubTemplate
		if perr := rdb.First(&pref, user.PreferredTemplateID).Error; perr == nil {
			prefFam := strings.ToLower(strings.TrimSpace(pref.ClientFamily))
			if prefFam == "" || prefFam == family {
				tpl = pref
				hasTpl = true
			}
		}
	}

	if !hasTpl {
		var tplID uint
		if strings.TrimSpace(user.Plan.ClientTemplatesJSON) != "" {
			var perClient map[string]uint
			if uerr := json.Unmarshal([]byte(user.Plan.ClientTemplatesJSON), &perClient); uerr == nil {
				if id := perClient[family]; id > 0 {
					tplID = id
				}
			}
		}
		if tplID == 0 {
			tplID = user.Plan.DefaultTemplateID
		}
		if tplID > 0 {
			err = rdb.First(&tpl, tplID).Error
		} else {
			err = rdb.Where("client_family = ?", family).Order("id asc").First(&tpl).Error
			if err != nil {
				err = rdb.Order("id asc").First(&tpl).Error
			}
		}
		if err != nil {
			return nil, sub.RuleSourceMetaCubeX, sub.MirrorFastlyJSDelivr, nil
		}
	}
	var groups []sub.GroupSpec
	_ = json.Unmarshal([]byte(tpl.GroupsSpecJSON), &groups)
	var customRules []sub.CustomRuleProvider
	_ = json.Unmarshal([]byte(tpl.CustomRulesJSON), &customRules)
	ruleSource := tpl.RuleSource
	if ruleSource == "" {
		ruleSource = sub.RuleSourceMetaCubeX
	}
	cdnMirror := tpl.CDNMirror
	if cdnMirror == "" {
		cdnMirror = sub.MirrorFastlyJSDelivr
	}
	return groups, ruleSource, cdnMirror, customRules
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

// Unused time reference safeguard for future expiry calculations.
var _ = time.UTC
