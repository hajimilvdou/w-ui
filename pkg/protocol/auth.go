package protocol

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	HeaderNodeID    = "X-Node-ID"
	HeaderTimestamp = "X-Timestamp"
	HeaderSignature = "X-Signature"

	// MaxClockSkew limits HMAC replay window for WSS handshake headers.
	MaxClockSkew = 60 * time.Second
)

var (
	ErrInvalidTimestamp = errors.New("invalid or expired request timestamp")
	ErrInvalidSignature = errors.New("invalid node hmac signature")
)

// RegisterRequest is sent once during agent installation with a one-time install token.
type RegisterRequest struct {
	InstallToken string `json:"install_token"`
	Hostname     string `json:"hostname"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	PublicIPv4   string `json:"public_ipv4,omitempty"`
	PublicIPv6   string `json:"public_ipv6,omitempty"`
	HasIPv4      bool   `json:"has_ipv4"`
	HasIPv6      bool   `json:"has_ipv6"`
	CountryCode  string `json:"country_code,omitempty"`
	AgentVersion string `json:"agent_version"`
}

// RegisterResponse returns the persistent node identity and secret (install token is immediately invalidated).
type RegisterResponse struct {
	NodeID     uint   `json:"node_id"`
	NodeSecret string `json:"node_secret"`
}

// RegistrationLimit 是注册请求和凭据回复各自的最大字节数。
const RegistrationLimit = 64 << 10

// ReadRegistration 完整校验一次注册报文。允许新增字段，身份字段不能重复或为 null。
func ReadRegistration[T RegisterRequest | RegisterResponse](r io.Reader, dst *T) error {
	data, err := io.ReadAll(io.LimitReader(r, RegistrationLimit+1))
	if err != nil {
		return err
	}
	if len(data) > RegistrationLimit {
		return errors.New("注册报文过大")
	}
	// --- 与 encoding/json 的字段匹配规则一致，大小写变化也视为同一字段 ---
	seen := make(map[string]bool, 3)
	if !utf8.Valid(data) || !validObjectFields(data, func(name string, value json.RawMessage) bool {
		for _, key := range []string{"install_token", "node_id", "node_secret"} {
			if strings.EqualFold(name, key) {
				if seen[key] || bytes.Equal(value, []byte("null")) {
					return false
				}
				seen[key] = true
				break
			}
		}
		return true
	}) {
		return errors.New("注册报文格式错误")
	}
	var decoded T
	if err := json.Unmarshal(data, &decoded); err != nil {
		return errors.New("注册字段类型错误")
	}
	*dst = decoded
	return nil
}

// SignHandshake computes HMAC-SHA256(secret, "nodeID:timestamp") encoded as lowercase hex.
func SignHandshake(nodeID uint, timestamp int64, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d:%d", nodeID, timestamp)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyHandshake validates replay window and constant-time HMAC signature.
func VerifyHandshake(nodeID uint, timestampStr, signature, secret string, now time.Time) error {
	ts, err := strconv.ParseInt(timestampStr, 10, 64)
	if err != nil {
		return ErrInvalidTimestamp
	}
	diff := now.UTC().Sub(time.Unix(ts, 0).UTC())
	if diff < -MaxClockSkew || diff > MaxClockSkew {
		return ErrInvalidTimestamp
	}

	expected := SignHandshake(nodeID, ts, secret)
	if !hmac.Equal([]byte(expected), []byte(signature)) {
		return ErrInvalidSignature
	}
	return nil
}

// GenerateSecureToken returns a URL-safe high-entropy lowercase hex token of byteLen*2 chars.
// Passing byteLen=16 produces a 32-char token (128 bits entropy) for /s/<token> or random paths.
func GenerateSecureToken(byteLen int) (string, error) {
	if byteLen < 8 {
		byteLen = 16
	}
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// HashToken returns SHA-256 hex digest for storing high-entropy tokens/secrets at rest.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// DeriveSS2022UserKey deterministically derives a valid standard-base64 SS2022 per-user key
// (16 bytes for aes-128-gcm, 32 bytes for aes-256-gcm and chacha20-poly1305) from the user's UUID.
func DeriveSS2022UserKey(userUUID, method string) string {
	sum := sha256.Sum256([]byte("w-ui-ss2022:" + strings.TrimSpace(userUUID)))
	low := strings.ToLower(method)
	if strings.Contains(low, "256") || strings.Contains(low, "chacha20") {
		return base64.StdEncoding.EncodeToString(sum[:32])
	}
	return base64.StdEncoding.EncodeToString(sum[:16])
}

// DeriveProxyPassword deterministically derives a clean 20-char URL-safe password for
// per-user authenticated SOCKS5, HTTP, and classic Shadowsocks AEAD inbounds.
func DeriveProxyPassword(userUUID string) string {
	sum := sha256.Sum256([]byte("w-ui-proxy-pass:" + strings.TrimSpace(userUUID)))
	return hex.EncodeToString(sum[:10])
}
