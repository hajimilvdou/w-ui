package store

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"w-ui/pkg/protocol"
)

// LineUsage 和用户总用量共用重置时刻。独立于按天明细，保留同日清零以及不按月重置的语义。
type LineUsage struct {
	UserID      uint `gorm:"primaryKey;autoIncrement:false"`
	InboundID   uint `gorm:"primaryKey;autoIncrement:false;index"`
	BilledBytes int64
}

func addLineUsage(tx *gorm.DB, rows []LineUsage) error {
	if len(rows) == 0 {
		return nil
	}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "inbound_id"}},
		DoUpdates: clause.Assignments(map[string]any{"billed_bytes": gorm.Expr("billed_bytes + excluded.billed_bytes")}),
	}).CreateInBatches(&rows, trafficWriteBatchSize).Error
}

// ClearLineUsage 与账号清零、删除或自动续期处于同一事务。
func ClearLineUsage(tx *gorm.DB, ids []uint) error {
	return tx.Where("user_id IN ?", ids).Delete(&LineUsage{}).Error
}

// RebuildLineUsage 补跑月结时使用与用户总额完全相同的 UTC 日期区间。
func RebuildLineUsage(tx *gorm.DB, ids []uint, from, through string) error {
	if err := ClearLineUsage(tx, ids); err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO line_usages (user_id,inbound_id,billed_bytes)
 SELECT user_id,inbound_id,SUM(billed_bytes) FROM traffic_dailies
 WHERE user_id IN ? AND inbound_id > 0 AND stat_date BETWEEN ? AND ?
 GROUP BY user_id,inbound_id HAVING SUM(billed_bytes)>0`, ids, from, through).Error
}

// NodeLineUsage 仅回传本机设置了独立额度的线路。userID 为零时读取本机所有账号。
func NodeLineUsage(tx *gorm.DB, nodeID, userID uint) (map[uint]*protocol.LineUsage, error) {
	q := tx.Table("line_usages AS l").Select("l.*").
		Joins("JOIN inbounds i ON i.id = l.inbound_id").
		Joins("JOIN users u ON u.id = l.user_id").
		Joins("JOIN plans p ON p.id = u.plan_id").
		Where("i.node_id = ? AND p.enforce_rules = ?", nodeID, true).
		Where(`json_extract(p.node_overrides_json, '$.items."inb:' || l.inbound_id || '".quota_gb') > 0`)
	if userID != 0 {
		q = q.Where("l.user_id = ?", userID)
	}
	var rows []LineUsage
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	result := make(map[uint]*protocol.LineUsage)
	for _, row := range rows {
		if result[row.UserID] == nil {
			result[row.UserID] = &protocol.LineUsage{}
		}
		(*result[row.UserID])[row.InboundID] = row.BilledBytes
	}
	return result, nil
}
