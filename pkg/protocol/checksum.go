package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

// RequireSHA256 normalizes raw into a lowercase 64-character SHA-256 hex digest.
func RequireSHA256(raw string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	digest, err := hex.DecodeString(value)
	if err != nil || len(digest) != sha256.Size {
		return "", errors.New("网络更新包需要有效的 SHA-256 校验值")
	}
	return value, nil
}
