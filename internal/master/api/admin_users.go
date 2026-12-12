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

func registerAdminUserRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub

	pushCommittedUser := func(user store.User) {
		if h == nil {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			syncNodesWithStaticAuthInbounds(ctx, st, h)
			cancel()
			h.PushPlanScopedUserDelta(context.Background(), &user)
		}()
	}

	// ---- Users (用户管理) ----
	pr.Get("/api/users", func(w http.ResponseWriter, r *http.Request) {
		var list []store.User
		_ = st.ReadDB().WithContext(r.Context()).Preload("Plan").Order("id asc").Find(&list).Error
		liveByUser := h.LiveUserTotals()
		userPath := st.GetSetting(r.Context(), store.SettingUserPath, "")
		subOrigin := ResolveSubscriptionOrigin(r.Context(), st, deps.HTTPSRuntime, deps.SubIPCert, r)

		out := make([]map[string]any, 0, len(list))
		for _, u := range list {
			live := liveByUser[u.ID]
			out = append(out, map[string]any{
				"id":                    u.ID,
				"username":              u.Username,
				"nickname":              u.Nickname,
				"remark":                u.Remark,
				"uuid":                  u.UUID,
				"sub_token":             u.SubToken,
				"sub_url":               subOrigin + "/s/" + u.SubToken,
				"user_portal_url":       subOrigin + userPath,
				"plan_id":               u.PlanID,
				"plan_name":             u.Plan.Name,
				"traffic_used_bytes":    u.TrafficUsedBytes,
				"traffic_limit_bytes":   u.EffectiveTrafficLimit(),
				"speed_limit_kbps":      u.EffectiveSpeedLimitKbps(),
				"max_connections":       u.Plan.MaxConnections,
				"max_online_ips":        u.Plan.MaxOnlineIPs,
				"expire_at":             u.ExpireAt,
				"enabled":               u.Enabled,
				"sub_enabled":           u.SubEnabled,
				"preferred_template_id": u.PreferredTemplateID,
				"live_up_bps":           live.UpBps,
				"live_down_bps":         live.DownBps,
				"active_conns":          live.ActiveConns,
				"online_ips":            live.OnlineIPs,
			})
		}
		writeJSON(w, http.StatusOK, out)
	})

	pr.Post("/api/users", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Username    string `json:"username"`
			Nickname    string `json:"nickname"`
			Remark      string `json:"remark"`
			Password    string `json:"password"`
			PlanID      uint   `json:"plan_id"`
			ExpireDays  int    `json:"expire_days"`
			NeverExpire bool   `json:"never_expire"`
		}
		if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Username) == "" || req.PlanID == 0 {
			writeErr(w, http.StatusBadRequest, "用户名和套餐不能为空")
			return
		}
		var plan store.Plan
		if err := st.ReadDB().WithContext(r.Context()).First(&plan, req.PlanID).Error; err != nil {
			writeErr(w, http.StatusBadRequest, "所选套餐不存在")
			return
		}
		expAt, err := initialUserExpiry(plan.DefaultExpireDays, req.ExpireDays, req.NeverExpire)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.Password == "" {
			req.Password, _ = protocol.GenerateSecureToken(8)
		}
		if len(req.Password) < 4 {
			writeErr(w, http.StatusBadRequest, "用户密码至少 4 位")
			return
		}
		if len(req.Password) > 72 {
			writeErr(w, http.StatusBadRequest, "用户密码长度不能超过 72 字节")
			return
		}
		pwHash, err := HashPassword(req.Password)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "密码加密失败: "+err.Error())
			return
		}
		subTok, _ := protocol.GenerateSecureToken(16)

		u := store.User{
			Username:     strings.TrimSpace(req.Username),
			Nickname:     strings.TrimSpace(req.Nickname),
			Remark:       strings.TrimSpace(req.Remark),
			PasswordHash: pwHash,
			UUID:         uuid.NewString(),
			SubToken:     subTok,
			PlanID:       plan.ID,
			ExpireAt:     expAt,
			Enabled:      true,
			SubEnabled:   true,
		}
		if err := st.DB().WithContext(r.Context()).Create(&u).Error; err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		u.Plan = plan
		pushCommittedUser(u)
		auditAdmin(r, st, "user.create", u.Username, fmt.Sprintf("创建用户 id=%d plan=%s", u.ID, plan.Name))
		subOrigin := ResolveSubscriptionOrigin(r.Context(), st, deps.HTTPSRuntime, deps.SubIPCert, r)
		writeJSON(w, http.StatusCreated, map[string]any{
			"user":             u,
			"initial_password": req.Password,
			"sub_url":          subOrigin + "/s/" + u.SubToken,
		})
	})

	pr.Put("/api/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var patch map[string]any
		if err := readJSON(r, &patch); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		stripProtectedKeys(patch, "id", "password_hash", "session_epoch", "quota_reset_utc_date", "quota_reset_utc_at", "uuid", "created_at", "updated_at")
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
					patch["expire_at"] = t.UTC()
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
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Select("id", "uuid").First(&u, id).Error; err != nil {
				return err
			}
			if len(patch) == 0 {
				return nil
			}
			res := tx.Model(&store.User{}).Where("id = ? AND uuid = ?", u.ID, u.UUID).Updates(patch)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			return nil
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "用户不存在")
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		pushCommittedUser(u)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	pr.Post("/api/users/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var req struct {
			Days int `json:"days"`
		}
		if err := readJSON(r, &req); err != nil || req.Days <= 0 {
			writeErr(w, http.StatusBadRequest, "days must be > 0")
			return
		}
		ctx := r.Context()
		var u store.User
		err := st.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Preload("Plan").First(&u, id).Error; err != nil {
				return err
			}
			return renewUserExpiry(tx, &u, time.Now().UTC(), req.Days)
		})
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
		pushCommittedUser(u)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "expire_at": u.ExpireAt})
	})

	pr.Post("/api/users/{id}/reset-traffic", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var u store.User
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Select("id", "uuid").First(&u, id).Error; err != nil {
				return err
			}
			patch := store.QuotaResetStamp(time.Now().UTC())
			patch["traffic_used_bytes"] = 0
			res := tx.Model(&store.User{}).Where("id = ? AND uuid = ?", u.ID, u.UUID).Updates(patch)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			return nil
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "用户不存在")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "流量重置保存失败")
			return
		}
		pushCommittedUser(u)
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
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sub_token": tok})
	})

	pr.Get("/api/users/{id}/uris", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var u store.User
		nodes, err := loadUserNodesByID(r.Context(), st, id, &u, nil)
		if err != nil {
			writeSubscriptionReadError(w, err)
			return
		}
		_, body, err := sub.Render(nodes, sub.RenderOptions{Format: sub.FormatURI})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "生成订阅链接失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"count": len(nodes), "base64": string(body), "nodes": nodes})
	})

	pr.Delete("/api/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		if id == 0 {
			writeErr(w, http.StatusNotFound, "用户不存在")
			return
		}
		var u store.User
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Select("id", "username").First(&u, id).Error; err != nil {
				return err
			}
			return tx.Delete(&store.User{}, id).Error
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
		var req struct {
			UserIDs []uint `json:"user_ids"`
			Action  string `json:"action"` // renew_days | never_expire | set_plan | enable | disable | delete
			Days    int    `json:"days"`
			PlanID  uint   `json:"plan_id"`
		}
		if err := readJSON(r, &req); err != nil || len(req.UserIDs) == 0 {
			writeErr(w, http.StatusBadRequest, "请至少选择一个用户")
			return
		}
		action := strings.ToLower(strings.TrimSpace(req.Action))
		var users []store.User
		if err := st.ReadDB().WithContext(ctx).Preload("Plan").Where("id IN ?", req.UserIDs).Find(&users).Error; err != nil || len(users) == 0 {
			writeErr(w, http.StatusNotFound, "未找到匹配的用户")
			return
		}

		ids := make([]uint, 0, len(users))
		for i := range users {
			ids = append(ids, users[i].ID)
		}

		var targetPlan store.Plan
		switch action {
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
			if err := st.ReadDB().WithContext(ctx).First(&targetPlan, req.PlanID).Error; err != nil {
				writeErr(w, http.StatusBadRequest, "目标套餐不存在")
				return
			}
		case "never_expire", "enable", "disable", "delete":
		default:
			writeErr(w, http.StatusBadRequest, "不支持的批量操作类型")
			return
		}

		affected := 0
		if err := st.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			switch action {
			case "renew_days":
				var current []store.User
				if err := tx.Where("id IN ?", ids).Find(&current).Error; err != nil {
					return err
				}
				if len(current) == 0 {
					return gorm.ErrRecordNotFound
				}
				now := time.Now().UTC()
				for i := range current {
					if err := renewUserExpiry(tx, &current[i], now, req.Days); err != nil {
						return err
					}
					affected++
				}
			case "never_expire":
				res := tx.Model(&store.User{}).Where("id IN ?", ids).Updates(map[string]any{
					"expire_at": nil,
					"enabled":   true,
				})
				if res.Error != nil {
					return res.Error
				}
				affected = int(res.RowsAffected)
			case "set_plan":
				res := tx.Model(&store.User{}).Where("id IN ?", ids).Update("plan_id", targetPlan.ID)
				if res.Error != nil {
					return res.Error
				}
				affected = int(res.RowsAffected)
			case "enable", "disable":
				want := action == "enable"
				res := tx.Model(&store.User{}).Where("id IN ?", ids).Update("enabled", want)
				if res.Error != nil {
					return res.Error
				}
				affected = int(res.RowsAffected)
			case "delete":
				res := tx.Where("id IN ?", ids).Delete(&store.User{})
				if res.Error != nil {
					return res.Error
				}
				affected = int(res.RowsAffected)
			}
			return nil
		}); err != nil {
			if errors.Is(err, store.ErrInvalidExpiry) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				writeErr(w, http.StatusNotFound, "未找到匹配的用户")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		if h != nil {
			go h.BroadcastConfigSync(context.Background())
		}
		auditAdmin(r, st, "user.batch."+action, fmt.Sprintf("%d users", affected), fmt.Sprintf("action=%s days=%d plan_id=%d affected=%d", action, req.Days, req.PlanID, affected))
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
	base := now
	if user.ExpireAt != nil && user.ExpireAt.After(now) {
		base = *user.ExpireAt
	}
	next, err := store.ExpiryAfterDays(base, days)
	if err != nil {
		return err
	}
	if err := tx.Model(user).Updates(map[string]any{
		"expire_at": next,
		"enabled":   true,
	}).Error; err != nil {
		return err
	}
	user.ExpireAt, user.Enabled = next, true
	return nil
}
