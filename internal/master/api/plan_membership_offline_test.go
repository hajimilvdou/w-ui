package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

func TestOfflinePlanRemovalRollback(t *testing.T) {
	st, send := offlinePlanRouter(t)
	plan := store.Plan{Name: "unused"}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("plans/%d", plan.ID)
	if err := st.DB().Exec("CREATE TRIGGER reject_plan BEFORE DELETE ON plans BEGIN SELECT RAISE(ABORT,'test'); END").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodDelete, path, "", http.StatusInternalServerError)
	var count int64
	if err := st.DB().Model(&store.AuditLog{}).Where("action = ? AND status = ?", "plan.delete", "ok").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("删除失败后不应写入成功审计: %d, %v", count, err)
	}
	if err := st.DB().Exec("DROP TRIGGER reject_plan").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodDelete, path, "", http.StatusOK)
	send(http.MethodDelete, path, "", http.StatusNotFound)
	send(http.MethodPut, path, `{"name":"missing"}`, http.StatusNotFound)
	if err := st.DB().Model(&store.AuditLog{}).Where("action = ? AND status = ?", "plan.delete", "ok").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("成功删除应只记录一次审计: %d, %v", count, err)
	}
}

func TestOfflinePlanSwitchAtomic(t *testing.T) {
	st, send := offlinePlanRouter(t)
	plans := []store.Plan{{Name: "old"}, {Name: "new", DefaultExpireDays: 12}}
	if err := st.DB().Create(&plans).Error; err != nil {
		t.Fatal(err)
	}
	expiry := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	users := make([]store.User, 503)
	ids := make([]string, len(users))
	for i := range users {
		name := fmt.Sprintf("member-%d", i)
		users[i] = store.User{Username: name, UUID: name, SubToken: name, PlanID: plans[0].ID, ExpireAt: &expiry, TrafficUsedBytes: 370}
	}
	if err := st.DB().CreateInBatches(&users, 30).Error; err != nil {
		t.Fatal(err)
	}
	for i := range users {
		ids[i] = fmt.Sprint(users[i].ID)
	}
	start := time.Now().UTC()
	check := func(plan uint) {
		t.Helper()
		var count int64
		q := st.DB().Model(&store.User{}).Where("plan_id = ? AND traffic_used_bytes = ?", plan, 370)
		if plan == plans[0].ID {
			q = q.Where("expire_at = ?", expiry)
		} else {
			q = q.Where("expire_at BETWEEN ? AND ?", start.AddDate(0, 0, 12), time.Now().UTC().AddDate(0, 0, 12))
		}
		if err := q.Count(&count).Error; err != nil || count != int64(len(users)) {
			t.Fatalf("换套餐后用户数量、已用流量或有效期不符: %d, %v", count, err)
		}
	}
	move := func(selected string, plan uint, status int) {
		t.Helper()
		body := fmt.Sprintf(`{"user_ids":[%s],"action":"set_plan","plan_id":%d}`, selected, plan)
		send(http.MethodPost, "users/batch-action", body, status)
	}
	oldPath := fmt.Sprintf("plans/%d", plans[0].ID)
	send(http.MethodDelete, oldPath, "", http.StatusConflict)
	move(ids[0]+",999999", plans[1].ID, http.StatusNotFound)
	check(plans[0].ID)
	move(ids[0], 999999, http.StatusBadRequest)
	if err := st.DB().Exec("CREATE TRIGGER reject_last BEFORE UPDATE OF plan_id ON users WHEN OLD.username = 'member-502' BEGIN SELECT RAISE(ABORT,'test'); END").Error; err != nil {
		t.Fatal(err)
	}
	all := strings.Join(ids, ",")
	move(all+",999999", plans[1].ID, http.StatusNotFound)
	check(plans[0].ID)
	move(all, plans[1].ID, http.StatusInternalServerError)
	check(plans[0].ID)
	if err := st.DB().Exec("DROP TRIGGER reject_last").Error; err != nil {
		t.Fatal(err)
	}
	move(all+","+ids[0], plans[1].ID, http.StatusOK)
	check(plans[1].ID)
	send(http.MethodDelete, oldPath, "", http.StatusOK)
	send(http.MethodPut, "users/"+ids[0], fmt.Sprintf(`{"plan_id":%d}`, plans[0].ID), http.StatusBadRequest)
	check(plans[1].ID)
}

func TestOfflinePlanChangeDuringEnrollment(t *testing.T) {
	for _, path := range []string{"users", "users/batch"} {
		t.Run(path, func(t *testing.T) {
			st, send := offlinePlanRouter(t)
			plan := store.Plan{Name: "pending", DefaultExpireDays: 30}
			if err := st.DB().Create(&plan).Error; err != nil {
				t.Fatal(err)
			}
			// --- 在预检查读完后模拟管理员提交变更，避免依赖线程调度或固定等待 ---
			changed := false
			err := st.DB().Callback().Query().After("gorm:query").Register("test:change_selected_plan", func(tx *gorm.DB) {
				if changed || tx.Statement.Table != "plans" {
					return
				}
				changed = true
				var err error
				if path == "users" {
					err = st.DB().Model(&plan).Update("default_expire_days", 0).Error
				} else {
					err = st.DB().Delete(&plan).Error
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			code, want := http.StatusCreated, 1
			if path == "users/batch" {
				code, want = http.StatusBadRequest, 0
			}
			send(http.MethodPost, path, fmt.Sprintf(`{"username":"pending","prefix":"pending","count":2,"plan_id":%d}`, plan.ID), code)
			var users []store.User
			if err := st.ReadDB().Where("plan_id = ?", plan.ID).Find(&users).Error; err != nil || !changed || len(users) != want {
				t.Fatalf("变更后开户结果不符，数量 %d，错误 %v", len(users), err)
			}
			if want > 0 && users[0].ExpireAt != nil {
				t.Fatal("用户仍然使用变更前的到期时间")
			}
		})
	}
}

func TestOfflinePlanRemovalRequiresUserCount(t *testing.T) {
	st, send := offlinePlanRouter(t)
	plan := store.Plan{Name: "in-use"}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	err := st.DB().Callback().Query().Before("gorm:query").Register("test:fail_member_count", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			tx.AddError(errors.New("模拟用户表暂不可读"))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	send(http.MethodDelete, fmt.Sprintf("plans/%d", plan.ID), "", http.StatusInternalServerError)
	if err := st.ReadDB().First(&plan, plan.ID).Error; err != nil {
		t.Fatalf("关联查询失败后套餐丢失: %v", err)
	}
}
