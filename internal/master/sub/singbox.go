package sub

import (
	"encoding/json"
	"fmt"
	"strings"

	"w-ui/pkg/protocol"
)

func renderSingBoxJSON(nodes []ProxyNodeIR, opts RenderOptions) ([]byte, error) {
	hardened := !opts.DisableHardenedSecurity
	blockQUIC := !opts.DisableBlockQUIC

	prepared, names := prepareDisplayNodes(nodes, opts)
	nodeOutbounds := make([]map[string]any, 0, len(prepared)+4)
	logicalNodes := make([]ProxyNodeIR, 0, len(prepared))

	for _, node := range prepared {
		if !FormatSingBox.supportsNode(&node) {
			continue
		}
		endpoints, needFB := names.expand(node)
		if len(endpoints) == 0 {
			continue
		}
		logicalNodes = append(logicalNodes, node)

		if needFB {
			members := make([]string, 0, len(endpoints))
			for _, ep := range endpoints {
				nodeOutbounds = append(nodeOutbounds, buildSingBoxOutbound(ep, hardened))
				members = append(members, ep.Name)
			}
			// Sing-box urltest fallback group preserving V4/V6 priority.
			nodeOutbounds = append(nodeOutbounds, map[string]any{
				"type":      "urltest",
				"tag":       node.Name,
				"outbounds": members,
				"url":       "https://cp.cloudflare.com/generate_204",
				"interval":  "1m",
				"tolerance": 200,
			})
		} else if len(endpoints) == 1 {
			nodeOutbounds = append(nodeOutbounds, buildSingBoxOutbound(endpoints[0], hardened))
		}
	}

	compiled, err := names.compileGroups(opts, logicalNodes)
	if err != nil {
		return nil, err
	}
	groups := compiled.groups

	groupOutbounds := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		if len(g.Proxies) == 0 {
			continue
		}
		members := g.Proxies
		if strings.EqualFold(strings.TrimSpace(g.Type), "url-test") {
			intervalStr := "5m"
			if g.Interval > 0 {
				intervalStr = fmt.Sprintf("%ds", g.Interval)
			}
			tol := g.Tolerance
			if tol <= 0 {
				tol = 50
			}
			groupOutbounds = append(groupOutbounds, map[string]any{
				"type":      "urltest",
				"tag":       g.Name,
				"outbounds": members,
				"url":       firstNonEmpty(g.URL, "https://cp.cloudflare.com/generate_204"),
				"interval":  intervalStr,
				"tolerance": tol,
			})
		} else {
			groupOutbounds = append(groupOutbounds, map[string]any{
				"type":      "selector",
				"tag":       g.Name,
				"outbounds": members,
				"default":   members[0],
			})
		}
	}

	primaryGroup := groups[0].Name
	allOutbounds := make([]map[string]any, 0, len(groupOutbounds)+len(nodeOutbounds)+1)
	allOutbounds = append(allOutbounds, groupOutbounds...)
	allOutbounds = append(allOutbounds,
		map[string]any{"type": "direct", "tag": "direct"},
	)
	allOutbounds = append(allOutbounds, nodeOutbounds...)

	// Modern sing-box 1.12+/1.14 remote binary .srs rule_set (MetaCubeX/meta-rules-dat@sing).
	sbSets := singBoxRuleSets()
	ruleSets := make([]map[string]any, 0, len(sbSets)+len(opts.CustomRules))
	routeRules := make([]map[string]any, 0, len(sbSets)+len(opts.CustomRules)+6)
	if hardened {
		routeRules = append(routeRules, map[string]any{"action": "sniff"})
	}
	routeRules = append(routeRules, map[string]any{"protocol": "dns", "action": "hijack-dns"})
	if hardened {
		routeRules = append(routeRules, map[string]any{"ip_is_private": true, "outbound": "direct"})
	}
	appendSingBoxRoute := func(tag, target string) {
		if target == "REJECT" {
			routeRules = append(routeRules, map[string]any{
				"rule_set": tag,
				"action":   "reject",
			})
			return
		}
		if target == "DIRECT" || target == "direct" {
			target = "direct"
		}
		routeRules = append(routeRules, map[string]any{
			"rule_set": tag,
			"outbound": target,
		})
	}
	// --- 保留嗅探、DNS 和私网保护规则的顺序，之后先匹配自定义规则，再按国内直连 -> 海外 QUIC 拦截 -> 海外代理 -> CN IP 兜底 ---
	addSet := func(tag, format, source, target string, seconds int) {
		interval := "1d"
		if seconds > 0 {
			interval = fmt.Sprintf("%ds", seconds)
		}
		ruleSets = append(ruleSets, map[string]any{
			"tag":             tag,
			"type":            "remote",
			"format":          format,
			"url":             source,
			"download_detour": primaryGroup,
			"update_interval": interval,
		})
		appendSingBoxRoute(tag, target)
	}
	if len(opts.CustomRules) > 0 {
		used := make(map[string]int, len(sbSets)+len(opts.CustomRules))
		for _, rs := range sbSets {
			used[rs.Tag] = 1
		}
		for _, cr := range opts.CustomRules {
			name := claimUnique(used, cr.Name, "%s_%d")
			addSet(name, cr.Format, cr.URL, compiled.target("custom", cr.TargetGroup), cr.Interval)
		}
	}
	quicEmitted := !blockQUIC
	for _, rs := range sbSets {
		if hardened && rs.ResolveBefore {
			// --- sing-box 1.12+ 的 CIDR 规则集不会自动触发域名解析；在已知海外域名规则之后插入 resolve 使未知国内域名可命中 geoip-cn ---
			routeRules = append(routeRules, map[string]any{"action": "resolve"})
		}
		source := buildMirrorURL(opts.CDNMirror, rs.Owner, rs.Repo, rs.Branch, rs.Path)
		addSet(rs.Tag, "binary", source, compiled.target(rs.Role, ""), 0)
		if !quicEmitted && rs.BlockQUICAfter {
			routeRules = append(routeRules, map[string]any{"protocol": "quic", "action": "reject"})
			quicEmitted = true
		}
	}
	if !quicEmitted {
		routeRules = append(routeRules, map[string]any{"protocol": "quic", "action": "reject"})
	}

	routeDoc := map[string]any{
		"rule_set":              ruleSets,
		"rules":                 routeRules,
		"final":                 primaryGroup,
		"auto_detect_interface": true,
	}
	doc := map[string]any{
		"log":       map[string]any{"level": "warn"},
		"outbounds": allOutbounds,
		"route":     routeDoc,
		"experimental": map[string]any{
			"cache_file": map[string]any{
				"enabled": true,
			},
		},
	}
	if hardened {
		// --- sing-box 1.12+/1.14 规范：显式 type/server DNS + action: reject + route.default_domain_resolver ---
		routeDoc["default_domain_resolver"] = "dns-direct"
		doc["dns"] = map[string]any{
			"servers": []map[string]any{
				{
					"tag":         "dns-remote",
					"type":        "https",
					"server":      "1.1.1.1",
					"server_port": 443,
					"path":        "/dns-query",
					"detour":      primaryGroup,
				},
				{
					"tag":         "dns-direct",
					"type":        "https",
					"server":      "223.5.5.5",
					"server_port": 443,
					"path":        "/dns-query",
				},
			},
			"rules": []map[string]any{
				{"rule_set": "geosite-ads", "action": "reject"},
				{
					"rule_set": []string{
						"geosite-private",
						"geosite-apple-cn",
						"geosite-microsoft-cn",
						"geosite-steam-cn",
						"geosite-google-cn",
						"geosite-cn",
					},
					"server": "dns-direct",
				},
			},
			"final":             "dns-remote",
			"independent_cache": true,
		}
	}
	return json.MarshalIndent(doc, "", "  ")
}

func buildSingBoxOutbound(n ProxyNodeIR, hardened bool) map[string]any {
	pType := strings.ToLower(n.Protocol)
	if pType == "ss2022" || pType == "ss" || pType == "shadowsocks" {
		pType = "shadowsocks"
	}
	if pType == "socks5" {
		pType = "socks"
	}
	ob := map[string]any{
		"type":        pType,
		"tag":         n.Name,
		"server":      n.Server,
		"server_port": n.Port,
	}
	if n.DialerProxy != "" {
		ob["detour"] = n.DialerProxy
	}
	if ds := singBoxDomainStrategy(n.EntryIPMode); ds != "" && n.Server != n.ServerIPv4 && n.Server != n.ServerIPv6 {
		if hardened {
			ob["domain_resolver"] = map[string]any{
				"server":   "dns-direct",
				"strategy": ds,
			}
		} else {
			ob["domain_strategy"] = ds
		}
	}
	switch pType {
	case "vless", "vmess", "trojan", "shadowsocks", "socks", "hysteria2":
		if n.DisableUDP {
			ob["network"] = "tcp"
		}
	}
	switch pType {
	case "anytls":
		ob["password"] = n.Password
		ob["idle_session_check_interval"] = "30s"
		ob["idle_session_timeout"] = "30s"
		ob["min_idle_session"] = 0
		alpn := n.ALPN
		if len(alpn) == 0 {
			alpn = []string{"h2", "http/1.1"}
		}
		tlsObj := map[string]any{
			"enabled":     true,
			"server_name": n.SNI,
			"insecure":    n.SkipCertVerify,
			"alpn":        alpn,
			"utls":        map[string]any{"enabled": true, "fingerprint": firstNonEmpty(n.Fingerprint, "chrome")},
		}
		ob["tls"] = tlsObj

	case "vless":
		ob["uuid"] = n.UUID
		if n.Flow != "" {
			ob["flow"] = n.Flow
		}
		if tr := buildSingBoxTransport(n); tr != nil {
			ob["transport"] = tr
		}
		if tlsObj := buildSingBoxTLS(n); tlsObj != nil {
			ob["tls"] = tlsObj
		}

	case "trojan":
		ob["password"] = n.Password
		if tr := buildSingBoxTransport(n); tr != nil {
			ob["transport"] = tr
		}
		if tlsObj := buildSingBoxTLS(n); tlsObj != nil {
			ob["tls"] = tlsObj
		}

	case "vmess":
		ob["uuid"] = n.UUID
		ob["security"] = firstNonEmpty(n.Security, "auto")
		ob["alter_id"] = n.AlterID
		if tr := buildSingBoxTransport(n); tr != nil {
			ob["transport"] = tr
		}
		if tlsObj := buildSingBoxTLS(n); tlsObj != nil {
			ob["tls"] = tlsObj
		}

	case "hysteria2":
		ob["password"] = n.Password
		if n.PortHopRange != "" {
			ob["server_ports"] = []string{strings.ReplaceAll(n.PortHopRange, "-", ":")}
			delete(ob, "server_port")
		}
		if n.ObfsPassword != "" {
			ob["obfs"] = map[string]any{
				"type":     firstNonEmpty(n.Obfs, "salamander"),
				"password": n.ObfsPassword,
			}
		}
		if n.UpMbps > 0 {
			ob["up_mbps"] = n.UpMbps
		}
		if n.DownMbps > 0 {
			ob["down_mbps"] = n.DownMbps
		}
		ob["tls"] = map[string]any{"enabled": true, "server_name": n.SNI, "insecure": n.SkipCertVerify}

	case "shadowsocks":
		ob["method"] = n.Method
		ob["password"] = n.Password

	case "socks":
		ob["version"] = "5"
		if n.Username != "" {
			ob["username"] = n.Username
		}
		if n.Password != "" {
			ob["password"] = n.Password
		}

	case "http":
		if n.Username != "" {
			ob["username"] = n.Username
		}
		if n.Password != "" {
			ob["password"] = n.Password
		}
		if n.TLS {
			ob["tls"] = map[string]any{"enabled": true, "insecure": n.SkipCertVerify}
		}
	}
	return ob
}

func buildSingBoxTLS(n ProxyNodeIR) map[string]any {
	if !n.TLS && n.RealityPubKey == "" {
		return nil
	}
	tlsObj := map[string]any{
		"enabled":     true,
		"server_name": n.SNI,
		"utls":        map[string]any{"enabled": true, "fingerprint": firstNonEmpty(n.Fingerprint, "chrome")},
	}
	if n.RealityPubKey != "" {
		tlsObj["reality"] = map[string]any{"enabled": true, "public_key": n.RealityPubKey, "short_id": n.RealityShortID}
	} else if n.SkipCertVerify {
		tlsObj["insecure"] = true
	}
	return tlsObj
}

func buildSingBoxTransport(n ProxyNodeIR) map[string]any {
	switch strings.ToLower(n.Network) {
	case "ws":
		tr := map[string]any{"type": "ws", "path": firstNonEmpty(n.Path, "/")}
		if n.Host != "" {
			tr["headers"] = map[string]any{"Host": n.Host}
		}
		return tr
	case "httpupgrade":
		tr := map[string]any{"type": "httpupgrade", "path": firstNonEmpty(n.Path, "/")}
		if n.Host != "" {
			tr["host"] = n.Host
		}
		return tr
	case "grpc":
		return map[string]any{
			"type":         "grpc",
			"service_name": firstNonEmpty(n.ServiceName, strings.TrimPrefix(n.Path, "/")),
		}
	default:
		return nil
	}
}

func singBoxDomainStrategy(mode protocol.IPStackMode) string {
	switch mode {
	case protocol.IPModeV4Only:
		return "ipv4_only"
	case protocol.IPModeV6Only:
		return "ipv6_only"
	case protocol.IPModeDualPreferV6:
		return "prefer_ipv6"
	case protocol.IPModeDualPreferV4:
		return "prefer_ipv4"
	default:
		return ""
	}
}
