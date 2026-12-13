package xray

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"

	"w-ui/pkg/protocol"
)

// trojanChainManager manages local loopback SOCKS5 -> Trojan-TLS chain bridges for
// server-side node_to_node chains whose landing hop uses Trojan.
// Using an in-process Go Trojan wire client avoids Xray-core's upstream Trojan outbound
// BufferedWriter bug ("common/buf: buffer is full") on >2KB HTTP POST/upload payloads.
type trojanChainManager struct {
	mu      sync.Mutex
	bridges []*landingBridge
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
// loopback SOCKS5 endpoint backed by landingBridge.
func (m *trojanChainManager) PrepareChainBridges(parentCtx context.Context, chains []protocol.ChainOutboundSpec) ([]protocol.ChainOutboundSpec, error) {
	if len(chains) == 0 {
		return nil, nil
	}
	out := make([]protocol.ChainOutboundSpec, 0, len(chains))
	var created []*landingBridge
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

func parseTrojanLanding(ch protocol.ChainOutboundSpec) (*landingTLS, string, error) {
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
				ServerName string      `json:"serverName"`
				Pins       landingPins `json:"pinnedPeerCertSha256"`
			} `json:"tlsSettings"`
		} `json:"streamSettings"`
	}
	if err := decodeLandingSettings(ch.SettingsJSON, &parsed); err != nil {
		return nil, "", err
	}

	targetHost := ch.TargetHost
	targetPort := ch.TargetPort
	password := ""
	if len(parsed.Settings.Servers) > 0 {
		if parsed.Settings.Servers[0].Address != "" {
			targetHost = parsed.Settings.Servers[0].Address
		}
		if parsed.Settings.Servers[0].Port != 0 {
			targetPort = parsed.Settings.Servers[0].Port
		}
		password = parsed.Settings.Servers[0].Password
	}
	if password == "" {
		return nil, "", errLandingSettings
	}
	settings := parsed.StreamSettings.TLSSettings
	landing, err := newLandingTLS(targetHost, targetPort, settings.ServerName, settings.Pins, "http/1.1")
	return landing, password, err
}

func startTrojanClientBridge(parentCtx context.Context, ch protocol.ChainOutboundSpec) (*landingBridge, protocol.ChainOutboundSpec, error) {
	landing, password, err := parseTrojanLanding(ch)
	if err != nil {
		return nil, protocol.ChainOutboundSpec{}, err
	}
	b := newLandingBridge(parentCtx, "wui-trj-br")
	sum := sha256.Sum224([]byte(password))
	key := hex.EncodeToString(sum[:])
	b.dial = func(ctx context.Context, target []byte) (net.Conn, error) {
		conn, err := landing.dial(ctx)
		if err != nil {
			return nil, err
		}
		return conn, writeTrojanHeader(conn, key, target)
	}
	return b.start(ch)
}

// --- 保留目标地址的原始编码，认证和命令头在同一次写入中发送 ---
func writeTrojanHeader(w io.Writer, key string, target []byte) error {
	frame := make([]byte, 0, len(key)+5+len(target))
	frame = append(frame, key...)
	frame = append(frame, '\r', '\n', 1)
	frame = append(frame, target...)
	frame = append(frame, '\r', '\n')
	return writeBridgeFrame(w, frame)
}
