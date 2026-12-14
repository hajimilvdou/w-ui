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

// --- 保存、预览、订阅读取共用入口。解码失败时不返回已填充的部分列表 ---
func decodeTemplateContent(groups, rules []byte) (sub.RenderOptions, error) {
	var opts sub.RenderOptions
	if len(groups) > 0 {
		if err := json.Unmarshal(groups, &opts.Groups); err != nil || opts.Groups == nil {
			return sub.RenderOptions{}, errors.New("策略组必须是有效的 JSON 数组")
		}
		if err := sub.ValidateGroups(opts.Groups); err != nil {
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
	// --- 仅校验，不重新编码，保留其他版本添加的字段 ---
	_, err = decodeTemplateContent([]byte(tpl.GroupsSpecJSON), []byte(tpl.CustomRulesJSON))
	return tpl, fields, err
}
