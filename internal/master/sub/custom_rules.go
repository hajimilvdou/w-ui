package sub

import (
	"fmt"
	"net/url"
	"path"
	"strings"
	"unicode"
)

// --- 只检查地址和格式，不下载规则。错误不包含可能带凭据的地址 ---
func (rule CustomRuleProvider) normalize(index int) (CustomRuleProvider, error) {
	rule.URL = strings.TrimSpace(rule.URL)
	u, err := url.Parse(rule.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		strings.IndexFunc(rule.URL, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return CustomRuleProvider{}, fmt.Errorf("第 %d 条自定义规则需要不含凭据的有效 HTTP 或 HTTPS 地址", index+1)
	}
	rule.Name = sanitizeRuleKey(rule.Name, fmt.Sprintf("custom_%d", index+1))
	rule.Format = strings.ToLower(strings.TrimSpace(rule.Format))
	// --- 旧版编辑器会把带查询参数的地址标成 yaml，按实际路径后缀纠正 ---
	if rule.Format == "" || rule.Format == "yaml" {
		switch strings.ToLower(path.Ext(u.Path)) {
		case ".srs":
			rule.Format = "binary"
		case ".json":
			rule.Format = "source"
		case ".mrs":
			rule.Format = "mrs"
		case ".txt", ".list":
			rule.Format = "text"
		default:
			rule.Format = "yaml"
		}
	}
	switch rule.Format {
	case "srs", "binary":
		rule.Format = "binary"
	case "json", "source":
		rule.Format = "source"
	case "yml", "yaml", "mrs", "text":
		if rule.Format == "yml" {
			rule.Format = "yaml"
		}
		defaultBehavior := "classical"
		if rule.Format == "mrs" {
			defaultBehavior = "domain"
		}
		rule.Behavior = firstNonEmpty(strings.ToLower(strings.TrimSpace(rule.Behavior)), defaultBehavior)
		switch rule.Behavior {
		case "domain", "ipcidr":
		case "classical":
			if rule.Format == "mrs" {
				return CustomRuleProvider{}, fmt.Errorf("第 %d 条自定义规则使用 MRS 格式时，匹配类型只能是 domain 或 ipcidr", index+1)
			}
		default:
			return CustomRuleProvider{}, fmt.Errorf("第 %d 条自定义规则的匹配类型无效", index+1)
		}
	default:
		return CustomRuleProvider{}, fmt.Errorf("第 %d 条自定义规则的文件格式无效", index+1)
	}
	return rule, nil
}

// ValidateCustomRules 检查模板中的规则，保持原始存储内容不变。
func ValidateCustomRules(rules []CustomRuleProvider) error {
	for i, rule := range rules {
		if _, err := rule.normalize(i); err != nil {
			return err
		}
	}
	return nil
}

func (opts RenderOptions) compatibleRules() ([]CustomRuleProvider, error) {
	var result []CustomRuleProvider
	for i, raw := range opts.CustomRules {
		rule, err := raw.normalize(i)
		if err != nil {
			return nil, err
		}
		singBox := rule.Format == "source" || rule.Format == "binary"
		if singBox == (opts.Format == FormatSingBox) {
			result = append(result, rule)
		}
	}
	return result, nil
}
