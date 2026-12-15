package brutal

import (
	"w-ui/pkg/protocol"
)

// SocketMetrics holds decoded Linux TCP_INFO telemetry for one active TCP socket.
type SocketMetrics struct {
	RTTMs           float64
	MinRTTMs        float64
	DeliveryRateBps uint64
	PacingRateBps   uint64
	BytesAcked      uint64
	BytesSent       uint64
	TotalRetrans    uint32
	Lost            uint32
	Retrans         uint32
	SndCwnd         uint32
	SndMSS          uint32
	NotsentBytes    uint32
	Unacked         uint32
}

// InstallTaskState tracks an asynchronous kernel module / eBPF install or uninstall job.
type InstallTaskState struct {
	TaskID      string   `json:"task_id,omitempty"`
	Engine      string   `json:"engine,omitempty"`  // brutal | skyline
	Op          string   `json:"op,omitempty"`      // install | uninstall | configure
	Profile     string   `json:"profile,omitempty"` // standard | extreme | aggressive | default
	Status      string   `json:"status"`            // idle | running | done | error
	Stage       string   `json:"stage,omitempty"`
	ProgressPct int      `json:"progress_pct,omitempty"`
	Logs        []string `json:"logs,omitempty"`
	Error       string   `json:"error,omitempty"`
	StartedAt   string   `json:"started_at,omitempty"`
	FinishedAt  string   `json:"finished_at,omitempty"`
}

// PortRuntimeMetric summarizes live Brutal/Skyline acceleration stats for one taken-over port.
type PortRuntimeMetric struct {
	Key              string  `json:"key"`
	Kind             string  `json:"kind"` // inbound | custom
	Name             string  `json:"name"`
	ListenPort       int     `json:"listen_port"`
	TargetAddr       string  `json:"target_addr,omitempty"`
	EngineRequested  string  `json:"engine_requested"`
	EngineActive     string  `json:"engine_active"` // brutal | skyline | fallback
	Strategy         string  `json:"strategy"`
	ActiveConns      int     `json:"active_conns"`
	ActiveGroups     int     `json:"active_groups"`
	TargetRateMbps   float64 `json:"target_rate_mbps"`
	DeliveryRateMbps float64 `json:"delivery_rate_mbps"`
	AvgRTTMs         float64 `json:"avg_rtt_ms"`
	MinRTTMs         float64 `json:"min_rtt_ms"`
	RetransPct       float64 `json:"retrans_pct"`
	FallbackConns    int     `json:"fallback_conns"`
	LastError        string  `json:"last_error,omitempty"`
}

// RuntimeSnapshot summarizes node-wide live TCP acceleration controller metrics.
type RuntimeSnapshot struct {
	Strategy             string              `json:"strategy"`
	AutoProtect          bool                `json:"auto_protect"`
	ConfiguredTotalMbps  int                 `json:"configured_total_mbps"`
	EffectivePoolMbps    float64             `json:"effective_pool_mbps"`
	EffectiveCwndGain    int                 `json:"effective_cwnd_gain"`
	CurrentTickMs        int                 `json:"current_tick_ms,omitempty"`
	TotalConns           int                 `json:"total_conns"`
	ActiveConns          int                 `json:"active_conns"`
	ActiveGroups         int                 `json:"active_groups"`
	DemandingGroups      int                 `json:"demanding_groups,omitempty"`
	AppLimitedGroups     int                 `json:"app_limited_groups,omitempty"`
	AggregateDeliveryMbs float64             `json:"aggregate_delivery_mbps"`
	AvgRTTMs             float64             `json:"avg_rtt_ms"`
	AvgMinRTTMs          float64             `json:"avg_min_rtt_ms"`
	AvgRetransPct        float64             `json:"avg_retrans_pct"`
	AntiCollapseCount    uint64              `json:"anti_collapse_count"`
	GuardState           string              `json:"guard_state"` // aggressive | protecting | recovering | idle
	Ports                []PortRuntimeMetric `json:"ports"`
}

// HostStatus reports complete host kernel capabilities, dual-engine availability, and live runtime state.
type HostStatus struct {
	OS                       string                     `json:"os"`
	Arch                     string                     `json:"arch,omitempty"`
	KernelVersion            string                     `json:"kernel_version"`
	KernelMajor              int                        `json:"kernel_major"`
	KernelMinor              int                        `json:"kernel_minor"`
	VirtType                 string                     `json:"virt_type"`
	IsContainer              bool                       `json:"is_container"`
	IsRoot                   bool                       `json:"is_root"`
	HasHeaders               bool                       `json:"has_headers"`
	HasBTF                   bool                       `json:"has_btf"`
	DefaultCC                string                     `json:"default_cc"`
	AvailableCC              []string                   `json:"available_cc"`
	ActiveQdisc              string                     `json:"active_qdisc"`
	QdiscIsFQ                bool                       `json:"qdisc_is_fq"`
	BrutalSupported          bool                       `json:"brutal_supported"`
	BrutalUnsupportedReason  string                     `json:"brutal_unsupported_reason,omitempty"`
	BrutalLoaded             bool                       `json:"brutal_loaded"`
	BrutalV2                 bool                       `json:"brutal_v2"`
	BrutalVersion            string                     `json:"brutal_version,omitempty"`
	BrutalProfile            string                     `json:"brutal_profile,omitempty"` // standard | extreme
	BrutalMinAckPct          int                        `json:"brutal_min_ack_pct,omitempty"`
	SkylineSupported         bool                       `json:"skyline_supported"`
	SkylineUnsupportedReason string                     `json:"skyline_unsupported_reason,omitempty"`
	SkylineInstalled         bool                       `json:"skyline_installed"`
	SkylineActive            bool                       `json:"skyline_active"`
	SkylinePreset            string                     `json:"skyline_preset,omitempty"`
	SkylineRedundancy        bool                       `json:"skyline_redundancy"`
	SuggestedRateMbps        int                        `json:"suggested_rate_mbps,omitempty"`
	SuggestedRateSource      string                     `json:"suggested_rate_source,omitempty"`
	Config                   *protocol.NodeBrutalConfig `json:"config,omitempty"`
	ActiveTask               *InstallTaskState          `json:"active_task,omitempty"`
	Runtime                  RuntimeSnapshot            `json:"runtime"`
}

// AttachOptions specifies per-connection acceleration parameters passed by TransparentProxy or AnyTLS.
type AttachOptions struct {
	PortKey        string
	PortKind       string // inbound | custom
	PortName       string
	ListenPort     int
	TargetAddr     string
	ClientKey      string // Client IP or authenticated user key for smart_auto grouping
	Engine         string // "" (inherit) | brutal | skyline
	Strategy       string // "" (inherit) | smart_auto | global_pool
	RateMbps       int    // 0 = inherit node pool
	CwndGain       int    // 0 = inherit node gain
}
