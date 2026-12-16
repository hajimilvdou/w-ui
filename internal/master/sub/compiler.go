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
	Hidden        bool     `json:"-"` // 编译器生成的内部组（如自动组的仅代理副本），不持久化到模板 JSON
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

func (opts RenderOptions) groupSpecs() []GroupSpec {
	if len(opts.Groups) == 0 {
		return []GroupSpec{
			{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"自动选择", "DIRECT"}},
			{Name: "自动选择", Type: "url-test", IncludeAll: true, URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
		}
	}
	return opts.Groups
}

// Render 将统一节点和策略组编译为对应客户端的订阅内容。
func Render(nodes []ProxyNodeIR, opts RenderOptions) (contentType string, body []byte, err error) {
	if opts.Format == FormatClash || opts.Format == FormatSingBox {
		opts.CustomRules, err = opts.compatibleRules()
		if err != nil {
			return "", nil, err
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

// isExactBuiltinAction 判断模板固定成员或规则目标是否为明确的内置策略动作（仅认精确关键字，避免旧模板手写 Direct 静默变成直连）。
func isExactBuiltinAction(format ClientFormat, name string) bool {
	name = strings.TrimSpace(name)
	if name == "DIRECT" || name == "REJECT" {
		return true
	}
	return format == FormatSingBox && name == "direct"
}

// isRejectReservedName 判断是否为各格式保留的拒绝类内置策略名（不区分大小写）。
// 这类名称不得通过原名映射反向绑定到真实代理节点，避免旧拒绝规则升级后变成代理转发。
func isRejectReservedName(format ClientFormat, name string) bool {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "REJECT":
		return true
	case "REJECT-DROP":
		return format == FormatClash || format == FormatSurge
	case "REJECT-TINYGIF", "REJECT-NO-DROP":
		return format == FormatSurge
	}
	return false
}

// isReservedPolicyName 统一各格式不可被真实节点或自定义策略组占用的内置保留名（不区分大小写）。
func isReservedPolicyName(format ClientFormat, name string) bool {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "DIRECT", "REJECT":
		return true
	case "REJECT-DROP":
		return format == FormatClash || format == FormatSurge
	case "COMPATIBLE", "PASS", "PASS-RULE":
		return format == FormatClash
	case "REJECT-TINYGIF", "REJECT-NO-DROP", "CELLULAR", "CELLULAR-ONLY", "HYBRID", "NO-HYBRID":
		return format == FormatSurge
	}
	return false
}

// --- 单次渲染共享同一张名称表，优先保留策略组，其次是逻辑节点，最后是双栈端点 ---
type displayNames struct {
	format    ClientFormat
	used      map[string]int
	sources   map[string]string
	endpoints []string
}

func (names displayNames) claim(name string) string {
	if names.format.usesGroups() && isReservedPolicyName(names.format, name) && names.used[name] == 0 {
		names.used[name] = 1
	}
	return claimUnique(names.used, name, "%s (%d)")
}

// --- 规则键和节点名共享序号分配逻辑，规则键还会用于本地缓存文件名 ---
func claimUnique(used map[string]int, name, pattern string) string {
	final := name
	if count := used[name]; count > 0 {
		for k := count + 1; ; k++ {
			final = fmt.Sprintf(pattern, name, k)
			if used[final] == 0 {
				used[name] = k
				break
			}
		}
	}
	used[final] = 1
	return final
}

func (names *displayNames) expand(node ProxyNodeIR) ([]ProxyNodeIR, bool) {
	endpoints, fallback := node.ExpandDualStackEntry()
	if fallback {
		for i := range endpoints {
			endpoints[i].Name = names.claim(endpoints[i].Name)
			names.endpoints = append(names.endpoints, endpoints[i].Name)
		}
	}
	return endpoints, fallback
}

func prepareDisplayNodes(nodes []ProxyNodeIR, opts RenderOptions) ([]ProxyNodeIR, displayNames) {
	return prepareForClient(nodes, opts, nil)
}

func prepareForClient(nodes []ProxyNodeIR, opts RenderOptions, missing func(string)) ([]ProxyNodeIR, displayNames) {
	used := make(map[string]int, len(nodes)+len(opts.Groups))
	names := displayNames{format: opts.Format, used: used}
	if opts.Format.usesGroups() {
		used["DIRECT"], used["REJECT"] = 1, 1
		if opts.Format == FormatSingBox {
			used["direct"] = 1
		}
		for _, group := range opts.groupSpecs() {
			used[opts.Format.label(group.Name)] = 1
		}
	}
	out := make([]ProxyNodeIR, len(nodes))
	cands := make([]string, len(nodes))
	reservedCand := make([]bool, len(nodes))
	for i, raw := range nodes {
		cand := opts.Format.label(displayNodeName(raw, opts.AppendMultLabel))
		if cand == "" {
			cand = fmt.Sprintf("node-%d", i+1)
		}
		cands[i] = cand
		reservedCand[i] = opts.Format.usesGroups() && isReservedPolicyName(opts.Format, cand)
	}
	// --- 第一遍先保留未改名且非保留字节点的原始名称（如原名本就叫 "香港 [×2]" 的 1x 节点优先于 2x 的 "香港"） ---
	for i, raw := range nodes {
		cand := cands[i]
		origLabel := opts.Format.label(raw.Name)
		if !reservedCand[i] && cand == origLabel && used[cand] == 0 {
			used[cand] = 1
			n := raw
			n.Name = cand
			out[i] = n
		}
	}
	// --- 紧接着保护所有带倍率标签节点的唯一非保留原名（如 3x 的 "香港 [×2]" 或 2x 的 "Direct (2)"），
	// 防止其他节点的倍率候选名（如 2x 的 "香港" → "香港 [×2]"）或后续自动编号与之碰撞 ---
	if opts.Format.usesGroups() && opts.AppendMultLabel {
		for i, raw := range nodes {
			if raw.Multiplier > 0 && raw.Multiplier != 1 {
				origLabel := opts.Format.label(raw.Name)
				if origLabel != "" && origLabel != cands[i] && !isReservedPolicyName(opts.Format, origLabel) && used[origLabel] == 0 {
					used[origLabel] = 1
				}
			}
		}
	}
	// --- 再保留带倍率标签且不与任何受保护原名冲突的候选名 ---
	for i, raw := range nodes {
		if out[i].Name != "" {
			continue
		}
		cand := cands[i]
		if !reservedCand[i] && used[cand] == 0 {
			used[cand] = 1
			n := raw
			n.Name = cand
			out[i] = n
		}
	}
	// --- 第二遍再为重名、与策略组冲突或命中内置保留字的节点分配唯一序号 ---
	for i, raw := range nodes {
		if out[i].Name == "" {
			n := raw
			n.Name = names.claim(cands[i])
			out[i] = n
		}
		if opts.Format.usesGroups() {
			origLabel := opts.Format.label(raw.Name)
			multRenamed := opts.AppendMultLabel && raw.Multiplier > 0 && raw.Multiplier != 1
			if origLabel != "" && out[i].Name != origLabel && (multRenamed || reservedCand[i]) &&
				!isExactBuiltinAction(opts.Format, origLabel) && !isRejectReservedName(opts.Format, origLabel) {
				if names.sources == nil {
					names.sources = make(map[string]string)
				}
				names.sources[out[i].Name] = origLabel
			}
		}
	}

	return resolveDialers(nodes, out, opts.Format, missing), names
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

// ValidateGroups 检查策略组名称、依赖关系和过滤条件（默认按 Clash/Mihomo 规则校验）。
func ValidateGroups(groups []GroupSpec) error {
	return ValidateGroupsForFormat(groups, FormatClash)
}

// ValidateGroupsForFormat 按目标客户端格式检查策略组保留名、去重、依赖关系、过滤条件和静态格式限制。
func ValidateGroupsForFormat(groups []GroupSpec, format ClientFormat) error {
	if !format.usesGroups() {
		format = FormatClash
	}
	order, err := groupOrder(groups, format)
	if err != nil {
		return err
	}
	for i, group := range groups {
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
	if format == FormatSingBox && len(groups) > 0 && hasStaticSingBoxLeadingReject(groups, order) {
		return fmt.Errorf("sing-box 主策略组 %q 不支持将 REJECT 排在首位，请改用路由规则拒绝或调整默认成员", strings.TrimSpace(groups[0].Name))
	}
	return nil
}

// hasStaticSingBoxLeadingReject 静态检测主策略组的首位固定成员是否为 REJECT 或同样以 REJECT 开头且无代理的子组。
func hasStaticSingBoxLeadingReject(groups []GroupSpec, order []int) bool {
	byName := make(map[string]int, len(groups))
	for i, g := range groups {
		byName[FormatSingBox.label(g.Name)] = i
	}
	leadingReject := make([]bool, len(groups))
	for _, i := range order {
		g := groups[i]
		for _, fixed := range g.Proxies {
			tok := FormatSingBox.label(fixed)
			if tok == "" {
				continue
			}
			if strings.EqualFold(tok, "REJECT") {
				leadingReject[i] = true
			} else if childIdx, ok := byName[tok]; ok && leadingReject[childIdx] {
				leadingReject[i] = true
			}
			break
		}
	}
	return leadingReject[0]
}

func matchGroupNodes(g GroupSpec, nodes []ProxyNodeIR, add func(string)) {
	if !g.IncludeAll && g.Filter == "" && g.IncludeType == "" && !g.OnlySelfHost && !g.OnlyExternal {
		return
	}
	incRe, excRe, typeRe := groupPatterns(g)

	for i := range nodes {
		n := &nodes[i]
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
		add(n.Name)
	}
}

func firstSlice(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}
