package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"w-ui/pkg/protocol"
)

// --- 原始错误可能携带完整地址、响应头或对端关闭原因。保留错误链，只输出固定诊断 ---
type masterIOError struct {
	stage string
	cause error
}

func (e *masterIOError) Unwrap() error { return e.cause }

func (e *masterIOError) Error() string {
	var cert *tls.CertificateVerificationError
	var dns *net.DNSError
	var network net.Error
	switch {
	case errors.Is(e.cause, context.Canceled):
		return e.stage + "（已取消）"
	case errors.Is(e.cause, context.DeadlineExceeded) || errors.As(e.cause, &network) && network.Timeout():
		return e.stage + "（超时）"
	case errors.As(e.cause, &cert):
		return e.stage + "（证书验证失败）"
	case errors.As(e.cause, &dns):
		return e.stage + "（域名解析失败）"
	case errors.Is(e.cause, syscall.ECONNREFUSED):
		return e.stage + "（连接被拒绝）"
	case errors.Is(e.cause, io.EOF), errors.Is(e.cause, io.ErrUnexpectedEOF):
		return e.stage + "（连接提前关闭）"
	}
	if code := websocket.CloseStatus(e.cause); code != -1 {
		return fmt.Sprintf("%s（WebSocket %d）", e.stage, code)
	}
	return e.stage
}

// --- 注册正文含一次性令牌，握手头含签名。两者只发给配置的主控端点 ---
func masterHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// --- 独立处理注册请求，主控地址和请求正文不进入日志 ---
func postRegistration(ctx context.Context, client *http.Client, u url.URL, payload protocol.RegisterRequest) (*AuthCredentials, error) {
	master := u.String()
	switch u.Scheme {
	case "wss":
		u.Scheme = "https"
	case "ws":
		u.Scheme = "http"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/register"

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, &masterIOError{"注册请求编码失败", err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, &masterIOError{"创建注册请求失败", err}
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, &masterIOError{"请求主控注册失败", err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("主控拒绝注册（HTTP %d）", resp.StatusCode)
	}
	// --- 注册回复只允许一份凭据，限制读取量并检查尾部是否还有其他内容 ---
	data, err := io.ReadAll(io.LimitReader(resp.Body, authFileLimit+1))
	if err != nil {
		return nil, &masterIOError{"读取注册回复失败", err}
	}
	if len(data) > authFileLimit {
		return nil, errors.New("主控注册回复过大")
	}
	var regResp protocol.RegisterResponse
	if err := json.Unmarshal(data, &regResp); err != nil {
		return nil, &masterIOError{"主控注册回复格式错误", err}
	}
	return &AuthCredentials{
		NodeID:     regResp.NodeID,
		NodeSecret: regResp.NodeSecret,
		MasterWS:   master,
	}, nil
}

// --- 所有握手能力声明与节点签名共用一个请求 ---
func dialMaster(ctx context.Context, client *http.Client, creds *AuthCredentials) (*websocket.Conn, http.Header, error) {
	now := time.Now().UTC().Unix()
	sig := protocol.SignHandshake(creds.NodeID, now, creds.NodeSecret)
	headers := http.Header{}
	headers.Set(protocol.HeaderNodeID, strconv.FormatUint(uint64(creds.NodeID), 10))
	headers.Set(protocol.HeaderTimestamp, strconv.FormatInt(now, 10))
	headers.Set(protocol.HeaderSignature, sig)
	headers.Set(protocol.HeaderQuotaGroups, "1")
	headers.Set(protocol.HeaderInboundGroups, "1")
	headers.Set(protocol.HeaderConfigParts, "1")
	headers.Set(protocol.HeaderTrafficParts, "1")
	headers.Set(protocol.HeaderLiveSpeeds, "1")

	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, response, err := websocket.Dial(dialCtx, creds.MasterWS, &websocket.DialOptions{
		HTTPClient: client,
		HTTPHeader: headers,
	})
	cancel()
	if err != nil {
		stage := "主控握手失败"
		if response != nil {
			stage = fmt.Sprintf("主控握手失败（HTTP %d）", response.StatusCode)
		}
		return nil, nil, &masterIOError{stage, err}
	}
	return conn, response.Header, nil
}
