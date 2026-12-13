package api

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

// --- 用户资料和静态认证节点的版本一起提交，网络通知由调用方在提交后发出 ---
func saveUserChange(db *gorm.DB, change func(*gorm.DB) error) ([]uint, error) {
	var ids []uint
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := change(tx); err != nil {
			return err
		}
		var err error
		ids, err = bumpStaticAuthVersions(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func bumpStaticAuthVersions(tx *gorm.DB) ([]uint, error) {
	var nodes []uint
	if err := tx.Model(&store.Inbound{}).Distinct("node_id").
		Where("enabled = ? AND lower(trim(protocol)) IN ?", true, []string{"socks5", "socks", "http"}).
		Pluck("node_id", &nodes).Error; err != nil {
		return nil, err
	}
	affected := make(map[uint]struct{}, len(nodes))
	for _, id := range nodes {
		affected[id] = struct{}{}
	}
	return bumpAffectedNodeVersions(tx, affected)
}

func writeCurrentUser(tx *gorm.DB, user store.User, patch map[string]any) error {
	return requireSingleWrite(tx.Model(&store.User{}).Where("id = ? AND uuid = ?", user.ID, user.UUID).Updates(patch))
}

// --- 重复选择只处理一次。各分块共用同一事务和续期基准时间 ---
func saveUserBatch(db *gorm.DB, ids []uint, action string, days int, planID uint) (int, error) {
	slices.Sort(ids)
	ids = slices.Compact(ids)
	_, err := saveUserChange(db, func(tx *gorm.DB) error {
		if action == "set_plan" {
			if err := requirePlan(tx, planID); err != nil {
				return err
			}
		}
		now := time.Now().UTC()
		for batch := range slices.Chunk(ids, 500) {
			if err := applyUserBatch(tx, batch, action, days, planID, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(ids), nil
}

func applyUserBatch(tx *gorm.DB, ids []uint, action string, days int, planID uint, now time.Time) error {
	// --- 先核对选择范围，区分用户已删除与数据库忽略写入 ---
	var count int64
	var current []store.User
	query := tx.Model(&store.User{}).Where("id IN ?", ids)
	if action == "renew_days" {
		if err := query.Select("id", "expire_at").Find(&current).Error; err != nil {
			return err
		}
		count = int64(len(current))
	} else if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count != int64(len(ids)) {
		return gorm.ErrRecordNotFound
	}
	users := tx.Model(&store.User{}).Where("id IN ?", ids)
	var result *gorm.DB
	switch action {
	case "renew_days":
		for i := range current {
			if err := renewUserExpiry(tx, &current[i], now, days); err != nil {
				return err
			}
		}
		return nil
	case "never_expire":
		result = users.Updates(map[string]any{"expire_at": nil, "enabled": true})
	case "set_plan":
		result = users.Update("plan_id", planID)
	case "enable", "disable":
		result = users.Update("enabled", action == "enable")
	case "delete":
		result = users.Delete(&store.User{})
	default:
		return errors.New("不支持的批量操作类型")
	}
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(ids)) {
		return fmt.Errorf("批量用户操作仅写入 %d/%d 条记录", result.RowsAffected, len(ids))
	}
	return nil
}
