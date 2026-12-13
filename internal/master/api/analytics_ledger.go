package api

import (
	"gorm.io/gorm"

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
		p.all.add(row)
		if v, ok := p.current[row.UserID]; ok {
			v.add(row)
			p.current[row.UserID] = v
		} else {
			p.historical.add(row)
		}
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

// 仪表盘按入站汇总，用户页按日期汇总。两个查询使用同一组计量字段。
const userTrafficSums = "SUM(raw_up_bytes) AS raw_up_bytes, SUM(raw_down_bytes) AS raw_down_bytes, SUM(billed_bytes) AS billed_bytes"
