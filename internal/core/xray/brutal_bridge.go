package xray

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"

	"w-ui/internal/agent/brutal"
	"w-ui/pkg/protocol"
)

// brutalInboundManager manages transparent zero-copy TCP Brutal / Skyline listeners sitting in front
// of embedded Xray TCP inbounds. Xray listens on an ephemeral 127.0.0.1 port with acceptProxyProtocol=true
// so real client IP:port is preserved 100% for WuiDispatcher IP limits, online tracking, and audit logs.
type brutalInboundManager struct {
	mu      sync.Mutex
	ctrl    *brutal.Controller
	proxies []*brutal.TransparentProxy
}

func newBrutalInboundManager() *brutalInboundManager {
	return &brutalInboundManager{}
}

func (m *brutalInboundManager) SetController(ctrl *brutal.Controller) {
	m.mu.Lock()
	m.ctrl = ctrl
	m.mu.Unlock()
}

func (m *brutalInboundManager) Controller() *brutal.Controller {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ctrl
}

func (m *brutalInboundManager) Stop() {
	m.mu.Lock()
	proxies := m.proxies
	m.proxies = nil
	m.mu.Unlock()
	for _, p := range proxies {
		p.Close()
	}
}

// PrepareInbounds inspects cfg.Inbounds and rewrites any TCP-capable Xray inbound that has
// settings_json.tcpBrutal.enabled == true so that:
//  1. Xray binds 127.0.0.1:<ephemeral_port> with streamSettings.sockopt.acceptProxyProtocol = true
//  2. TransparentProxy binds the original public ListenAddr:ListenPort and splices via PROXY v2
//  3. Shadowsocks/SS2022 inbounds with UDP enabled automatically get a companion UDP-only inbound
//     on the original public port so UDP relay keeps working seamlessly alongside TCP Brutal.
//
// AnyTLS inbounds are NOT proxied here because anytlsInbound attaches Brutal directly on Accept().
func (m *brutalInboundManager) PrepareInbounds(cfg *protocol.ConfigSyncPayload) (*protocol.ConfigSyncPayload, []brutal.ProxySpec, error) {
	if cfg == nil {
		return nil, nil, nil
	}
	ctrl := m.Controller()
	if ctrl == nil {
		return cfg, nil, nil
	}

	out := *cfg
	out.Inbounds = make([]protocol.InboundRuntimeSpec, 0, len(cfg.Inbounds))
	out.ChainOutbounds = append([]protocol.ChainOutboundSpec(nil), cfg.ChainOutbounds...)
	var planned []brutal.ProxySpec

	chainByTag := make(map[string]protocol.ChainOutboundSpec, len(cfg.ChainOutbounds))
	for _, ch := range cfg.ChainOutbounds {
		chainByTag[ch.TransitInboundTag] = ch
	}

	for _, spec := range cfg.Inbounds {
		protoLow := strings.ToLower(strings.TrimSpace(spec.Protocol))
		bs := protocol.ParseInboundBrutalSpec(spec.SettingsJSON)
		if !bs.Enabled || !protocol.SupportsTCPBrutalProtocol(protoLow) || protoLow == "anytls" {
			out.Inbounds = append(out.Inbounds, spec)
			continue
		}

		// Allocate a free local loopback port for Xray's internal listener.
		internalPort, err := allocLoopbackTCPPort()
		if err != nil {
			return nil, nil, fmt.Errorf("alloc brutal loopback port for %q: %w", spec.Tag, err)
		}

		extra := map[string]any{}
		if len(spec.SettingsJSON) > 0 {
			_ = json.Unmarshal(spec.SettingsJSON, &extra)
		}

		// Determine public bind address matching W-UI EntryIPMode & optional explicit override.
		publicHost := ListenAddressForEntry(spec.EntryIPMode)
		if override, ok := extra["listen"].(string); ok && strings.TrimSpace(override) != "" {
			publicHost = strings.TrimSpace(override)
		}
		listenNet := "tcp"
		if publicHost == "0.0.0.0" || spec.EntryIPMode == protocol.IPModeV4Only {
			listenNet = "tcp4"
		} else if spec.EntryIPMode == protocol.IPModeV6Only {
			listenNet = "tcp6"
		}

		// If Shadowsocks/SS2022 serves both TCP and UDP, keep UDP directly on the public port via a companion spec.
		isSS := protoLow == "ss2022" || protoLow == "shadowsocks2022" || protoLow == "shadowsocks" || protoLow == "ss"
		if isSS {
			netStr, _ := extra["network"].(string)
			if strings.TrimSpace(netStr) == "" {
				netStr = "tcp,udp"
			}
			if strings.Contains(strings.ToLower(netStr), "udp") {
				udpExtra := cloneJSONMap(extra)
				udpExtra["network"] = "udp"
				delete(udpExtra, "tcpBrutal")
				udpBytes, _ := json.Marshal(udpExtra)
				udpSpec := spec
				udpSpec.Tag = spec.Tag + "__udp"
				udpSpec.SettingsJSON = udpBytes
				out.Inbounds = append(out.Inbounds, udpSpec)
				if ch, ok := chainByTag[spec.Tag]; ok {
					chCopy := ch
					chCopy.TransitInboundTag = udpSpec.Tag
					out.ChainOutbounds = append(out.ChainOutbounds, chCopy)
				}
			}
			extra["network"] = "tcp"
		}

		// Rewrite the TCP Xray inbound onto 127.0.0.1:<internalPort> with PROXY protocol v2 enabled.
		tcpExtra := cloneJSONMap(extra)
		tcpExtra["listen"] = "127.0.0.1"
		tcpExtra["__wui_accept_proxy_protocol"] = true
		tcpBytes, _ := json.Marshal(tcpExtra)

		tcpSpec := spec
		tcpSpec.ListenPort = internalPort
		tcpSpec.SettingsJSON = tcpBytes
		out.Inbounds = append(out.Inbounds, tcpSpec)

		planned = append(planned, brutal.ProxySpec{
			Key:           "inbound:" + spec.Tag,
			Kind:          "inbound",
			Name:          spec.Tag,
			ListenNetwork: listenNet,
			ListenAddr:    publicHost,
			ListenPort:    spec.ListenPort,
			TargetAddr:    fmt.Sprintf("127.0.0.1:%d", internalPort),
			Engine:        bs.Engine,
			Strategy:      bs.Strategy,
			RateMbps:      bs.RateMbps,
			CwndGain:      bs.CwndGain,
			ProxyProtocol: true,
		})
	}

	return &out, planned, nil
}

// StartPlanned binds all planned public transparent Brutal listeners (called after Xray inst.Start()).
func (m *brutalInboundManager) StartPlanned(ctx context.Context, planned []brutal.ProxySpec) error {
	if len(planned) == 0 {
		return nil
	}
	ctrl := m.Controller()
	started := make([]*brutal.TransparentProxy, 0, len(planned))
	for _, sp := range planned {
		prx, err := brutal.StartTransparentProxy(ctx, ctrl, sp)
		if err != nil {
			for _, s := range started {
				s.Close()
			}
			return fmt.Errorf("start brutal transparent listener for %q (:%d): %w", sp.Name, sp.ListenPort, err)
		}
		started = append(started, prx)
	}
	m.mu.Lock()
	m.proxies = append(m.proxies, started...)
	m.mu.Unlock()
	return nil
}

func allocLoopbackTCPPort() (int, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func cloneJSONMap(src map[string]any) map[string]any {
	b, err := json.Marshal(src)
	if err != nil {
		cp := make(map[string]any, len(src))
		for k, v := range src {
			cp[k] = v
		}
		return cp
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}
