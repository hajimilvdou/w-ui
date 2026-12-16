package store

import (
	"errors"
	"time"
)

// AdminUser stores panel administrator credentials.
type AdminUser struct {
	Access map[string]string `gorm:"serializer:json" json:"-"`
	// --- 首次初始化的主管理员使用全局会话版本。普通管理员从 1 起，独立撤销 ---
	OperatorRevision int64     `gorm:"not null;default:0" json:"-"`
	TOTPSecret       []byte    `json:"-"`
	TOTPLastStep     int64     `gorm:"not null;default:0" json:"-"`
	RecoveryHashes   string    `gorm:"not null;default:''" json:"-"`
	ID               uint      `gorm:"primaryKey"`
	Username         string    `gorm:"size:64;uniqueIndex;not null"`
	PasswordHash     string    `gorm:"size:255;not null" json:"-"`
	CreatedAt        time.Time `gorm:"autoCreateTime"`
	UpdatedAt        time.Time `gorm:"autoUpdateTime"`
}

// APIKey 只保存随机密钥的摘要。权限与管理员登录会话互相独立。
type APIKey struct {
	ID        uint       `gorm:"primaryKey" json:"id"`
	Name      string     `gorm:"not null;size:64" json:"name"`
	Digest    string     `gorm:"not null;uniqueIndex" json:"-"`
	Scopes    []string   `gorm:"serializer:json;not null" json:"scopes"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// SystemSetting is a KV table for hot-reloadable gateway, probe privacy, and FX rate settings.
type SystemSetting struct {
	Key       string    `gorm:"primaryKey;size:128"`
	Value     string    `gorm:"type:text;not null"`
	UpdatedAt time.Time `gorm:"autoUpdateTime"`
}

// ProbeSkin tracks user-uploaded custom public probe skins (static .zip pack or .css override).
type ProbeSkin struct {
	ID        string    `gorm:"primaryKey;size:64"`
	Name      string    `gorm:"size:128;not null"`
	Kind      string    `gorm:"size:16;not null"` // zip | css
	DirPath   string    `gorm:"size:512;not null"`
	SizeBytes int64     `gorm:"not null"`
	Active    bool      `gorm:"index;not null;default:false"`
	CreatedAt time.Time `gorm:"autoCreateTime"`
}

// SubTemplate stores built-in and custom visual proxy-group subscription templates backed by upstream GitHub rule-sets.
type SubTemplate struct {
	ID              uint      `gorm:"primaryKey"`
	Name            string    `gorm:"size:128;uniqueIndex;not null"`
	ClientFamily    string    `gorm:"size:32;not null;default:'clash'"`              // clash | singbox | surge | loon
	RuleSource      string    `gorm:"size:32;not null;default:'metacubex_official'"` // metacubex_official | blackmatrix7 | loyalsoldier
	CDNMirror       string    `gorm:"size:128;not null;default:'fastly_jsdelivr'"`   // fastly_jsdelivr | github_raw | custom mirror URL
	IsBuiltin       bool      `gorm:"not null;default:false"`
	UserVisible     bool      `gorm:"not null;default:true"`
	GroupsSpecJSON  string    `gorm:"type:text;not null;default:'[]'"` // Declarative visual group builder JSON
	CustomRulesJSON string    `gorm:"type:text;not null;default:'[]'"` // Optional extra remote GitHub rule-providers
	RawOverrideBody string    `gorm:"type:text;not null;default:''"`   // Optional custom template override
	CreatedAt       time.Time `gorm:"autoCreateTime"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime"`
}

// Plan defines reusable quota, speed, concurrency, device-IP, forward quota, and node scope templates.
type Plan struct {
	ID                    uint      `gorm:"primaryKey"`
	Name                  string    `gorm:"size:128;uniqueIndex;not null"`
	Description           string    `gorm:"size:512;not null;default:''"`
	TrafficLimitBytes     int64     `gorm:"not null;default:0"`                    // 0 = unlimited
	TrafficCalcMode       string    `gorm:"size:16;not null;default:'both'"`       // both | double_2x | down_only | up_only
	MonthlyResetEnabled   bool      `gorm:"not null;default:true"`                 // Toggle monthly quota reset
	ResetMode             string    `gorm:"size:16;not null;default:'fixed_day'"`  // fixed_day | bind_date
	ResetDay              int       `gorm:"not null;default:1"`                    // 1..31 monthly reset day
	ExpireAction          string    `gorm:"size:24;not null;default:'disable'"`    // disable | throttle | auto_renew
	SpeedLimitKbps        int       `gorm:"not null;default:0"`                    // 0 = unlimited
	MaxConnections        int       `gorm:"not null;default:0"`                    // 0 = unlimited
	MaxOnlineIPs          int       `gorm:"not null;default:0"`                    // 0 = unlimited (60s sliding window)
	OverLimitAction       string    `gorm:"size:24;not null;default:'reject_new'"` // reject_new | kick_oldest | warn_only
	EnforceRules          bool      `gorm:"not null;default:false"`                // 旧套餐在管理员预览确认后启用
	AutoThrottleRulesJSON string    `gorm:"type:text;not null;default:'[]'"`       // [{threshold_mbps,duration_sec,limit_mbps,penalty_min}]
	ForwardQuotaJSON      string    `gorm:"type:text;not null;default:'{}'"`       // {enabled,max_rules,max_entry_ports,speed_limit_mbps,max_conns,allowed_chain_ids}
	UsePlanNodeNames      bool      `gorm:"not null;default:false"`                // Override node display names per plan
	DefaultExpireDays     int       `gorm:"not null;default:30"`
	DefaultTemplateID     uint      `gorm:"not null;default:0"`
	ClientTemplatesJSON   string    `gorm:"type:text;not null;default:'{}'"` // Per-client template overrides (clash/singbox/surge/loon/quantumultx)
	NodeTagsJSON          string    `gorm:"type:text;not null;default:'[]'"` // Legacy/tag filter when NodeOverridesJSON.selected_keys is unset
	NodeOverridesJSON     string    `gorm:"type:text;not null;default:'{}'"` // {selected_keys:[...], items:{key:{alias,multiplier,speed_mbps,max_conns,quota_gb}}}
	CreatedAt             time.Time `gorm:"autoCreateTime"`
	UpdatedAt             time.Time `gorm:"autoUpdateTime"`
}

// UserPlanTerm 保存已切出的套餐期限。当前套餐仍以 User.ExpireAt 为准，自动续期无需双写。
type UserPlanTerm struct {
	UserID   uint `gorm:"primaryKey;autoIncrement:false"`
	PlanID   uint `gorm:"primaryKey;autoIncrement:false;index"`
	ExpireAt *time.Time
	User     *User `gorm:"constraint:OnDelete:CASCADE" json:"-"`
	Plan     *Plan `gorm:"constraint:OnDelete:CASCADE" json:"-"`
}

// --- 个人中心附加权限，基础资料、改密和订阅不受这些开关影响 ---
const (
	PortalTrend uint8 = 1 << iota
	PortalLines
	PortalTemplate
	PortalReset
	PortalAll = PortalTrend | PortalLines | PortalTemplate | PortalReset
)

// User represents a proxy subscriber with optional self-service portal login.
type User struct {
	PortalAccess         uint8      `gorm:"not null;default:0" json:"portal_access"`
	ID                   uint       `gorm:"primaryKey"`
	Username             string     `gorm:"size:64;uniqueIndex;not null"`
	Nickname             string     `gorm:"size:64;not null;default:''"`
	Remark               string     `gorm:"size:255;not null;default:''"`
	PasswordHash         string     `gorm:"size:255;not null" json:"-"`
	SessionEpoch         int64      `gorm:"not null;default:0" json:"-"`
	UUID                 string     `gorm:"size:64;uniqueIndex;not null"`
	SubToken             string     `gorm:"size:64;uniqueIndex;not null"`
	PlanID               uint       `gorm:"index;not null"`
	Plan                 Plan       `gorm:"foreignKey:PlanID"`
	PreferredTemplateID  uint       `gorm:"not null;default:0"`
	TrafficUsedBytes     int64      `gorm:"not null;default:0"`
	QuotaResetUTCDate    string     `gorm:"size:10;not null;default:''" json:"-"`
	QuotaResetUTCAt      *time.Time `gorm:"" json:"-"`
	TrafficLimitOverride *int64     `gorm:""`                   // nil = inherit from Plan
	SpeedLimitOverride   *int       `gorm:""`                   // nil = inherit from Plan
	CustomResetDay       int        `gorm:"not null;default:0"` // 0 = follow Plan.ResetDay
	ExpireAt             *time.Time `gorm:"index"`
	Enabled              bool       `gorm:"index;not null;default:true"`
	SubEnabled           bool       `gorm:"not null;default:true"`
	CreatedAt            time.Time  `gorm:"autoCreateTime"`
	UpdatedAt            time.Time  `gorm:"autoUpdateTime"`
}

// EffectiveTrafficLimit returns user override if set, otherwise plan traffic limit.
func (u *User) EffectiveTrafficLimit() int64 {
	if u.TrafficLimitOverride != nil {
		return *u.TrafficLimitOverride
	}
	return u.Plan.TrafficLimitBytes
}

// EffectiveSpeedLimitKbps returns user override if set, otherwise plan speed limit.
func (u *User) EffectiveSpeedLimitKbps() int {
	if u.SpeedLimitOverride != nil {
		return *u.SpeedLimitOverride
	}
	return u.Plan.SpeedLimitKbps
}

// ErrInvalidExpiry 表示有效期无法用接口支持的日期表示。
var ErrInvalidExpiry = errors.New("有效天数不能为负数，到期年份不能超过 9999")

// ExpiryAfterDays 按 UTC 日延长有效期。零天表示永久，先校验再相加，防止日期溢出。
func ExpiryAfterDays(base time.Time, days int) (*time.Time, error) {
	if days == 0 {
		return nil, nil
	}
	base = base.UTC()
	last := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	if days < 0 || int64(days) > (last.Unix()-base.Unix())/86400 {
		return nil, ErrInvalidExpiry
	}
	next := base.AddDate(0, 0, days)
	return &next, nil
}

// ExpiredAt 从到期时刻起失效，未设置到期时间表示永久有效。
func (u *User) ExpiredAt(now time.Time) bool {
	return u.ExpireAt != nil && !now.Before(*u.ExpireAt)
}

// ProxyEnabledAt reports whether the user's account itself is authorized for proxy credentials
// (enabled and not expired), independent of transient traffic-quota exhaustion.
func (u *User) ProxyEnabledAt(now time.Time) bool {
	return u.Enabled && !u.ExpiredAt(now)
}

// IsBlockedAt checks whether the user must be disconnected/rejected at time now.
// Per confirmed W-UI policy: disabled, expired, or traffic quota exhausted => immediate block.
func (u *User) IsBlockedAt(now time.Time) bool {
	if !u.ProxyEnabledAt(now) {
		return true
	}
	limit := u.EffectiveTrafficLimit()
	if limit > 0 && u.TrafficUsedBytes >= limit {
		return true
	}
	return false
}

// TrafficResetDay returns the user's effective monthly traffic reset day (1..31) and whether reset is enabled.
func (u *User) TrafficResetDay() (int, bool) {
	if u.CustomResetDay > 0 {
		return min(31, u.CustomResetDay), true
	}
	if !u.Plan.MonthlyResetEnabled {
		return 0, false
	}
	if u.Plan.ResetMode == "bind_date" {
		return u.CreatedAt.UTC().Day(), true
	}
	return min(31, max(1, u.Plan.ResetDay)), true
}

// TrafficResetDate returns the UTC reset execution date for the given month, clamping short months to month-end.
func TrafficResetDate(month time.Time, day int) time.Time {
	month = month.UTC()
	last := time.Date(month.Year(), month.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(month.Year(), month.Month(), min(day, last), 0, 0, 0, 0, time.UTC)
}

// QuotaResetStamp returns the DB patch recording both the UTC reset date and exact reset instant.
func QuotaResetStamp(at time.Time) map[string]any {
	at = at.UTC()
	return map[string]any{
		"quota_reset_utc_date": at.Format(time.DateOnly),
		"quota_reset_utc_at":   at,
	}
}

// Node represents a managed VPS running w-ui-agent (or local standalone agent).
type Node struct {
	ID                 uint       `gorm:"primaryKey"`
	Name               string     `gorm:"size:128;uniqueIndex;not null"`
	GroupName          string     `gorm:"size:64;index;not null;default:'Default'"`
	RegionCode         string     `gorm:"size:8;not null;default:'US'"`
	SortOrder          int        `gorm:"index;not null;default:0"`
	Secret             string     `gorm:"size:128;not null;default:''" json:"-"` // Shared HMAC secret for Agent WSS auth
	SecretHash         string     `gorm:"size:128;not null;default:''" json:"-"`
	InstallTokenHash   string     `gorm:"size:128;index;not null;default:''" json:"-"`
	PublicHost         string     `gorm:"size:255;not null;default:''"` // Optional domain or primary address
	PublicIPv4         string     `gorm:"size:64;not null;default:''"`  // Dedicated IPv4 endpoint for dual-stack entry
	PublicIPv6         string     `gorm:"size:64;not null;default:''"`  // Dedicated IPv6 endpoint for dual-stack entry
	HasIPv4            bool       `gorm:"not null;default:true"`
	HasIPv6            bool       `gorm:"not null;default:false"`
	NICInterface       string     `gorm:"size:64;not null;default:''"` // Optional NIC filter for probe accounting (e.g. eth0)
	TrafficMultiplier  float64    `gorm:"not null;default:1.0"`
	MonthlyQuotaBytes  int64      `gorm:"not null;default:0"`              // 0 = unlimited
	TrafficCalcMode    string     `gorm:"size:16;not null;default:'both'"` // both | up_only | down_only | max
	TrafficOffsetRx    int64      `gorm:"not null;default:0"`              // Manual monthly RX calibration offset in bytes
	TrafficOffsetTx    int64      `gorm:"not null;default:0"`              // Manual monthly TX calibration offset in bytes
	QuotaResetDay      int        `gorm:"not null;default:1"`
	BillingCurrency    string     `gorm:"size:16;not null;default:'USD'"`
	BillingAmount      float64    `gorm:"not null;default:0"`
	BillingCycle       string     `gorm:"size:16;not null;default:'monthly'"` // monthly | quarterly | semiannual | yearly | biennial | triennial | onetime | free
	BillingExpireAt    *time.Time `gorm:""`
	BillingAutoRenew   bool       `gorm:"not null;default:false"`          // Auto-rollover expiry when due (CF auto_renewal)
	TagsJSON           string     `gorm:"type:text;not null;default:'[]'"` // Public probe badges e.g. ["CN2 GIA","BGP"]
	Remark             string     `gorm:"type:text;not null;default:''"`   // Internal admin remark ONLY (never exposed on public probe)
	FirewallMode       string     `gorm:"not null;default:''"`             // 空值继承全局，on/off 为单机覆盖
	MonitorOnly        bool       `gorm:"not null;default:false"`          // Pure monitoring agent mode (skips proxy core)
	TelemetrySec       int        `gorm:"not null;default:0"`              // 0 = inherit global WSS telemetry push interval
	ReportSec          int        `gorm:"not null;default:0"`              // 0 = inherit default 30s traffic accounting interval
	PingMode           string     `gorm:"size:16;not null;default:''"`     // "" = inherit target mode | tcping | icmp
	CustomTargetsJSON  string     `gorm:"type:text;not null;default:''"`   // Optional per-node override JSON [{target_id,name,host_port,probe_type,interval_sec}]
	CustomTargetNextID uint       `gorm:"not null;default:0"`
	BrutalConfigJSON   string     `gorm:"type:text;not null;default:'{}'"` // Server-wide S13 TCP Brutal v2 config & custom port takeover rules
	OSInfo             string     `gorm:"size:128;not null;default:''"`
	Arch               string     `gorm:"size:32;not null;default:''"`
	KernelVersion      string     `gorm:"size:64;not null;default:''"`
	CPUModel           string     `gorm:"size:160;not null;default:''"`
	Virtualization     string     `gorm:"size:32;not null;default:''"`
	PublicVisible      bool       `gorm:"not null;default:true"`
	IsStandalone       bool       `gorm:"not null;default:false"`
	ConfigVersion      int64      `gorm:"not null;default:1"`
	LastSeenAt         *time.Time `gorm:"index"`
	CreatedAt          time.Time  `gorm:"autoCreateTime"`
	UpdatedAt          time.Time  `gorm:"autoUpdateTime"`
}

// Inbound represents one Xray inbound listener hosted on a Node.
type Inbound struct {
	ID           uint      `gorm:"primaryKey"`
	NodeID       uint      `gorm:"uniqueIndex:idx_node_tag;index;not null"`
	Tag          string    `gorm:"size:128;uniqueIndex:idx_node_tag;not null"`
	Name         string    `gorm:"size:128;not null"`
	Protocol     string    `gorm:"size:32;index;not null"` // vless | hysteria2 | ss2022
	ListenPort   int       `gorm:"not null"`
	PortHopRange string    `gorm:"size:64;not null;default:''"` // e.g. "20000-29999" for Hy2
	TLSMode      string    `gorm:"size:32;not null;default:'reality'"`
	SNIOrDomain  string    `gorm:"size:255;not null;default:''"`
	EntryIPMode  string    `gorm:"size:24;not null;default:'dual_prefer_v4'"` // ipv4_only | ipv6_only | dual_prefer_v4 | dual_prefer_v6
	ExitIPMode   string    `gorm:"size:24;not null;default:'dual_prefer_v4'"` // ipv4_only | ipv6_only | dual_prefer_v4 | dual_prefer_v6
	TagsJSON     string    `gorm:"type:text;not null;default:'[]'"`
	SettingsJSON string    `gorm:"type:text;not null;default:'{}'"`
	SortOrder    int       `gorm:"not null;default:0"`
	Enabled      bool      `gorm:"index;not null;default:true"`
	CreatedAt    time.Time `gorm:"autoCreateTime"`
	UpdatedAt    time.Time `gorm:"autoUpdateTime"`
}

// ChainRoute defines a synthesized chained proxy:
// - node_to_node: Transit Inbound (Node A) -> Landing Inbound (Node B)
// - node_to_socks5: Transit Inbound (Node A) -> External SOCKS5 Proxy (e.g. Residential IP)
// - node_to_http: Transit Inbound (Node A) -> External HTTP Proxy
type ChainRoute struct {
	ID               uint      `gorm:"primaryKey"`
	Name             string    `gorm:"size:128;uniqueIndex;not null"`
	ChainType        string    `gorm:"size:24;not null;default:'node_to_node'"` // node_to_node | node_to_socks5 | node_to_http
	DeliveryMode     string    `gorm:"size:24;not null;default:'server_xray'"`  // server_xray | client_dialer
	TransitNodeID    uint      `gorm:"index;not null"`
	TransitInboundID uint      `gorm:"not null"`
	LandingNodeID    uint      `gorm:"index;not null;default:0"`
	LandingInboundID uint      `gorm:"not null;default:0"`
	ExitHost         string    `gorm:"size:255;not null;default:''"`
	ExitPort         int       `gorm:"not null;default:0"`
	ExitUsername     string    `gorm:"size:128;not null;default:''"`
	ExitPassword     string    `gorm:"size:255;not null;default:''"`
	HideLandingNode  bool      `gorm:"not null;default:false"`
	Enabled          bool      `gorm:"not null;default:true"`
	CreatedAt        time.Time `gorm:"autoCreateTime"`
	UpdatedAt        time.Time `gorm:"autoUpdateTime"`
}

// ExternalSub stores imported external airport subscriptions or single URIs mixed into plans.
type ExternalSub struct {
	ID              uint       `gorm:"primaryKey"`
	Name            string     `gorm:"size:128;uniqueIndex;not null"`
	SourceType      string     `gorm:"size:16;not null"` // sub_url | manual_uri | socks5
	URLOrURI        string     `gorm:"type:text;not null"`
	UserAgent       string     `gorm:"size:64;not null;default:'v2rayN'"`
	TagsJSON        string     `gorm:"type:text;not null;default:'[]'"`
	ParsedNodesJSON string     `gorm:"type:text;not null;default:'[]'"`
	LastSyncAt      *time.Time `gorm:""`
	Enabled         bool       `gorm:"not null;default:true"`
	CreatedAt       time.Time  `gorm:"autoCreateTime"`
	UpdatedAt       time.Time  `gorm:"autoUpdateTime"`
}

// TrafficDaily aggregates per-day x user x node x inbound traffic for billing and analytics.
// Keeping daily granularity bounds database growth to < 50MB/year even with thousands of users.
type TrafficDaily struct {
	ID           uint   `gorm:"primaryKey"`
	StatDate     string `gorm:"size:10;uniqueIndex:idx_traffic_daily_key;not null"` // YYYY-MM-DD
	UserID       uint   `gorm:"uniqueIndex:idx_traffic_daily_key;index;not null"`
	NodeID       uint   `gorm:"uniqueIndex:idx_traffic_daily_key;index;not null"`
	InboundID    uint   `gorm:"uniqueIndex:idx_traffic_daily_key;not null"`
	RawUpBytes   int64  `gorm:"not null;default:0"`
	RawDownBytes int64  `gorm:"not null;default:0"`
	BilledBytes  int64  `gorm:"not null;default:0"`
}

// NodeTrafficDaily aggregates daily 3-layer traffic per server:
// OtherSystemBytes = max(0, NICTotalBytes - ProxyTotalBytes - ChainTotalBytes).
type NodeTrafficDaily struct {
	ID              uint   `gorm:"primaryKey"`
	StatDate        string `gorm:"size:10;uniqueIndex:idx_node_traffic_daily_key;not null"`
	NodeID          uint   `gorm:"uniqueIndex:idx_node_traffic_daily_key;index;not null"`
	NICTotalBytes   int64  `gorm:"not null;default:0"`
	NICRxBytes      int64  `gorm:"not null;default:0"`
	NICTxBytes      int64  `gorm:"not null;default:0"`
	ProxyTotalBytes int64  `gorm:"not null;default:0"`
	ChainTotalBytes int64  `gorm:"not null;default:0"`
	PeakSpeedBps    int64  `gorm:"not null;default:0"`
}

// AgentReportState persists each node's legacy last processed traffic batch watermark (kept for upgrade migration).
type AgentReportState struct {
	NodeID      uint      `gorm:"primaryKey"`
	XrayBootID  string    `gorm:"size:64;not null"`
	LastSeq     int64     `gorm:"not null;default:0"`
	LastBatchID string    `gorm:"size:64;not null"`
	UpdatedAt   time.Time `gorm:"autoUpdateTime"`
}

// AgentReportBootState retains the last ingested billing watermark per (node_id, xray_boot_id)
// so replayed batches across multiple Xray restarts cannot double-bill traffic.
type AgentReportBootState struct {
	NodeID      uint   `gorm:"primaryKey;autoIncrement:false"`
	XrayBootID  string `gorm:"primaryKey;size:64"`
	LastSeq     int64  `gorm:"not null"`
	LastBatchID string `gorm:"size:64;not null"`
	UpdatedAt   time.Time
}

// ProbeTarget configures a multi-carrier latency target probed by every Agent.
type ProbeTarget struct {
	ID          uint   `gorm:"primaryKey"`
	Name        string `gorm:"size:64;uniqueIndex;not null"`
	HostPort    string `gorm:"size:255;not null"`
	ProbeType   string `gorm:"size:16;not null;default:'tcping'"` // tcping | icmp
	IntervalSec int    `gorm:"not null;default:30"`
	SortOrder   int    `gorm:"not null;default:0"`
	Enabled     bool   `gorm:"not null;default:true"`
}

// NodeLatencyLog stores bounded recent latency samples (pruned every hour to keep last N days).
// Composite covering indexes include (target_id, rtt_ms) so history aggregation and P95/Jitter
// queries avoid random table B-tree lookups, while idx_latency_sampled_at accelerates hourly prunes.
type NodeLatencyLog struct {
	ID        uint      `gorm:"primaryKey"`
	NodeID    uint      `gorm:"index:idx_latency_node_time_cov,priority:1;index:idx_latency_node_target_time_cov,priority:1;not null"`
	TargetID  uint      `gorm:"index:idx_latency_node_time_cov,priority:3;index:idx_latency_node_target_time_cov,priority:2;not null"`
	RTTMs     float64   `gorm:"index:idx_latency_node_time_cov,priority:4;index:idx_latency_node_target_time_cov,priority:4;not null"` // -1 = unreachable
	LossRate  float64   `gorm:"not null"`
	SampledAt time.Time `gorm:"index:idx_latency_sampled_at;index:idx_latency_node_time_cov,priority:2;index:idx_latency_node_target_time_cov,priority:3;not null"`
}

// NodeMetricsHistory stores 1-minute aggregated hardware, disk IO, network, and connection history
// for 1h / 6h / 12h / 24h / 7d charts without SQLite write churn.
type NodeMetricsHistory struct {
	ID           uint      `gorm:"primaryKey"`
	NodeID       uint      `gorm:"index:idx_metrics_node_time;not null"`
	SampledAt    time.Time `gorm:"index:idx_metrics_sampled_at;index:idx_metrics_node_time;not null"`
	CPUPct       float64   `gorm:"not null;default:0"`
	MemPct       float64   `gorm:"not null;default:0"`
	SwapPct      float64   `gorm:"not null;default:0"`
	DiskPct      float64   `gorm:"not null;default:0"`
	Load1        float64   `gorm:"not null;default:0"`
	NetUpBps     int64     `gorm:"not null;default:0"`
	NetDownBps   int64     `gorm:"not null;default:0"`
	DiskReadBps  int64     `gorm:"not null;default:0"`
	DiskWriteBps int64     `gorm:"not null;default:0"`
	TCPConns     int       `gorm:"not null;default:0"`
	UDPConns     int       `gorm:"not null;default:0"`
	Processes    int       `gorm:"not null;default:0"`
}

// AlertEvent records fired alert notifications and channel delivery status for auditability.
type AlertEvent struct {
	ID        uint      `gorm:"primaryKey"`
	NodeID    uint      `gorm:"index;not null;default:0"`
	NodeName  string    `gorm:"size:128;not null;default:''"`
	RuleType  string    `gorm:"size:32;index;not null"`             // offline | recovery | resource | traffic | expiry | sub_expiry | sub_quota | test
	Severity  string    `gorm:"size:16;not null;default:'warning'"` // info | warning | critical | resolved
	Title     string    `gorm:"size:255;not null"`
	Message   string    `gorm:"type:text;not null"`
	Channel   string    `gorm:"size:32;not null"`                // telegram | webhook | smtp | bark | wecom | feishu | dingtalk
	Status    string    `gorm:"size:16;not null;default:'sent'"` // sent | failed
	Error     string    `gorm:"type:text;not null;default:''"`
	CreatedAt time.Time `gorm:"index;autoCreateTime"`
}

// AuditLog records security-sensitive admin and user mutations for traceability.
type AuditLog struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Actor     string    `gorm:"size:64;index;not null;default:''" json:"actor"`
	Role      string    `gorm:"size:16;index;not null;default:'admin'" json:"role"` // admin | user | system
	Action    string    `gorm:"size:64;index;not null" json:"action"`
	Target    string    `gorm:"size:160;not null;default:''" json:"target"`
	Detail    string    `gorm:"type:text;not null;default:''" json:"detail"`
	ClientIP  string    `gorm:"size:64;not null;default:''" json:"client_ip"`
	Status    string    `gorm:"size:16;not null;default:'ok'" json:"status"` // ok | fail
	CreatedAt time.Time `gorm:"index;autoCreateTime" json:"created_at"`
}

// DNSProvider stores reusable DNS-01 API credentials (Cloudflare, Aliyun, TencentCloud, DNSPod, NameSilo, GoDaddy).
type DNSProvider struct {
	ID              uint      `gorm:"primaryKey"`
	Name            string    `gorm:"size:128;uniqueIndex;not null"`
	ProviderType    string    `gorm:"size:32;index;not null"` // cloudflare | alidns | tencentcloud | dnspod | namesilo | godaddy
	CredentialsJSON string    `gorm:"type:text;not null;default:'{}'" json:"-"`
	CreatedAt       time.Time `gorm:"autoCreateTime"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime"`
}

// ManagedCertificate persists ACME-issued or manually uploaded SSL/TLS certificates for panel HTTPS and proxy nodes.
type ManagedCertificate struct {
	ID              uint       `gorm:"primaryKey"`
	Domain          string     `gorm:"size:255;uniqueIndex;not null"`
	SANsJSON        string     `gorm:"type:text;not null;default:'[]'"`
	Email           string     `gorm:"size:255;not null;default:''"`
	CAProvider      string     `gorm:"size:32;not null;default:'letsencrypt'"` // letsencrypt | letsencrypt_staging | zerossl | google | custom_upload
	ChallengeType   string     `gorm:"size:16;not null;default:'dns01'"`       // dns01 | http01 | upload
	DNSProviderID   uint       `gorm:"index;not null;default:0"`
	IncludeWildcard bool       `gorm:"not null;default:false"`
	AutoRenew       bool       `gorm:"not null;default:true"`
	AutoDeploy      bool       `gorm:"not null;default:false"`
	CertPEM         string     `gorm:"type:text;not null;default:''"`
	KeyPEM          string     `gorm:"type:text;not null;default:''" json:"-"`
	Issuer          string     `gorm:"size:255;not null;default:''"`
	SHA256          string     `gorm:"size:128;not null;default:''"`
	NotBefore       *time.Time `gorm:""`
	NotAfter        *time.Time `gorm:""`
	Status          string     `gorm:"size:24;not null;default:'active'"` // active | expiring | error
	LastError       string     `gorm:"type:text;not null;default:''"`
	CreatedAt       time.Time  `gorm:"autoCreateTime"`
	UpdatedAt       time.Time  `gorm:"autoUpdateTime"`
}
