package sub

import (
	"encoding/json"
	"fmt"
	"strings"

	"w-ui/pkg/protocol"
)

func renderSingBoxJSON(nodes []ProxyNodeIR, opts RenderOptions) ([]byte, error) {
	prepared := prepareDisplayNodes(nodes, opts.AppendMultLabel, nil)
	nodeOutbounds := make([]map[string]any, 0, len(prepared)+4)
	logicalNodes := make([]ProxyNodeIR, 0, len(prepared))

	for _, node := range prepared {
		endpoints, needFB := node.ExpandDualStackEntry()
		if len(endpoints) == 0 {
			continue
		}
		logicalNodes = append(logicalNodes, node)

		if needFB {
			members := make([]string, 0, len(endpoints))
			for _, ep := range endpoints {
				nodeOutbounds = append(nodeOutbounds, buildSingBoxOutbound(ep))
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
			nodeOutbounds = append(nodeOutbounds, buildSingBoxOutbound(endpoints[0]))
		}
	}

	groups := opts.Groups
	if len(groups) == 0 {
		groups = []GroupSpec{
			{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"自动选择", "DIRECT"}},
			{Name: "自动选择", Type: "url-test", IncludeAll: true, URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
		}
	}

	groupOutbounds := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		matched := matchGroupNodes(g, logicalNodes)
		seen := make(map[string]bool, len(g.Proxies)+len(matched))
		members := make([]string, 0, len(g.Proxies)+len(matched))
		addMember := func(tag string) {
			if tag == "" || seen[tag] {
				return
			}
			seen[tag] = true
			members = append(members, tag)
		}
		for _, fixed := range g.Proxies {
			if strings.EqualFold(fixed, "DIRECT") {
				addMember("direct")
			} else if strings.EqualFold(fixed, "REJECT") {
				// sing-box 1.11+ removed legacy "block" outbound; reject is handled as a route action.
				continue
			} else {
				addMember(fixed)
			}
		}
		for _, m := range matched {
			addMember(m.Name)
		}
		if len(members) == 0 {
			addMember("direct")
		}
		if g.Type == "url-test" {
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

	// Modern sing-box remote binary .srs rule_set (MetaCubeX/meta-rules-dat@sing, daily auto-updated).
	hardened := !opts.DisableHardenedSecurity
	blockQUIC := !opts.DisableBlockQUIC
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
	if blockQUIC {
		routeRules = append(routeRules, map[string]any{"protocol": "quic", "action": "reject"})
	}
	appendSingBoxRoute := func(tag, target string) {
		if strings.EqualFold(target, "REJECT") {
			routeRules = append(routeRules, map[string]any{
				"rule_set": tag,
				"action":   "reject",
			})
			return
		}
		if strings.EqualFold(target, "DIRECT") {
			target = "direct"
		}
		routeRules = append(routeRules, map[string]any{
			"rule_set": tag,
			"outbound": target,
		})
	}
	for _, rs := range sbSets {
		ruleSets = append(ruleSets, map[string]any{
			"tag":             rs.Tag,
			"type":            "remote",
			"format":          "binary",
			"url":             buildMirrorURL(opts.CDNMirror, rs.Owner, rs.Repo, rs.Branch, rs.Path),
			"download_detour": primaryGroup,
			"update_interval": "1d",
		})
		dest := resolveRoleTarget(rs.Role, "", groups)
		appendSingBoxRoute(rs.Tag, dest)
	}
	for i, cr := range opts.CustomRules {
		name := sanitizeRuleKey(cr.Name, fmt.Sprintf("custom_%d", i+1))
		u := strings.TrimSpace(cr.URL)
		if name == "" || u == "" {
			continue
		}
		lowURL := strings.ToLower(u)
		lowFmt := strings.ToLower(strings.TrimSpace(cr.Format))
		sbFmt := ""
		switch {
		case lowFmt == "binary" || lowFmt == "srs" || strings.HasSuffix(lowURL, ".srs"):
			sbFmt = "binary"
		case lowFmt == "source" || lowFmt == "json" || strings.HasSuffix(lowURL, ".json"):
			sbFmt = "source"
		default:
			// Skip Clash-only yaml/mrs providers that sing-box cannot parse as rule_set.
			continue
		}
		ruleSets = append(ruleSets, map[string]any{
			"tag":             name,
			"type":            "remote",
			"format":          sbFmt,
			"url":             u,
			"download_detour": primaryGroup,
			"update_interval": "1d",
		})
		dest := firstNonEmpty(strings.TrimSpace(cr.TargetGroup), primaryGroup)
		appendSingBoxRoute(name, dest)
	}

	doc := map[string]any{
		"log":       map[string]any{"level": "warn"},
		"outbounds": allOutbounds,
		"route": map[string]any{
			"rule_set":              ruleSets,
			"rules":                 routeRules,
			"final":                 primaryGroup,
			"auto_detect_interface": true,
		},
	}
	if hardened {
		doc["dns"] = map[string]any{
			"servers": []map[string]any{
				{
					"tag":     "dns-remote",
					"address": "https://1.1.1.1/dns-query",
					"detour":  primaryGroup,
				},
				{
					"tag":     "dns-direct",
					"address": "https://223.5.5.5/dns-query",
					"detour":  "direct",
				},
				{
					"tag":     "dns-block",
					"address": "rcode://refused",
				},
			},
			"rules": []map[string]any{
				{"outbound": "any", "server": "dns-direct"},
				{"rule_set": "geosite-ads", "server": "dns-block"},
				{"rule_set": []string{"geosite-private", "geosite-cn", "geosite-apple-cn"}, "server": "dns-direct"},
			},
			"final":             "dns-remote",
			"independent_cache": true,
		}
	}
	return json.MarshalIndent(doc, "", "  ")
}

func buildSingBoxOutbound(n ProxyNodeIR) map[string]any {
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
		ob["domain_strategy"] = ds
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
