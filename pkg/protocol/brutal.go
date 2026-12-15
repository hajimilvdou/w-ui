package protocol

import (
	"encoding/json"
	"fmt"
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

const (
	MinBrutalRateMbps     = 5
	MaxBrutalRateMbps     = 20000
	DefaultBrutalRateMbps = 200
)

// IsIndependentBrutalRate reports whether a per-port rate defines an independent Brutal pool (5..20000 Mbps).
func IsIndependentBrutalRate(rateMbps int) bool {
	return rateMbps >= MinBrutalRateMbps && rateMbps <= MaxBrutalRateMbps
}

// IsInvalidLegacyPortRate reports whether a stored per-port rate falls in the invalid
// positive gap 1..4 Mbps (legacy DB values must NOT be silently amplified to the shared pool).
func IsInvalidLegacyPortRate(rateMbps int) bool {
	return rateMbps > 0 && rateMbps < MinBrutalRateMbps
}

// ValidatePortBrutalRate validates a per-port rate submitted via API: 0 = inherit node pool, 5..20000 = independent pool (R02).
func ValidatePortBrutalRate(rateMbps int) error {
	if rateMbps == 0 {
		return nil
	}
	if !IsIndependentBrutalRate(rateMbps) {
		return fmt.Errorf("单端口独立限速需为 0（继承本机带宽）或在 %d ~ %d Mbps 之间", MinBrutalRateMbps, MaxBrutalRateMbps)
	}
	return nil
}

// BrutalEngineMode selects the underlying Linux sender-side TCP acceleration engine (unified S13 TCP Brutal v2).
type BrutalEngineMode string

const (
	BrutalEngineBrutal BrutalEngineMode = "brutal" // HyNetworks/tcp-brutal v2 DKMS kernel module (Linux >= 5.10)
)

// CustomBrutalPort configures a standalone transparent TCP port wrapper managed inside w-ui-agent
// for accelerating non-W-UI / external local or remote TCP services without extra sidecar processes.
type CustomBrutalPort struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Enabled       bool   `json:"enabled"`
	ListenPort    int    `json:"listen_port"`
	TargetAddr    string `json:"target_addr"`              // e.g. "127.0.0.1:443"
	Engine        string `json:"engine,omitempty"`         // "" | brutal
	Strategy      string `json:"strategy,omitempty"`       // "" (inherit node) | smart_auto | global_pool
	RateMbps      int    `json:"rate_mbps,omitempty"`      // 0 = inherit node total_rate_mbps
	CwndGain      int    `json:"cwnd_gain,omitempty"`      // 0 = inherit node cwnd_gain (tenths, 5..80)
	ProxyProtocol bool   `json:"proxy_protocol,omitempty"` // Emit PROXY protocol v2 header to target
}

// NodeBrutalConfig stores server-wide S13 TCP Brutal v2 acceleration policy and custom port rules.
type NodeBrutalConfig struct {
	Enabled               bool               `json:"enabled"`
	DefaultEngine         BrutalEngineMode   `json:"default_engine,omitempty"`
	Strategy              BrutalStrategy     `json:"strategy,omitempty"`
	AutoProtect           *bool              `json:"auto_protect,omitempty"`            // nil => true (triple-trigger anti-collapse guard)
	RateConfigured        bool               `json:"rate_configured"`                   // true once the user explicitly confirmed/saved this server's bandwidth ceiling
	TotalRateMbps         int                `json:"total_rate_mbps"`                   // Total VPS pool ceiling in Mbps (runtime fallback 200 when unconfigured)
	PerClientMaxMbps      int                `json:"per_client_max_mbps,omitempty"`     // 0 = allow single client to use full TotalRateMbps
	CwndGain              int                `json:"cwnd_gain"`                         // Base tenths: 15=1.5x, 20=2.0x, 25=2.5x (range 5..80)
	OverbookPct           int                `json:"overbook_pct,omitempty"`            // Retained for config backward compatibility (auto-adapted in smart_auto)
	KernelProfile         string             `json:"kernel_profile,omitempty"`          // standard (80% ack / 1.25x) | extreme (55% ack / 1.82x)
	FirstPacketRedundancy *bool              `json:"first_packet_redundancy,omitempty"` // Built-in TC eBPF SYN-ACK & first-16KiB budgeted +10ms dual-send (Linux >= 5.10, nil => false)
	CustomPorts           []CustomBrutalPort `json:"custom_ports,omitempty"`
}

// InboundBrutalSpec is stored under Inbound.SettingsJSON["tcpBrutal"] to enable transparent TCP
// acceleration on any individual W-UI TCP subscription inbound without changing client configs.
type InboundBrutalSpec struct {
	Enabled  bool   `json:"enabled"`
	Engine   string `json:"engine,omitempty"`    // "" | brutal
	Strategy string `json:"strategy,omitempty"`  // "" (inherit node) | smart_auto | global_pool
	RateMbps int    `json:"rate_mbps,omitempty"` // 0 = inherit node total_rate_mbps
	CwndGain int    `json:"cwnd_gain,omitempty"` // 0 = inherit node cwnd_gain
}

// DefaultNodeBrutalConfig returns opinionated extreme-performance defaults (smart_auto fused engine + triple-trigger guard).
func DefaultNodeBrutalConfig() NodeBrutalConfig {
	return NodeBrutalConfig{
		Enabled:          false,
		DefaultEngine:    BrutalEngineBrutal,
		Strategy:         BrutalStrategySmartAuto,
		AutoProtect:      new(true),
		TotalRateMbps:    200,
		PerClientMaxMbps: 0,
		CwndGain:         20,
		OverbookPct:      112,
		KernelProfile:    "standard",
	}
}

// Clone 复制可变字段，让运行配置、回滚快照与调用方各自独立。
func (c NodeBrutalConfig) Clone() NodeBrutalConfig {
	if c.AutoProtect != nil {
		c.AutoProtect = new(*c.AutoProtect)
	}
	if c.FirstPacketRedundancy != nil {
		c.FirstPacketRedundancy = new(*c.FirstPacketRedundancy)
	}
	c.CustomPorts = slices.Clone(c.CustomPorts)
	return c
}

// Normalize clamps out-of-range values and fills safe defaults while preserving explicit toggles.
func (c *NodeBrutalConfig) Normalize() {
	if c == nil {
		return
	}
	c.DefaultEngine = BrutalEngineBrutal
	c.Strategy = NormalizeBrutalStrategy(string(c.Strategy), false)
	if c.AutoProtect == nil {
		c.AutoProtect = new(true)
	}
	if c.TotalRateMbps <= 0 {
		c.TotalRateMbps = DefaultBrutalRateMbps
	}
	if c.TotalRateMbps < MinBrutalRateMbps {
		c.TotalRateMbps = MinBrutalRateMbps
	}
	if c.TotalRateMbps > MaxBrutalRateMbps {
		c.TotalRateMbps = MaxBrutalRateMbps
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
	for i := range c.CustomPorts {
		cp := &c.CustomPorts[i]
		cp.ID = strings.TrimSpace(cp.ID)
		cp.Name = strings.TrimSpace(cp.Name)
		cp.TargetAddr = strings.TrimSpace(cp.TargetAddr)
		if strings.TrimSpace(cp.Engine) != "" {
			cp.Engine = string(BrutalEngineBrutal)
		} else {
			cp.Engine = ""
		}
		cp.Strategy = string(NormalizeBrutalStrategy(cp.Strategy, true))
		if cp.CwndGain > 80 {
			cp.CwndGain = 80
		}
		if cp.CwndGain > 0 && cp.CwndGain < 5 {
			cp.CwndGain = 5
		}
		// R02: Preserve legacy invalid positive values (1..4) so callers surface a confirmation
		// warning and fail open to default TCP instead of silently amplifying to the shared pool.
		if cp.RateMbps < 0 {
			cp.RateMbps = 0
		} else if cp.RateMbps > MaxBrutalRateMbps {
			cp.RateMbps = MaxBrutalRateMbps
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

// FirstPacketRedundancyEnabled returns true when the built-in TC eBPF first-packet dual-send boost is enabled.
func (c *NodeBrutalConfig) FirstPacketRedundancyEnabled() bool {
	if c == nil || c.FirstPacketRedundancy == nil {
		return false
	}
	return *c.FirstPacketRedundancy
}

// ParseNodeBrutalConfig unmarshals raw JSON from Node.BrutalConfigJSON and applies defaults.
func ParseNodeBrutalConfig(raw string) *NodeBrutalConfig {
	cfg := DefaultNodeBrutalConfig()
	raw = strings.TrimSpace(raw)
	if raw != "" && raw != "{}" && raw != "null" {
		_ = json.Unmarshal([]byte(raw), &cfg)
		// F04/C03: Validate rate_configured strictly against an explicitly stored valid total_rate_mbps.
		// Never treat `{"rate_configured":true}` (missing total_rate_mbps) as confirmed 200 Mbps!
		var rawFields map[string]json.RawMessage
		if json.Unmarshal([]byte(raw), &rawFields) == nil {
			rawRate, hasRate := rawFields["total_rate_mbps"]
			parsedRate := 0
			rateValid := hasRate && json.Unmarshal(rawRate, &parsedRate) == nil && parsedRate >= MinBrutalRateMbps && parsedRate <= MaxBrutalRateMbps
			if _, hasExplicitFlag := rawFields["rate_configured"]; !hasExplicitFlag {
				cfg.RateConfigured = rateValid
			} else if cfg.RateConfigured && !rateValid {
				cfg.RateConfigured = false
				cfg.TotalRateMbps = 0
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
	if strings.TrimSpace(spec.Engine) != "" {
		spec.Engine = string(BrutalEngineBrutal)
	} else {
		spec.Engine = ""
	}
	spec.Strategy = string(NormalizeBrutalStrategy(spec.Strategy, true))
	// R02: Preserve legacy invalid positive values (1..4) so callers surface a confirmation
	// warning and fail open to default TCP instead of silently amplifying to the shared pool.
	if spec.RateMbps < 0 {
		spec.RateMbps = 0
	} else if spec.RateMbps > MaxBrutalRateMbps {
		spec.RateMbps = MaxBrutalRateMbps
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
