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
	"sync"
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

const bridgeSetupTimeout = 15 * time.Second

// --- AnyTLS 通过同步 DialOut 回调建立新连接，复用已有会话时不会调用 ---
type landingSetupKey struct{}

type landingSetup struct {
	stop  func() bool
	abort func()
}

func watchLanding(ctx context.Context, c net.Conn) {
	// --- 新会话优先保留底层 TLS 回调，复用会话仅登记本次申请的流 ---
	if setup, ok := ctx.Value(landingSetupKey{}).(*landingSetup); ok && setup.stop == nil {
		setup.abort = sync.OnceFunc(func() { _ = c.Close() })
		setup.stop = context.AfterFunc(ctx, setup.abort)
	}
}

func openLanding(parent context.Context, deadline time.Time, open func(context.Context) (net.Conn, error)) (net.Conn, error) {
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var setup landingSetup
	conn, err := open(context.WithValue(ctx, landingSetupKey{}, &setup))
	// --- 返回的是业务流，可能与底层 TLS 连接不同。先解除回调再取消建连上下文 ---
	if setup.stop != nil {
		setup.stop()
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	}
	if err != nil {
		if setup.abort != nil {
			setup.abort()
		}
		if conn != nil {
			_ = conn.Close()
		}
		return nil, err
	}
	return conn, nil
}

// --- TLS 握手之后还要发送协议首包，桥接器此时尚未接管上游连接 ---
func (l *landingTLS) dial(ctx context.Context) (net.Conn, error) {
	conn, err := l.dialer.DialContext(ctx, "tcp", l.address)
	if err != nil {
		return nil, err
	}
	watchLanding(ctx, conn)
	return conn, nil
}
