package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

// --- 模板、套餐默认项、客户端指定项和用户偏好必须同时切换 ---
func TestOfflineTemplateWriteDelete(t *testing.T) {
	for _, tc := range []struct{ name, trigger string }{
		{"success", ""},
		{"ignored preference", "BEFORE UPDATE OF preferred_template_id ON users BEGIN SELECT RAISE(IGNORE); END"},
		{"ignored plan", "BEFORE UPDATE OF client_templates_json ON plans BEGIN SELECT RAISE(IGNORE); END"},
		{"ignored deletion", "BEFORE DELETE ON sub_templates BEGIN SELECT RAISE(IGNORE); END"},
		{"failed deletion", "BEFORE DELETE ON sub_templates BEGIN SELECT RAISE(ABORT,'test'); END"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, send := offlinePlanRouter(t)
			db := st.DB()
			templates := []store.SubTemplate{{Name: "custom"}, {Name: "fallback", IsBuiltin: true}}
			if err := db.Create(&templates).Error; err != nil {
				t.Fatal(err)
			}
			id, other := templates[0].ID, templates[1].ID
			target := fmt.Sprintf("templates/%d", id)
			clients := fmt.Sprintf(`{"clash":%d,"singbox":%d,"surge":%d}`, id, other, id)
			plans := []store.Plan{{Name: "one", DefaultTemplateID: id, ClientTemplatesJSON: clients}, {Name: "two", DefaultTemplateID: other, ClientTemplatesJSON: clients}}
			if err := db.Create(&plans).Error; err != nil {
				t.Fatal(err)
			}
			users := []store.User{
				{PlanID: plans[0].ID, Username: "a", UUID: "a", SubToken: "a", PreferredTemplateID: id},
				{PlanID: plans[1].ID, Username: "b", UUID: "b", SubToken: "b", PreferredTemplateID: other},
			}
			if err := db.Create(&users).Error; err != nil {
				t.Fatal(err)
			}
			send(http.MethodDelete, fmt.Sprintf("templates/%d", other), "", 400)
			if tc.trigger != "" {
				if err := db.Exec("CREATE TRIGGER interrupted " + tc.trigger).Error; err != nil {
					t.Fatal(err)
				}
				send(http.MethodDelete, target, "", 500)
			} else {
				send(http.MethodDelete, target, "", 200)
				send(http.MethodDelete, target, "", 404)
				send(http.MethodPut, target, `{"name":"missing"}`, 404)
			}
			var left []store.SubTemplate
			if err := db.Where("id IN ?", []uint{id, other}).Find(&left).Error; err != nil {
				t.Fatal(err)
			}
			var after []store.Plan
			if err := db.Order("id").Find(&after).Error; err != nil || len(after) != 2 {
				t.Fatalf("plans: %v", err)
			}
			var prefs []uint
			if err := db.Model(&store.User{}).Order("id").Pluck("preferred_template_id", &prefs).Error; err != nil || len(prefs) != 2 {
				t.Fatalf("preferences: %v", err)
			}
			if after[1].DefaultTemplateID != other || prefs[1] != other {
				t.Fatal("unrelated reference changed")
			}
			if tc.trigger != "" {
				if len(left) != 2 || after[0].DefaultTemplateID != id || prefs[0] != id || after[0].ClientTemplatesJSON != clients || after[1].ClientTemplatesJSON != clients {
					t.Fatal("incomplete rollback")
				}
				return
			}
			if len(left) != 1 || left[0].ID != other || after[0].DefaultTemplateID != 0 || prefs[0] != 0 {
				t.Fatal("dangling template reference")
			}
			for _, plan := range after {
				var got map[string]uint
				if err := json.Unmarshal([]byte(plan.ClientTemplatesJSON), &got); err != nil || len(got) != 1 || got["singbox"] != other {
					t.Fatal("invalid client fallback")
				}
			}
			tpl, err := findSubscriptionTemplate(db, &store.User{Plan: after[1]}, "clash")
			if err != nil || tpl == nil || tpl.ID != other {
				t.Fatalf("fallback: %v", err)
			}
		})
	}
}

func TestOfflineTemplateWriteReferences(t *testing.T) {
	st, send := offlinePlanRouter(t)
	db := st.DB()
	plan := store.Plan{Name: "initial"}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{Username: "local", UUID: "member", PlanID: plan.ID}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("plans/%d", plan.ID)
	send(http.MethodPost, "plans", `{"Name":"invalid","DefaultTemplateID":999999}`, 400)
	send(http.MethodPut, path, `{"default_template_id":999999}`, 400)
	send(http.MethodPut, path, `{"client_templates_json":"{\"clash\":999999}"}`, 400)
	send(http.MethodPut, path, `{"client_templates_json":"["}`, 400)
	send(http.MethodPut, fmt.Sprintf("users/%d", user.ID), `{"preferred_template_id":999999}`, 400)
	created := send(http.MethodPost, "templates", `{"Name":"target","UserVisible":false}`, 201)
	var tpl store.SubTemplate
	if err := json.Unmarshal(created.Body.Bytes(), &tpl); err != nil || tpl.ID == 0 || tpl.UserVisible {
		t.Fatalf("template creation: %v", err)
	}
	payload := fmt.Sprintf(`{"Name":"mapped","DefaultTemplateID":%d,"ClientTemplatesJSON":"{\"clash\":%d}","MonthlyResetEnabled":false}`, tpl.ID, tpl.ID)
	send(http.MethodPost, "plans", payload, 201)
	send(http.MethodPut, path, fmt.Sprintf(`{"default_template_id":%d}`, tpl.ID), 200)
	send(http.MethodPut, fmt.Sprintf("users/%d", user.ID), fmt.Sprintf(`{"preferred_template_id":%d}`, tpl.ID), 200)
	if err := db.Exec("CREATE TRIGGER ignore_edit BEFORE UPDATE ON sub_templates BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, fmt.Sprintf("templates/%d", tpl.ID), `{"name":"ignored"}`, 500)
	send(http.MethodDelete, fmt.Sprintf("templates/%d", tpl.ID), "", 200)
	send(http.MethodPost, "plans", payload, 400)
	var mapped store.Plan
	if err := db.Where("name = ?", "mapped").First(&mapped).Error; err != nil || mapped.DefaultTemplateID != 0 || mapped.ClientTemplatesJSON != "{}" || mapped.MonthlyResetEnabled {
		t.Fatalf("unexpected template defaults: %v", err)
	}
}

func TestOfflineTemplateWritePreference(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	db := st.DB()
	plan := store.Plan{Name: "local"}
	tpl := store.SubTemplate{Name: "visible", UserVisible: true}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&tpl).Error; err != nil {
		t.Fatal(err)
	}
	user := store.User{Username: "offline", UUID: "offline", PlanID: plan.ID, SessionEpoch: 2}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	save := func(epoch int64, id uint, want error) {
		t.Helper()
		if err := savePreferredTemplate(db.WithContext(t.Context()), user.ID, epoch, id); !errors.Is(err, want) {
			t.Fatalf("preference: %v, want %v", err, want)
		}
	}
	save(2, tpl.ID, errPortalDenied)
	save(2, 0, errPortalDenied)
	save(2, 999999, errPortalDenied)
	if err := db.Model(&user).Update("portal_access", store.PortalTemplate).Error; err != nil {
		t.Fatal(err)
	}
	save(2, tpl.ID, nil)
	if err := db.Exec("CREATE TRIGGER skip_template BEFORE UPDATE OF preferred_template_id ON users BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := savePreferredTemplate(db.WithContext(t.Context()), user.ID, 2, 0); err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("ignored preference write misreported")
	}
	if err := db.Exec("DROP TRIGGER skip_template").Error; err != nil {
		t.Fatal(err)
	}
	save(1, 0, gorm.ErrRecordNotFound)
	save(2, 999999, errTemplateMissing)
	var got store.User
	if err := db.First(&got, user.ID).Error; err != nil || got.PreferredTemplateID != tpl.ID {
		t.Fatalf("preference lost: %v", err)
	}
	if err := db.Model(&tpl).Update("user_visible", false).Error; err != nil {
		t.Fatal(err)
	}
	save(2, 0, nil)
	save(2, tpl.ID, errTemplateMissing)
	if err := db.First(&got, user.ID).Error; err != nil || got.PreferredTemplateID != 0 {
		t.Fatalf("preference not cleared: %v", err)
	}
	// 回归：保存偏好不得在外层持有单连接事务跨过 gorm:update，确保并发提升 session_epoch 时无自锁且返回 ErrRecordNotFound。
	if err := db.Model(&tpl).Update("user_visible", true).Error; err != nil {
		t.Fatal(err)
	}
	var bumpOnce atomic.Bool
	bumpOnce.Store(true)
	update := "UPDATE users SET session_epoch = session_epoch + 1 WHERE id = ?"
	if err := db.Callback().Update().Before("gorm:update").Register("test:offline_pref_bump", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "users" && bumpOnce.CompareAndSwap(true, false) {
			tx.AddError(db.Exec(update, user.ID).Error)
		}
	}); err != nil {
		t.Fatal(err)
	}
	save(2, tpl.ID, gorm.ErrRecordNotFound)
	if err := db.First(&got, user.ID).Error; err != nil || got.PreferredTemplateID != 0 || got.SessionEpoch != 3 {
		t.Fatalf("mid-flight epoch bump mismatch: %+v err=%v", got, err)
	}
	update = "UPDATE users SET portal_access = 0 WHERE id = ?"
	bumpOnce.Store(true)
	save(3, tpl.ID, errPortalDenied)
	if err := db.First(&got, user.ID).Error; err != nil || got.PreferredTemplateID != 0 {
		t.Fatalf("操作中撤权后仍写入了模板 %v", err)
	}
}
