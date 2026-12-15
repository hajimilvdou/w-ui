package xray

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"strings"
	"sync"

	"w-ui/internal/agent/brutal"
	"w-ui/pkg/protocol"
)

// brutalInboundManager manages transparent zero-copy TCP Brutal v2 listeners sitting in front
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
	ctrl := m.ctrl
	m.mu.Unlock()
	if len(proxies) == 0 {
		return
	}
	closeAll := func() {
		for _, p := range proxies {
			p.Close()
		}
	}
	if ctrl != nil {
		ctrl.WithDeferredPortsSync(closeAll)
		return
	}
	closeAll()
}

type brutalInboundPlan struct {
	proxies       []brutal.ProxySpec
	companionTags map[string][]string
}

func newBrutalInboundPlan() *brutalInboundPlan {
	return &brutalInboundPlan{companionTags: make(map[string][]string)}
}

// PrepareInbounds inspects cfg.Inbounds and rewrites any TCP-capable Xray inbound that has
// settings_json.tcpBrutal.enabled == true so that:
//  1. Xray binds 127.0.0.1:<ephemeral_port> with streamSettings.sockopt.acceptProxyProtocol = true
//  2. TransparentProxy binds the original public ListenAddr:ListenPort and splices via PROXY v2
//  3. Shadowsocks/SS2022 inbounds with UDP enabled automatically get a companion UDP-only inbound
//     on the original public port so UDP relay keeps working seamlessly alongside TCP Brutal.
//
// AnyTLS inbounds are NOT proxied here because anytlsInbound attaches Brutal directly on Accept().
func (m *brutalInboundManager) PrepareInbounds(cfg *protocol.ConfigSyncPayload) (*protocol.ConfigSyncPayload, *brutalInboundPlan, error) {
	if cfg == nil || m.Controller() == nil {
		return cfg, newBrutalInboundPlan(), nil
	}
	return prepareBrutalInbounds(cfg, allocLoopbackTCPPort)
}

func prepareBrutalInbounds(cfg *protocol.ConfigSyncPayload, allocate func() (int, error)) (*protocol.ConfigSyncPayload, *brutalInboundPlan, error) {
	out := *cfg
	out.Inbounds = make([]protocol.InboundRuntimeSpec, 0, len(cfg.Inbounds))
	out.ChainOutbounds = append([]protocol.ChainOutboundSpec(nil), cfg.ChainOutbounds...)
	planned := newBrutalInboundPlan()

	chainByTag := make(map[string]protocol.ChainOutboundSpec, len(cfg.ChainOutbounds))
	for _, ch := range cfg.ChainOutbounds {
		chainByTag[ch.TransitInboundTag] = ch
	}

	for _, spec := range cfg.Inbounds {
		protoLow := strings.ToLower(strings.TrimSpace(spec.Protocol))
		if !protocol.SupportsTCPBrutalProtocol(protoLow) || protoLow == "anytls" {
			out.Inbounds = append(out.Inbounds, spec)
			continue
		}
		bs := protocol.ParseInboundBrutalSpec(spec.SettingsJSON)
		if !bs.Enabled {
			out.Inbounds = append(out.Inbounds, spec)
			continue
		}

		extra, err := entrySettings(spec.SettingsJSON)
		if err != nil {
			return nil, nil, fmt.Errorf("brutal inbound %q: %w", spec.Tag, err)
		}

		listenNet, publicHost, err := entryListener(spec.EntryIPMode, extra)
		if err != nil {
			return nil, nil, fmt.Errorf("brutal inbound %q: %w", spec.Tag, err)
		}
		// --- 预检只展开 TCP 和 UDP 入站，沿用原端口编译，不申请回环端口 ---
		internalPort := spec.ListenPort
		if allocate != nil {
			internalPort, err = allocate()
			if err != nil {
				return nil, nil, fmt.Errorf("alloc brutal loopback port for %q: %w", spec.Tag, err)
			}
		}

		// If Shadowsocks/SS2022 serves both TCP and UDP, keep UDP directly on the public port via a companion spec.
		isSS := protoLow == "ss2022" || protoLow == "shadowsocks2022" || protoLow == "shadowsocks" || protoLow == "ss"
		if isSS {
			netStr, _ := extra["network"].(string)
			if strings.TrimSpace(netStr) == "" {
				netStr = "tcp,udp"
			}
			if strings.Contains(strings.ToLower(netStr), "udp") {
				// --- 仅改顶层字段，保留嵌套设置和大整数，避免重复编解码 ---
				udpExtra := maps.Clone(extra)
				udpExtra["network"] = "udp"
				delete(udpExtra, "tcpBrutal")
				udpBytes, err := json.Marshal(udpExtra)
				if err != nil {
					return nil, nil, fmt.Errorf("encode UDP companion %q: %w", spec.Tag, err)
				}
				udpSpec := spec
				udpSpec.Tag = spec.Tag + "__udp"
				udpSpec.SettingsJSON = udpBytes
				out.Inbounds = append(out.Inbounds, udpSpec)
				// --- 只关联实际生成的入站，独立入站也可能使用同样的后缀 ---
				planned.companionTags[spec.Tag] = []string{udpSpec.Tag}
				if ch, ok := chainByTag[spec.Tag]; ok {
					chCopy := ch
					chCopy.TransitInboundTag = udpSpec.Tag
					out.ChainOutbounds = append(out.ChainOutbounds, chCopy)
				}
			}
			extra["network"] = "tcp"
		}

		// Rewrite the TCP Xray inbound onto 127.0.0.1:<internalPort> with PROXY protocol v2 enabled.
		extra["__wui_accept_proxy_protocol"] = true
		extra["listen"] = net.IPv4(127, 0, 0, 1).String()
		tcpBytes, err := json.Marshal(extra)
		if err != nil {
			return nil, nil, fmt.Errorf("encode TCP loopback %q: %w", spec.Tag, err)
		}

		tcpSpec := spec
		// --- 公网端已限制地址族，内部固定走 IPv4 回环，PROXY 头仍可携带 IPv6 ---
		tcpSpec.EntryIPMode = protocol.IPModeDualPreferV4
		tcpSpec.ListenPort = internalPort
		tcpSpec.SettingsJSON = tcpBytes
		out.Inbounds = append(out.Inbounds, tcpSpec)

		planned.proxies = append(planned.proxies, brutal.ProxySpec{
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
// Coalesces all RegisterPort calls into a single port-change notification (M03).
func (m *brutalInboundManager) StartPlanned(ctx context.Context, planned []brutal.ProxySpec) error {
	if len(planned) == 0 {
		return nil
	}
	ctrl := m.Controller()
	var started []*brutal.TransparentProxy
	var startErr error
	run := func() {
		started = make([]*brutal.TransparentProxy, 0, len(planned))
		for _, sp := range planned {
			prx, err := brutal.StartTransparentProxy(ctx, ctrl, sp)
			if err != nil {
				for _, s := range started {
					s.Close()
				}
				started = nil
				startErr = fmt.Errorf("start brutal transparent listener for %q (:%d): %w", sp.Name, sp.ListenPort, err)
				return
			}
			started = append(started, prx)
		}
	}
	if ctrl != nil {
		ctrl.WithDeferredPortsSync(run)
	} else {
		run()
	}
	if startErr != nil {
		return startErr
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
