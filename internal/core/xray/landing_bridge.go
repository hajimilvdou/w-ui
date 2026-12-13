package xray

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/sagernet/sing/common/varbin"
	"github.com/sagernet/sing/protocol/socks/socks5"

	"w-ui/pkg/protocol"
)

// --- 两种落地协议共用本地握手、建连期限和连接回收，只替换上游拨号 ---
type landingBridge struct {
	ctx        context.Context
	cancel     context.CancelFunc
	listener   net.Listener
	client     io.Closer
	dial       func(context.Context, []byte) (net.Conn, error)
	user, pass string
	connsMu    sync.Mutex
	conns      map[net.Conn]struct{}
}

func newLandingBridge(parent context.Context, user string) *landingBridge {
	ctx, cancel := context.WithCancel(parent)
	var key [16]byte
	rand.Read(key[:])
	return &landingBridge{
		ctx: ctx, cancel: cancel,
		user: user, pass: hex.EncodeToString(key[:]),
		conns: make(map[net.Conn]struct{}),
	}
}

func (b *landingBridge) start(ch protocol.ChainOutboundSpec) (*landingBridge, protocol.ChainOutboundSpec, error) {
	if err := b.ctx.Err(); err != nil {
		b.Close()
		return nil, protocol.ChainOutboundSpec{}, err
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		b.Close()
		return nil, protocol.ChainOutboundSpec{}, err
	}
	b.listener = ln
	addr := ln.Addr().(*net.TCPAddr)
	ch.Protocol = "socks"
	ch.TargetHost, ch.TargetPort = addr.IP.String(), addr.Port
	ch.SettingsJSON, err = json.Marshal(map[string]any{
		"settings": map[string]any{
			"servers": []map[string]any{{
				"address": ch.TargetHost, "port": ch.TargetPort,
				"users": []map[string]string{{"user": b.user, "pass": b.pass}},
			}},
		},
	})
	if err != nil {
		b.Close()
		return nil, protocol.ChainOutboundSpec{}, err
	}
	go b.acceptLoop()
	return b, ch, nil
}

func (b *landingBridge) trackConn(c net.Conn) bool {
	b.connsMu.Lock()
	defer b.connsMu.Unlock()
	if b.conns == nil {
		return false
	}
	b.conns[c] = struct{}{}
	return true
}

func (b *landingBridge) untrackConn(c net.Conn) {
	b.connsMu.Lock()
	delete(b.conns, c)
	b.connsMu.Unlock()
}

// Close 停止接收新请求，并释放已登记的两端连接和可选的会话池。
func (b *landingBridge) Close() {
	b.cancel()
	if b.listener != nil {
		_ = b.listener.Close()
	}
	b.connsMu.Lock()
	active := b.conns
	b.conns = nil
	b.connsMu.Unlock()
	for c := range active {
		_ = c.Close()
	}
	if b.client != nil {
		_ = b.client.Close()
	}
}

func (b *landingBridge) acceptLoop() {
	var tempDelay time.Duration
	for {
		c, err := b.listener.Accept()
		if err != nil {
			if b.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			var ok bool
			tempDelay, ok = acceptBackoffSleep(b.ctx, tempDelay)
			if !ok {
				return
			}
			continue
		}
		tempDelay = 0
		if !b.trackConn(c) {
			_ = c.Close()
			return
		}
		go b.handleSocks5(c)
	}
}

func (b *landingBridge) handleSocks5(c net.Conn) {
	defer func() {
		b.untrackConn(c)
		_ = c.Close()
	}()
	deadline := time.Now().Add(bridgeSetupTimeout)
	if err := c.SetDeadline(deadline); err != nil {
		return
	}

	target, ok := readBridgeTarget(c, b.user, b.pass)
	if !ok {
		return
	}
	upConn, err := openLanding(b.ctx, deadline, func(ctx context.Context) (net.Conn, error) {
		return b.dial(ctx, target)
	})
	if err != nil {
		_ = replyBridge(c, socks5.ReplyCodeConnectionRefused)
		return
	}
	if !b.trackConn(upConn) {
		_ = upConn.Close()
		return
	}
	defer func() {
		b.untrackConn(upConn)
		_ = upConn.Close()
	}()

	if err := replyBridge(c, socks5.ReplyCodeSuccess); err != nil {
		return
	}
	if err := c.SetDeadline(time.Time{}); err != nil {
		return
	}

	relayBidirectional(b.ctx, c, upConn, &relayBufPool32K)
}

// --- 短写后不能再拼下一帧或进入转发 ---
func writeBridgeFrame(w io.Writer, frame []byte) error {
	n, err := w.Write(frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}

func replyBridge(w io.Writer, code byte) error {
	return writeBridgeFrame(w, []byte{socks5.Version, code, 0, 1, 0, 0, 0, 0, 0, 0})
}

// --- 只读取请求本身，留在同一数据段里的业务首包由转发层接收 ---
func readBridgeTarget(c io.ReadWriter, user, pass string) ([]byte, bool) {
	r := varbin.StubReader(c)
	offer, err := socks5.ReadAuthRequest(r)
	if err != nil {
		return nil, false
	}
	if bytes.IndexByte(offer.Methods, socks5.AuthTypeUsernamePassword) < 0 {
		_ = writeBridgeFrame(c, []byte{socks5.Version, socks5.AuthTypeNoAcceptedMethods})
		return nil, false
	}
	if err := writeBridgeFrame(c, []byte{socks5.Version, socks5.AuthTypeUsernamePassword}); err != nil {
		return nil, false
	}
	auth, err := socks5.ReadUsernamePasswordAuthRequest(r)
	if err != nil || auth.Username != user || auth.Password != pass {
		_ = writeBridgeFrame(c, []byte{1, socks5.UsernamePasswordStatusFailure})
		return nil, false
	}
	if err := writeBridgeFrame(c, []byte{1, socks5.UsernamePasswordStatusSuccess}); err != nil {
		return nil, false
	}

	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, false
	}
	if hdr[0] != socks5.Version || hdr[2] != 0 {
		_ = replyBridge(c, socks5.ReplyCodeFailure)
		return nil, false
	}
	if hdr[1] != socks5.CommandConnect {
		_ = replyBridge(c, socks5.ReplyCodeUnsupported)
		return nil, false
	}

	return readBridgeAddress(c, hdr[3])
}

// --- AnyTLS 和 Trojan 都使用 ATYP + ADDR + PORT，保留原始地址类型和域名 ---
func readBridgeAddress(c io.ReadWriter, atyp byte) ([]byte, bool) {
	var size int
	switch atyp {
	case 1:
		size = net.IPv4len
	case 4:
		size = net.IPv6len
	case 3:
		length, err := varbin.StubReader(c).ReadByte()
		if err != nil {
			return nil, false
		}
		if length == 0 {
			_ = replyBridge(c, socks5.ReplyCodeAddressTypeUnsupported)
			return nil, false
		}
		size = 1 + int(length)
	default:
		_ = replyBridge(c, socks5.ReplyCodeAddressTypeUnsupported)
		return nil, false
	}
	target := make([]byte, 1+size+2)
	target[0] = atyp
	start := 1
	if atyp == 3 {
		target[1] = byte(size - 1)
		start++
	}
	if _, err := io.ReadFull(c, target[start:]); err != nil {
		return nil, false
	}
	port := binary.BigEndian.Uint16(target[1+size:])
	if port == 0 {
		_ = replyBridge(c, socks5.ReplyCodeFailure)
		return nil, false
	}
	if atyp == 3 {
		host := string(target[2 : 1+size])
		if !protocol.ValidTCPForwardTarget(net.JoinHostPort(host, strconv.Itoa(int(port)))) {
			_ = replyBridge(c, socks5.ReplyCodeAddressTypeUnsupported)
			return nil, false
		}
	}
	return target, true
}
