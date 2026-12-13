package api

import (
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// --- 原始传输量和套餐计费量分开累计，历史账号只保留汇总值 ---
type trafficAmounts struct {
	up, down, billed int64
}

func (v trafficAmounts) raw() int64 { return v.up + v.down }

func (v *trafficAmounts) add(row store.TrafficDaily) {
	v.up += row.RawUpBytes
	v.down += row.RawDownBytes
	v.billed += row.BilledBytes
}

type periodUsage struct {
	current         map[uint]trafficAmounts
	all, historical trafficAmounts
}

func (p *periodUsage) add(id uint, row store.TrafficDaily) {
	p.all.add(row)
	if v, ok := p.current[id]; ok {
		v.add(row)
		p.current[id] = v
	} else {
		p.historical.add(row)
	}
}

func summarizeUsage(users []store.User, rows []store.TrafficDaily, start string) periodUsage {
	p := periodUsage{current: make(map[uint]trafficAmounts, len(users))}
	for i := range users {
		p.current[users[i].ID] = trafficAmounts{}
	}
	for _, row := range rows {
		// --- 仪表盘已按区间聚合，用户页还需从 30 天日活数据中截取所选区间 ---
		if row.StatDate != "" && row.StatDate < start {
			continue
		}
		p.add(row.UserID, row)
	}
	return p
}

func summarizeInbounds(inbounds []store.Inbound, rows []store.TrafficDaily) periodUsage {
	p := periodUsage{current: make(map[uint]trafficAmounts, len(inbounds))}
	for i := range inbounds {
		p.current[inbounds[i].ID] = trafficAmounts{}
	}
	for _, row := range rows {
		p.add(row.InboundID, row)
	}
	return p
}

// --- 只读取统计所需字段，用户和套餐必须来自同一份数据库快照 ---
func readAnalyticsUsers(tx *gorm.DB, users *[]store.User) error {
	return tx.Select("id", "username", "plan_id", "traffic_used_bytes", "traffic_limit_override", "expire_at", "enabled").
		Preload("Plan", func(db *gorm.DB) *gorm.DB {
			return db.Select("id", "name", "traffic_limit_bytes")
		}).Order("id asc").Find(users).Error
}

// --- 统一各页日账的统计口径 ---
const (
	rawTrafficSums    = "SUM(raw_up_bytes) AS raw_up_bytes, SUM(raw_down_bytes) AS raw_down_bytes"
	userTrafficSums   = rawTrafficSums + ", SUM(billed_bytes) AS billed_bytes"
	historicalInbound = "已删除入站节点"
	historicalServer  = "已删除服务器"
)

// --- 在同一快照中读取当前周期和趋势。历史筛选与近期分离时跳过中间的空档 ---
func readServerLedger(tx *gorm.DB, now time.Time, recentStart, from, to string, nodes *[]store.Node, rows *[]store.NodeTrafficDaily) error {
	if err := tx.Select("id", "name", "region_code", "monthly_quota_bytes", "quota_reset_day",
		"traffic_calc_mode", "traffic_offset_rx", "traffic_offset_tx", "billing_currency", "billing_amount",
		"billing_cycle", "billing_expire_at", "billing_auto_renew").Order("id asc").Find(nodes).Error; err != nil {
		return err
	}
	today := now.UTC().Format(time.DateOnly)
	for i := range *nodes {
		recentStart = min(recentStart, hub.TrafficCycleStartDate(now, (*nodes)[i].QuotaResetDay))
	}
	q := tx.Where("stat_date BETWEEN ? AND ?", recentStart, today)
	if from != "" && from < recentStart {
		q = q.Or("stat_date BETWEEN ? AND ?", from, min(to, today))
	}
	return q.Find(rows).Error
}

type serverBytes struct {
	nic, proxy, chain, other int64
}

func (v *serverBytes) add(nd store.NodeTrafficDaily, nic int64) {
	v.nic = hub.AdjustTrafficBytes(v.nic, nic)
	v.proxy = hub.AdjustTrafficBytes(v.proxy, nd.ProxyTotalBytes)
	v.chain = hub.AdjustTrafficBytes(v.chain, nd.ChainTotalBytes)
	v.other = hub.AdjustTrafficBytes(v.other, max(0, nic-nd.ProxyTotalBytes-nd.ChainTotalBytes))
}

type serverUsage struct {
	current         map[uint]*serverBytes
	all, historical serverBytes
}

func newServerUsage(nodes []store.Node) serverUsage {
	s := serverUsage{current: make(map[uint]*serverBytes, len(nodes))}
	for i := range nodes {
		s.current[nodes[i].ID] = &serverBytes{}
	}
	return s
}

// --- 逐日校准后的网卡流量只分配一次，已删除服务器不参与实时状态和配额计算 ---
func (s *serverUsage) add(nd store.NodeTrafficDaily, nic int64) {
	s.all.add(nd, nic)
	v := s.current[nd.NodeID]
	if v == nil {
		v = &s.historical
	}
	v.add(nd, nic)
}

func (v serverBytes) row(id uint, name string) map[string]any {
	return map[string]any{
		"node_id": id, "name": name, "proxy_bytes": v.proxy,
		"chain_bytes": v.chain, "other_bytes": v.other,
	}
}

func (s serverUsage) rows(nodes []store.Node, detail bool) []map[string]any {
	rows := make([]map[string]any, 0, len(nodes)+1)
	appendRow := func(id uint, name string, quota int64, v serverBytes) {
		row := v.row(id, name)
		if detail {
			row["nic_bytes"], row["quota_bytes"] = v.nic, quota
		} else {
			row["bytes"] = v.nic
		}
		rows = append(rows, row)
	}
	for i := range nodes {
		n := &nodes[i]
		appendRow(n.ID, n.Name, n.MonthlyQuotaBytes, *s.current[n.ID])
	}
	if s.historical.nic > 0 {
		appendRow(0, historicalServer, 0, s.historical)
	}
	return rows
}
