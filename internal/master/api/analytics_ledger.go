package api

import (
	"fmt"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// --- 原始传输量和套餐计费量分开累计，历史账号只保留汇总值 ---
type trafficAmounts struct {
	up, down, billed int64
}

func (v trafficAmounts) raw() int64 { return hub.AdjustTrafficBytes(v.up, v.down) }

func (v *trafficAmounts) add(row store.TrafficDaily) {
	v.up = hub.AdjustTrafficBytes(v.up, row.RawUpBytes)
	v.down = hub.AdjustTrafficBytes(v.down, row.RawDownBytes)
	v.billed = hub.AdjustTrafficBytes(v.billed, row.BilledBytes)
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

func userUsage(users []store.User) periodUsage {
	p := periodUsage{current: make(map[uint]trafficAmounts, len(users))}
	for i := range users {
		p.current[users[i].ID] = trafficAmounts{}
	}
	return p
}

func inboundUsage(inbounds []store.Inbound) periodUsage {
	p := periodUsage{current: make(map[uint]trafficAmounts, len(inbounds))}
	for i := range inbounds {
		p.current[inbounds[i].ID] = trafficAmounts{}
	}
	return p
}

// --- 按组读取并立即汇总，事务内只保留当前行。读取中断时整份报表作废 ---
func scanUsage(tx *gorm.DB, from, to, group, sums string, consume func(), fields ...any) error {
	rows, err := tx.Model(&store.TrafficDaily{}).Select(group+", "+sums).
		Where("stat_date BETWEEN ? AND ?", from, to).Group(group).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(fields...); err != nil {
			return err
		}
		consume()
	}
	return rows.Err()
}

// --- 只读取统计所需字段，用户和套餐必须来自同一份数据库快照 ---
func readAnalyticsUsers(tx *gorm.DB, users *[]store.User) error {
	return tx.Select("id", "username", "plan_id", "traffic_used_bytes", "traffic_limit_override", "expire_at", "enabled").
		Preload("Plan", func(db *gorm.DB) *gorm.DB {
			return db.Select("id", "name", "traffic_limit_bytes")
		}).Order("id asc").Find(users).Error
}

// --- SQLite 的 SUM 在整数溢出时会终止查询。高低 32 位分开累加，合并时限制显示上限 ---
// 列名仅来自下方的固定投影。
func trafficSumSQL(column string) string {
	return fmt.Sprintf("MIN(9223372036854775807, SUM(%[1]s >> 32) * 4294967296 + SUM(%[1]s & 4294967295)) AS %[1]s", column)
}

var (
	rawTrafficSums  = trafficSumSQL("raw_up_bytes") + ", " + trafficSumSQL("raw_down_bytes")
	userTrafficSums = rawTrafficSums + ", " + trafficSumSQL("billed_bytes")
)

const (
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
	return readTrafficDays(tx, now, recentStart, from, to, *nodes, rows)
}

func readTrafficDays(tx *gorm.DB, now time.Time, recentStart, from, to string, nodes []store.Node, rows *[]store.NodeTrafficDaily) error {
	today := now.UTC().Format(time.DateOnly)
	for i := range nodes {
		recentStart = min(recentStart, hub.TrafficCycleStartDate(now, nodes[i].QuotaResetDay))
	}
	q := tx.Where("stat_date BETWEEN ? AND ?", recentStart, today)
	if from != "" && from < recentStart {
		q = q.Or("stat_date BETWEEN ? AND ?", from, min(to, today))
	}
	return q.Find(rows).Error
}

type serverBytes struct {
	nic, recorded, proxy, chain, other int64
}

func (v *serverBytes) add(nd store.NodeTrafficDaily, nic int64) {
	v.nic = hub.AdjustTrafficBytes(v.nic, nic)
	v.recorded = hub.AdjustTrafficBytes(v.recorded, nd.NICTotalBytes)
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
		"recorded_bytes": v.recorded, "adjustment_bytes": v.nic - v.recorded,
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
