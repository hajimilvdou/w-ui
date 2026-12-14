package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errUniqueObject = errors.New("请求必须是单个 JSON 对象，且顶层字段不能重复")

// UnmarshalUniqueObject 解码单个 JSON 对象，同一顶层字段只能提交一次。
// 嵌套值由各自的业务类型解析，保留整数精度和显式 null 的语义。
func UnmarshalUniqueObject(raw []byte, dst any) error {
	seen := make(map[string]struct{})
	if dstMap, ok := dst.(*map[string]json.RawMessage); ok && dstMap != nil {
		out := make(map[string]json.RawMessage)
		if !validObjectFields(raw, func(name string, value json.RawMessage) bool {
			key := foldFieldKey(name)
			if _, exists := seen[key]; exists {
				return false
			}
			seen[key] = struct{}{}
			out[name] = bytes.Clone(value)
			return true
		}) {
			return errUniqueObject
		}
		*dstMap = out
		return nil
	}
	if !validObjectFields(raw, func(name string, _ json.RawMessage) bool {
		key := foldFieldKey(name)
		if _, exists := seen[key]; exists {
			return false
		}
		seen[key] = struct{}{}
		return true
	}) {
		return errUniqueObject
	}
	if _, ok := dst.(*struct{}); ok {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func foldFieldKey(name string) string {
	return strings.Map(foldFieldRune, name)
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

// --- 单遍消费完整 JSON 对象并确认结束符与 EOF，覆盖 UTF-8、重复键与转义字段名 ---
func validObjectFields(raw []byte, accept func(string, json.RawMessage) bool) bool {
	if !utf8.Valid(raw) {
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
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}
