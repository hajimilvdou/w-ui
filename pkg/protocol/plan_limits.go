package protocol

// ThrottleRule 按同一用户在本机的持续收发速率触发临时降速。
type ThrottleRule struct {
	ThresholdMbps float64 `json:"threshold_mbps"`
	DurationSec   int     `json:"duration_sec"`
	LimitMbps     float64 `json:"limit_mbps"`
	PenaltyMin    int     `json:"penalty_min"`
}

// ConnectionLimit 是共享同一份速度和连接预算的范围。
type ConnectionLimit struct {
	SpeedKbps int `json:"speed_kbps,omitempty"`
	MaxConns  int `json:"max_conns,omitempty"`
}

// LineLimit 只作用于一个自管入口，转发入口还受转发总额约束。
type LineLimit struct {
	ConnectionLimit
	QuotaBytes int64 `json:"quota_bytes,omitempty"`
	Forward    bool  `json:"forward,omitempty"`
}

// PlanLimits 同一套餐在一台服务器上共用只读规则，运行时计数按用户独立保存。
type PlanLimits struct {
	Throttle []ThrottleRule     `json:"throttle,omitempty"`
	Lines    map[uint]LineLimit `json:"lines,omitempty"`
	Forward  ConnectionLimit    `json:"forward,omitempty"`
}

// LineUsage 按入站编号记录本周期已结算字节。
type LineUsage map[uint]int64
