package api

import (
	"fmt"
	"net/http"
	"testing"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

func TestOfflineWizardBatchRetry(t *testing.T) {
	st, send := offlinePlanRouter(t)
	plan := store.Plan{Name: "wizard"}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"plan_id":%d,"count":2,"require_empty_plan":true}`, plan.ID)
	const path = "users/batch"
	// --- 模拟开户已提交但回执丢失，重试不得再生成一批用户 ---
	first := send(http.MethodPost, path, body, http.StatusCreated)
	if first.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("开户回执不应被缓存")
	}
	send(http.MethodPost, path, body, http.StatusConflict)
	send(http.MethodPost, path, fmt.Sprintf(`{"plan_id":%d,"count":1}`, plan.ID), http.StatusCreated)
	var count int64
	if err := st.DB().Model(&store.User{}).Where("plan_id = ?", plan.ID).Count(&count).Error; err != nil || count != 3 {
		t.Fatalf("向导重试或普通追加开户数量不符 %d，错误 %v", count, err)
	}
}

func TestOfflineWizardBatchConcurrentEnrollment(t *testing.T) {
	st, send := offlinePlanRouter(t)
	plan := store.Plan{Name: "concurrent"}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	// --- 在预检与事务之间插入另一笔开户，不依赖睡眠或线程调度 ---
	inserted := false
	err := st.DB().Callback().Query().After("gorm:query").Register("test:enroll_after_check", func(tx *gorm.DB) {
		if inserted || tx.Statement.Table != "users" {
			return
		}
		inserted = true
		if err := st.DB().Create(&store.User{Username: "first", PlanID: plan.ID}).Error; err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, "users/batch", fmt.Sprintf(`{"plan_id":%d,"count":1,"require_empty_plan":true}`, plan.ID), http.StatusConflict)
	var count int64
	if err := st.DB().Model(&store.User{}).Where("plan_id = ?", plan.ID).Count(&count).Error; err != nil || !inserted || count != 1 {
		t.Fatalf("并发重试重复开户，数量 %d，错误 %v", count, err)
	}
}
