package protocol

import (
	"bytes"
	"encoding/json"
)

// --- 先检查报文完整性，再按出现顺序逐项校验，保留重复键和转义后的真实字段名 ---
func validObjectFields(raw []byte, accept func(string, json.RawMessage) bool) bool {
	if !json.Valid(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return false
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		var value json.RawMessage
		if err != nil || !ok || dec.Decode(&value) != nil || !accept(name, value) {
			return false
		}
	}
	return true
}
