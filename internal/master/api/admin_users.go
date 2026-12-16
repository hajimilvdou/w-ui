package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
	"w-ui/pkg/protocol"
)

// --- 含用户交付信息的响应不得由浏览器或中间缓存保存 ---
func writeUserDetails(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, code, data)
}

// --- 两种入口共用凭据生成、套餐验证、静态认证更新和提交后的节点同步。 ---
func (deps AdminDeps) pushCommittedUser(user store.User, nodeIDs []uint) {
	if deps.Hub != nil {
		go deps.Hub.PushPlanScopedUserDelta(context.Background(), &user, nodeIDs...)
	}
}

func provisionUser(db *gorm.DB, u *store.User, password string, days int, permanent bool, expectedDays *int) ([]uint, error) {
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	subToken, err := protocol.GenerateSecureToken(16)
	if err != nil {
		return nil, err
	}
	u.PasswordHash, u.UUID, u.SubToken = hash, uuid.NewString(), subToken
	u.Enabled, u.SubEnabled = true, true
	return createPlanUsers(db, u.PlanID, days, permanent, func(tx *gorm.DB, plan store.Plan, expiry *time.Time) error {
		if !permanent && days == 0 && expectedDays != nil && *expectedDays != plan.DefaultExpireDays {
			return errPlanExpiryChanged
		}
		u.ExpireAt = expiry
		if err := requireSingleWrite(tx.Create(u)); err != nil {
			return err
		}
		u.Plan = plan
		return nil
	})
}

func registerAdminUserRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub

	// --- 管理员仍能导出地址。按生成的地址判断能否订阅，整张用户表只查一次 ---
	subscriptionOrigin := func(r *http.Request) (string, bool) {
		origin := ResolveSubscriptionOrigin(r.Context(), st, deps.HTTPSRuntime, deps.SubIPCert, r)
		return origin, subscriptionTransportAllowed(r.Context(), st, strings.HasPrefix(origin, "https://"))
	}

	// ---- Users (用户管理) ----
	pr.Get("/api/users/portal", func(w http.ResponseWriter, r *http.Request) {
		origin, _ := subscriptionOrigin(r)
		writeUserDetails(w, 200, map[string]string{"url": origin + st.GetSetting(r.Context(), store.SettingUserPath, "")})
	})
	pr.Get("/api/users", func(w http.ResponseWriter, r *http.Request) {
		if viewOnly(r, "users") {
			serveUserSummaries(w, st.ReadDB().WithContext(r.Context()), false)
			return
		}
		var list []store.User
		var saved []store.UserPlanTerm
		err := st.ReadDB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Find(&saved).Error; err != nil {
				return err
			}
			return tx.Select("id", "username", "nickname", "remark", "uuid", "sub_token", "plan_id",
				"traffic_used_bytes", "traffic_limit_override", "speed_limit_override",
				"quota_reset_utc_date", "quota_reset_utc_at",
				"expire_at", "enabled", "sub_enabled", "portal_access", "preferred_template_id").
				Preload("Plan", func(q *gorm.DB) *gorm.DB {
					return q.Select("id", "name", "traffic_limit_bytes", "speed_limit_kbps", "max_connections", "max_online_ips", "over_limit_action")
				}).Order("id asc").Find(&list).Error
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取用户列表失败，请稍后重试")
			return
		}
		var liveByUser map[uint]protocol.UserLiveSpeed
		if h != nil {
			liveByUser = h.LiveUserTotals()
		}
		userPath := st.GetSetting(r.Context(), store.SettingUserPath, "")
		subOrigin, allowed := subscriptionOrigin(r)

		history := make(map[uint]map[uint]*time.Time)
		for _, term := range saved {
			if history[term.UserID] == nil {
				history[term.UserID] = make(map[uint]*time.Time)
			}
			history[term.UserID][term.PlanID] = term.ExpireAt
		}
		out := make([]map[string]any, 0, len(list))
		for _, u := range list {
			live := liveByUser[u.ID]
			out = append(out, map[string]any{
				"id":                     u.ID,
				"username":               u.Username,
				"nickname":               u.Nickname,
				"remark":                 u.Remark,
				"uuid":                   u.UUID,
				"sub_token":              u.SubToken,
				"sub_url":                subOrigin + "/s/" + u.SubToken,
				"sub_transport_allowed":  allowed,
				"user_portal_url":        subOrigin + userPath,
				"plan_id":                u.PlanID,
				"plan_name":              u.Plan.Name,
				"plan_expiries":          history[u.ID],
				"traffic_used_bytes":     u.TrafficUsedBytes,
				"quota_reset_version":    quotaResetVersion(&u),
				"traffic_limit_bytes":    u.EffectiveTrafficLimit(),
				"speed_limit_kbps":       u.EffectiveSpeedLimitKbps(),
				"traffic_limit_override": u.TrafficLimitOverride,
				"speed_limit_override":   u.SpeedLimitOverride,
				"max_connections":        u.Plan.MaxConnections,
				"max_online_ips":         u.Plan.MaxOnlineIPs,
				"over_limit_action":      u.Plan.OverLimitAction,
				"expire_at":              u.ExpireAt,
				"enabled":                u.Enabled,
				"sub_enabled":            u.SubEnabled,
				"portal_access":          u.PortalAccess,
				"preferred_template_id":  u.PreferredTemplateID,
				"live_up_bps":            live.UpBps,
				"live_down_bps":          live.DownBps,
				"active_conns":           live.ActiveConns,
				"online_ips":             live.OnlineIPs,
			})
		}
		writeUserDetails(w, http.StatusOK, out)
	})

	pr.Post("/api/users", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Username            string `json:"username"`
			Nickname            string `json:"nickname"`
			Remark              string `json:"remark"`
			Password            string `json:"password"`
			PlanID              uint   `json:"plan_id"`
			ExpireDays          int    `json:"expire_days"`
			NeverExpire         bool   `json:"never_expire"`
			ExpectedDefaultDays *int   `json:"expected_default_expire_days"`
			PortalAccess        uint8  `json:"portal_access"`
		}
		if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Username) == "" || req.PlanID == 0 {
			writeErr(w, http.StatusBadRequest, "用户名和套餐不能为空")
			return
		}
		if req.PortalAccess > store.PortalAll {
			writeErr(w, 400, "用户权限无效")
			return
		}
		db := st.DB().WithContext(r.Context())
		if err := requirePlan(db, req.PlanID); err != nil {
			writePlanError(w, err)
			return
		}
		if req.Password == "" {
			generated, err := protocol.GenerateSecureToken(8)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "生成初始密码失败")
				return
			}
			req.Password = generated
		}
		if len(req.Password) < 4 {
			writeErr(w, http.StatusBadRequest, "用户密码至少 4 位")
			return
		}
		if len(req.Password) > 72 {
			writeErr(w, http.StatusBadRequest, "用户密码长度不能超过 72 字节")
			return
		}
		u := store.User{Username: strings.TrimSpace(req.Username), Nickname: strings.TrimSpace(req.Nickname), Remark: strings.TrimSpace(req.Remark), PlanID: req.PlanID, PortalAccess: req.PortalAccess}
		nodeIDs, err := provisionUser(db, &u, req.Password, req.ExpireDays, req.NeverExpire, req.ExpectedDefaultDays)
		if err != nil {
			writePlanError(w, err)
			return
		}
		deps.pushCommittedUser(u, nodeIDs)
		auditAdmin(r, st, "user.create", u.Username, fmt.Sprintf("创建用户 id=%d plan=%s", u.ID, u.Plan.Name))
		subOrigin, allowed := subscriptionOrigin(r)
		writeUserDetails(w, http.StatusCreated, map[string]any{
			"user":                  u,
			"initial_password":      req.Password,
			"sub_url":               subOrigin + "/s/" + u.SubToken,
			"sub_transport_allowed": allowed,
		})
	})

	pr.Put("/api/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var options userEditOptions
		patch, err := readUserPatch(r, &options)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if rawPwd, exists := patch["password"]; exists {
			if plain, ok := rawPwd.(string); ok && plain != "" {
				if len(plain) < 4 {
					writeErr(w, http.StatusBadRequest, "用户密码至少 4 位")
					return
				}
				if len(plain) > 72 {
					writeErr(w, http.StatusBadRequest, "用户密码长度不能超过 72 字节")
					return
				}
				hsh, err := HashPassword(plain)
				if err != nil {
					writeErr(w, http.StatusBadRequest, "密码加密失败: "+err.Error())
					return
				}
				patch["password_hash"] = hsh
				patch["session_epoch"] = gorm.Expr("session_epoch + 1")
			}
		}
		delete(patch, "password")
		if rawExp, exists := patch["expire_at"]; exists {
			switch v := rawExp.(type) {
			case nil:
				patch["expire_at"] = nil
			case string:
				s := strings.TrimSpace(v)
				if s == "" {
					patch["expire_at"] = nil
				} else if t, err := time.Parse(time.RFC3339, s); err == nil {
					// --- 节点策略和用户回执都会按 UTC 编码，时区换算可能跨过年份边界 ---
					utc := t.UTC()
					if utc.Year() < 0 || utc.Year() > 9999 {
						writeErr(w, http.StatusBadRequest, "换算为 UTC 后的到期年份超出有效范围")
						return
					}
					patch["expire_at"] = utc
				} else if t, err := time.Parse("2006-01-02", s); err == nil {
					patch["expire_at"] = t
				} else {
					writeErr(w, http.StatusBadRequest, "无效的到期时间格式")
					return
				}
			default:
				writeErr(w, http.StatusBadRequest, "无效的到期时间格式")
				return
			}
		}
		var u store.User
		db := st.DB().WithContext(r.Context())
		if len(patch) == 0 && options.Term == nil {
			if err := db.Select("id").First(&u, id).Error; err != nil {
				writePlanError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		sync := options.Term != nil || userPolicyChanged(patch)
		nodeIDs, err := saveUserEdit(db, sync, func(tx *gorm.DB) error {
			if err := tx.Select("id", "uuid", "plan_id", "expire_at", "enabled").First(&u, id).Error; err != nil {
				return err
			}
			if templateID, ok := patch["preferred_template_id"].(uint); ok {
				if err := validatePreferredTemplateRef(tx, templateID); err != nil {
					return err
				}
			}
			return options.apply(tx, u, patch, time.Now().UTC())
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "用户不存在")
			return
		}
		if err != nil {
			writePlanError(w, err)
			return
		}
		if sync {
			deps.pushCommittedUser(u, nodeIDs)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	pr.Post("/api/users/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var req struct {
			Days     int             `json:"days"`
			Expected renewalSnapshot `json:"expected_renewals"`
		}
		if err := readJSON(r, &req); err != nil || req.Days <= 0 {
			writeErr(w, http.StatusBadRequest, "days must be > 0")
			return
		}
		ctx := r.Context()
		var u store.User
		nodeIDs, err := saveUserChange(st.DB().WithContext(ctx), func(tx *gorm.DB) error {
			if err := tx.Preload("Plan").First(&u, id).Error; err != nil {
				return err
			}
			if err := req.Expected.check(&u); err != nil {
				return err
			}
			return renewUserExpiry(tx, &u, time.Now().UTC(), req.Days)
		})
		if errors.Is(err, errRenewalChanged) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, store.ErrInvalidExpiry) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "用户不存在")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "续期保存失败")
			return
		}
		deps.pushCommittedUser(u, nodeIDs)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "expire_at": u.ExpireAt})
	})

	pr.Post("/api/users/{id}/reset-traffic", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var u store.User
		nodeIDs, err := saveUserChange(st.DB().WithContext(r.Context()), func(tx *gorm.DB) error {
			if err := tx.Select("id", "uuid", "quota_reset_utc_date", "quota_reset_utc_at").First(&u, id).Error; err != nil {
				return err
			}
			if match := r.Header.Get("If-Match"); match != "" && match != "*" && match != fmt.Sprintf("%q", quotaResetVersion(&u)) {
				return errQuotaResetChanged
			}
			if err := store.ClearLineUsage(tx, []uint{id}); err != nil {
				return err
			}
			patch := store.QuotaResetStamp(time.Now().UTC())
			patch["traffic_used_bytes"] = 0
			return writeCurrentUser(tx, u, patch)
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "用户不存在")
			return
		}
		if errors.Is(err, errQuotaResetChanged) {
			writeErr(w, http.StatusPreconditionFailed, err.Error())
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "流量重置保存失败")
			return
		}
		deps.pushCommittedUser(u, nodeIDs)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	pr.Post("/api/users/{id}/reset-token", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		tok, err := st.ResetUserSubscriptionToken(r.Context(), id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "用户不存在")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "重置订阅令牌失败")
			return
		}
		auditAdmin(r, st, "user.reset_token", fmt.Sprintf("user#%d", id), "管理员重置订阅令牌")
		writeUserDetails(w, http.StatusOK, map[string]any{"ok": true, "sub_token": tok})
	})

	pr.Get("/api/users/{id}/usage", func(w http.ResponseWriter, r *http.Request) {
		serveUsage(w, r, st, parseID(chi.URLParam(r, "id")), nil)
	})
	pr.Get("/api/users/{id}/compatibility", userCompatibility(st))
	pr.Get("/api/users/{id}/uris", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var u store.User
		nodes, err := loadUserNodes(r.Context(), st, &u, func(tx *gorm.DB) error {
			return tx.Preload("Plan").First(&u, id).Error
		})
		if err != nil {
			writeSubscriptionReadError(w, err)
			return
		}
		body, exported := sub.ExportURIs(nodes)
		writeUserDetails(w, http.StatusOK, map[string]any{"count": len(exported), "base64": string(body), "nodes": exported})
	})

	pr.Delete("/api/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeErr(w, http.StatusNotFound, "用户不存在")
			return
		}
		var u store.User
		_, err := saveUserChange(st.DB().WithContext(r.Context()), func(tx *gorm.DB) error {
			if err := tx.Select("id", "username").First(&u, id).Error; err != nil {
				return err
			}
			if err := store.ClearLineUsage(tx, []uint{id}); err != nil {
				return err
			}
			return requireSingleWrite(tx.Delete(&store.User{}, id))
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "删除用户失败")
			return
		}
		if h != nil {
			go h.BroadcastConfigSync(context.Background())
		}
		auditAdmin(r, st, "user.delete", u.Username, fmt.Sprintf("删除用户 id=%d", id))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// U4: Batch User Operations (renew_days | never_expire | set_plan | enable | disable | delete).
	pr.Post("/api/users/batch-action", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req userBatch
		if err := readJSON(r, &req); err != nil || len(req.UserIDs) == 0 {
			writeErr(w, http.StatusBadRequest, "请至少选择一个用户")
			return
		}
		req.Action = strings.ToLower(strings.TrimSpace(req.Action))
		switch req.Action {
		case "renew_days":
			if req.Days <= 0 || req.Days > 36500 {
				writeErr(w, http.StatusBadRequest, "续期天数需在 1 ~ 36500 之间")
				return
			}
		case "set_plan":
			if req.PlanID == 0 {
				writeErr(w, http.StatusBadRequest, "请选择目标套餐")
				return
			}
		case "never_expire", "enable", "disable", "delete":
		default:
			writeErr(w, http.StatusBadRequest, "不支持的批量操作类型")
			return
		}

		affected, err := req.save(st.DB().WithContext(ctx))
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "所选用户已发生变更，整批未执行，请刷新后重试")
			return
		}
		if err != nil {
			writePlanError(w, err)
			return
		}

		if h != nil {
			go h.BroadcastConfigSync(context.Background())
		}
		auditAdmin(r, st, "user.batch."+req.Action, fmt.Sprintf("%d users", affected), fmt.Sprintf("action=%s days=%d plan_id=%d affected=%d", req.Action, req.Days, req.PlanID, affected))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "affected": affected})
	})
}

// --- 单人和批量开户共用优先级：指定永久、指定天数、继承套餐 ---
func initialUserExpiry(planDays, days int, permanent bool) (*time.Time, error) {
	if permanent {
		return nil, nil
	}
	if days == 0 {
		days = planDays
	}
	return store.ExpiryAfterDays(time.Now(), days)
}

func renewUserExpiry(tx *gorm.DB, user *store.User, now time.Time, days int) error {
	next, err := (planTermEdit{Days: days}).expiry(user.ExpireAt, now)
	if err != nil {
		return err
	}
	if err := requireSingleWrite(tx.Model(user).Updates(map[string]any{
		"expire_at": next,
		"enabled":   true,
	})); err != nil {
		return err
	}
	user.ExpireAt, user.Enabled = next, true
	return nil
}
