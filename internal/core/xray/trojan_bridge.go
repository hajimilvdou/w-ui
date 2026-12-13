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
	"time"

	"w-ui/pkg/protocol"
)

// trojanChainManager manages local loopback SOCKS5 -> Trojan-TLS chain bridges for
// server-side node_to_node chains whose landing hop uses Trojan.
// Using an in-process Go Trojan wire client avoids Xray-core's upstream Trojan outbound
// BufferedWriter bug ("common/buf: buffer is full") on >2KB HTTP POST/upload payloads.
type trojanChainManager struct {
	mu      sync.Mutex
	bridges []*trojanClientBridge
}

func newTrojanChainManager() *trojanChainManager {
	return &trojanChainManager{}
}

func (m *trojanChainManager) Stop() {
	m.mu.Lock()
	bridges := m.bridges
	m.bridges = nil
	m.mu.Unlock()
	for _, br := range bridges {
		br.Close()
	}
}

// PrepareChainBridges rewrites any ChainOutboundSpec whose Protocol=="trojan" into a local
// loopback SOCKS5 endpoint backed by trojanClientBridge.
func (m *trojanChainManager) PrepareChainBridges(parentCtx context.Context, chains []protocol.ChainOutboundSpec) ([]protocol.ChainOutboundSpec, error) {
	if len(chains) == 0 {
		return nil, nil
	}
	out := make([]protocol.ChainOutboundSpec, 0, len(chains))
	var created []*trojanClientBridge
	for _, ch := range chains {
		if !strings.EqualFold(strings.TrimSpace(ch.Protocol), "trojan") {
			out = append(out, ch)
			continue
		}
		br, rewritten, err := startTrojanClientBridge(parentCtx, ch)
		if err != nil {
			for _, b := range created {
				b.Close()
			}
			return nil, fmt.Errorf("start trojan chain bridge for %q: %w", ch.OutboundTag, err)
		}
		created = append(created, br)
		out = append(out, rewritten)
	}
	m.mu.Lock()
	m.bridges = append(m.bridges, created...)
	m.mu.Unlock()
	return out, nil
}

type trojanClientBridge struct {
	listener   net.Listener
	targetAddr string
	sni        string
	certPin    string
	keyHex     [56]byte
	user       string
	pass       string
	ctx        context.Context
	cancel     context.CancelFunc

	connsMu sync.Mutex
	conns   map[net.Conn]struct{}
	closed  bool
}

func startTrojanClientBridge(parentCtx context.Context, ch protocol.ChainOutboundSpec) (*trojanClientBridge, protocol.ChainOutboundSpec, error) {
	var parsed struct {
		Settings struct {
			Servers []struct {
				Address  string `json:"address"`
				Port     int    `json:"port"`
				Password string `json:"password"`
			} `json:"servers"`
		} `json:"settings"`
		StreamSettings struct {
			TLSSettings struct {
				ServerName        string `json:"serverName"`
				PinnedPeerCertSha string `json:"pinnedPeerCertSha256"`
			} `json:"tlsSettings"`
		} `json:"streamSettings"`
	}
	_ = json.Unmarshal(ch.SettingsJSON, &parsed)

	targetHost := strings.Trim(strings.TrimSpace(ch.TargetHost), "[]")
	targetPort := ch.TargetPort
	password := ""
	if len(parsed.Settings.Servers) > 0 {
		if parsed.Settings.Servers[0].Address != "" {
			targetHost = strings.Trim(strings.TrimSpace(parsed.Settings.Servers[0].Address), "[]")
		}
		if parsed.Settings.Servers[0].Port > 0 {
			targetPort = parsed.Settings.Servers[0].Port
		}
		password = parsed.Settings.Servers[0].Password
	}
	if password == "" {
		return nil, protocol.ChainOutboundSpec{}, errors.New("missing trojan landing password")
	}
	sni := strings.TrimSpace(parsed.StreamSettings.TLSSettings.ServerName)
	if sni == "" {
		sni = targetHost
	}
	certPin := strings.ToLower(strings.TrimSpace(parsed.StreamSettings.TLSSettings.PinnedPeerCertSha))

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, protocol.ChainOutboundSpec{}, err
	}

	tok := make([]byte, 16)
	_, _ = rand.Read(tok)
	bridgeUser := "wui-trj-br"
	bridgePass := hex.EncodeToString(tok)

	// Trojan auth key is lowercase hex(SHA224(password)) (56 ASCII bytes).
	sum := sha256.Sum224([]byte(password))
	var keyHex [56]byte
	hex.Encode(keyHex[:], sum[:])

	ctx, cancel := context.WithCancel(parentCtx)
	br := &trojanClientBridge{
		listener:   ln,
		targetAddr: net.JoinHostPort(targetHost, strconv.Itoa(targetPort)),
		sni:        sni,
		certPin:    certPin,
		keyHex:     keyHex,
		user:       bridgeUser,
		pass:       bridgePass,
		ctx:        ctx,
		cancel:     cancel,
		conns:      make(map[net.Conn]struct{}),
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

func (b *trojanClientBridge) trackConn(c net.Conn) bool {
	b.connsMu.Lock()
	defer b.connsMu.Unlock()
	if b.closed {
		return false
	}
	b.conns[c] = struct{}{}
	return true
}

func (b *trojanClientBridge) untrackConn(c net.Conn) {
	b.connsMu.Lock()
	if b.conns != nil {
		delete(b.conns, c)
	}
	b.connsMu.Unlock()
}

func (b *trojanClientBridge) Close() {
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
}

func (b *trojanClientBridge) acceptLoop() {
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

func (b *trojanClientBridge) dialTrojan(ctx context.Context, atyp byte, addrBytes []byte, port uint16) (net.Conn, error) {
	raw, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", b.targetAddr)
	if err != nil {
		return nil, err
	}
	if tc, ok := raw.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	tlsCfg := &tls.Config{
		ServerName: b.sni,
		NextProtos: []string{"http/1.1"},
		MinVersion: tls.VersionTLS12,
	}
	if len(b.certPin) == 64 {
		tlsCfg.InsecureSkipVerify = true
		tlsCfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("missing peer certificate")
			}
			sum := sha256.Sum256(rawCerts[0])
			if hex.EncodeToString(sum[:]) != b.certPin {
				return errors.New("trojan landing cert sha256 mismatch")
			}
			return nil
		}
	}
	tc := tls.Client(raw, tlsCfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}

	// Build Trojan TCP header: 56B hex(sha224) + "\r\n" + cmd(1) + atyp(1) + addr + port(2) + "\r\n"
	hdr := make([]byte, 0, 64+len(addrBytes))
	hdr = append(hdr, b.keyHex[:]...)
	hdr = append(hdr, '\r', '\n', 0x01, atyp)
	hdr = append(hdr, addrBytes...)
	var pbuf [2]byte
	binary.BigEndian.PutUint16(pbuf[:], port)
	hdr = append(hdr, pbuf[:]...)
	hdr = append(hdr, '\r', '\n')
	if _, err := tc.Write(hdr); err != nil {
		_ = tc.Close()
		return nil, err
	}
	return tc, nil
}

func (b *trojanClientBridge) handleSocks5(c net.Conn) {
	defer func() {
		b.untrackConn(c)
		_ = c.Close()
	}()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))

	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if _, err := c.Write([]byte{0x05, 0x02}); err != nil {
		return
	}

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

	reqHdr := make([]byte, 4)
	if _, err := io.ReadFull(c, reqHdr); err != nil || reqHdr[0] != 0x05 || reqHdr[1] != 0x01 {
		_, _ = c.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	atyp := reqHdr[3]
	var addrBytes []byte
	switch atyp {
	case 0x01:
		ip := make([]byte, 4)
		if _, err := io.ReadFull(c, ip); err != nil {
			return
		}
		a, _ := netip.AddrFromSlice(ip)
		_ = a
		addrBytes = ip
	case 0x03:
		dl := make([]byte, 1)
		if _, err := io.ReadFull(c, dl); err != nil {
			return
		}
		dom := make([]byte, dl[0])
		if _, err := io.ReadFull(c, dom); err != nil {
			return
		}
		addrBytes = append([]byte{dl[0]}, dom...)
	case 0x04:
		ip := make([]byte, 16)
		if _, err := io.ReadFull(c, ip); err != nil {
			return
		}
		addrBytes = ip
	default:
		_, _ = c.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(c, portBuf); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(portBuf)

	upConn, err := b.dialTrojan(b.ctx, atyp, addrBytes, port)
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

	relayBidirectional(b.ctx, c, upConn, &relayBufPool32K)
}
