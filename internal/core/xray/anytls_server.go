package xray

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	singanytls "github.com/anytls/sing-anytls"
	anytlsPadding "github.com/anytls/sing-anytls/padding"
	singAuth "github.com/sagernet/sing/common/auth"
	singLogger "github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/uot"
	xnet "github.com/xtls/xray-core/common/net"
	xprotocol "github.com/xtls/xray-core/common/protocol"
	xsession "github.com/xtls/xray-core/common/session"
	xcore "github.com/xtls/xray-core/core"

	"w-ui/internal/agent/brutal"
	"w-ui/internal/relay"
	"w-ui/pkg/protocol"
)

// anytlsManager manages in-process AnyTLS inbound listeners (using official github.com/anytls/sing-anytls)
// and optional local AnyTLS outbound chain bridges so AnyTLS can act as BOTH transit front-hop and landing hop
// while reusing W-UI's WuiDispatcher, PolicyEnforcer, TrafficTracker, and Xray dual-stack Freedom/Chain routers.
type anytlsManager struct {
	mu         sync.Mutex
	inbounds   map[string]*anytlsInbound
	bridges    []*anytlsClientBridge
	brutalCtrl *brutal.Controller
}

func newAnyTLSManager() *anytlsManager {
	return &anytlsManager{
		inbounds: make(map[string]*anytlsInbound),
	}
}

func (m *anytlsManager) SetBrutalController(ctrl *brutal.Controller) {
	m.mu.Lock()
	m.brutalCtrl = ctrl
	m.mu.Unlock()
}

func (m *anytlsManager) Stop() {
	m.mu.Lock()
	inbs := m.inbounds
	bridges := m.bridges
	m.inbounds = make(map[string]*anytlsInbound)
	m.bridges = nil
	m.mu.Unlock()

	for _, inb := range inbs {
		inb.Close()
	}
	for _, br := range bridges {
		br.Close()
	}
}

// PrepareChainBridges starts local loopback SOCKS5->AnyTLS bridges for any ChainOutboundSpec
// whose landing protocol is "anytls", returning a rewritten copy of ChainOutbounds for Xray-core.
func (m *anytlsManager) PrepareChainBridges(ctx context.Context, chains []protocol.ChainOutboundSpec) ([]protocol.ChainOutboundSpec, error) {
	if len(chains) == 0 {
		return nil, nil
	}
	out := make([]protocol.ChainOutboundSpec, 0, len(chains))
	var created []*anytlsClientBridge

	for _, ch := range chains {
		if !strings.EqualFold(strings.TrimSpace(ch.Protocol), "anytls") {
			out = append(out, ch)
			continue
		}
		br, rewritten, err := startAnyTLSClientBridge(ctx, ch)
		if err != nil {
			for _, b := range created {
				b.Close()
			}
			return nil, fmt.Errorf("start anytls chain bridge for %q: %w", ch.OutboundTag, err)
		}
		created = append(created, br)
		out = append(out, rewritten)
	}

	m.mu.Lock()
	m.bridges = append(m.bridges, created...)
	m.mu.Unlock()
	return out, nil
}

// StartInbounds 按编译后的 AnyTLS 入站及出口策略启动监听。
func (m *anytlsManager) StartInbounds(ctx context.Context, specs []protocol.InboundRuntimeSpec, users []protocol.UserPolicy, inst *xcore.Instance) error {
	if len(specs) == 0 {
		return nil
	}
	usersByID := make(map[uint]protocol.UserPolicy, len(users))
	for _, u := range users {
		if u.Enabled {
			usersByID[u.UserID] = u
		}
	}

	m.mu.Lock()
	bCtrl := m.brutalCtrl
	m.mu.Unlock()

	dns := newUoTDNS(ctx, net.DefaultResolver.LookupNetIP)
	started := make(map[string]*anytlsInbound, len(specs))
	for _, spec := range specs {
		inbUsers := resolveInboundUsers(spec.UserIDs, usersByID, users)
		srv, err := startAnyTLSInbound(ctx, spec, inbUsers, inst, bCtrl, dns)
		if err != nil {
			for _, s := range started {
				s.Close()
			}
			return fmt.Errorf("start anytls inbound %q: %w", spec.Tag, err)
		}
		started[spec.Tag] = srv
	}

	m.mu.Lock()
	for k, v := range started {
		m.inbounds[k] = v
	}
	m.mu.Unlock()
	return nil
}

// syncUserSet 只在重建成功后发布新集合，调用方不得再修改 next。
func (m *anytlsManager) syncUserSet(tag string, next map[string]struct{}) error {
	m.mu.Lock()
	inb := m.inbounds[tag]
	m.mu.Unlock()
	if inb == nil {
		return errors.New("找不到 AnyTLS 入站")
	}
	return inb.SyncUsers(next)
}

// SyncInboundUsers atomically replaces the full authorized UUID set for one AnyTLS inbound,
// rebuilding singanytls.Service at most once only when the membership actually changed.
func (m *anytlsManager) SyncInboundUsers(tag string, users []protocol.UserPolicy) bool {
	next := make(map[string]struct{}, len(users))
	for _, u := range users {
		if u.Enabled && u.UUID != "" {
			next[u.UUID] = struct{}{}
		}
	}
	return m.syncUserSet(tag, next) == nil
}

// ==================== AnyTLS Inbound Server ====================

type anytlsInbound struct {
	spec          protocol.InboundRuntimeSpec
	dns           *uotDNS
	inst          *xcore.Instance
	paddingScheme []byte
	listener      net.Listener
	tlsConfig     *tls.Config
	brutalCtrl    *brutal.Controller
	brutalSpec    protocol.InboundBrutalSpec

	ctx    context.Context
	cancel context.CancelFunc

	connsMu sync.Mutex
	conns   map[net.Conn]struct{}
	closed  bool

	usersMu sync.Mutex
	users   map[string]struct{}
	svcPtr  atomic.Pointer[singanytls.Service]
}

func startAnyTLSInbound(parentCtx context.Context, spec protocol.InboundRuntimeSpec, users []protocol.UserPolicy, inst *xcore.Instance, brutalCtrl *brutal.Controller, dns *uotDNS) (*anytlsInbound, error) {
	extra, err := entrySettings(spec.SettingsJSON)
	if err != nil {
		return nil, err
	}

	cert, err := loadAnyTLSCert(spec, extra)
	if err != nil {
		return nil, fmt.Errorf("load tls certificate: %w", err)
	}

	alpn := []string{"h2", "http/1.1"}
	if rawAlpn, ok := extra["alpn"].([]any); ok && len(rawAlpn) > 0 {
		parsed := make([]string, 0, len(rawAlpn))
		for _, v := range rawAlpn {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				parsed = append(parsed, strings.TrimSpace(s))
			}
		}
		if len(parsed) > 0 {
			alpn = parsed
		}
	}

	padBytes := parseAnyTLSPaddingScheme(extra)

	network, listenHost, err := entryListener(spec.EntryIPMode, extra)
	if err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(listenHost, strconv.Itoa(spec.ListenPort))
	ln, err := net.Listen(network, addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s %s: %w", network, addr, err)
	}

	bs := protocol.ParseInboundBrutalSpec(spec.SettingsJSON)
	ctx, cancel := context.WithCancel(parentCtx)
	a := &anytlsInbound{
		spec:          spec,
		dns:           dns,
		inst:          inst,
		paddingScheme: padBytes,
		listener:      ln,
		brutalCtrl:    brutalCtrl,
		brutalSpec:    bs,
		tlsConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
			NextProtos:   alpn,
		},
		ctx:    ctx,
		cancel: cancel,
		conns:  make(map[net.Conn]struct{}),
		users:  make(map[string]struct{}, len(users)),
	}
	for _, u := range users {
		if u.Enabled && u.UUID != "" {
			a.users[u.UUID] = struct{}{}
		}
	}
	if err := a.rebuildServiceLocked(); err != nil {
		_ = ln.Close()
		cancel()
		return nil, err
	}
	if a.brutalCtrl != nil && a.brutalSpec.Enabled {
		a.brutalCtrl.RegisterPort("inbound:"+spec.Tag, "inbound", spec.Tag, spec.ListenPort, "direct(anytls)", bs.Engine, bs.Strategy, bs.RateMbps, bs.CwndGain)
	}

	go a.acceptLoop()
	return a, nil
}

func (a *anytlsInbound) rebuildServiceLocked() error {
	list := make([]singanytls.User, 0, len(a.users))
	for uuid := range a.users {
		list = append(list, singanytls.User{
			Name:     uuid,
			Password: uuid,
		})
	}
	svc, err := singanytls.NewService(singanytls.ServiceConfig{
		PaddingScheme: a.paddingScheme,
		Users:         list,
		Handler:       a,
		Logger:        singLogger.NOP(),
	})
	if err != nil {
		return err
	}
	a.svcPtr.Store(svc)
	return nil
}

func (a *anytlsInbound) SyncUsers(next map[string]struct{}) error {
	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	if len(a.users) == len(next) {
		same := true
		for k := range next {
			if _, ok := a.users[k]; !ok {
				same = false
				break
			}
		}
		if same {
			return nil
		}
	}
	prev := a.users
	a.users = next
	if err := a.rebuildServiceLocked(); err != nil {
		a.users = prev
		return err
	}
	return nil
}

func (a *anytlsInbound) Close() {
	a.cancel()
	if a.listener != nil {
		_ = a.listener.Close()
	}
	if a.brutalCtrl != nil && a.brutalSpec.Enabled {
		a.brutalCtrl.UnregisterPort("inbound:" + a.spec.Tag)
	}
	a.connsMu.Lock()
	a.closed = true
	active := make([]net.Conn, 0, len(a.conns))
	for c := range a.conns {
		active = append(active, c)
	}
	a.conns = nil
	a.connsMu.Unlock()
	for _, c := range active {
		_ = c.Close()
	}
}

func (a *anytlsInbound) trackConn(c net.Conn) bool {
	a.connsMu.Lock()
	defer a.connsMu.Unlock()
	if a.closed {
		return false
	}
	if a.conns == nil {
		a.conns = make(map[net.Conn]struct{})
	}
	a.conns[c] = struct{}{}
	return true
}

func (a *anytlsInbound) untrackConn(c net.Conn) {
	a.connsMu.Lock()
	if a.conns != nil {
		delete(a.conns, c)
	}
	a.connsMu.Unlock()
}

func acceptBackoffSleep(ctx context.Context, prev time.Duration) (time.Duration, bool) {
	next := 5 * time.Millisecond
	if prev > 0 {
		next = prev * 2
		if next > time.Second {
			next = time.Second
		}
	}
	timer := time.NewTimer(next)
	defer timer.Stop()
	select {
	case <-timer.C:
		return next, true
	case <-ctx.Done():
		return next, false
	}
}

func (a *anytlsInbound) acceptLoop() {
	var tempDelay time.Duration
	for {
		rawConn, err := a.listener.Accept()
		if err != nil {
			if a.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			var ok bool
			tempDelay, ok = acceptBackoffSleep(a.ctx, tempDelay)
			if !ok {
				return
			}
			continue
		}
		tempDelay = 0
		go a.serveConn(rawConn)
	}
}

const anyTLSHandshakeTimeout = 15 * time.Second

// --- sing-anytls 只读一次首包。复用它的缓冲区拼齐跨 TLS 记录的头和填充 ---
type anyTLSHandshakeConn struct {
	net.Conn
	ready bool
}

// Read 首次只交付完整握手帧，认证和后续会话解析仍由 sing-anytls 负责。
func (c *anyTLSHandshakeConn) Read(p []byte) (int, error) {
	if c.ready {
		return c.Conn.Read(p)
	}
	if len(p) == 0 {
		return 0, nil
	}
	const headerSize = sha256.Size + 2
	if len(p) < headerSize {
		return 0, io.ErrShortBuffer
	}
	if err := c.SetReadDeadline(time.Now().Add(anyTLSHandshakeTimeout)); err != nil {
		return 0, err
	}
	n, err := io.ReadFull(c.Conn, p[:headerSize])
	if err != nil {
		return n, err
	}
	size := headerSize + int(binary.BigEndian.Uint16(p[sha256.Size:headerSize]))
	if size > len(p) {
		return n, io.ErrShortBuffer
	}
	m, err := io.ReadFull(c.Conn, p[headerSize:size])
	if err != nil {
		return n + m, err
	}
	if err := c.SetReadDeadline(time.Time{}); err != nil {
		return size, err
	}
	c.ready = true
	return size, nil
}

func (a *anytlsInbound) serveConn(rawConn net.Conn) {
	if !a.trackConn(rawConn) {
		_ = rawConn.Close()
		return
	}
	defer func() {
		a.untrackConn(rawConn)
		_ = rawConn.Close()
	}()
	if tc, ok := rawConn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
		if a.brutalCtrl != nil && a.brutalSpec.Enabled {
			clientKey := ""
			if ta, ok := tc.RemoteAddr().(*net.TCPAddr); ok && ta != nil && ta.IP != nil {
				clientKey = ta.IP.String()
			}
			detach := a.brutalCtrl.AttachConn(tc, brutal.AttachOptions{
				PortKey:    "inbound:" + a.spec.Tag,
				PortKind:   "inbound",
				PortName:   a.spec.Tag,
				ListenPort: a.spec.ListenPort,
				TargetAddr: "direct(anytls)",
				ClientKey:  clientKey,
				Engine:     a.brutalSpec.Engine,
				Strategy:   a.brutalSpec.Strategy,
				RateMbps:   a.brutalSpec.RateMbps,
				CwndGain:   a.brutalSpec.CwndGain,
			})
			defer detach()
		}
	}

	tlsConn := tls.Server(rawConn, a.tlsConfig)
	hsCtx, hsCancel := context.WithTimeout(a.ctx, anyTLSHandshakeTimeout)
	err := tlsConn.HandshakeContext(hsCtx)
	hsCancel()
	if err != nil {
		return
	}

	svc := a.svcPtr.Load()
	if svc == nil {
		return
	}
	src := M.SocksaddrFromNet(rawConn.RemoteAddr())
	_ = svc.NewConnection(a.ctx, &anyTLSHandshakeConn{Conn: tlsConn}, src, nil)
}

var errAnyTLSStreamRejected = errors.New("stream rejected")

// NewConnectionEx 为每条 AnyTLS 流独立确认握手并管理转发生命周期。
func (a *anytlsInbound) NewConnectionEx(ctx context.Context, stream net.Conn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	streamCtx, streamCancel := context.WithCancel(ctx)
	reported := false
	var reportErr error
	defer func() {
		streamCancel()
		if !reported {
			// --- 拒绝时只发送通用错误，避免将内部策略和目标信息交给对端 ---
			N.CloseOnHandshakeFailure(stream, onClose, errAnyTLSStreamRejected)
			return
		}
		_ = stream.Close()
		if onClose != nil {
			onClose(reportErr)
		}
	}()

	userUUID, ok := singAuth.UserFromContext[string](streamCtx)
	if !ok || userUUID == "" || a.inst == nil || streamCtx.Err() != nil {
		return
	}

	var srcDest xnet.Destination
	if source.IsValid() {
		if source.Addr.IsValid() {
			srcDest = xnet.TCPDestination(xnet.IPAddress(source.Addr.Unmap().AsSlice()), xnet.Port(source.Port))
		}
	}

	inbSession := &xsession.Inbound{
		Tag:    a.spec.Tag,
		Source: srcDest,
		User:   &xprotocol.MemoryUser{Email: userUUID, Level: 0},
		Conn:   stream,
	}
	dialCtx := xsession.ContextWithInbound(streamCtx, inbSession)

	legacy := destination.Fqdn == uot.LegacyMagicAddress
	isUoT := legacy || destination.Fqdn == uot.MagicAddress
	var upConn net.Conn
	if !isUoT {
		target := socksaddrToXrayDest(xnet.Network_TCP, destination)
		if !target.IsValid() || target.Port == 0 {
			return
		}
		var err error
		upConn, err = xcore.Dial(dialCtx, a.inst, target)
		if err != nil {
			return
		}
		defer upConn.Close()
	}

	// --- v2 复用连接等不到确认会关闭整个会话。UoT 请求头可能随首包才到 ---
	reported = true
	if ack, ok := stream.(N.HandshakeSuccess); ok {
		if reportErr = ack.HandshakeSuccess(); reportErr != nil {
			return
		}
	}
	if isUoT {
		a.handleUoT(dialCtx, stream, legacy)
		return
	}
	relayBidirectional(dialCtx, stream, upConn, &relayBufPool32K)
}

func socksaddrToXrayDest(netType xnet.Network, addr M.Socksaddr) xnet.Destination {
	if addr.Addr.IsValid() {
		return xnet.Destination{
			Network: netType,
			Address: xnet.IPAddress(addr.Addr.Unmap().AsSlice()),
			Port:    xnet.Port(addr.Port),
		}
	}
	if addr.Fqdn != "" {
		return xnet.Destination{
			Network: netType,
			Address: xnet.DomainAddress(addr.Fqdn),
			Port:    xnet.Port(addr.Port),
		}
	}
	return xnet.Destination{}
}

var (
	relayBufPool32K = sync.Pool{New: func() any { b := make([]byte, 32*1024); return &b }}
	relayBufPool64K = sync.Pool{New: func() any { b := make([]byte, 64*1024); return &b }}
)

// --- 两个方向独立借用缓冲区，复制结束即归还，等待回包时不占用 ---
func relayBidirectional(ctx context.Context, a, b net.Conn, pool *sync.Pool) {
	relay.Run(ctx, a, b, func(dst io.Writer, src io.Reader) (int64, error) {
		buf := pool.Get().(*[]byte)
		defer pool.Put(buf)
		return io.CopyBuffer(dst, src, *buf)
	})
}

func loadAnyTLSCert(spec protocol.InboundRuntimeSpec, extra map[string]any) (tls.Certificate, error) {
	cert, err := protocol.ResolveInboundCertificate("anytls", extra)
	if err != nil {
		return tls.Certificate{}, err
	}
	if cert.CertFile != "" {
		return tls.LoadX509KeyPair(cert.CertFile, cert.KeyFile)
	}
	if cert.SHA256 != "" {
		return cert.Pair, nil
	}
	dom := strings.TrimSpace(spec.SNIOrDomain)
	if dom == "" {
		dom = "www.bing.com"
	}
	certLines, keyLines, err := getOrCreateSelfSignedPEM(dom)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair([]byte(strings.Join(certLines, "\n")), []byte(strings.Join(keyLines, "\n")))
}

func parseAnyTLSPaddingScheme(extra map[string]any) []byte {
	var raw string
	switch v := extra["paddingScheme"].(type) {
	case string:
		raw = v
	case []any:
		lines := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				lines = append(lines, strings.TrimSpace(s))
			}
		}
		raw = strings.Join(lines, "\n")
	}
	if strings.TrimSpace(raw) == "" {
		switch v := extra["padding_scheme"].(type) {
		case string:
			raw = v
		case []any:
			lines := make([]string, 0, len(v))
			for _, item := range v {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					lines = append(lines, strings.TrimSpace(s))
				}
			}
			raw = strings.Join(lines, "\n")
		}
	}
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if raw != "" && anytlsPadding.NewPaddingFactory([]byte(raw)) != nil {
		return []byte(raw)
	}
	return anytlsPadding.DefaultPaddingScheme
}

// ==================== AnyTLS Landing Chain Bridge (Loopback SOCKS5 -> AnyTLS Client) ====================

type anytlsClientBridge struct {
	listener net.Listener
	client   *singanytls.Client
	user     string
	pass     string
	ctx      context.Context
	cancel   context.CancelFunc

	connsMu sync.Mutex
	conns   map[net.Conn]struct{}
	closed  bool
}

func parseAnyTLSLanding(ch protocol.ChainOutboundSpec) (*landingTLS, string, error) {
	var settings struct {
		Password string      `json:"password"`
		SNI      string      `json:"sni"`
		Pins     landingPins `json:"certSha256"`
	}
	if err := decodeLandingSettings(ch.SettingsJSON, &settings); err != nil {
		return nil, "", err
	}
	if settings.Password == "" {
		return nil, "", errLandingSettings
	}
	landing, err := newLandingTLS(ch.TargetHost, ch.TargetPort, settings.SNI, settings.Pins, "h2", "http/1.1")
	return landing, settings.Password, err
}

func startAnyTLSClientBridge(parentCtx context.Context, ch protocol.ChainOutboundSpec) (*anytlsClientBridge, protocol.ChainOutboundSpec, error) {
	landing, password, err := parseAnyTLSLanding(ch)
	if err != nil {
		return nil, protocol.ChainOutboundSpec{}, err
	}
	ctx, cancel := context.WithCancel(parentCtx)
	cli, err := singanytls.NewClient(ctx, singanytls.ClientConfig{
		Password:                 password,
		IdleSessionCheckInterval: 30 * time.Second,
		IdleSessionTimeout:       60 * time.Second,
		MinIdleSession:           0,
		Logger:                   singLogger.NOP(),
		DialOut:                  landing.dial,
	})
	if err != nil {
		cancel()
		return nil, protocol.ChainOutboundSpec{}, err
	}

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		_ = cli.Close()
		cancel()
		return nil, protocol.ChainOutboundSpec{}, err
	}

	tok := make([]byte, 16)
	_, _ = rand.Read(tok)
	bridgeUser := "wui-anytls-br"
	bridgePass := hex.EncodeToString(tok)

	br := &anytlsClientBridge{
		listener: ln,
		client:   cli,
		user:     bridgeUser,
		pass:     bridgePass,
		ctx:      ctx,
		cancel:   cancel,
		conns:    make(map[net.Conn]struct{}),
	}
	go br.acceptLoop()

	port := ln.Addr().(*net.TCPAddr).Port
	rewrittenSettings, _ := json.Marshal(map[string]any{
		"settings": map[string]any{
			"servers": []map[string]any{
				{
					"address": "127.0.0.1",
					"port":    port,
					"users": []map[string]any{
						{"user": bridgeUser, "pass": bridgePass},
					},
				},
			},
		},
	})

	rewritten := ch
	rewritten.Protocol = "socks"
	rewritten.TargetHost = "127.0.0.1"
	rewritten.TargetPort = port
	rewritten.SettingsJSON = rewrittenSettings
	return br, rewritten, nil
}

func (b *anytlsClientBridge) trackConn(c net.Conn) bool {
	b.connsMu.Lock()
	defer b.connsMu.Unlock()
	if b.closed {
		return false
	}
	b.conns[c] = struct{}{}
	return true
}

func (b *anytlsClientBridge) untrackConn(c net.Conn) {
	b.connsMu.Lock()
	if b.conns != nil {
		delete(b.conns, c)
	}
	b.connsMu.Unlock()
}

func (b *anytlsClientBridge) Close() {
	b.cancel()
	if b.listener != nil {
		_ = b.listener.Close()
	}
	b.connsMu.Lock()
	b.closed = true
	active := make([]net.Conn, 0, len(b.conns))
	for c := range b.conns {
		active = append(active, c)
	}
	b.conns = nil
	b.connsMu.Unlock()
	for _, c := range active {
		_ = c.Close()
	}
	if b.client != nil {
		_ = b.client.Close()
	}
}

func (b *anytlsClientBridge) acceptLoop() {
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

func (b *anytlsClientBridge) handleSocks5(c net.Conn) {
	defer func() {
		b.untrackConn(c)
		_ = c.Close()
	}()
	deadline := time.Now().Add(bridgeSetupTimeout)
	if err := c.SetDeadline(deadline); err != nil {
		return
	}

	// 1. Greeting: VER(1) NMETHODS(1) METHODS(N)
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	// Require RFC 1929 Username/Password auth (0x02)
	if _, err := c.Write([]byte{0x05, 0x02}); err != nil {
		return
	}

	// 2. Auth: VER(1) ULEN(1) UNAME PLEN(1) PASSWD
	authHdr := make([]byte, 2)
	if _, err := io.ReadFull(c, authHdr); err != nil || authHdr[0] != 0x01 {
		return
	}
	uBuf := make([]byte, authHdr[1])
	if _, err := io.ReadFull(c, uBuf); err != nil {
		return
	}
	pLen := make([]byte, 1)
	if _, err := io.ReadFull(c, pLen); err != nil {
		return
	}
	pBuf := make([]byte, pLen[0])
	if _, err := io.ReadFull(c, pBuf); err != nil {
		return
	}
	if string(uBuf) != b.user || string(pBuf) != b.pass {
		_, _ = c.Write([]byte{0x01, 0x01})
		return
	}
	if _, err := c.Write([]byte{0x01, 0x00}); err != nil {
		return
	}

	// 3. Request: VER(1) CMD(1) RSV(1) ATYP(1) DST.ADDR DST.PORT
	reqHdr := make([]byte, 4)
	if _, err := io.ReadFull(c, reqHdr); err != nil || reqHdr[0] != 0x05 || reqHdr[1] != 0x01 {
		_, _ = c.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	var dest M.Socksaddr
	switch reqHdr[3] {
	case 0x01: // IPv4
		ip := make([]byte, 4)
		if _, err := io.ReadFull(c, ip); err != nil {
			return
		}
		a, _ := netip.AddrFromSlice(ip)
		dest.Addr = a
	case 0x03: // Domain
		dl := make([]byte, 1)
		if _, err := io.ReadFull(c, dl); err != nil {
			return
		}
		dom := make([]byte, dl[0])
		if _, err := io.ReadFull(c, dom); err != nil {
			return
		}
		dest.Fqdn = string(dom)
	case 0x04: // IPv6
		ip := make([]byte, 16)
		if _, err := io.ReadFull(c, ip); err != nil {
			return
		}
		a, _ := netip.AddrFromSlice(ip)
		dest.Addr = a
	default:
		_, _ = c.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(c, portBuf); err != nil {
		return
	}
	dest.Port = binary.BigEndian.Uint16(portBuf)

	upConn, err := openLanding(b.ctx, deadline, func(ctx context.Context) (net.Conn, error) {
		return b.client.CreateProxy(ctx, dest)
	})
	if err != nil {
		_, _ = c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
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

	if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	if err := c.SetDeadline(time.Time{}); err != nil {
		return
	}

	relayBidirectional(b.ctx, c, upConn, &relayBufPool32K)
}
