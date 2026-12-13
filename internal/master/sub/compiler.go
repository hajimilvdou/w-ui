package sub

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

// ClientFormat identifies the rendered subscription output format sniffed from User-Agent or ?t= query.
type ClientFormat string

const (
	FormatClash   ClientFormat = "clash"
	FormatSurge   ClientFormat = "surge"
	FormatSingBox ClientFormat = "singbox"
	FormatURI     ClientFormat = "base64"
)

// GroupSpec represents one visual proxy-group rule from SubTemplate.GroupsSpecJSON.
type GroupSpec struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"` // select | url-test | fallback | load-balance
	IncludeAll    bool     `json:"include_all"`
	OnlySelfHost  bool     `json:"only_self_host,omitempty"`
	OnlyExternal  bool     `json:"only_external,omitempty"`
	Filter        string   `json:"filter,omitempty"`
	ExcludeFilter string   `json:"exclude_filter,omitempty"`
	IncludeType   string   `json:"include_type,omitempty"`
	Proxies       []string `json:"proxies,omitempty"`
	URL           string   `json:"url,omitempty"`
	Interval      int      `json:"interval,omitempty"`
	Tolerance     int      `json:"tolerance,omitempty"`
}

// RenderOptions configures subscription rendering behavior.
type RenderOptions struct {
	Format                  ClientFormat
	SubURL                  string // Optional full subscription URL for Surge #!MANAGED-CONFIG header
	SkipValidCAPin          bool
	AppendMultLabel         bool
	DisableHardenedSecurity bool // When false (default), emit zero-DNS-leak encrypted DoH, sniffer, proxy-tunneled rulesets & anti-leak guards
	DisableBlockQUIC        bool // When false (default), reject UDP/443 QUIC so browsers stay inside TCP/443 encrypted proxy tunnels
	Groups                  []GroupSpec
	RuleSource              string               // metacubex_official | loyalsoldier | blackmatrix7
	CDNMirror               string               // fastly_jsdelivr | github_raw | custom mirror prefix
	CustomRules             []CustomRuleProvider // Optional extra remote rule-providers
}

// SniffClientFormat 返回订阅的输出格式，供无需查询模板的预览等入口使用。
func SniffClientFormat(queryFormat, userAgent string) ClientFormat {
	format, _ := ResolveClientTarget(queryFormat, userAgent)
	return format
}

// ResolveClientTarget 同时确定响应格式和模板类别，显式指定的格式优先于客户端标识。
func ResolveClientTarget(queryFormat, userAgent string) (ClientFormat, string) {
	q := strings.ToLower(strings.TrimSpace(queryFormat))
	var format ClientFormat
	switch q {
	case "clash", "mihomo", "stash", "yaml":
		format = FormatClash
	case "surge", "surge5", "conf":
		format = FormatSurge
	case "singbox", "sing-box", "sfa", "sfi", "sfm", "sft", "json":
		format = FormatSingBox
	case "base64", "uri", "v2ray", "shadowrocket":
		return FormatURI, ""
	}
	if format != "" {
		return format, string(format)
	}

	ua := strings.ToLower(userAgent)
	switch {
	case strings.Contains(ua, "surge"):
		format = FormatSurge
	case strings.Contains(ua, "sing-box"), strings.Contains(ua, "singbox"),
		strings.Contains(ua, "sfa"), strings.Contains(ua, "sfi"), strings.Contains(ua, "sfm"), strings.Contains(ua, "sft"):
		format = FormatSingBox
	case strings.Contains(ua, "clash"), strings.Contains(ua, "mihomo"), strings.Contains(ua, "stash"):
		format = FormatClash
	default:
		return FormatURI, ""
	}

	// --- 兼容旧版模板映射，Loon 和 Quantumult X 没有独立的文件渲染器 ---
	switch q {
	case "loon":
		return format, "loon"
	case "qx", "quantumultx":
		return format, "quantumultx"
	}
	switch {
	case strings.Contains(ua, "loon"):
		return format, "loon"
	case strings.Contains(ua, "quantumult"):
		return format, "quantumultx"
	default:
		return format, string(format)
	}
}

// IsBrowserUA detects common desktop/mobile browsers when SettingSubBlockBrowser is enabled.
func IsBrowserUA(userAgent string) bool {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	if ua == "" {
		return true
	}
	if strings.Contains(ua, "clash") || strings.Contains(ua, "mihomo") || strings.Contains(ua, "sing-box") ||
		strings.Contains(ua, "shadowrocket") || strings.Contains(ua, "surge") || strings.Contains(ua, "loon") ||
		strings.Contains(ua, "stash") || strings.Contains(ua, "v2ray") || strings.Contains(ua, "nekobox") {
		return false
	}
	return strings.Contains(ua, "mozilla/") || strings.Contains(ua, "chrome/") || strings.Contains(ua, "safari/") || strings.Contains(ua, "firefox/")
}

// Render compiles unified ProxyNodeIR items + visual GroupSpecs into deterministic Clash/Mihomo YAML,
// Surge .conf, sing-box JSON, or Base64 share URI output.
func Render(nodes []ProxyNodeIR, opts RenderOptions) (contentType string, body []byte, err error) {
	switch opts.Format {
	case FormatClash:
		out, err := renderClashYAML(nodes, opts)
		return "text/yaml; charset=utf-8", out, err
	case FormatSurge:
		out, err := renderSurgeConf(nodes, opts)
		return "text/plain; charset=utf-8", out, err
	case FormatSingBox:
		out, err := renderSingBoxJSON(nodes, opts)
		return "application/json; charset=utf-8", out, err
	default:
		out := renderBase64URIs(nodes, opts)
		return "text/plain; charset=utf-8", out, nil
	}
}

// SubscriptionUserinfoHeader formats the standard client quota header.
func SubscriptionUserinfoHeader(upBytes, downBytes, totalBytes int64, expireUnix int64) string {
	return fmt.Sprintf("upload=%d; download=%d; total=%d; expire=%d", upBytes, downBytes, totalBytes, expireUnix)
}

func displayNodeName(n ProxyNodeIR, appendMult bool) string {
	name := strings.TrimSpace(n.Name)
	if name == "" {
		name = "node"
	}
	if appendMult && n.Multiplier > 0 && n.Multiplier != 1.0 {
		name = fmt.Sprintf("%s [×%g]", name, n.Multiplier)
	}
	return name
}

// prepareDisplayNodes assigns unique display names to all nodes (avoiding fatal duplicate proxy name
// errors in Clash/sing-box/Surge) and remaps DialerProxy references to the resolved transit display name.
func prepareDisplayNodes(nodes []ProxyNodeIR, appendMult bool, sanitizeFn func(string) string) []ProxyNodeIR {
	out := make([]ProxyNodeIR, len(nodes))
	used := make(map[string]int, len(nodes))
	rawToFinal := make(map[string]string, len(nodes))

	for i, raw := range nodes {
		n := raw
		cand := displayNodeName(raw, appendMult)
		if sanitizeFn != nil {
			cand = sanitizeFn(cand)
		}
		if cand == "" {
			cand = fmt.Sprintf("node-%d", i+1)
		}
		finalName := cand
		if cnt := used[cand]; cnt > 0 {
			for k := cnt + 1; ; k++ {
				alt := fmt.Sprintf("%s (%d)", cand, k)
				if used[alt] == 0 {
					finalName = alt
					used[cand] = k
					break
				}
			}
		}
		used[finalName] = 1
		if _, exists := rawToFinal[raw.Name]; !exists {
			rawToFinal[raw.Name] = finalName
		}
		n.Name = finalName
		out[i] = n
	}

	for i := range out {
		if dp := strings.TrimSpace(out[i].DialerProxy); dp != "" {
			if mapped, ok := rawToFinal[dp]; ok {
				out[i].DialerProxy = mapped
			} else if sanitizeFn != nil {
				out[i].DialerProxy = sanitizeFn(dp)
			}
		}
	}
	return out
}

var clashRuleReplacer = strings.NewReplacer("\r", "", "\n", " ")

func safeClashRuleScalar(s string) string {
	if strings.ContainsAny(s, "\r\n") {
		s = clashRuleReplacer.Replace(s)
	}
	if strings.ContainsAny(s, ":#\"'[]{}!&*?|>%@`") {
		return yamlQuote(s)
	}
	return s
}

type cachedRegexpEntry struct {
	re *regexp.Regexp
}

const maxCachedRegexps = 512

var (
	regexpCache      sync.Map // pattern -> cachedRegexpEntry
	regexpCacheCount atomic.Int32
)

func compileCachedRegexp(pattern string) *regexp.Regexp {
	if v, ok := regexpCache.Load(pattern); ok {
		return v.(cachedRegexpEntry).re
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		re = nil
	}
	// Reset bounded cache if an adversary or admin churns >512 unique patterns.
	if regexpCacheCount.Load() >= maxCachedRegexps {
		regexpCache.Range(func(k, _ any) bool {
			regexpCache.Delete(k)
			return true
		})
		regexpCacheCount.Store(0)
	}
	if _, loaded := regexpCache.LoadOrStore(pattern, cachedRegexpEntry{re: re}); !loaded {
		regexpCacheCount.Add(1)
	}
	return re
}

// --- 校验和渲染使用相同的正则表达式，避免把编译失败当成未设置过滤条件 ---
func groupPatterns(g GroupSpec) (include, exclude, kind *regexp.Regexp) {
	if strings.TrimSpace(g.Filter) != "" {
		include = compileCachedRegexp("(?i)" + g.Filter)
	}
	if strings.TrimSpace(g.ExcludeFilter) != "" {
		exclude = compileCachedRegexp("(?i)" + g.ExcludeFilter)
	}
	if strings.TrimSpace(g.IncludeType) != "" {
		kind = compileCachedRegexp("(?i)^(" + g.IncludeType + ")$")
	}
	return
}

// ValidateGroups 检查策略组名称和过滤条件，错误只包含位置和字段名。
func ValidateGroups(groups []GroupSpec) error {
	seen := make(map[string]struct{}, len(groups))
	for i, group := range groups {
		name := strings.TrimSpace(group.Name)
		if name == "" {
			return fmt.Errorf("第 %d 个策略组缺少名称", i+1)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("第 %d 个策略组的名称重复", i+1)
		}
		seen[name] = struct{}{}
		include, exclude, kind := groupPatterns(group)
		switch {
		case include == nil && strings.TrimSpace(group.Filter) != "":
			return fmt.Errorf("第 %d 个策略组的包含表达式无效", i+1)
		case exclude == nil && strings.TrimSpace(group.ExcludeFilter) != "":
			return fmt.Errorf("第 %d 个策略组的排除表达式无效", i+1)
		case kind == nil && strings.TrimSpace(group.IncludeType) != "":
			return fmt.Errorf("第 %d 个策略组的类型表达式无效", i+1)
		}
	}
	return nil
}

func matchGroupNodes(g GroupSpec, nodes []ProxyNodeIR) []ProxyNodeIR {
	if !g.IncludeAll && g.Filter == "" && g.IncludeType == "" && !g.OnlySelfHost && !g.OnlyExternal {
		return nil
	}
	incRe, excRe, typeRe := groupPatterns(g)

	out := make([]ProxyNodeIR, 0, len(nodes))
	for _, n := range nodes {
		if g.OnlySelfHost && n.IsExternal {
			continue
		}
		if g.OnlyExternal && !n.IsExternal {
			continue
		}
		if typeRe != nil && !typeRe.MatchString(n.Protocol) {
			continue
		}
		if incRe != nil && !incRe.MatchString(n.Name) {
			continue
		}
		if excRe != nil && excRe.MatchString(n.Name) {
			continue
		}
		out = append(out, n)
	}
	return out
}

func firstSlice(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}
