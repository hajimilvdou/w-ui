package protocol

import (
	"encoding/json"
	"time"
)

// MessageType identifies a Master <-> Agent WebSocket envelope action.
type MessageType string

const (
	MsgConfigSync    MessageType = "config.sync"
	MsgConfigAck     MessageType = "config.ack"
	MsgUserDelta     MessageType = "user.delta"
	MsgUserDeltaAck  MessageType = "user.delta.ack"
	MsgTelemetryPush MessageType = "telemetry.push"
	MsgTrafficReport MessageType = "traffic.report"
	MsgTrafficAck    MessageType = "traffic.ack"
	MsgWatchLive     MessageType = "watch.live"
	MsgCmdExec       MessageType = "cmd.exec"
	MsgCmdCancel     MessageType = "cmd.cancel" // 仅取消当前连接中与外层 ID 匹配的命令
	MsgCmdResult     MessageType = "cmd.result"
)

// Envelope is the top-level frame exchanged over wss://{panel_host}/ws/agent.
type Envelope struct {
	Type      MessageType     `json:"type"`
	ID        string          `json:"id,omitempty"`
	Timestamp int64           `json:"ts"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// NewEnvelope marshals payload into a typed Envelope with current UTC unix seconds.
func NewEnvelope(msgType MessageType, id string, payload any) (*Envelope, error) {
	var raw json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	return &Envelope{
		Type:      msgType,
		ID:        id,
		Timestamp: time.Now().UTC().Unix(),
		Payload:   raw,
	}, nil
}

// QuotaRule 用于估算提前上报时机，仅包含本服务器上不同于默认值的入站倍率。
type QuotaRule struct {
	Mode       string           `json:"mode,omitempty"`
	Multiplier float64          `json:"multiplier"`
	Inbounds   map[uint]float64 `json:"inbounds,omitempty"`
}

// UserPolicy defines per-user credentials and in-process enforcement rules pushed to Agent.
type UserPolicy struct {
	Limits              *PlanLimits `json:"limits,omitempty"`
	LineUsed            *LineUsage  `json:"line_used,omitempty"`
	UserID              uint        `json:"user_id"`
	Username            string      `json:"username"`
	UUID                string      `json:"uuid"`
	Password            string      `json:"password,omitempty"`              // Used by SS2022 / Hysteria2
	SpeedLimitKbps      int         `json:"speed_limit_kbps"`                // 0 = unlimited
	MaxConnections      int         `json:"max_connections"`                 // 0 = unlimited
	MaxOnlineIPs        int         `json:"max_online_ips"`                  // 0 = unlimited (60s sliding window)
	OverLimitAction     string      `json:"over_limit_action,omitempty"`     // reject_new | kick_oldest | warn_only
	QuotaRemainingBytes int64       `json:"quota_remaining_bytes,omitempty"` // 0 = unlimited, >0 = remaining raw-scaled trigger, <0 = exhausted
	QuotaBilledBytes    int64       `json:"quota_billed_bytes,omitempty"`
	QuotaRule           *QuotaRule  `json:"quota_rule,omitempty"`
	ExpiresAt           time.Time   `json:"expires_at,omitzero"` // UTC 到期时刻，旧配置和永久账号省略
	Enabled             bool        `json:"enabled"`
}

// IPStackMode controls IPv4/IPv6 selection and failover priority for inbound entry or outbound exit.
type IPStackMode string

const (
	IPModeV4Only       IPStackMode = "ipv4_only"
	IPModeV6Only       IPStackMode = "ipv6_only"
	IPModeDualPreferV4 IPStackMode = "dual_prefer_v4" // Prefer IPv4; auto-failover to IPv6
	IPModeDualPreferV6 IPStackMode = "dual_prefer_v6" // Prefer IPv6; auto-failover to IPv4
)

// InboundRuntimeSpec is the normalized inbound definition synced from Master to Agent.
type InboundRuntimeSpec struct {
	InboundID    uint            `json:"inbound_id"`
	Tag          string          `json:"tag"`
	Protocol     string          `json:"protocol"` // vless | anytls | hysteria2 | trojan | vmess | ss2022 | shadowsocks | socks5 | http
	ListenPort   int             `json:"listen_port"`
	PortHopRange string          `json:"port_hop_range,omitempty"`
	TLSMode      string          `json:"tls_mode"` // reality | tls | none
	SNIOrDomain  string          `json:"sni_or_domain,omitempty"`
	EntryIPMode  IPStackMode     `json:"entry_ip_mode"` // Controls listener stack & client entry priority
	ExitIPMode   IPStackMode     `json:"exit_ip_mode"`  // Controls Xray freedom domainStrategy (UseIPv4/v6/v4v6/v6v4)
	SettingsJSON json.RawMessage `json:"settings_json"`
	UserIDs      []uint          `json:"user_ids"`
}

// ChainOutboundSpec configures a single-hop transit -> landing dialerProxy outbound.
type ChainOutboundSpec struct {
	RouteID           uint            `json:"route_id"`
	TransitInboundTag string          `json:"transit_inbound_tag"`
	OutboundTag       string          `json:"outbound_tag"`
	Protocol          string          `json:"protocol"`
	TargetHost        string          `json:"target_host"`
	TargetPort        int             `json:"target_port"`
	SettingsJSON      json.RawMessage `json:"settings_json"`
}

// ProbeTargetSpec defines an active TCPing / ICMP latency probe target for Agent.
type ProbeTargetSpec struct {
	TargetID    uint   `json:"target_id"`
	Name        string `json:"name"`
	HostPort    string `json:"host_port"`
	ProbeType   string `json:"probe_type"` // tcping | icmp
	IntervalSec int    `json:"interval_sec"`
}

// CloseNodeRemoved 仅在删除服务器事务提交后发送，普通断线保持服务。
const CloseNodeRemoved = 4101

// ConfigSyncPayload carries the complete authoritative node runtime configuration.
type ConfigSyncPayload struct {
	Version        int64                `json:"version"`
	NodeID         uint                 `json:"node_id"`
	NICInterface   string               `json:"nic_interface,omitempty"`
	MonitorOnly    bool                 `json:"monitor_only,omitempty"`
	AutoFirewall   bool                 `json:"auto_firewall,omitempty"`
	TelemetrySec   int                  `json:"telemetry_sec,omitempty"`
	ReportSec      int                  `json:"report_sec,omitempty"`
	Inbounds       []InboundRuntimeSpec `json:"inbounds"`
	ChainOutbounds []ChainOutboundSpec  `json:"chain_outbounds,omitempty"`
	Users          []UserPolicy         `json:"users"`
	BlockedUsers   []string             `json:"blocked_users"` // Authoritative UserIDs/UUIDs to drop immediately
	ProbeTargets   []ProbeTargetSpec    `json:"probe_targets,omitempty"`
	BrutalConfig   *NodeBrutalConfig    `json:"brutal_config,omitempty"`
}

// ConfigAckPayload acknowledges application and local snapshot persistence of a config version.
type ConfigAckPayload struct {
	Version int64  `json:"version"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// UserDeltaAction represents hot per-user lifecycle mutations without dropping other users.
type UserDeltaAction string

const (
	UserDeltaUpsert UserDeltaAction = "upsert"
	UserDeltaRemove UserDeltaAction = "remove"
	UserDeltaBlock  UserDeltaAction = "block"
)

// UserDeltaPayload pushes a single-user hot change.
type UserDeltaPayload struct {
	Action      UserDeltaAction `json:"action"`
	QuotaOnly   bool            `json:"quota_only,omitempty"`
	InboundTags []string        `json:"inbound_tags,omitempty"`
	User        UserPolicy      `json:"user"`
}

// UserDeltaAckPayload acknowledges a hot user delta.
type UserDeltaAckPayload struct {
	UserID uint   `json:"user_id"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}

// CarrierSample represents a single TCPing / ICMP measurement sample from an Agent.
type CarrierSample struct {
	TargetID uint    `json:"target_id"`
	Name     string  `json:"name"`
	RTTMs    float64 `json:"rtt_ms"` // < 0 means timeout / unreachable
	LossRate float64 `json:"loss_rate"`
}

// UserLiveSpeed 提供仪表盘跨节点去重和用户页实时统计所需的明细。
type UserLiveSpeed struct {
	UserID      uint  `json:"user_id"`
	UpBps       int64 `json:"up_bps"`
	DownBps     int64 `json:"down_bps"`
	ActiveConns int   `json:"active_conns"`
	OnlineIPs   int   `json:"online_ips"`
}

// TelemetryPushPayload is sent every 2s over WSS for real-time probe & dashboard updates.
type TelemetryPushPayload struct {
	NodeID         uint            `json:"node_id"`
	CPUPercent     float64         `json:"cpu_percent"`
	CPUCores       int             `json:"cpu_cores"`
	MemUsed        uint64          `json:"mem_used"`
	MemTotal       uint64          `json:"mem_total"`
	SwapUsed       uint64          `json:"swap_used,omitempty"`
	SwapTotal      uint64          `json:"swap_total,omitempty"`
	DiskUsed       uint64          `json:"disk_used"`
	DiskTotal      uint64          `json:"disk_total"`
	DiskReadBps    int64           `json:"disk_read_bps,omitempty"`
	DiskWriteBps   int64           `json:"disk_write_bps,omitempty"`
	DiskReadIOPS   float64         `json:"disk_read_iops,omitempty"`
	DiskWriteIOPS  float64         `json:"disk_write_iops,omitempty"`
	DiskUtilPct    float64         `json:"disk_util_pct,omitempty"`
	Load1          float64         `json:"load_1"`
	Load5          float64         `json:"load_5"`
	Load15         float64         `json:"load_15"`
	UptimeSec      uint64          `json:"uptime_sec"`
	NetUpBps       int64           `json:"net_up_bps"`
	NetDownBps     int64           `json:"net_down_bps"`
	NetOutTotal    uint64          `json:"net_out_total"`
	NetInTotal     uint64          `json:"net_in_total"`
	TCPConns       int             `json:"tcp_conns,omitempty"`
	UDPConns       int             `json:"udp_conns,omitempty"`
	Processes      int             `json:"processes,omitempty"`
	OS             string          `json:"os,omitempty"`
	Arch           string          `json:"arch,omitempty"`
	Kernel         string          `json:"kernel,omitempty"`
	CPUModel       string          `json:"cpu_model,omitempty"`
	Virtualization string          `json:"virtualization,omitempty"`
	GPUName        string          `json:"gpu_name,omitempty"`
	GPUUtilPct     float64         `json:"gpu_util_pct,omitempty"`
	GPUMemUsed     uint64          `json:"gpu_mem_used,omitempty"`
	GPUMemTotal    uint64          `json:"gpu_mem_total,omitempty"`
	GPUTempC       float64         `json:"gpu_temp_c,omitempty"`
	ActiveConns    int             `json:"active_conns"`
	OnlineUsers    int             `json:"online_users"`
	Carriers       []CarrierSample `json:"carriers,omitempty"`
	UserSpeeds     []UserLiveSpeed `json:"user_speeds,omitempty"`
	PackedSpeeds   []byte          `json:"user_speeds_v1,omitempty"`
	PublicIPv4     string          `json:"public_ipv4,omitempty"`
	PublicIPv6     string          `json:"public_ipv6,omitempty"`
	HasIPv4        bool            `json:"has_ipv4,omitempty"`
	HasIPv6        bool            `json:"has_ipv6,omitempty"`
	CountryCode    string          `json:"country_code,omitempty"`
	AgentVersion   string          `json:"agent_version"`
}

// UserTrafficDelta reports bytes transferred by a user on a specific inbound during one batch window.
type UserTrafficDelta struct {
	UserID    uint  `json:"user_id"`
	InboundID uint  `json:"inbound_id"`
	UpBytes   int64 `json:"up_bytes"`
	DownBytes int64 `json:"down_bytes"`
}

// TrafficReportPayload is sent every 30s (or replayed after reconnect) for atomic idempotent accounting.
type TrafficReportPayload struct {
	NodeID           uint               `json:"node_id"`
	XrayBootID       string             `json:"xray_boot_id"` // Unique per Xray process start; prevents restart double-count
	Seq              int64              `json:"seq"`          // Strictly monotonic per XrayBootID
	BatchID          string             `json:"batch_id"`     // UUID for idempotent ACK/replay
	StatDate         string             `json:"stat_date"`    // YYYY-MM-DD (UTC)
	CapturedAtUnixMS int64              `json:"captured_at_unix_ms,omitempty"`
	NICDeltaBytes    int64              `json:"nic_delta_bytes"`
	NICRxDeltaBytes  int64              `json:"nic_rx_delta_bytes,omitempty"`
	NICTxDeltaBytes  int64              `json:"nic_tx_delta_bytes,omitempty"`
	ProxyBytes       int64              `json:"proxy_bytes"`
	ChainBytes       int64              `json:"chain_bytes"`
	PeakSpeedBps     int64              `json:"peak_speed_bps"`
	UserDeltas       []UserTrafficDelta `json:"user_deltas"`
}

// TrafficAckPayload confirms ledger persistence and piggybacks the authoritative blocked list.
type TrafficAckPayload struct {
	BatchID        string              `json:"batch_id"`
	OK             bool                `json:"ok"`
	Duplicate      bool                `json:"duplicate,omitempty"`
	BlockedClients []string            `json:"blocked_clients"` // Fallback enforcement even during WS jitter
	QuotaRemaining map[uint]int64      `json:"quota_remaining,omitempty"`
	LineUsed       map[uint]*LineUsage `json:"line_used,omitempty"`
	QuotaBilled    map[uint]int64      `json:"quota_billed,omitempty"`
}

// WatchLivePayload toggles on-demand high-frequency per-user speed reporting on an Agent.
type WatchLivePayload struct {
	Enabled bool `json:"enabled"`
}

// CmdExecPayload requests an Agent maintenance action (no arbitrary shell execution allowed!).
type CmdExecPayload struct {
	CmdID     string          `json:"cmd_id"`
	Action    string          `json:"action"` // tune_network | rollback_network | check_sni | reload
	Payload   json.RawMessage `json:"payload,omitempty"`
	TimeoutMS int64           `json:"timeout_ms,omitempty"`
}

// CommandTimeout 返回维护命令从排队到收到回执的总时限。
func CommandTimeout(action string) time.Duration {
	switch action {
	case "install_iperf3", "harden_swap":
		return 180 * time.Second
	case "self_update":
		return 120 * time.Second
	case "rollback_network", "tune_network", "tcpfit_archives":
		return 90 * time.Second
	default:
		return 30 * time.Second
	}
}

// Timeout 按节点上限截断剩余毫秒数，旧版主控未传时使用完整时限。
func (p CmdExecPayload) Timeout() time.Duration {
	limit := CommandTimeout(p.Action)
	if p.TimeoutMS == 0 {
		return limit
	}
	return time.Duration(max(0, min(p.TimeoutMS, limit.Milliseconds()))) * time.Millisecond
}

// CmdResultPayload returns the structured outcome of a CmdExecPayload.
type CmdResultPayload struct {
	CmdID  string          `json:"cmd_id"`
	OK     bool            `json:"ok"`
	Error  string          `json:"error,omitempty"`
	Output json.RawMessage `json:"output,omitempty"`
}

// ==================== PUBLIC PROBE DATA CONTRACT (STRICTLY SANITIZED) ====================
// Any built-in or user-uploaded custom probe skin consumes ONLY these sanitized structures via:
//   GET /api/probe/snapshot
//   WS  /ws/probe
// Real server IPs, proxy ports, user counts, and proxy traffic ratios are NEVER exposed here.

// ProbeBillingPublic is omitted completely when admin disables public billing visibility.
type ProbeBillingPublic struct {
	Currency       string  `json:"currency"`
	Amount         float64 `json:"amount"`
	Cycle          string  `json:"cycle"` // monthly | quarterly | semiannual | yearly | biennial | triennial | onetime | free
	AutoRenew      bool    `json:"auto_renew,omitempty"`
	DisplayLabel   string  `json:"display_label"`
	ExpireDays     *int    `json:"expire_days,omitempty"`
	ExpireDate     string  `json:"expire_date,omitempty"`
	RemainingValue float64 `json:"remaining_value,omitempty"`
	RemainingLabel string  `json:"remaining_label,omitempty"`
}

// ProbeCarrierPublic represents one carrier latency row (with recent history bar points).
type ProbeCarrierPublic struct {
	TargetID    uint      `json:"target_id,omitempty"`
	Name        string    `json:"name"`
	LatestMs    *float64  `json:"latest_ms"` // nil when unreachable
	LossRate    float64   `json:"loss_rate"`
	HistoryMs   []float64 `json:"history_ms"`             // -1 denotes packet loss/timeout
	HistoryTS   []int64   `json:"history_ts,omitempty"`   // Unix seconds aligned 1:1 with HistoryMs
	IntervalSec int       `json:"interval_sec,omitempty"` // Probe sampling interval in seconds
}

// ProbeNodePublic is the sanitized public representation of a monitored server.
type ProbeNodePublic struct {
	ID                uint                 `json:"id"`
	Alias             string               `json:"alias"`
	GroupName         string               `json:"group_name"`
	RegionCode        string               `json:"region_code"`
	SortOrder         int                  `json:"sort_order"`
	Tags              []string             `json:"tags,omitempty"`
	Online            bool                 `json:"online"`
	HasIPv4           bool                 `json:"has_ipv4"`
	HasIPv6           bool                 `json:"has_ipv6"`
	OS                string               `json:"os,omitempty"`
	Arch              string               `json:"arch,omitempty"`
	Kernel            string               `json:"kernel,omitempty"`
	CPUModel          string               `json:"cpu_model,omitempty"`
	Virtualization    string               `json:"virtualization,omitempty"`
	CPUPercent        float64              `json:"cpu_percent"`
	CPUCores          int                  `json:"cpu_cores"`
	MemUsed           uint64               `json:"mem_used"`
	MemTotal          uint64               `json:"mem_total"`
	SwapUsed          uint64               `json:"swap_used,omitempty"`
	SwapTotal         uint64               `json:"swap_total,omitempty"`
	DiskUsed          uint64               `json:"disk_used"`
	DiskTotal         uint64               `json:"disk_total"`
	DiskReadBps       int64                `json:"disk_read_bps,omitempty"`
	DiskWriteBps      int64                `json:"disk_write_bps,omitempty"`
	DiskReadIOPS      float64              `json:"disk_read_iops,omitempty"`
	DiskWriteIOPS     float64              `json:"disk_write_iops,omitempty"`
	DiskUtilPct       float64              `json:"disk_util_pct,omitempty"`
	Load1             float64              `json:"load_1"`
	Load5             float64              `json:"load_5"`
	Load15            float64              `json:"load_15"`
	NetUpBps          int64                `json:"net_up_bps"`
	NetDownBps        int64                `json:"net_down_bps"`
	NetOutTotal       uint64               `json:"net_out_total"`
	NetInTotal        uint64               `json:"net_in_total"`
	TCPConns          int                  `json:"tcp_conns,omitempty"`
	UDPConns          int                  `json:"udp_conns,omitempty"`
	Processes         int                  `json:"processes,omitempty"`
	GPUName           string               `json:"gpu_name,omitempty"`
	GPUUtilPct        float64              `json:"gpu_util_pct,omitempty"`
	GPUMemUsed        uint64               `json:"gpu_mem_used,omitempty"`
	GPUMemTotal       uint64               `json:"gpu_mem_total,omitempty"`
	GPUTempC          float64              `json:"gpu_temp_c,omitempty"`
	MonthlyQuotaBytes int64                `json:"monthly_quota_bytes"` // 0 = unlimited
	MonthlyUsedBytes  int64                `json:"monthly_used_bytes"`
	MonthlyRxBytes    int64                `json:"monthly_rx_bytes,omitempty"`
	MonthlyTxBytes    int64                `json:"monthly_tx_bytes,omitempty"`
	TrafficCalcMode   string               `json:"traffic_calc_mode,omitempty"`
	TrafficResetDay   int                  `json:"traffic_reset_day,omitempty"`
	UptimeDays        int                  `json:"uptime_days"`
	Uptime24hPct      *float64             `json:"uptime_24h_pct,omitempty"`
	ExpireDays        *int                 `json:"expire_days,omitempty"`
	ExpireDate        string               `json:"expire_date,omitempty"`
	Billing           *ProbeBillingPublic  `json:"billing,omitempty"`
	Carriers          []ProbeCarrierPublic `json:"carriers,omitempty"`
}

// ProbeSnapshot is the top-level payload for GET /api/probe/snapshot and WS /ws/probe.
type ProbeSnapshot struct {
	SiteTitle           string            `json:"site_title"`
	Subtitle            string            `json:"subtitle,omitempty"`
	FaviconURL          string            `json:"favicon_url,omitempty"`
	FooterText          string            `json:"footer_text,omitempty"`
	BuiltinTheme        string            `json:"builtin_theme,omitempty"`
	BuiltinNight        *bool             `json:"builtin_night,omitempty"`
	DefaultView         string            `json:"default_view,omitempty"`
	DefaultLang         string            `json:"default_lang,omitempty"`
	DefaultSort         string            `json:"default_sort,omitempty"`
	ShowSpecs           bool              `json:"show_specs"`
	ShowIPFlags         bool              `json:"show_ip_flags"`
	ShowTraffic         bool              `json:"show_traffic"`
	ShowExpire          bool              `json:"show_expire"`
	ShowCarriers        bool              `json:"show_carriers"`
	ShowRemaining       bool              `json:"show_remaining_value"`
	AssetCurrency       string            `json:"asset_currency,omitempty"`
	AssetSymbol         string            `json:"asset_symbol,omitempty"`
	AssetPeriod         string            `json:"asset_period,omitempty"`
	Announcement        string            `json:"announcement,omitempty"`
	BillingVisible      bool              `json:"billing_visible"`
	TotalAssetCNY       *float64          `json:"total_asset_cny,omitempty"`
	TotalMonthlyAsset   *float64          `json:"total_monthly_asset,omitempty"`
	TotalYearlyAsset    *float64          `json:"total_yearly_asset,omitempty"`
	TotalRemainingValue *float64          `json:"total_remaining_value,omitempty"`
	OnlineCount         int               `json:"online_count"`
	TotalCount          int               `json:"total_count"`
	TotalUpBps          int64             `json:"total_up_bps"`
	TotalDownBps        int64             `json:"total_down_bps"`
	TotalOutBytes       uint64            `json:"total_out_bytes"`
	TotalInBytes        uint64            `json:"total_in_bytes"`
	GeneratedAtUnix     int64             `json:"generated_at"`
	Nodes               []ProbeNodePublic `json:"nodes"`
}

// ProbeHistoryPoint holds one downsampled hardware & network telemetry bucket for charts.
type ProbeHistoryPoint struct {
	TS           int64   `json:"ts"`
	CPUPct       float64 `json:"cpu_pct"`
	MemPct       float64 `json:"mem_pct"`
	SwapPct      float64 `json:"swap_pct"`
	DiskPct      float64 `json:"disk_pct"`
	Load1        float64 `json:"load_1"`
	NetUpBps     int64   `json:"net_up_bps"`
	NetDownBps   int64   `json:"net_down_bps"`
	DiskReadBps  int64   `json:"disk_read_bps"`
	DiskWriteBps int64   `json:"disk_write_bps"`
	TCPConns     int     `json:"tcp_conns"`
	UDPConns     int     `json:"udp_conns"`
	Processes    int     `json:"processes"`
}

// ProbeLatencySeries holds downsampled RTT & packet loss time-series plus P95 / jitter quality metrics.
type ProbeLatencySeries struct {
	Name           string    `json:"name"`
	ProbeType      string    `json:"probe_type"`
	Timestamps     []int64   `json:"ts"`
	AvgMs          []float64 `json:"avg_ms"`   // -1 = all lost in bucket
	LossPct        []float64 `json:"loss_pct"` // 0..100
	AvgMsOverall   float64   `json:"avg_ms_overall,omitempty"`
	P95Ms          float64   `json:"p95_ms,omitempty"`
	JitterMs       float64   `json:"jitter_ms,omitempty"`
	LossPctOverall float64   `json:"loss_pct_overall,omitempty"`
}

// ProbeSLAStats summarizes 24h / 7d availability SLA % and overall latency tail quality.
type ProbeSLAStats struct {
	Uptime24hPct    float64 `json:"uptime_24h_pct"`
	Uptime7dPct     float64 `json:"uptime_7d_pct"`
	Samples24h      int     `json:"samples_24h"`
	Samples7d       int     `json:"samples_7d"`
	OverallAvgMs    float64 `json:"overall_avg_ms,omitempty"`
	OverallP95Ms    float64 `json:"overall_p95_ms,omitempty"`
	OverallJitterMs float64 `json:"overall_jitter_ms,omitempty"`
}

// ProbeHistoryResponse is returned by GET /api/probe/history?node_id=<id>&range=1h|6h|12h|24h|7d.
type ProbeHistoryResponse struct {
	NodeID   uint                 `json:"node_id"`
	Range    string               `json:"range"`
	Points   []ProbeHistoryPoint  `json:"points"`
	Carriers []ProbeLatencySeries `json:"carriers"`
	SLA      *ProbeSLAStats       `json:"sla,omitempty"`
}
