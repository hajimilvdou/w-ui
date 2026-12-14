package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// UnmarshalUniqueObject 解码单个 JSON 对象，同一顶层字段只能提交一次。
// 嵌套值由各自的业务类型解析，保留整数精度和显式 null 的语义。
func UnmarshalUniqueObject(raw []byte, dst any) error {
	seen := make(map[string]struct{})
	if !utf8.Valid(raw) || !validObjectFields(raw, func(name string, _ json.RawMessage) bool {
		key := strings.Map(foldFieldRune, name)
		if _, exists := seen[key]; exists {
			return false
		}
		seen[key] = struct{}{}
		return true
	}) {
		return errors.New("请求必须是单个 JSON 对象，且顶层字段不能重复")
	}
	return json.Unmarshal(raw, dst)
}

// --- 按 encoding/json 的大小写匹配规则归一化，非 ASCII 字符也取同一折叠组的最小值 ---
func foldFieldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if 'a' <= r && r <= 'z' {
			return r - 'a' + 'A'
		}
		return r
	}
	for {
		next := unicode.SimpleFold(r)
		if next <= r {
			return next
		}
		r = next
	}
}

// --- 先检查报文完整性，再按出现顺序逐项校验，保留重复键和转义后的真实字段名 ---
func validObjectFields(raw []byte, accept func(string, json.RawMessage) bool) bool {
	if !json.Valid(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return false
	}
	var value json.RawMessage
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || dec.Decode(&value) != nil || !accept(name, value) {
			return false
		}
	}
	return true
}
