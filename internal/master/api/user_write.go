package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

var errQuotaResetChanged = errors.New("流量周期已变化，未清零，请刷新核对")

// --- 仅绑定账号和重置边界，同一周期的正常计费不会使确认失效 ---
func quotaResetVersion(u *store.User) string {
	var stamp string
	if u.QuotaResetUTCAt != nil {
		stamp = u.QuotaResetUTCAt.UTC().Format(time.RFC3339Nano)
	}
	key := fmt.Sprintf("%d:%q:%q:%s", u.ID, u.UUID, u.QuotaResetUTCDate, stamp)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

// --- 只接收可编辑列。用户限额为 null 时继承套餐，显式零值表示不限 ---
func readUserPatch(r *http.Request) (map[string]any, error) {
	fields, err := readEditFields(r)
	if err != nil {
		return nil, err
	}
	patch := make(map[string]any)
	for _, column := range strings.Fields(`
		username nickname remark password sub_token plan_id preferred_template_id
		traffic_used_bytes traffic_limit_override speed_limit_override custom_reset_day
		expire_at enabled sub_enabled
	`) {
		raw, ok := fields[strings.ReplaceAll(column, "_", "")]
		if !ok {
			continue
		}
		invalid := fmt.Errorf("用户字段 %s 的值无效", column)
		if string(raw) == "null" {
			switch column {
			case "traffic_limit_override", "speed_limit_override", "expire_at":
				patch[column] = nil
				continue
			default:
				return nil, invalid
			}
		}
		switch column {
		case "plan_id", "preferred_template_id":
			var value uint
			if json.Unmarshal(raw, &value) != nil || (column == "plan_id" && value == 0) {
				return nil, invalid
			}
			patch[column] = value
		case "traffic_used_bytes", "traffic_limit_override", "speed_limit_override", "custom_reset_day":
			var value int64
			if json.Unmarshal(raw, &value) != nil || value < 0 || (column == "custom_reset_day" && value > 31) {
				return nil, invalid
			}
			patch[column] = value
		case "enabled", "sub_enabled":
			var value bool
			if json.Unmarshal(raw, &value) != nil {
				return nil, invalid
			}
			patch[column] = value
		default:
			var value string
			if json.Unmarshal(raw, &value) != nil || (column == "username" && strings.TrimSpace(value) == "") {
				return nil, invalid
			}
			patch[column] = value
		}
	}
	return patch, nil
}

// --- 昵称、备注等门户资料不参与节点配置 ---
func userPolicyChanged(patch map[string]any) bool {
	for key := range patch {
		switch key {
		case "username", "enabled", "expire_at", "plan_id", "traffic_used_bytes", "traffic_limit_override", "speed_limit_override":
			return true
		}
	}
	return false
}

// --- 用户资料和静态认证节点的版本一起提交，网络通知由调用方在提交后发出 ---
func saveUserChange(db *gorm.DB, change func(*gorm.DB) error) ([]uint, error) {
	return saveUserEdit(db, true, change)
}

func saveUserEdit(db *gorm.DB, sync bool, change func(*gorm.DB) error) ([]uint, error) {
	var ids []uint
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := change(tx); err != nil || !sync {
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
	return store.BumpNodeVersions(tx, affected)
}

func writeCurrentUser(tx *gorm.DB, user store.User, patch map[string]any) error {
	return requireSingleWrite(tx.Model(&store.User{}).Where("id = ? AND uuid = ?", user.ID, user.UUID).Updates(patch))
}

var errRenewalChanged = errors.New("用户启用状态或有效期已变化，本次操作未执行，请刷新核对")

// --- 新面板按用户核对确认时的状态，旧客户端未传快照时仍按原规则续期 ---
type renewalSnapshot map[uint]struct {
	Enabled  *bool      `json:"enabled"`
	ExpireAt *time.Time `json:"expire_at"`
}

func (expected renewalSnapshot) check(u *store.User) error {
	if expected == nil {
		return nil
	}
	prev, ok := expected[u.ID]
	if !ok || prev.Enabled == nil || *prev.Enabled != u.Enabled || (prev.ExpireAt == nil) != (u.ExpireAt == nil) {
		return errRenewalChanged
	}
	if prev.ExpireAt != nil && !prev.ExpireAt.Equal(*u.ExpireAt) {
		return errRenewalChanged
	}
	return nil
}

// --- 重复选择只处理一次。各分块共用同一事务和续期基准时间 ---
func saveUserBatch(db *gorm.DB, ids []uint, action string, days int, planID uint, expected renewalSnapshot) (int, error) {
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
			if err := applyUserBatch(tx, batch, action, days, planID, now, expected); err != nil {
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

func applyUserBatch(tx *gorm.DB, ids []uint, action string, days int, planID uint, now time.Time, expected renewalSnapshot) error {
	// --- 先核对选择范围，区分用户已删除与数据库忽略写入 ---
	var count int64
	var current []store.User
	query := tx.Model(&store.User{}).Where("id IN ?", ids)
	if action == "renew_days" || (action == "never_expire" && expected != nil) {
		if err := query.Select("id", "enabled", "expire_at").Find(&current).Error; err != nil {
			return err
		}
		count = int64(len(current))
	} else if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count != int64(len(ids)) {
		return gorm.ErrRecordNotFound
	}
	for i := range current {
		if err := expected.check(&current[i]); err != nil {
			return err
		}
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
