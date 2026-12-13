package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

func registerAdminPlanRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub

	// ---- Plans (套餐管理) ----
	pr.Get("/api/plans", func(w http.ResponseWriter, r *http.Request) {
		var list []store.Plan
		if err := st.ReadDB().WithContext(r.Context()).Order("id asc").Find(&list).Error; err != nil {
			log.Printf("[api] 读取套餐列表失败: %v", err)
			writeErr(w, http.StatusInternalServerError, "读取套餐列表失败")
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	pr.Post("/api/plans", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			store.Plan
			MonthlyResetEnabled *bool `json:"MonthlyResetEnabled"`
			DefaultExpireDays   *int  `json:"DefaultExpireDays"`
		}
		if err := readJSON(r, &payload); err != nil || strings.TrimSpace(payload.Name) == "" {
			writeErr(w, http.StatusBadRequest, "套餐名称不能为空")
			return
		}
		p := payload.Plan
		if payload.DefaultExpireDays != nil {
			if _, err := store.ExpiryAfterDays(time.Now(), *payload.DefaultExpireDays); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			p.DefaultExpireDays = *payload.DefaultExpireDays
		}
		wantReset := true
		if payload.MonthlyResetEnabled != nil {
			wantReset = *payload.MonthlyResetEnabled
		}
		p.MonthlyResetEnabled = wantReset
		if p.TrafficCalcMode == "" {
			p.TrafficCalcMode = "both"
		}
		if p.ResetMode == "" {
			p.ResetMode = "fixed_day"
		}
		if p.ResetDay <= 0 {
			p.ResetDay = 1
		}
		if p.ExpireAction == "" {
			p.ExpireAction = "disable"
		}
		if p.OverLimitAction == "" {
			p.OverLimitAction = "reject_new"
		}
		if p.AutoThrottleRulesJSON == "" {
			p.AutoThrottleRulesJSON = "[]"
		}
		if p.ForwardQuotaJSON == "" {
			p.ForwardQuotaJSON = "{}"
		}
		if p.NodeTagsJSON == "" {
			p.NodeTagsJSON = "[]"
		}
		if p.ClientTemplatesJSON == "" {
			p.ClientTemplatesJSON = "{}"
		}
		if p.NodeOverridesJSON == "" {
			p.NodeOverridesJSON = "{}"
		}
		// --- 省略天数时沿用表默认值，明确传 0 时保留永久有效的语义 ---
		overrides := make(map[string]any, 2)
		if !wantReset {
			overrides["monthly_reset_enabled"] = false
		}
		if payload.DefaultExpireDays != nil && *payload.DefaultExpireDays == 0 {
			overrides["default_expire_days"] = 0
		}
		if err := createWithOverrides(st.DB().WithContext(r.Context()), &p, overrides); err != nil {
			writePlanError(w, err)
			return
		}
		p.MonthlyResetEnabled = wantReset
		if payload.DefaultExpireDays != nil {
			p.DefaultExpireDays = *payload.DefaultExpireDays
		}
		auditAdmin(r, st, "plan.create", p.Name, fmt.Sprintf("创建套餐 id=%d", p.ID))
		writeJSON(w, http.StatusCreated, p)
	})
	pr.Put("/api/plans/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var patch map[string]any
		if err := readJSON(r, &patch); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		stripProtectedKeys(patch, "id", "created_at", "updated_at")
		for _, key := range []string{"default_expire_days", "DefaultExpireDays"} {
			raw, exists := patch[key]
			if !exists {
				continue
			}
			value, ok := raw.(float64)
			if !ok || value != float64(int(value)) {
				writeErr(w, http.StatusBadRequest, "套餐有效天数必须是整数")
				return
			}
			if _, err := store.ExpiryAfterDays(time.Now(), int(value)); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		result := st.DB().WithContext(r.Context()).Model(&store.Plan{}).Where("id = ?", id).Updates(patch)
		if result.Error != nil {
			writePlanError(w, result.Error)
			return
		}
		if result.RowsAffected == 0 {
			writeErr(w, http.StatusNotFound, "套餐不存在")
			return
		}
		if h != nil {
			go h.BroadcastConfigSync(context.Background())
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	pr.Delete("/api/plans/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var userCnt int64
		// --- 关联检查与删除共用写事务，停用用户也保留套餐归属 ---
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&store.User{}).Where("plan_id = ?", id).Count(&userCnt).Error; err != nil || userCnt > 0 {
				return err
			}
			result := tx.Where("id = ?", id).Delete(&store.Plan{})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			return nil
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "套餐不存在")
			return
		}
		if err != nil {
			log.Printf("[api] 删除套餐 %d 失败: %v", id, err)
			writeErr(w, http.StatusInternalServerError, "删除套餐失败")
			return
		}
		if userCnt > 0 {
			writeErr(w, http.StatusConflict, fmt.Sprintf("该套餐下仍有 %d 名用户正在使用，请先将用户切换至其他套餐后再删除", userCnt))
			return
		}
		auditAdmin(r, st, "plan.delete", fmt.Sprintf("plan#%d", id), fmt.Sprintf("删除套餐 id=%d", id))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// ---- Visual Subscription Templates (模板管理) ----
	pr.Get("/api/templates/rule-sources", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, sub.UpstreamRuleSources())
	})
	pr.Get("/api/templates", func(w http.ResponseWriter, r *http.Request) {
		var list []store.SubTemplate
		_ = st.ReadDB().WithContext(r.Context()).Order("id asc").Find(&list).Error
		writeJSON(w, http.StatusOK, list)
	})
	pr.Post("/api/templates", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			store.SubTemplate
			UserVisible *bool `json:"UserVisible"`
		}
		if err := readJSON(r, &payload); err != nil || strings.TrimSpace(payload.Name) == "" {
			writeErr(w, http.StatusBadRequest, "模板名称不能为空")
			return
		}
		tpl := payload.SubTemplate
		tpl.IsBuiltin = false
		wantVisible := true
		if payload.UserVisible != nil {
			wantVisible = *payload.UserVisible
		}
		tpl.UserVisible = wantVisible
		if tpl.ClientFamily == "" {
			tpl.ClientFamily = "clash"
		}
		if tpl.RuleSource == "" {
			tpl.RuleSource = sub.RuleSourceMetaCubeX
		}
		if tpl.CDNMirror == "" {
			tpl.CDNMirror = sub.MirrorFastlyJSDelivr
		}
		if tpl.GroupsSpecJSON == "" {
			tpl.GroupsSpecJSON = "[]"
		}
		if tpl.CustomRulesJSON == "" {
			tpl.CustomRulesJSON = "[]"
		}
		var overrides map[string]any
		if !wantVisible {
			overrides = map[string]any{"user_visible": false}
		}
		if err := createWithOverrides(st.DB().WithContext(r.Context()), &tpl, overrides); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		tpl.UserVisible = wantVisible
		writeJSON(w, http.StatusCreated, tpl)
	})
	pr.Put("/api/templates/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var patch map[string]any
		if err := readJSON(r, &patch); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		stripProtectedKeys(patch, "id", "is_builtin", "created_at", "updated_at")
		if err := st.DB().WithContext(r.Context()).Model(&store.SubTemplate{}).Where("id = ?", id).Updates(patch).Error; err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	pr.Delete("/api/templates/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var tpl store.SubTemplate
		if err := st.DB().WithContext(r.Context()).First(&tpl, id).Error; err != nil {
			writeErr(w, http.StatusNotFound, "模板不存在")
			return
		}
		if tpl.IsBuiltin {
			writeErr(w, http.StatusBadRequest, "系统内置模板不可删除")
			return
		}
		_ = st.DB().WithContext(r.Context()).Delete(&store.SubTemplate{}, id).Error
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	pr.Post("/api/templates/preview", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Format      string                   `json:"format"`
			Groups      []sub.GroupSpec          `json:"groups"`
			RuleSource  string                   `json:"rule_source"`
			CDNMirror   string                   `json:"cdn_mirror"`
			CustomRules []sub.CustomRuleProvider `json:"custom_rules"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid payload")
			return
		}
		// Render against current live nodes using a synthetic preview user.
		previewUser := &store.User{Username: "preview", UUID: "00000000-0000-0000-0000-000000000000"}
		nodes, err := loadUserNodes(r.Context(), st, previewUser, nil)
		if err != nil {
			writeSubscriptionReadError(w, err)
			return
		}
		format := sub.SniffClientFormat(req.Format, "")
		if req.Format == "" {
			format = sub.FormatClash
		}
		hardenedSec := strings.EqualFold(st.GetSetting(r.Context(), store.SettingSubHardenedSecurity, "true"), "true")
		blockQUIC := strings.EqualFold(st.GetSetting(r.Context(), store.SettingSubBlockQUIC, "true"), "true")
		_, body, err := sub.Render(nodes, sub.RenderOptions{
			Format:                  format,
			SkipValidCAPin:          true,
			AppendMultLabel:         true,
			DisableHardenedSecurity: !hardenedSec,
			DisableBlockQUIC:        !blockQUIC,
			Groups:                  req.Groups,
			RuleSource:              req.RuleSource,
			CDNMirror:               req.CDNMirror,
			CustomRules:             req.CustomRules,
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"node_count": len(nodes), "preview": string(body)})
	})

}
