package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

type adminPlanRow struct {
	store.Plan
	InvalidNodeTags      bool   `json:",omitempty"`
	InvalidNodeOverrides bool   `json:",omitempty"`
	NodeRepairVersion    string `json:",omitempty"`
	NodePolicyVersion    string `json:",omitempty"`
}

func registerAdminPlanRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub

	// ---- Plans (套餐管理) ----
	pr.Get("/api/plans/catalog", planCatalogHandler(st))
	pr.Get("/api/plans", func(w http.ResponseWriter, r *http.Request) {
		var list []store.Plan
		if err := st.ReadDB().WithContext(r.Context()).Order("id asc").Find(&list).Error; err != nil {
			log.Printf("[api] 读取套餐列表失败: %v", err)
			writeErr(w, http.StatusInternalServerError, "读取套餐列表失败")
			return
		}
		// --- 分别检查两个独立字段，复用下发端校验，修复时保留未损坏的部分 ---
		rows := make([]adminPlanRow, len(list))
		for i, p := range list {
			tags := store.Plan{ID: p.ID, NodeTagsJSON: p.NodeTagsJSON, NodeOverridesJSON: "{}"}
			overrides := store.Plan{ID: p.ID, NodeTagsJSON: "[]", NodeOverridesJSON: p.NodeOverridesJSON}
			_, tagErr := tags.NodePolicy()
			_, overrideErr := overrides.NodePolicy()
			rows[i] = adminPlanRow{Plan: p, InvalidNodeTags: tagErr != nil, InvalidNodeOverrides: overrideErr != nil}
			if tagErr != nil || overrideErr != nil {
				rows[i].NodeRepairVersion = planNodeVersion(&p)
			} else {
				rows[i].NodePolicyVersion = planNodeVersion(&p)
			}
		}
		writeJSON(w, http.StatusOK, rows)
	})
	pr.Post("/api/plans", func(w http.ResponseWriter, r *http.Request) {
		p, fields, err := readPlanFields(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if p.Name == "" {
			writeErr(w, http.StatusBadRequest, "套餐名称不能为空")
			return
		}
		p.EnforceRules = true
		wantReset := p.MonthlyResetEnabled
		wizard := r.URL.Query().Get("wizard") == "1"
		hasExpiry := slices.Contains(fields, "DefaultExpireDays")
		if wizard && (!wizardPlanTags(p.NodeTagsJSON) || !hasExpiry) {
			writeErr(w, http.StatusBadRequest, "请提供向导任务标签和套餐有效期")
			return
		}
		permanent := hasExpiry && p.DefaultExpireDays == 0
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
		if !slices.Contains(fields, "AutoThrottleRulesJSON") {
			p.AutoThrottleRulesJSON = "[]"
		}
		if !slices.Contains(fields, "ForwardQuotaJSON") {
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
		if permanent {
			overrides["default_expire_days"] = 0
		}
		var reused bool
		err = st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := validateTemplateRefs(tx, p.DefaultTemplateID, p.ClientTemplatesJSON); err != nil {
				return err
			}
			if wizard {
				saved, err := savedWizardPlan(tx, p)
				if err != nil {
					return err
				}
				if saved.ID != 0 {
					p, reused = saved, true
					return nil
				}
			}
			if err := validateExecution(tx, &p); err != nil {
				return err
			}
			return createWithOverrides(tx, &p, overrides)
		})
		if errors.Is(err, errWizardRecordChanged) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		if err != nil {
			writePlanError(w, err)
			return
		}
		if reused {
			writeJSON(w, http.StatusOK, p)
			return
		}
		p.MonthlyResetEnabled = wantReset
		if permanent {
			p.DefaultExpireDays = 0
		}
		auditAdmin(r, st, "plan.create", p.Name, fmt.Sprintf("创建套餐 id=%d", p.ID))
		writeJSON(w, http.StatusCreated, p)
	})
	pr.Post("/api/plans/{id}/preview-rules", previewPlanRules(st))
	pr.Put("/api/plans/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		p, fields, err := readPlanFields(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		sync, err := savePlanEdit(st.DB().WithContext(r.Context()), id, &p, fields, r.Header.Get("If-Match"))
		if errors.Is(err, errPlanChanged) {
			writeErr(w, http.StatusPreconditionFailed, err.Error())
			return
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "套餐不存在")
			return
		}
		if err != nil {
			writePlanError(w, err)
			return
		}
		if sync && h != nil {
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
		db := st.ReadDB().WithContext(r.Context())
		if viewOnly(r, "templates") {
			db = db.Select("id,name,client_family,user_visible,is_builtin")
		}
		if err := db.Order("id asc").Find(&list).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "读取模板列表失败")
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	pr.Post("/api/templates", func(w http.ResponseWriter, r *http.Request) {
		tpl, _, err := readTemplateFields(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		wantVisible := tpl.UserVisible
		if tpl.ClientFamily == "" {
			tpl.ClientFamily = "clash"
		}
		if tpl.RuleSource == "" {
			tpl.RuleSource = sub.RuleSourceMetaCubeX
		}
		if tpl.CDNMirror == "" {
			tpl.CDNMirror = sub.MirrorFastlyJSDelivr
		}
		var overrides map[string]any
		if !wantVisible {
			overrides = map[string]any{"user_visible": false}
		}
		db := st.DB().WithContext(r.Context())
		if r.URL.Query().Get("wizard") == "1" {
			if !wizardTemplateName(tpl.Name) {
				writeErr(w, http.StatusBadRequest, "模板名称缺少向导任务标识")
				return
			}
			saved, err := savedWizardTemplate(db, tpl)
			if errors.Is(err, errWizardRecordChanged) {
				writeErr(w, http.StatusConflict, err.Error())
				return
			}
			if err != nil {
				writeTemplateError(w, err)
				return
			}
			if saved.ID != 0 {
				writeJSON(w, http.StatusOK, saved)
				return
			}
		}
		if err := createWithOverrides(db, &tpl, overrides); err != nil {
			writeTemplateError(w, err)
			return
		}
		tpl.UserVisible = wantVisible
		writeJSON(w, http.StatusCreated, tpl)
	})
	pr.Put("/api/templates/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		patch, fields, err := readTemplateFields(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		err = st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			var tpl store.SubTemplate
			if err := tx.Select("id", "client_family", "groups_spec_json", "custom_rules_json", "cdn_mirror").First(&tpl, id).Error; err != nil {
				return err
			}
			if len(fields) == 0 {
				return nil
			}
			effective := tpl
			if slices.Contains(fields, "ClientFamily") {
				effective.ClientFamily = patch.ClientFamily
			}
			if slices.Contains(fields, "GroupsSpecJSON") {
				effective.GroupsSpecJSON = patch.GroupsSpecJSON
			}
			if slices.Contains(fields, "CustomRulesJSON") {
				effective.CustomRulesJSON = patch.CustomRulesJSON
			}
			if slices.Contains(fields, "CDNMirror") {
				effective.CDNMirror = patch.CDNMirror
			}
			if slices.Contains(fields, "ClientFamily") || slices.Contains(fields, "GroupsSpecJSON") || slices.Contains(fields, "CustomRulesJSON") || slices.Contains(fields, "CDNMirror") {
				if strings.TrimSpace(effective.ClientFamily) == "" {
					if err := validateTemplateAllFormats(effective); err != nil {
						return err
					}
				} else if _, err := decodeTemplateContent([]byte(effective.GroupsSpecJSON), []byte(effective.CustomRulesJSON), templateValidationFormat(effective.ClientFamily)); err != nil {
					return templateValidationError{err: err}
				}
				if err := validateTemplateEditAgainstPlans(tx, effective); err != nil {
					return err
				}
			}
			return requireSingleWrite(tx.Model(&tpl).Select(fields).Updates(&patch))
		})
		if err != nil {
			writeTemplateError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	pr.Delete("/api/templates/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		if err := deleteSubscriptionTemplate(st.DB().WithContext(r.Context()), id); err != nil {
			writeTemplateError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	pr.Post("/api/templates/preview", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Format      string          `json:"format"`
			Groups      json.RawMessage `json:"groups"`
			RuleSource  string          `json:"rule_source"`
			CDNMirror   string          `json:"cdn_mirror"`
			CustomRules json.RawMessage `json:"custom_rules"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid payload")
			return
		}
		if err := sub.ValidateCDNMirror(req.CDNMirror); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		format := sub.SniffClientFormat(req.Format, "")
		if req.Format == "" {
			format = sub.FormatClash
		}
		content, err := decodeTemplateContent(req.Groups, req.CustomRules, format)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		// --- 真实订阅可能包含外部线路凭据。业务管理员用示例节点校对模板。 ---
		const previewID = "00000000-0000-0000-0000-000000000000"
		var nodes []sub.ProxyNodeIR
		if c := currentAdminClaims(r); c != nil && c.OperatorRevision != 0 {
			nodes = []sub.ProxyNodeIR{{Name: "Example", Protocol: "vless", Server: "example.invalid", Port: 443, UUID: previewID}}
		} else {
			nodes, err = loadUserNodes(r.Context(), st, &store.User{Username: "preview", UUID: previewID}, nil)
			if err != nil {
				writeSubscriptionReadError(w, err)
				return
			}
		}
		hardenedSec := strings.EqualFold(st.GetSetting(r.Context(), store.SettingSubHardenedSecurity, "true"), "true")
		blockQUIC := strings.EqualFold(st.GetSetting(r.Context(), store.SettingSubBlockQUIC, "true"), "true")
		_, body, err := sub.Render(nodes, sub.RenderOptions{
			Format:                  format,
			SkipValidCAPin:          true,
			AppendMultLabel:         true,
			DisableHardenedSecurity: !hardenedSec,
			DisableBlockQUIC:        !blockQUIC,
			Groups:                  content.Groups,
			RuleSource:              req.RuleSource,
			CDNMirror:               req.CDNMirror,
			CustomRules:             content.CustomRules,
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"node_count":       sub.CountSupportedNodes(nodes, format),
			"total_node_count": len(nodes),
			"preview":          string(body),
		})
	})

}
