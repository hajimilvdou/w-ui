package sub

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Upstream GitHub high-star continuously-maintained rule-set identifiers.
const (
	RuleSourceMetaCubeX    = "metacubex_official" // MetaCubeX/meta-rules-dat (.mrs / .srs)
	RuleSourceLoyalsoldier = "loyalsoldier"       // Loyalsoldier/clash-rules + MetaCubeX .srs
	RuleSourceBlackmatrix7 = "blackmatrix7"       // blackmatrix7/ios_rule_script + MetaCubeX .srs
)

// CDN mirror modes for accelerating GitHub raw rule-set downloads in mainland China.
const (
	MirrorFastlyJSDelivr = "fastly_jsdelivr" // https://fastly.jsdelivr.net/gh/{owner}/{repo}@{branch}/{path}
	MirrorGitHubRaw      = "github_raw"      // https://raw.githubusercontent.com/{owner}/{repo}/{branch}/{path}
)

// CustomRuleProvider allows admins to attach any third-party GitHub/remote rule-provider URL.
type CustomRuleProvider struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	Behavior    string `json:"behavior"`     // domain | ipcidr | classical
	Format      string `json:"format"`       // mrs | yaml | text | srs | json | binary | source
	TargetGroup string `json:"target_group"` // DIRECT | REJECT | primary group | custom group name
	Interval    int    `json:"interval,omitempty"`
}

// RuleSourceInfo describes an officially curated upstream GitHub rule-set ecosystem for the UI catalog.
type RuleSourceInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Repo        string `json:"repo"`
	RepoURL     string `json:"repo_url"`
	SingBoxRepo string `json:"singbox_repo"`
	FormatLabel string `json:"format_label"`
	UpdateFreq  string `json:"update_freq"`
	Description string `json:"description"`
	RuleCount   int    `json:"rule_count"`
}

// UpstreamRuleSources returns the catalog of high-star continuously updated GitHub rule-set projects.
func UpstreamRuleSources() []RuleSourceInfo {
	return []RuleSourceInfo{
		{
			ID:          RuleSourceMetaCubeX,
			Name:        "MetaCubeX 官方二进制规则集（推荐）",
			Repo:        "MetaCubeX/meta-rules-dat",
			RepoURL:     "https://github.com/MetaCubeX/meta-rules-dat",
			SingBoxRepo: "MetaCubeX/meta-rules-dat (@sing .srs)",
			FormatLabel: "Mihomo .mrs / sing-box .srs / Surge .list",
			UpdateFreq:  "GitHub Actions 每日自动构建",
			Description: "Mihomo、sing-box 与 Surge 统一推荐的官方规则库，体积小、零解析卡顿；覆盖广告拦截、CN 细分直连（Apple/Microsoft/Steam/Google CN）、AI（OpenAI/Claude/Gemini）、流媒体、Telegram 与兜底分流。",
			RuleCount:   18,
		},
		{
			ID:          RuleSourceBlackmatrix7,
			Name:        "blackmatrix7/ios_rule_script 精细分流（已归档）",
			Repo:        "blackmatrix7/ios_rule_script",
			RepoURL:     "https://github.com/blackmatrix7/ios_rule_script",
			SingBoxRepo: "MetaCubeX/meta-rules-dat (@sing .srs)",
			FormatLabel: "Clash YAML / sing-box .srs",
			UpdateFreq:  "已于 2026-11 归档只读（兼容保留）",
			Description: "历史高星细粒度分流规则库（OpenAI / Claude / Gemini / Netflix / Disney+ / YouTube / Spotify / Telegram / ChinaMax）；上游已归档停更，仅作存量模板兼容保留，新建建议选 MetaCubeX。",
			RuleCount:   18,
		},
		{
			ID:          RuleSourceLoyalsoldier,
			Name:        "Loyalsoldier/clash-rules 经典规则集",
			Repo:        "Loyalsoldier/clash-rules",
			RepoURL:     "https://github.com/Loyalsoldier/clash-rules",
			SingBoxRepo: "MetaCubeX/meta-rules-dat (@sing .srs)",
			FormatLabel: "Clash YAML / sing-box .srs",
			UpdateFreq:  "每日自动更新 (release 分支)",
			Description: "经典国内外 YAML 精准分流（reject / private / apple / icloud / google / proxy / direct / gfw / telegramcidr / cncidr / lancidr）；未独立拆分 AI/流媒体，低内存设备建议选 MetaCubeX 二进制规则。",
			RuleCount:   12,
		},
	}
}

type clashRuleProviderSpec struct {
	Key            string
	Behavior       string // domain | ipcidr | classical
	Format         string // mrs | yaml
	Owner          string
	Repo           string
	Branch         string
	Path           string
	DirectURL      string // Optional override for custom providers
	Role           string // reject | direct | ai | streaming | telegram | proxy | custom
	CustomDest     string // Used when Role == "custom"
	NoResolve      bool
	Interval       int
	BlockQUICAfter bool // 在国内直连域名段结束后插入非 CN 的 QUIC 拦截规则
}

type singRuleSetSpec struct {
	Tag            string
	Owner          string
	Repo           string
	Branch         string
	Path           string
	Role           string // reject | direct | ai | streaming | telegram | proxy
	NoResolve      bool
	BlockQUICAfter bool
	ResolveBefore  bool // 在该 IP 规则集前触发一次路由 resolve，避免未知域名跳过 geoip-cn
}

// ValidateCDNMirror 校验自定义 GitHub 镜像前缀：仅允许内置预设或不含凭据/查询串的 HTTPS 前缀。
func ValidateCDNMirror(mirror string) error {
	m := strings.TrimSpace(mirror)
	if m == "" || m == MirrorFastlyJSDelivr || m == MirrorGitHubRaw {
		return nil
	}
	if strings.IndexFunc(m, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("规则集加速镜像地址不能包含空白或控制字符")
	}
	u, err := url.Parse(m)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("自定义规则集加速镜像必须是有效的 HTTPS 前缀且不能包含凭据或查询参数")
	}
	return nil
}

// buildMirrorURL transforms (owner, repo, branch, path) using the user's chosen GitHub CDN mirror.
func buildMirrorURL(mirror, owner, repo, branch, filePath string) string {
	filePath = strings.TrimLeft(filePath, "/")
	m := strings.TrimSpace(mirror)
	switch {
	case m == "" || m == MirrorFastlyJSDelivr:
		return fmt.Sprintf("https://fastly.jsdelivr.net/gh/%s/%s@%s/%s", owner, repo, branch, filePath)
	case m == MirrorGitHubRaw:
		return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s", owner, repo, branch, filePath)
	default:
		// Custom GitHub proxy prefix e.g. https://gh-proxy.com/ or https://mirror.example.com/
		raw := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s", owner, repo, branch, filePath)
		return strings.TrimRight(m, "/") + "/" + raw
	}
}

// --- 短缩写不能命中其他英文单词内部，例如 main 中的 ai；中文可紧贴缩写 ---
var roleGroups = map[string]*regexp.Regexp{
	"ai":        regexp.MustCompile(`(?i)(^|[^a-z])ai($|[^a-z])|openai|gpt|claude|gemini`),
	"streaming": regexp.MustCompile(`(?i)流媒体|media|netflix|youtube|视频`),
	"telegram":  regexp.MustCompile(`(?i)telegram|电报|(^|[^a-z])tg($|[^a-z])`),
}

func resolveRoleTarget(role, customDest string, groups []GroupSpec) string {
	primary := "节点选择"
	if len(groups) > 0 && strings.TrimSpace(groups[0].Name) != "" {
		primary = groups[0].Name
	}
	switch role {
	case "reject":
		return "REJECT"
	case "direct":
		return "DIRECT"
	case "custom":
		if strings.TrimSpace(customDest) != "" {
			return strings.TrimSpace(customDest)
		}
	}
	if pattern := roleGroups[role]; pattern != nil {
		for _, g := range groups {
			if !g.Hidden && pattern.MatchString(g.Name) {
				return g.Name
			}
		}
	}
	return primary
}

func clashProvidersForSource(source string, custom []CustomRuleProvider) []clashRuleProviderSpec {
	var list []clashRuleProviderSpec
	switch strings.ToLower(strings.TrimSpace(source)) {
	case RuleSourceLoyalsoldier:
		// --- 先匹配广告与国内/私网直连域名，再拦截海外 QUIC 与代理域名，最后用 CN IP 兜底 ---
		list = []clashRuleProviderSpec{
			{Key: "ls_reject", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "reject.txt", Role: "reject"},
			{Key: "ls_private", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "private.txt", Role: "direct"},
			{Key: "ls_lancidr", Behavior: "ipcidr", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "lancidr.txt", Role: "direct", NoResolve: true},
			{Key: "ls_icloud", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "icloud.txt", Role: "direct"},
			{Key: "ls_apple", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "apple.txt", Role: "direct"},
			{Key: "ls_direct", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "direct.txt", Role: "direct", BlockQUICAfter: true},
			{Key: "ls_telegramcidr", Behavior: "ipcidr", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "telegramcidr.txt", Role: "telegram", NoResolve: true},
			{Key: "ls_google", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "google.txt", Role: "proxy"},
			{Key: "ls_proxy", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "proxy.txt", Role: "proxy"},
			{Key: "ls_gfw", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "gfw.txt", Role: "proxy"},
			{Key: "ls_tld_not_cn", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "tld-not-cn.txt", Role: "proxy"},
			{Key: "ls_cncidr", Behavior: "ipcidr", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "cncidr.txt", Role: "direct"},
		}

	case RuleSourceBlackmatrix7:
		// --- 按上游目录说明补齐域名分片、经典规则及 Netflix IP 分片 ---
		list = []clashRuleProviderSpec{
			{Key: "bm7_ads", Behavior: "domain", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/AdvertisingLite/AdvertisingLite_Domain.yaml", Role: "reject"},
			{Key: "bm7_ads_classical", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/AdvertisingLite/AdvertisingLite.yaml", Role: "reject"},
			{Key: "bm7_apple_domain", Behavior: "domain", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Apple/Apple_Domain.yaml", Role: "direct"},
			{Key: "bm7_apple", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Apple/Apple.yaml", Role: "direct"},
			{Key: "bm7_cn_domain", Behavior: "domain", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/ChinaMax/ChinaMax_Domain.yaml", Role: "direct"},
			{Key: "bm7_cn_classical", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/ChinaMax/ChinaMax.yaml", Role: "direct", BlockQUICAfter: true},
			{Key: "bm7_openai", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/OpenAI/OpenAI.yaml", Role: "ai"},
			{Key: "bm7_claude", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Claude/Claude.yaml", Role: "ai"},
			{Key: "bm7_gemini", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Gemini/Gemini.yaml", Role: "ai"},
			{Key: "bm7_netflix", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Netflix/Netflix.yaml", Role: "streaming"},
			{Key: "bm7_netflix_ip", Behavior: "ipcidr", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Netflix/Netflix_IP.yaml", Role: "streaming", NoResolve: true},
			{Key: "bm7_disney", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Disney/Disney.yaml", Role: "streaming"},
			{Key: "bm7_youtube", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/YouTube/YouTube.yaml", Role: "streaming"},
			{Key: "bm7_spotify", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Spotify/Spotify.yaml", Role: "streaming"},
			{Key: "bm7_telegram", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Telegram/Telegram.yaml", Role: "telegram"},
			{Key: "bm7_github", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/GitHub/GitHub.yaml", Role: "proxy"},
			{Key: "bm7_google", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Google/Google.yaml", Role: "proxy"},
			{Key: "bm7_cn_ip", Behavior: "ipcidr", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/ChinaMax/ChinaMax_IP.yaml", Role: "direct"},
		}

	default: // RuleSourceMetaCubeX (official .mrs binary)
		// --- 顺序：广告/私网 -> CN 细分与国内域名(直连，放行国内 QUIC) -> 海外 QUIC 拦截 -> 专用/海外域名 -> 末尾 CN IP 兜底 ---
		list = []clashRuleProviderSpec{
			{Key: "mcx_ads", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/category-ads-all.mrs", Role: "reject"},
			{Key: "mcx_private_domain", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/private.mrs", Role: "direct"},
			{Key: "mcx_private_ip", Behavior: "ipcidr", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geoip/private.mrs", Role: "direct", NoResolve: true},
			{Key: "mcx_apple_cn", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/apple-cn.mrs", Role: "direct"},
			{Key: "mcx_microsoft_cn", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/microsoft@cn.mrs", Role: "direct"},
			{Key: "mcx_steam_cn", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/steam@cn.mrs", Role: "direct"},
			{Key: "mcx_google_cn", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/google-cn.mrs", Role: "direct"},
			{Key: "mcx_cn_domain", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/cn.mrs", Role: "direct", BlockQUICAfter: true},
			{Key: "mcx_ai", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/category-ai-!cn.mrs", Role: "ai"},
			{Key: "mcx_youtube", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/youtube.mrs", Role: "streaming"},
			{Key: "mcx_netflix", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/netflix.mrs", Role: "streaming"},
			{Key: "mcx_disney", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/disney.mrs", Role: "streaming"},
			{Key: "mcx_telegram_domain", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/telegram.mrs", Role: "telegram"},
			{Key: "mcx_telegram_ip", Behavior: "ipcidr", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geoip/telegram.mrs", Role: "telegram", NoResolve: true},
			{Key: "mcx_github", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/github.mrs", Role: "proxy"},
			{Key: "mcx_google", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/google.mrs", Role: "proxy"},
			{Key: "mcx_geolocation_noncn", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/geolocation-!cn.mrs", Role: "proxy"},
			{Key: "mcx_cn_ip", Behavior: "ipcidr", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geoip/cn.mrs", Role: "direct"},
		}
	}

	// --- 保留内置键，为同名自定义规则单独分配缓存路径和匹配标识 ---
	if len(custom) > 0 {
		used := make(map[string]int, len(list)+len(custom))
		for _, rp := range list {
			used[rp.Key] = 1
		}
		customList := make([]clashRuleProviderSpec, 0, len(custom))
		for _, c := range custom {
			customList = append(customList, clashRuleProviderSpec{
				Key:        claimUnique(used, c.Name, "%s_%d"),
				Behavior:   c.Behavior,
				Format:     c.Format,
				DirectURL:  c.URL,
				Role:       "custom",
				CustomDest: c.TargetGroup,
				NoResolve:  c.Behavior == "ipcidr",
				Interval:   c.Interval,
			})
		}
		list = append(customList, list...)
	}
	return list
}

func singBoxRuleSets() []singRuleSetSpec {
	// --- geoip-cn 必须置于 geosite-noncn 之后，避免海外域名在命中域名规则前提前触发 IP 解析 ---
	return []singRuleSetSpec{
		{Tag: "geosite-ads", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/category-ads-all.srs", Role: "reject"},
		{Tag: "geosite-private", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/private.srs", Role: "direct"},
		{Tag: "geoip-private", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geoip/private.srs", Role: "direct"},
		{Tag: "geosite-apple-cn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/apple-cn.srs", Role: "direct"},
		{Tag: "geosite-microsoft-cn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/microsoft@cn.srs", Role: "direct"},
		{Tag: "geosite-steam-cn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/steam@cn.srs", Role: "direct"},
		{Tag: "geosite-google-cn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/google-cn.srs", Role: "direct"},
		{Tag: "geosite-cn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/cn.srs", Role: "direct", BlockQUICAfter: true},
		{Tag: "geosite-ai", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/category-ai-!cn.srs", Role: "ai"},
		{Tag: "geosite-youtube", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/youtube.srs", Role: "streaming"},
		{Tag: "geosite-netflix", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/netflix.srs", Role: "streaming"},
		{Tag: "geosite-disney", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/disney.srs", Role: "streaming"},
		{Tag: "geosite-telegram", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/telegram.srs", Role: "telegram"},
		{Tag: "geoip-telegram", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geoip/telegram.srs", Role: "telegram"},
		{Tag: "geosite-github", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/github.srs", Role: "proxy"},
		{Tag: "geosite-google", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/google.srs", Role: "proxy"},
		{Tag: "geosite-noncn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/geolocation-!cn.srs", Role: "proxy"},
		{Tag: "geoip-cn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geoip/cn.srs", Role: "direct", ResolveBefore: true},
	}
}

type surgeRuleSetSpec struct {
	Owner          string
	Repo           string
	Branch         string
	Path           string
	Role           string // reject | direct | ai | streaming | telegram | proxy
	DomainSet      bool   // true 时输出 DOMAIN-SET（纯域名表），false 时输出 RULE-SET
	NoResolve      bool
	BlockQUICAfter bool
}

// surgeRuleSets 默认使用每日持续构建的 MetaCubeX 规则集（轻量组合 + Surge 内置 GEOIP,CN）；
// 仅在模板显式指定 blackmatrix7 时保留历史只读归档源以兼容旧配置。
func surgeRuleSets(source string) []surgeRuleSetSpec {
	if strings.EqualFold(strings.TrimSpace(source), RuleSourceBlackmatrix7) {
		// --- 按 blackmatrix7/ios_rule_script 上游目录结构配对 DOMAIN-SET 与 RULE-SET，移除不存在的 ChinaMax_IP.list ---
		return []surgeRuleSetSpec{
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/AdvertisingLite/AdvertisingLite_Domain.list", Role: "reject", DomainSet: true},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/AdvertisingLite/AdvertisingLite.list", Role: "reject"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Lan/Lan.list", Role: "direct", NoResolve: true},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Apple/Apple_Domain.list", Role: "direct", DomainSet: true},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Apple/Apple.list", Role: "direct"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/ChinaMax/ChinaMax_Domain.list", Role: "direct", DomainSet: true, BlockQUICAfter: true},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/OpenAI/OpenAI.list", Role: "ai"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Claude/Claude.list", Role: "ai"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Gemini/Gemini.list", Role: "ai"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Netflix/Netflix.list", Role: "streaming"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Disney/Disney.list", Role: "streaming"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/YouTube/YouTube.list", Role: "streaming"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Spotify/Spotify.list", Role: "streaming"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Telegram/Telegram.list", Role: "telegram"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/GitHub/GitHub.list", Role: "proxy"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Google/Google.list", Role: "proxy"},
			{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/ChinaMax/ChinaMax.list", Role: "direct"},
		}
	}
	return []surgeRuleSetSpec{
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/category-ads-all.list", Role: "reject"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/private.list", Role: "direct"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geoip/classical/private.list", Role: "direct", NoResolve: true},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/apple-cn.list", Role: "direct"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/microsoft@cn.list", Role: "direct"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/steam@cn.list", Role: "direct"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/google-cn.list", Role: "direct", BlockQUICAfter: true},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/category-ai-!cn.list", Role: "ai"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/youtube.list", Role: "streaming"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/netflix.list", Role: "streaming"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/disney.list", Role: "streaming"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/telegram.list", Role: "telegram"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geoip/classical/telegram.list", Role: "telegram", NoResolve: true},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/github.list", Role: "proxy"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/google.list", Role: "proxy"},
		{Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/classical/geolocation-!cn.list", Role: "proxy"},
	}
}

func sanitizeRuleKey(raw, fallback string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}
