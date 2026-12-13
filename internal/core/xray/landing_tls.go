package xray

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"w-ui/pkg/protocol"
)

var (
	errLandingSettings = errors.New("落地节点地址、认证或 TLS 设置无效")
	errLandingPin      = errors.New("落地节点证书指纹格式无效")
	errLandingMismatch = errors.New("落地节点叶证书指纹不匹配")
)

// --- 配置加载时一次解析，缺省或空字符串保留系统 CA 校验，错误输入禁止降级 ---
type landingPins [][sha256.Size]byte

func decodeLandingSettings(raw json.RawMessage, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		if errors.Is(err, errLandingPin) {
			return errLandingPin
		}
		return errLandingSettings
	}
	return nil
}

func (pins *landingPins) UnmarshalJSON(raw []byte) error {
	var value *string
	if *pins != nil || json.Unmarshal(raw, &value) != nil || value == nil {
		return errLandingPin
	}
	*pins = landingPins{}
	if *value == "" {
		return nil
	}
	for part := range strings.SplitSeq(*value, ",") {
		text := strings.TrimSpace(part)
		// --- 兼容 OpenSSL 的冒号格式和证书轮换期间的多枚叶证书指纹 ---
		if strings.Contains(text, ":") {
			for octet := range strings.SplitSeq(text, ":") {
				if len(octet) != 2 {
					return errLandingPin
				}
			}
			text = strings.ReplaceAll(text, ":", "")
		}
		var digest [sha256.Size]byte
		if len(text) != hex.EncodedLen(len(digest)) {
			return errLandingPin
		}
		if _, err := hex.Decode(digest[:], []byte(text)); err != nil {
			return errLandingPin
		}
		*pins = append(*pins, digest)
	}
	return nil
}

func (pins landingPins) verify(state tls.ConnectionState) error {
	if len(state.PeerCertificates) == 0 || !slices.Contains(pins, sha256.Sum256(state.PeerCertificates[0].Raw)) {
		return errLandingMismatch
	}
	return nil
}

type landingTLS struct {
	address string
	dialer  tls.Dialer
}

func newLandingTLS(host string, port int, sni string, pins landingPins, alpn ...string) (*landingTLS, error) {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	address := net.JoinHostPort(host, strconv.Itoa(port))
	if !protocol.ValidTCPForwardTarget(address) {
		return nil, errLandingSettings
	}
	sni = strings.TrimSpace(sni)
	if sni == "" {
		sni = host
	}
	config := &tls.Config{ServerName: sni, MinVersion: tls.VersionTLS12, NextProtos: alpn}
	if len(pins) > 0 {
		// --- 精确匹配叶证书，支持自签证书，恢复会话也要执行同一验证 ---
		config.InsecureSkipVerify = true
		config.VerifyConnection = pins.verify
	}
	return &landingTLS{address: address, dialer: tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second},
		Config:    config,
	}}, nil
}

// --- 超时覆盖 TCP 建连和 TLS 握手，成功后不限制转发时长 ---
func (l *landingTLS) dial(ctx context.Context) (net.Conn, error) {
	return l.dialer.DialContext(ctx, "tcp", l.address)
}
