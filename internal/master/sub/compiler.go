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

func (format ClientFormat) usesGroups() bool {
	return format == FormatClash || format == FormatSingBox || format == FormatSurge
}

// Render compiles unified ProxyNodeIR items + visual GroupSpecs into deterministic Clash/Mihomo YAML,
// Surge .conf, sing-box JSON, or Base64 share URI output.
func Render(nodes []ProxyNodeIR, opts RenderOptions) (contentType string, body []byte, err error) {
	// --- 默认策略组与模板策略组同样参与名称分配 ---
	if opts.Format.usesGroups() && len(opts.Groups) == 0 {
		opts.Groups = []GroupSpec{
			{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"自动选择", "DIRECT"}},
			{Name: "自动选择", Type: "url-test", IncludeAll: true, URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
		}
	}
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
		out := renderBase64URIs(nodes, opts, nil)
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

// --- 单次渲染共享同一张名称表，优先保留策略组，其次是逻辑节点，最后是双栈端点 ---
type displayNames map[string]int

func (used displayNames) claim(name string) string {
	final := name
	if count := used[name]; count > 0 {
		for k := count + 1; ; k++ {
			final = fmt.Sprintf("%s (%d)", name, k)
			if used[final] == 0 {
				used[name] = k
				break
			}
		}
	}
	used[final] = 1
	return final
}

func (used displayNames) expand(node ProxyNodeIR) ([]ProxyNodeIR, bool) {
	endpoints, fallback := node.ExpandDualStackEntry()
	if fallback {
		for i := range endpoints {
			endpoints[i].Name = used.claim(endpoints[i].Name)
		}
	}
	return endpoints, fallback
}

func prepareDisplayNodes(nodes []ProxyNodeIR, opts RenderOptions) ([]ProxyNodeIR, displayNames) {
	var supported func(string) bool
	used := make(displayNames, len(nodes)+len(opts.Groups))
	if opts.Format.usesGroups() {
		used["DIRECT"], used["REJECT"] = 1, 1
		if opts.Format == FormatSingBox {
			used["direct"] = 1
		}
		for _, group := range opts.Groups {
			name := group.Name
			if opts.Format == FormatSurge {
				name = sanitizeSurgeName(name)
			}
			used[name] = 1
		}
	}
	if opts.Format == FormatSurge {
		supported = isSurgeSupportedProtocol
	}
	out := make([]ProxyNodeIR, len(nodes))

	for i, raw := range nodes {
		n := raw
		cand := displayNodeName(raw, opts.AppendMultLabel)
		if opts.Format == FormatSurge {
			cand = sanitizeSurgeName(cand)
		}
		if cand == "" {
			cand = fmt.Sprintf("node-%d", i+1)
		}
		n.Name = used.claim(cand)
		out[i] = n
	}

	return resolveDialers(nodes, out, supported), used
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
