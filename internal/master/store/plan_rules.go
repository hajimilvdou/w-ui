package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"gorm.io/gorm"
	"w-ui/pkg/protocol"
)

// ForwardQuota 由管理员分配，链数和入口数按整个套餐的授权清单核算。
type ForwardQuota struct {
	Enabled       bool    `json:"enabled"`
	MaxRules      int     `json:"max_rules"`
	MaxEntryPorts int     `json:"max_entry_ports"`
	SpeedMbps     float64 `json:"speed_limit_mbps"`
	MaxConns      int     `json:"max_conns"`
	ChainIDs      []uint  `json:"allowed_chain_ids"`
}

// PlanRules 在同一份链路快照上编译授权，供订阅和接入端共用。
type PlanRules struct {
	Throttle []protocol.ThrottleRule
	Forward  ForwardQuota
	entries  map[uint]bool
	allowed  map[uint]uint
}

func (p *Plan) compileRules() (*PlanRules, error) {
	r := new(PlanRules)
	if (p.AutoThrottleRulesJSON != "" && json.Unmarshal([]byte(p.AutoThrottleRulesJSON), &r.Throttle) != nil) || (p.ForwardQuotaJSON != "" && json.Unmarshal([]byte(p.ForwardQuotaJSON), &r.Forward) != nil) {
		return nil, errors.New("无法解析套餐的自动降速或转发额度")
	}
	return r, nil
}

// ChainEntries 不读取出口凭据。端口数跨服务器统计，不能只查询当前服务器。
func ChainEntries(tx *gorm.DB) ([]ChainRoute, error) {
	var rows []ChainRoute
	err := tx.Select("id", "transit_inbound_id", "delivery_mode").Where("enabled = ?", true).Order("id").Find(&rows).Error
	return rows, err
}

// BindChains 先按管理员选择顺序分配，再约束入口。服务端转发独占路由，不能经同入口的客户端链绕过。
func (r *PlanRules) BindChains(chains []ChainRoute) {
	if r == nil || len(chains) == 0 {
		return
	}
	r.entries = make(map[uint]bool)
	entries := make(map[uint]uint, len(chains))
	for _, ch := range chains {
		entries[ch.ID] = ch.TransitInboundID
		r.entries[ch.TransitInboundID] = false
	}
	q := r.Forward
	if !q.Enabled || q.MaxRules == 0 {
		return
	}
	r.allowed = make(map[uint]uint)
	ports := 0
	for _, id := range q.ChainIDs {
		if len(r.allowed) >= q.MaxRules {
			break
		}
		entry, ok := entries[id]
		if !ok {
			continue
		}
		if !r.entries[entry] {
			if q.MaxEntryPorts > 0 && ports >= q.MaxEntryPorts {
				continue
			}
			ports++
			r.entries[entry] = true
		}
		r.allowed[id] = entry
	}
	for _, ch := range chains {
		if !strings.EqualFold(ch.DeliveryMode, "client_dialer") {
			_, r.entries[ch.TransitInboundID] = r.allowed[ch.ID]
		}
	}
}

// AllowsChain 控制订阅中可见的客户端组合线路。
func (r *PlanRules) AllowsChain(id uint) bool {
	if r == nil {
		return true
	}
	entry, granted := r.allowed[id]
	return granted && r.entries[entry]
}

func (r *PlanRules) allowsEntry(id uint) bool {
	if r == nil {
		return true
	}
	allowed, exists := r.entries[id]
	return !exists || allowed
}

func speedKbps(mbps float64) int {
	return int(math.Ceil(mbps * 1000))
}

// NodeLimits 只下发本服务器上需要执行的规则。外部订阅不经过自管入口。
func (p *PlanNodePolicy) NodeLimits(inbounds []Inbound) *protocol.PlanLimits {
	if p == nil || p.Rules == nil {
		return nil
	}
	r := p.Rules
	limits := protocol.PlanLimits{Throttle: r.Throttle}
	for _, inb := range inbounds {
		item := p.Items[fmt.Sprintf("inb:%d", inb.ID)]
		line := protocol.LineLimit{
			ConnectionLimit: protocol.ConnectionLimit{SpeedKbps: speedKbps(item.SpeedMbps), MaxConns: item.MaxConns},
			QuotaBytes:      int64(math.Ceil(item.QuotaGB * (1 << 30))),
			Forward:         r.entries[inb.ID],
		}
		if line.Forward {
			limits.Forward = protocol.ConnectionLimit{SpeedKbps: speedKbps(r.Forward.SpeedMbps), MaxConns: r.Forward.MaxConns}
		}
		if line != (protocol.LineLimit{}) {
			if limits.Lines == nil {
				limits.Lines = make(map[uint]protocol.LineLimit)
			}
			limits.Lines[inb.ID] = line
		}
	}
	if len(limits.Lines) == 0 && len(limits.Throttle) == 0 {
		return nil
	}
	return &limits
}
