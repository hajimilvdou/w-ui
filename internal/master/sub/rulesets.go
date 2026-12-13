package sub

import (
	"fmt"
	"regexp"
	"strings"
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
	Format      string `json:"format"`       // mrs | yaml | text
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
			FormatLabel: "Mihomo .mrs / sing-box .srs",
			UpdateFreq:  "GitHub Actions 每日自动构建",
			Description: "Mihomo 与 sing-box 官方二进制规则库，体积极小、零解析卡顿；覆盖广告拦截、AI 全家桶 (OpenAI/Claude/Gemini)、流媒体、Telegram、GitHub、国内直连。",
			RuleCount:   15,
		},
		{
			ID:          RuleSourceBlackmatrix7,
			Name:        "blackmatrix7/ios_rule_script 精细分流",
			Repo:        "blackmatrix7/ios_rule_script",
			RepoURL:     "https://github.com/blackmatrix7/ios_rule_script",
			SingBoxRepo: "MetaCubeX/meta-rules-dat (@sing .srs)",
			FormatLabel: "Clash YAML / sing-box .srs",
			UpdateFreq:  "高频持续维护",
			Description: "高星全场景细粒度分流规则库，独立拆分 OpenAI / Claude / Gemini / Netflix / Disney+ / YouTube / Spotify / Telegram / ChinaMax。",
			RuleCount:   14,
		},
		{
			ID:          RuleSourceLoyalsoldier,
			Name:        "Loyalsoldier/clash-rules 经典规则集",
			Repo:        "Loyalsoldier/clash-rules",
			RepoURL:     "https://github.com/Loyalsoldier/clash-rules",
			SingBoxRepo: "MetaCubeX/meta-rules-dat (@sing .srs)",
			FormatLabel: "Clash YAML / sing-box .srs",
			UpdateFreq:  "每日自动更新 (release 分支)",
			Description: "久经考验的国内外经典精准分流（reject / private / apple / icloud / google / proxy / direct / gfw / telegramcidr / cncidr / lancidr）。",
			RuleCount:   12,
		},
	}
}

type clashRuleProviderSpec struct {
	Key        string
	Behavior   string // domain | ipcidr | classical
	Format     string // mrs | yaml
	Owner      string
	Repo       string
	Branch     string
	Path       string
	DirectURL  string // Optional override for custom providers
	Role       string // reject | direct | ai | streaming | telegram | proxy | custom
	CustomDest string // Used when Role == "custom"
	NoResolve  bool
	Interval   int
}

type singRuleSetSpec struct {
	Tag       string
	Owner     string
	Repo      string
	Branch    string
	Path      string
	Role      string // reject | direct | ai | streaming | telegram | proxy
	NoResolve bool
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
			if pattern.MatchString(g.Name) {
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
		list = []clashRuleProviderSpec{
			{Key: "ls_reject", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "reject.txt", Role: "reject"},
			{Key: "ls_private", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "private.txt", Role: "direct"},
			{Key: "ls_lancidr", Behavior: "ipcidr", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "lancidr.txt", Role: "direct", NoResolve: true},
			{Key: "ls_icloud", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "icloud.txt", Role: "direct"},
			{Key: "ls_apple", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "apple.txt", Role: "direct"},
			{Key: "ls_google", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "google.txt", Role: "proxy"},
			{Key: "ls_telegramcidr", Behavior: "ipcidr", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "telegramcidr.txt", Role: "telegram", NoResolve: true},
			{Key: "ls_proxy", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "proxy.txt", Role: "proxy"},
			{Key: "ls_gfw", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "gfw.txt", Role: "proxy"},
			{Key: "ls_tld_not_cn", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "tld-not-cn.txt", Role: "proxy"},
			{Key: "ls_direct", Behavior: "domain", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "direct.txt", Role: "direct"},
			{Key: "ls_cncidr", Behavior: "ipcidr", Format: "yaml", Owner: "Loyalsoldier", Repo: "clash-rules", Branch: "release", Path: "cncidr.txt", Role: "direct", NoResolve: true},
		}

	case RuleSourceBlackmatrix7:
		list = []clashRuleProviderSpec{
			{Key: "bm7_ads", Behavior: "domain", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/AdvertisingLite/AdvertisingLite_Domain.yaml", Role: "reject"},
			{Key: "bm7_openai", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/OpenAI/OpenAI.yaml", Role: "ai"},
			{Key: "bm7_claude", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Claude/Claude.yaml", Role: "ai"},
			{Key: "bm7_gemini", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Gemini/Gemini.yaml", Role: "ai"},
			{Key: "bm7_netflix", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Netflix/Netflix.yaml", Role: "streaming"},
			{Key: "bm7_disney", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Disney/Disney.yaml", Role: "streaming"},
			{Key: "bm7_youtube", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/YouTube/YouTube.yaml", Role: "streaming"},
			{Key: "bm7_spotify", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Spotify/Spotify.yaml", Role: "streaming"},
			{Key: "bm7_telegram", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Telegram/Telegram.yaml", Role: "telegram"},
			{Key: "bm7_github", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/GitHub/GitHub.yaml", Role: "proxy"},
			{Key: "bm7_google", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Google/Google.yaml", Role: "proxy"},
			{Key: "bm7_apple", Behavior: "classical", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/Apple/Apple.yaml", Role: "direct"},
			{Key: "bm7_cn_domain", Behavior: "domain", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/ChinaMax/ChinaMax_Domain.yaml", Role: "direct"},
			{Key: "bm7_cn_ip", Behavior: "ipcidr", Format: "yaml", Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Clash/ChinaMax/ChinaMax_IP.yaml", Role: "direct", NoResolve: true},
		}

	default: // RuleSourceMetaCubeX (official .mrs binary)
		list = []clashRuleProviderSpec{
			{Key: "mcx_ads", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/category-ads-all.mrs", Role: "reject"},
			{Key: "mcx_private_domain", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/private.mrs", Role: "direct"},
			{Key: "mcx_private_ip", Behavior: "ipcidr", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geoip/private.mrs", Role: "direct", NoResolve: true},
			{Key: "mcx_ai", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/category-ai-!cn.mrs", Role: "ai"},
			{Key: "mcx_youtube", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/youtube.mrs", Role: "streaming"},
			{Key: "mcx_netflix", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/netflix.mrs", Role: "streaming"},
			{Key: "mcx_disney", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/disney.mrs", Role: "streaming"},
			{Key: "mcx_telegram_domain", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/telegram.mrs", Role: "telegram"},
			{Key: "mcx_telegram_ip", Behavior: "ipcidr", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geoip/telegram.mrs", Role: "telegram", NoResolve: true},
			{Key: "mcx_github", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/github.mrs", Role: "proxy"},
			{Key: "mcx_google", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/google.mrs", Role: "proxy"},
			{Key: "mcx_apple_cn", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/apple-cn.mrs", Role: "direct"},
			{Key: "mcx_cn_domain", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/cn.mrs", Role: "direct"},
			{Key: "mcx_cn_ip", Behavior: "ipcidr", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geoip/cn.mrs", Role: "direct", NoResolve: true},
			{Key: "mcx_geolocation_noncn", Behavior: "domain", Format: "mrs", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "meta", Path: "geo/geosite/geolocation-!cn.mrs", Role: "proxy"},
		}
	}

	// Prepend any admin-attached custom remote GitHub rule providers so they take priority.
	if len(custom) > 0 {
		customList := make([]clashRuleProviderSpec, 0, len(custom))
		for i, c := range custom {
			u := strings.TrimSpace(c.URL)
			if u == "" {
				continue
			}
			key := sanitizeRuleKey(c.Name, fmt.Sprintf("custom_%d", i+1))
			beh := firstNonEmpty(strings.ToLower(strings.TrimSpace(c.Behavior)), "classical")
			fmtType := firstNonEmpty(strings.ToLower(strings.TrimSpace(c.Format)), "yaml")
			interval := c.Interval
			if interval <= 0 {
				interval = 86400
			}
			customList = append(customList, clashRuleProviderSpec{
				Key:        key,
				Behavior:   beh,
				Format:     fmtType,
				DirectURL:  u,
				Role:       "custom",
				CustomDest: c.TargetGroup,
				NoResolve:  beh == "ipcidr",
				Interval:   interval,
			})
		}
		list = append(customList, list...)
	}
	return list
}

func singBoxRuleSets() []singRuleSetSpec {
	return []singRuleSetSpec{
		{Tag: "geosite-ads", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/category-ads-all.srs", Role: "reject"},
		{Tag: "geosite-private", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/private.srs", Role: "direct"},
		{Tag: "geoip-private", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geoip/private.srs", Role: "direct"},
		{Tag: "geosite-ai", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/category-ai-!cn.srs", Role: "ai"},
		{Tag: "geosite-youtube", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/youtube.srs", Role: "streaming"},
		{Tag: "geosite-netflix", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/netflix.srs", Role: "streaming"},
		{Tag: "geosite-disney", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/disney.srs", Role: "streaming"},
		{Tag: "geosite-telegram", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/telegram.srs", Role: "telegram"},
		{Tag: "geoip-telegram", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geoip/telegram.srs", Role: "telegram"},
		{Tag: "geosite-github", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/github.srs", Role: "proxy"},
		{Tag: "geosite-google", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/google.srs", Role: "proxy"},
		{Tag: "geosite-apple-cn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/apple-cn.srs", Role: "direct"},
		{Tag: "geosite-cn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/cn.srs", Role: "direct"},
		{Tag: "geoip-cn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geoip/cn.srs", Role: "direct"},
		{Tag: "geosite-noncn", Owner: "MetaCubeX", Repo: "meta-rules-dat", Branch: "sing", Path: "geo/geosite/geolocation-!cn.srs", Role: "proxy"},
	}
}

type surgeRuleSetSpec struct {
	Owner     string
	Repo      string
	Branch    string
	Path      string
	Role      string // reject | direct | ai | streaming | telegram | proxy
	NoResolve bool
}

// surgeRuleSets returns continuously-updated blackmatrix7/ios_rule_script Surge .list URLs.
func surgeRuleSets() []surgeRuleSetSpec {
	return []surgeRuleSetSpec{
		{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/AdvertisingLite/AdvertisingLite.list", Role: "reject"},
		{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Lan/Lan.list", Role: "direct", NoResolve: true},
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
		{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/Apple/Apple.list", Role: "direct"},
		{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/ChinaMax/ChinaMax_Domain.list", Role: "direct"},
		{Owner: "blackmatrix7", Repo: "ios_rule_script", Branch: "master", Path: "rule/Surge/ChinaMax/ChinaMax_IP.list", Role: "direct", NoResolve: true},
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
