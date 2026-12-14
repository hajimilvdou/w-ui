package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

func templateValidationFormat(clientFamily string) sub.ClientFormat {
	switch strings.ToLower(strings.TrimSpace(clientFamily)) {
	case "singbox", "sing-box", "sfa", "sfi", "sfm", "sft", "json":
		return sub.FormatSingBox
	case "surge", "surge5", "conf":
		return sub.FormatSurge
	default:
		return sub.FormatClash
	}
}

// --- 保存、预览、订阅读取共用入口。按目标格式校验策略组，解码失败时不返回已填充的部分列表 ---
func decodeTemplateContent(groups, rules []byte, format sub.ClientFormat) (sub.RenderOptions, error) {
	var opts sub.RenderOptions
	if len(groups) > 0 {
		if err := json.Unmarshal(groups, &opts.Groups); err != nil || opts.Groups == nil {
			return sub.RenderOptions{}, errors.New("策略组必须是有效的 JSON 数组")
		}
		if err := sub.ValidateGroupsForFormat(opts.Groups, format); err != nil {
			return sub.RenderOptions{}, err
		}
	}
	if len(rules) > 0 {
		if err := json.Unmarshal(rules, &opts.CustomRules); err != nil || opts.CustomRules == nil {
			return sub.RenderOptions{}, errors.New("自定义规则必须是有效的 JSON 数组")
		}
		if err := sub.ValidateCustomRules(opts.CustomRules); err != nil {
			return sub.RenderOptions{}, err
		}
	}
	return opts, nil
}

func readTemplateFields(r *http.Request) (store.SubTemplate, []string, error) {
	tpl := store.SubTemplate{UserVisible: true}
	fields, err := decodeEditFields(r, map[string]any{
		"Name": &tpl.Name, "ClientFamily": &tpl.ClientFamily, "UserVisible": &tpl.UserVisible,
		"RuleSource": &tpl.RuleSource, "CDNMirror": &tpl.CDNMirror, "RawOverrideBody": &tpl.RawOverrideBody,
		"GroupsSpecJSON": &tpl.GroupsSpecJSON, "CustomRulesJSON": &tpl.CustomRulesJSON,
	})
	if err != nil {
		return tpl, nil, err
	}
	tpl.Name = strings.TrimSpace(tpl.Name)
	if (r.Method == http.MethodPost || slices.Contains(fields, "Name")) && tpl.Name == "" {
		return tpl, nil, errors.New("模板名称不能为空")
	}
	if tpl.GroupsSpecJSON == "" {
		tpl.GroupsSpecJSON = "[]"
	}
	if tpl.CustomRulesJSON == "" {
		tpl.CustomRulesJSON = "[]"
	}
	if err := sub.ValidateCDNMirror(tpl.CDNMirror); err != nil {
		return tpl, nil, err
	}
	// --- 仅校验，不重新编码，保留其他版本添加的字段；PUT 未携带 ClientFamily 时先校验规则与 JSON 结构，组名校验在事务内按实际 ClientFamily 执行 ---
	if r.Method == http.MethodPut && !slices.Contains(fields, "ClientFamily") {
		if slices.Contains(fields, "GroupsSpecJSON") {
			var parsed []sub.GroupSpec
			if err := json.Unmarshal([]byte(tpl.GroupsSpecJSON), &parsed); err != nil || parsed == nil {
				return tpl, nil, errors.New("策略组必须是有效的 JSON 数组")
			}
		}
		_, err = decodeTemplateContent(nil, []byte(tpl.CustomRulesJSON), sub.FormatClash)
		return tpl, fields, err
	}
	_, err = decodeTemplateContent([]byte(tpl.GroupsSpecJSON), []byte(tpl.CustomRulesJSON), templateValidationFormat(tpl.ClientFamily))
	return tpl, fields, err
}
