package protocol

import (
	"encoding/json"
	"slices"
	"strings"
)

// BrutalStrategy defines how TCP Brutal allocates bandwidth across concurrent users/connections.
type BrutalStrategy string

const (
	// BrutalStrategySmartAuto is the unified fused engine (S13: per-client v2 group_id +
	// adaptive 250/350/500ms tick + TCP_INFO kernel-queue-pressure elastic water-filling +
	// 3-tier loss-adaptive cwnd_gain + triple-trigger anti-collapse).
	BrutalStrategySmartAuto BrutalStrategy = "smart_auto"
	// BrutalStrategyGlobalPool is an optional advanced single-user unisolated mode sharing group_id=1.
	BrutalStrategyGlobalPool BrutalStrategy = "global_pool"
	// Legacy aliases preserved for backward compatibility; normalized transparently to BrutalStrategySmartAuto.
	BrutalStrategyActiveFair  BrutalStrategy = "active_fair"
	BrutalStrategyExtremeAuto BrutalStrategy = "extreme_auto"
)

// NormalizeBrutalStrategy maps empty or legacy strategy identifiers onto the canonical strategy.
// When allowInherit is true, empty string or "inherit" is preserved as "" (inherit node config).
func NormalizeBrutalStrategy(raw string, allowInherit bool) BrutalStrategy {
	switch BrutalStrategy(strings.ToLower(strings.TrimSpace(raw))) {
	case "", "inherit":
		if allowInherit {
			return ""
		}
		return BrutalStrategySmartAuto
	case BrutalStrategyGlobalPool:
		return BrutalStrategyGlobalPool
	default:
		// smart_auto, legacy active_fair, legacy extreme_auto, or unknown => unified fused engine.
		return BrutalStrategySmartAuto
	}
}

// BrutalEngineMode selects the underlying Linux sender-side TCP acceleration engine.
type BrutalEngineMode string

const (
	BrutalEngineAuto    BrutalEngineMode = "auto"    // Prefer Brutal v2 (or Skyline if explicitly chosen)
	BrutalEngineBrutal  BrutalEngineMode = "brutal"  // HyNetworks/tcp-brutal v2 DKMS kernel module (Linux >= 5.10)
	BrutalEngineSkyline BrutalEngineMode = "skyline" // CYBERVERSE-Research/skyline-speeder eBPF (Linux >= 6.12 + BTF)
)

// CustomBrutalPort configures a standalone transparent TCP port wrapper managed inside w-ui-agent
// for accelerating non-W-UI / external local or remote TCP services without extra sidecar processes.
type CustomBrutalPort struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Enabled       bool   `json:"enabled"`
	ListenPort    int    `json:"listen_port"`
	TargetAddr    string `json:"target_addr"`              // e.g. "127.0.0.1:443"
	Engine        string `json:"engine,omitempty"`         // "" (inherit node) | brutal | skyline
	Strategy      string `json:"strategy,omitempty"`       // "" (inherit node) | smart_auto | global_pool
	RateMbps      int    `json:"rate_mbps,omitempty"`      // 0 = inherit node total_rate_mbps
	CwndGain      int    `json:"cwnd_gain,omitempty"`      // 0 = inherit node cwnd_gain (tenths, 5..80)
	ProxyProtocol bool   `json:"proxy_protocol,omitempty"` // Emit PROXY protocol v2 header to target
}

// NodeBrutalConfig stores server-wide TCP Brutal / Skyline acceleration policy and custom port rules.
type NodeBrutalConfig struct {
	Enabled           bool               `json:"enabled"`
	DefaultEngine     BrutalEngineMode   `json:"default_engine,omitempty"`
	Strategy          BrutalStrategy     `json:"strategy,omitempty"`
	AutoProtect       *bool              `json:"auto_protect,omitempty"`        // nil => true (triple-trigger anti-collapse guard)
	RateConfigured    bool               `json:"rate_configured"`               // true once the user explicitly confirmed/saved this server's bandwidth ceiling
	TotalRateMbps     int                `json:"total_rate_mbps"`               // Total VPS pool ceiling in Mbps (runtime fallback 200 when unconfigured)
	PerClientMaxMbps  int                `json:"per_client_max_mbps,omitempty"` // 0 = allow single client to use full TotalRateMbps
	CwndGain          int                `json:"cwnd_gain"`                     // Base tenths: 15=1.5x, 20=2.0x, 25=2.5x (range 5..80)
	OverbookPct       int                `json:"overbook_pct,omitempty"`        // Retained for config backward compatibility (auto-adapted in smart_auto)
	KernelProfile     string             `json:"kernel_profile,omitempty"`      // standard (80% ack / 1.25x) | extreme (55% ack / 1.82x)
	SkylinePreset     string             `json:"skyline_preset,omitempty"`      // default | aggressive | high_loss
	SkylineRedundancy *bool              `json:"skyline_redundancy,omitempty"`  // First 64KiB 10ms dual-send (nil => true)
	CustomPorts       []CustomBrutalPort `json:"custom_ports,omitempty"`
}

// InboundBrutalSpec is stored under Inbound.SettingsJSON["tcpBrutal"] to enable transparent TCP
// acceleration on any individual W-UI TCP subscription inbound without changing client configs.
type InboundBrutalSpec struct {
	Enabled  bool   `json:"enabled"`
	Engine   string `json:"engine,omitempty"`    // "" (inherit node) | brutal | skyline
	Strategy string `json:"strategy,omitempty"`  // "" (inherit node) | smart_auto | global_pool
	RateMbps int    `json:"rate_mbps,omitempty"` // 0 = inherit node total_rate_mbps
	CwndGain int    `json:"cwnd_gain,omitempty"` // 0 = inherit node cwnd_gain
}

// DefaultNodeBrutalConfig returns opinionated extreme-performance defaults (smart_auto fused engine + triple-trigger guard).
func DefaultNodeBrutalConfig() NodeBrutalConfig {
	return NodeBrutalConfig{
		Enabled:           false,
		DefaultEngine:     BrutalEngineBrutal,
		Strategy:          BrutalStrategySmartAuto,
		AutoProtect:       new(true),
		TotalRateMbps:     200,
		PerClientMaxMbps:  0,
		CwndGain:          20,
		OverbookPct:       112,
		KernelProfile:     "standard",
		SkylinePreset:     "aggressive",
		SkylineRedundancy: new(true),
	}
}

// Clone 复制可变字段，让运行配置、回滚快照与调用方各自独立。
func (c NodeBrutalConfig) Clone() NodeBrutalConfig {
	if c.AutoProtect != nil {
		c.AutoProtect = new(*c.AutoProtect)
	}
	if c.SkylineRedundancy != nil {
		c.SkylineRedundancy = new(*c.SkylineRedundancy)
	}
	c.CustomPorts = slices.Clone(c.CustomPorts)
	return c
}

// Normalize clamps out-of-range values and fills safe defaults while preserving explicit toggles.
func (c *NodeBrutalConfig) Normalize() {
	if c == nil {
		return
	}
	switch BrutalEngineMode(strings.ToLower(strings.TrimSpace(string(c.DefaultEngine)))) {
	case BrutalEngineSkyline:
		c.DefaultEngine = BrutalEngineSkyline
	case BrutalEngineAuto:
		c.DefaultEngine = BrutalEngineAuto
	default:
		c.DefaultEngine = BrutalEngineBrutal
	}
	c.Strategy = NormalizeBrutalStrategy(string(c.Strategy), false)
	if c.AutoProtect == nil {
		c.AutoProtect = new(true)
	}
	if c.SkylineRedundancy == nil {
		c.SkylineRedundancy = new(true)
	}
	if c.TotalRateMbps <= 0 {
		c.TotalRateMbps = 200
	}
	if c.TotalRateMbps > 20000 {
		c.TotalRateMbps = 20000
	}
	if c.PerClientMaxMbps < 0 {
		c.PerClientMaxMbps = 0
	}
	if c.PerClientMaxMbps > c.TotalRateMbps {
		c.PerClientMaxMbps = c.TotalRateMbps
	}
	if c.CwndGain <= 0 {
		c.CwndGain = 20
	}
	if c.CwndGain < 5 {
		c.CwndGain = 5
	}
	if c.CwndGain > 80 {
		c.CwndGain = 80
	}
	if c.OverbookPct <= 0 {
		c.OverbookPct = 112
	}
	if c.OverbookPct < 100 {
		c.OverbookPct = 100
	}
	if c.OverbookPct > 200 {
		c.OverbookPct = 200
	}
	if strings.ToLower(strings.TrimSpace(c.KernelProfile)) == "extreme" {
		c.KernelProfile = "extreme"
	} else {
		c.KernelProfile = "standard"
	}
	switch strings.ToLower(strings.TrimSpace(c.SkylinePreset)) {
	case "default", "high_loss", "aggressive":
		c.SkylinePreset = strings.ToLower(strings.TrimSpace(c.SkylinePreset))
	default:
		c.SkylinePreset = "aggressive"
	}
	for i := range c.CustomPorts {
		cp := &c.CustomPorts[i]
		cp.ID = strings.TrimSpace(cp.ID)
		cp.Name = strings.TrimSpace(cp.Name)
		cp.TargetAddr = strings.TrimSpace(cp.TargetAddr)
		cp.Engine = strings.ToLower(strings.TrimSpace(cp.Engine))
		cp.Strategy = string(NormalizeBrutalStrategy(cp.Strategy, true))
		if cp.CwndGain > 80 {
			cp.CwndGain = 80
		}
		if cp.CwndGain > 0 && cp.CwndGain < 5 {
			cp.CwndGain = 5
		}
		if cp.RateMbps < 0 {
			cp.RateMbps = 0
		}
	}
}

// AutoProtectEnabled returns true unless explicitly disabled.
func (c *NodeBrutalConfig) AutoProtectEnabled() bool {
	if c == nil || c.AutoProtect == nil {
		return true
	}
	return *c.AutoProtect
}

// ParseNodeBrutalConfig unmarshals raw JSON from Node.BrutalConfigJSON and applies defaults.
func ParseNodeBrutalConfig(raw string) *NodeBrutalConfig {
	cfg := DefaultNodeBrutalConfig()
	raw = strings.TrimSpace(raw)
	if raw != "" && raw != "{}" && raw != "null" {
		_ = json.Unmarshal([]byte(raw), &cfg)
		// Legacy compatibility: configs saved before rate_configured existed are treated as
		// already configured when they explicitly stored total_rate_mbps or enabled=true.
		var rawFields map[string]json.RawMessage
		if json.Unmarshal([]byte(raw), &rawFields) == nil {
			if _, hasExplicitFlag := rawFields["rate_configured"]; !hasExplicitFlag {
				if _, hasRate := rawFields["total_rate_mbps"]; hasRate || cfg.Enabled {
					cfg.RateConfigured = true
				}
			}
		}
	}
	cfg.Normalize()
	return &cfg
}

// ParseInboundBrutalSpec extracts optional settings_json["tcpBrutal"] from an inbound specification.
func ParseInboundBrutalSpec(settingsJSON json.RawMessage) InboundBrutalSpec {
	if len(settingsJSON) == 0 {
		return InboundBrutalSpec{}
	}
	var wrapper struct {
		TCPBrutal *InboundBrutalSpec `json:"tcpBrutal"`
	}
	if err := json.Unmarshal(settingsJSON, &wrapper); err != nil || wrapper.TCPBrutal == nil {
		return InboundBrutalSpec{}
	}
	spec := *wrapper.TCPBrutal
	spec.Engine = strings.ToLower(strings.TrimSpace(spec.Engine))
	spec.Strategy = string(NormalizeBrutalStrategy(spec.Strategy, true))
	if spec.RateMbps < 0 {
		spec.RateMbps = 0
	}
	if spec.CwndGain > 80 {
		spec.CwndGain = 80
	}
	if spec.CwndGain > 0 && spec.CwndGain < 5 {
		spec.CwndGain = 5
	}
	return spec
}

// SupportsTCPBrutalProtocol returns true for inbound protocols that accept TCP client connections.
// Pure UDP protocols like Hysteria2 use QUIC Brutal natively and skip TCP transparent takeover.
func SupportsTCPBrutalProtocol(proto string) bool {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "hysteria2", "hysteria":
		return false
	default:
		return true
	}
}
