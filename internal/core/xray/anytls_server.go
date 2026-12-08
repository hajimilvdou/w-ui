package xray

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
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
	singBuf "github.com/sagernet/sing/common/buf"
	singLogger "github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/uot"
	xnet "github.com/xtls/xray-core/common/net"
	xprotocol "github.com/xtls/xray-core/common/protocol"
	xsession "github.com/xtls/xray-core/common/session"
	xcore "github.com/xtls/xray-core/core"

	"w-ui/internal/agent/brutal"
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

// StartInbounds binds and serves all protocol=="anytls" inbounds in cfg, dispatching streams through inst.
func (m *anytlsManager) StartInbounds(ctx context.Context, cfg *protocol.ConfigSyncPayload, inst *xcore.Instance) error {
	usersByID := make(map[uint]protocol.UserPolicy, len(cfg.Users))
	for _, u := range cfg.Users {
		if u.Enabled {
			usersByID[u.UserID] = u
		}
	}

	m.mu.Lock()
	bCtrl := m.brutalCtrl
	m.mu.Unlock()

	started := make(map[string]*anytlsInbound)
	for _, spec := range cfg.Inbounds {
		if !strings.EqualFold(strings.TrimSpace(spec.Protocol), "anytls") {
			continue
		}
		inbUsers := resolveInboundUsers(spec.UserIDs, usersByID, cfg.Users)
		srv, err := startAnyTLSInbound(ctx, spec, inbUsers, inst, bCtrl)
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

// UpsertUser hot-updates an active user on matching AnyTLS inbounds without disrupting existing sessions.
func (m *anytlsManager) UpsertUser(tags []string, u protocol.UserPolicy) {
	m.mu.Lock()
	targets := m.selectLocked(tags)
	m.mu.Unlock()

	for _, inb := range targets {
		if u.Enabled {
			inb.UpsertUser(u.UUID)
		} else {
			inb.RemoveUser(u.UUID)
		}
	}
}

// RemoveUser hot-removes a user UUID from matching AnyTLS inbounds.
func (m *anytlsManager) RemoveUser(tags []string, userUUID string) {
	if userUUID == "" {
		return
	}
	m.mu.Lock()
	targets := m.selectLocked(tags)
	m.mu.Unlock()

	for _, inb := range targets {
		inb.RemoveUser(userUUID)
	}
}

// SyncInboundUsers atomically replaces the full authorized UUID set for one AnyTLS inbound,
// rebuilding singanytls.Service at most once only when the membership actually changed.
func (m *anytlsManager) SyncInboundUsers(tag string, users []protocol.UserPolicy) bool {
	m.mu.Lock()
	inb := m.inbounds[tag]
	m.mu.Unlock()
	if inb == nil {
		return false
	}
	next := make(map[string]struct{}, len(users))
	for _, u := range users {
		if u.Enabled && u.UUID != "" {
			next[u.UUID] = struct{}{}
		}
	}
	return inb.SyncUsers(next) == nil
}

func (m *anytlsManager) selectLocked(tags []string) []*anytlsInbound {
	if len(tags) == 0 {
		out := make([]*anytlsInbound, 0, len(m.inbounds))
		for _, inb := range m.inbounds {
			out = append(out, inb)
		}
		return out
	}
	out := make([]*anytlsInbound, 0, len(tags))
	for _, t := range tags {
		if inb, ok := m.inbounds[t]; ok {
			out = append(out, inb)
		}
	}
	return out
}

// ==================== AnyTLS Inbound Server ====================

type anytlsInbound struct {
	spec          protocol.InboundRuntimeSpec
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

func startAnyTLSInbound(parentCtx context.Context, spec protocol.InboundRuntimeSpec, users []protocol.UserPolicy, inst *xcore.Instance, brutalCtrl *brutal.Controller) (*anytlsInbound, error) {
	extra := map[string]any{}
	if len(spec.SettingsJSON) > 0 {
		_ = json.Unmarshal(spec.SettingsJSON, &extra)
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

	listenHost := ListenAddressForEntry(spec.EntryIPMode)
	if override, ok := extra["listen"].(string); ok && strings.TrimSpace(override) != "" {
		listenHost = strings.TrimSpace(override)
	}
	network := "tcp"
	if listenHost == "0.0.0.0" || spec.EntryIPMode == protocol.IPModeV4Only {
		network = "tcp4"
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

func (a *anytlsInbound) UpsertUser(userUUID string) {
	if userUUID == "" {
		return
	}
	a.usersMu.Lock()
	a.users[userUUID] = struct{}{}
	_ = a.rebuildServiceLocked()
	a.usersMu.Unlock()
}

func (a *anytlsInbound) RemoveUser(userUUID string) {
	if userUUID == "" {
		return
	}
	a.usersMu.Lock()
	if _, exists := a.users[userUUID]; exists {
		delete(a.users, userUUID)
		_ = a.rebuildServiceLocked()
	}
	a.usersMu.Unlock()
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
	hsCtx, hsCancel := context.WithTimeout(a.ctx, 15*time.Second)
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
	_ = svc.NewConnection(a.ctx, tlsConn, src, nil)
}

// NewConnectionEx implements sing's N.TCPConnectionHandlerEx for every AnyTLS multiplexed stream.
func (a *anytlsInbound) NewConnectionEx(ctx context.Context, stream net.Conn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	streamCtx, streamCancel := context.WithCancel(ctx)
	defer func() {
		streamCancel()
		_ = stream.Close()
		if onClose != nil {
			onClose(nil)
		}
	}()

	userUUID, ok := singAuth.UserFromContext[string](streamCtx)
	if !ok || userUUID == "" || a.inst == nil {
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

	// Check for sing-box / Mihomo UDP-over-TCP (UoT) magic destination.
	if destination.Fqdn == uot.MagicAddress || destination.Fqdn == uot.LegacyMagicAddress {
		a.handleUoT(dialCtx, stream, destination.Fqdn == uot.LegacyMagicAddress)
		return
	}

	target := socksaddrToXrayDest(xnet.Network_TCP, destination)
	if !target.IsValid() {
		return
	}

	upConn, err := xcore.Dial(dialCtx, a.inst, target)
	if err != nil {
		return
	}
	defer upConn.Close()

	relayBidirectional(stream, upConn)
}

func (a *anytlsInbound) handleUoT(dialCtx context.Context, stream net.Conn, legacy bool) {
	var req *uot.Request
	if legacy {
		req = &uot.Request{IsConnect: false}
	} else {
		var err error
		req, err = uot.ReadRequest(stream)
		if err != nil {
			return
		}
	}

	if req.IsConnect {
		target := socksaddrToXrayDest(xnet.Network_UDP, req.Destination)
		if !target.IsValid() {
			return
		}
		upConn, err := xcore.Dial(dialCtx, a.inst, target)
		if err != nil {
			return
		}
		defer upConn.Close()
		// Server-side UoT already consumed the request header via uot.ReadRequest;
		// use uot.NewConn (NOT NewLazyConn, which prepends a client request header on Write).
		uotConn := uot.NewConn(stream, *req)
		relayBidirectionalWithBuf(uotConn, upConn, 64*1024)
		return
	}

	pktConn, err := xcore.DialUDP(dialCtx, a.inst)
	if err != nil {
		return
	}
	defer pktConn.Close()

	uotConn := uot.NewConn(stream, *req)
	var wg sync.WaitGroup
	wg.Add(2)

	// UoT client -> Xray UDP outbound (guard FQDN destinations against nil-IP Xray dispatcher panic).
	go func() {
		defer wg.Done()
		pbuf := singBuf.NewSize(64 * 1024)
		defer pbuf.Release()
		for {
			pbuf.Reset()
			dest, err := uotConn.ReadPacket(pbuf)
			if pbuf.Len() > 0 && dest.IsValid() && dest.Port > 0 {
				var udpAddr *net.UDPAddr
				if dest.IsIP() {
					udpAddr = &net.UDPAddr{
						IP:   dest.Addr.Unmap().AsSlice(),
						Port: int(dest.Port),
					}
				} else if dest.IsFqdn() {
					if ip := resolveUoTFQDN(dialCtx, dest.Fqdn, a.spec.ExitIPMode); len(ip) > 0 {
						udpAddr = &net.UDPAddr{
							IP:   ip,
							Port: int(dest.Port),
						}
					}
				}
				if udpAddr != nil && len(udpAddr.IP) > 0 {
					_, _ = pktConn.WriteTo(pbuf.Bytes(), udpAddr)
				}
			}
			if err != nil {
				_ = pktConn.Close()
				return
			}
		}
	}()

	// Xray UDP outbound -> UoT client
	go func() {
		defer wg.Done()
		bufPtr := getRelayBuf(64 * 1024)
		defer putRelayBuf(bufPtr, 64*1024)
		buf := *bufPtr
		for {
			n, addr, err := pktConn.ReadFrom(buf)
			if n > 0 && addr != nil {
				_, _ = uotConn.WriteTo(buf[:n], addr)
			}
			if err != nil {
				_ = uotConn.Close()
				return
			}
		}
	}()

	wg.Wait()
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

func getRelayBuf(size int) *[]byte {
	if size >= 64*1024 {
		return relayBufPool64K.Get().(*[]byte)
	}
	return relayBufPool32K.Get().(*[]byte)
}

func putRelayBuf(p *[]byte, size int) {
	if p == nil {
		return
	}
	if size >= 64*1024 {
		relayBufPool64K.Put(p)
		return
	}
	relayBufPool32K.Put(p)
}

func relayBidirectional(a, b net.Conn) {
	relayBidirectionalWithBuf(a, b, 32*1024)
}

func relayBidirectionalWithBuf(a, b net.Conn, bufSize int) {
	if bufSize <= 0 {
		bufSize = 32 * 1024
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		bp := getRelayBuf(bufSize)
		defer putRelayBuf(bp, bufSize)
		_, _ = io.CopyBuffer(b, a, (*bp)[:bufSize])
		if cw, ok := b.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
			_ = b.SetReadDeadline(time.Now().Add(10 * time.Second))
		} else {
			_ = b.SetReadDeadline(time.Now().Add(2 * time.Second))
		}
	}()

	bp := getRelayBuf(bufSize)
	_, _ = io.CopyBuffer(a, b, (*bp)[:bufSize])
	putRelayBuf(bp, bufSize)
	if cw, ok := a.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		_ = a.SetReadDeadline(time.Now().Add(10 * time.Second))
	} else {
		_ = a.SetReadDeadline(time.Now().Add(2 * time.Second))
	}
	wg.Wait()
}

func loadAnyTLSCert(spec protocol.InboundRuntimeSpec, extra map[string]any) (tls.Certificate, error) {
	// 1. Custom certificate files inside streamSettings.tlsSettings.certificates
	if ss, ok := extra["streamSettings"].(map[string]any); ok {
		if ts, ok := ss["tlsSettings"].(map[string]any); ok {
			if certs, ok := ts["certificates"].([]any); ok && len(certs) > 0 {
				if c0, ok := certs[0].(map[string]any); ok {
					cf, _ := c0["certificateFile"].(string)
					kf, _ := c0["keyFile"].(string)
					if cf != "" && kf != "" {
						return tls.LoadX509KeyPair(cf, kf)
					}
				}
			}
		}
	}
	if cf, _ := extra["certFile"].(string); strings.TrimSpace(cf) != "" {
		if kf, _ := extra["keyFile"].(string); strings.TrimSpace(kf) != "" {
			return tls.LoadX509KeyPair(strings.TrimSpace(cf), strings.TrimSpace(kf))
		}
	}
	// 2. Persistent ACME or auto-generated PEM stored in SettingsJSON by Master
	certPEM, _ := extra["tlsCertPem"].(string)
	keyPEM, _ := extra["tlsKeyPem"].(string)
	if strings.TrimSpace(certPEM) != "" && strings.TrimSpace(keyPEM) != "" {
		return tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	}
	// 3. Fallback in-memory self-signed ECDSA certificate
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

type uotDNSEntry struct {
	ip        net.IP
	expiresAt time.Time
}

var (
	uotDNSMu    sync.RWMutex
	uotDNSCache = make(map[string]uotDNSEntry)
)

func resolveUoTFQDN(ctx context.Context, fqdn string, exitMode protocol.IPStackMode) net.IP {
	fqdn = strings.ToLower(strings.TrimSpace(fqdn))
	if fqdn == "" {
		return nil
	}
	cacheKey := string(exitMode) + "|" + fqdn
	now := time.Now()
	uotDNSMu.RLock()
	if ent, ok := uotDNSCache[cacheKey]; ok && now.Before(ent.expiresAt) {
		uotDNSMu.RUnlock()
		return ent.ip
	}
	uotDNSMu.RUnlock()

	resCtx, resCancel := context.WithTimeout(ctx, 3*time.Second)
	ips, err := net.DefaultResolver.LookupIPAddr(resCtx, fqdn)
	resCancel()
	if err != nil || len(ips) == 0 {
		return nil
	}

	var v4, v6 net.IP
	for _, ia := range ips {
		if len(ia.IP) == 0 {
			continue
		}
		if ip4 := ia.IP.To4(); ip4 != nil {
			if v4 == nil {
				v4 = ip4
			}
		} else if v6 == nil {
			v6 = ia.IP
		}
	}
	var chosen net.IP
	switch exitMode {
	case protocol.IPModeV4Only:
		chosen = v4
	case protocol.IPModeV6Only:
		chosen = v6
	case protocol.IPModeDualPreferV6:
		if v6 != nil {
			chosen = v6
		} else {
			chosen = v4
		}
	default:
		if v4 != nil {
			chosen = v4
		} else {
			chosen = v6
		}
	}
	if chosen == nil {
		return nil
	}

	uotDNSMu.Lock()
	if len(uotDNSCache) >= 256 {
		for k, v := range uotDNSCache {
			if !now.Before(v.expiresAt) {
				delete(uotDNSCache, k)
			}
		}
		if len(uotDNSCache) >= 256 {
			clear(uotDNSCache)
		}
	}
	uotDNSCache[cacheKey] = uotDNSEntry{ip: chosen, expiresAt: now.Add(60 * time.Second)}
	uotDNSMu.Unlock()
	return chosen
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

func startAnyTLSClientBridge(parentCtx context.Context, ch protocol.ChainOutboundSpec) (*anytlsClientBridge, protocol.ChainOutboundSpec, error) {
	extra := map[string]any{}
	if len(ch.SettingsJSON) > 0 {
		_ = json.Unmarshal(ch.SettingsJSON, &extra)
	}
	password, _ := extra["password"].(string)
	sni, _ := extra["sni"].(string)
	certSha256, _ := extra["certSha256"].(string)
	targetHost := strings.Trim(strings.TrimSpace(ch.TargetHost), "[]")
	if sni == "" {
		sni = targetHost
	}
	targetAddr := net.JoinHostPort(targetHost, strconv.Itoa(ch.TargetPort))

	ctx, cancel := context.WithCancel(parentCtx)
	cli, err := singanytls.NewClient(ctx, singanytls.ClientConfig{
		Password:                 password,
		IdleSessionCheckInterval: 30 * time.Second,
		IdleSessionTimeout:       60 * time.Second,
		MinIdleSession:           0,
		Logger:                   singLogger.NOP(),
		DialOut: func(dctx context.Context) (net.Conn, error) {
			dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
			raw, err := dialer.DialContext(dctx, "tcp", targetAddr)
			if err != nil {
				return nil, err
			}
			if tc, ok := raw.(*net.TCPConn); ok {
				_ = tc.SetNoDelay(true)
			}
			tlsCfg := &tls.Config{
				ServerName: sni,
				NextProtos: []string{"h2", "http/1.1"},
				MinVersion: tls.VersionTLS12,
			}
			if pin := strings.ToLower(strings.TrimSpace(certSha256)); len(pin) == 64 {
				// Self-signed or pinned cert: disable standard CA chain check and verify exact leaf SHA-256.
				tlsCfg.InsecureSkipVerify = true
				tlsCfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
					if len(rawCerts) == 0 {
						return errors.New("missing peer certificate")
					}
					sum := sha256.Sum256(rawCerts[0])
					if hex.EncodeToString(sum[:]) != pin {
						return errors.New("anytls landing cert sha256 mismatch")
					}
					return nil
				}
			}
			tc := tls.Client(raw, tlsCfg)
			if err := tc.HandshakeContext(dctx); err != nil {
				_ = raw.Close()
				return nil, err
			}
			return tc, nil
		},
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
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))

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

	upConn, err := b.client.CreateProxy(b.ctx, dest)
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
	_ = c.SetDeadline(time.Time{})

	relayBidirectional(c, upConn)
}
