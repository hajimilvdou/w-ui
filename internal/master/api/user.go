package api

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

// NewUserRouter builds the isolated friend self-service API mounted exclusively under /{UserPath}/api/*.
func NewUserRouter(st *store.Store, h *hub.Hub, auth *AuthService) http.Handler {
	return NewUserRouterWithSubIP(st, h, auth, nil, nil)
}

func userSessionIsCurrent(ctx context.Context, st *store.Store, claims *AuthClaims) bool {
	var user store.User
	err := st.ReadDB().WithContext(ctx).Select("id", "enabled", "session_epoch").
		First(&user, claims.SubjectID).Error
	return err == nil && user.Enabled && user.SessionEpoch == claims.Epoch
}

type portalProfile struct {
	user         store.User
	templates    []store.SubTemplate
	nodeCount    int
	availability map[sub.ClientFormat]sub.Availability
}

// --- 在同一份数据库快照中校验会话并读取资料，避免旧会话读到轮换后的链接 ---
func loadPortalProfile(ctx context.Context, st *store.Store, claims *AuthClaims) (portalProfile, error) {
	var profile portalProfile
	err := st.ReadDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := store.UserSessionScope(tx, claims.SubjectID, claims.Epoch).
			Preload("Plan").First(&profile.user).Error; err != nil {
			return err
		}
		if profile.user.PortalAccess&store.PortalTemplate != 0 {
			if err := tx.Select("id", "name", "client_family").Where("user_visible = ?", true).
				Order("id asc").Find(&profile.templates).Error; err != nil {
				return err
			}
		}
		if !canPullSubscription(&profile.user, time.Now()) || !subscriptionServiceEnabled(ctx, st) {
			return nil
		}
		nodes, err := selectUserNodes(tx, &profile.user)
		profile.availability = sub.ClientAvailability(nodes)
		profile.nodeCount = len(sub.ResolveDialers(nodes))
		return err
	})
	return profile, err
}

// NewUserRouterWithSubIP constructs the Friend Self-Service API wired with HTTPS / IP-cert origin resolution.
func NewUserRouterWithSubIP(st *store.Store, h *hub.Hub, auth *AuthService, httpsRT *gateway.HTTPSRuntime, subIPMgr *SubIPCertManager) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			next.ServeHTTP(w, r)
		})
	})

	// --- 以实际生成的订阅地址判断 HTTPS，兼容从明文管理入口取得加密订阅 ---
	subscriptionURL := func(r *http.Request, user *store.User, now time.Time) string {
		ctx := r.Context()
		if !canPullSubscription(user, now) || !subscriptionServiceEnabled(ctx, st) {
			return ""
		}
		origin := ResolveSubscriptionOrigin(ctx, st, httpsRT, subIPMgr, r)
		if !subscriptionTransportAllowed(ctx, st, strings.HasPrefix(origin, "https://")) {
			return ""
		}
		return origin + "/s/" + user.SubToken
	}

	r.Get("/api/auth/status", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		release := st.HoldUserPortalState()
		authed := false
		if ck, err := r.Cookie(UserCookieName); err == nil && ck.Value != "" {
			if claims, err := auth.ParseToken(ck.Value, "user"); err == nil && userSessionIsCurrent(ctx, st, claims) {
				authed = true
			}
		}
		panelTheme := st.GetSetting(ctx, store.SettingPanelTheme, "classic")
		panelNight := strings.EqualFold(st.GetSetting(ctx, store.SettingPanelNight, "false"), "true")
		release()
		writeJSON(w, http.StatusOK, map[string]any{
			"authed":      authed,
			"panel_theme": panelTheme,
			"panel_night": panelNight,
		})
	})

	r.Post("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if err := auth.CheckLoginAllowed(ctx, r); err != nil {
			writeErr(w, http.StatusTooManyRequests, err.Error())
			return
		}
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid request body")
			return
		}

		release := st.HoldUserPortalState()
		defer release()

		key, err := auth.getSecret()
		if err != nil {
			release()
			writeErr(w, http.StatusServiceUnavailable, "读取用户会话配置失败")
			return
		}
		var user store.User
		if err := st.ReadDB().WithContext(ctx).First(&user, "username = ?", strings.TrimSpace(req.Username)).Error; err != nil || !CheckPassword(user.PasswordHash, req.Password) {
			release()
			auth.RecordLoginFailure(ctx, r)
			writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		if !user.Enabled {
			release()
			writeErr(w, http.StatusForbidden, "账号已被停用，请联系管理员")
			return
		}
		tok, err := signSessionToken(key, user.ID, user.Username, "user", user.SessionEpoch, 7*24*time.Hour)
		if err != nil {
			release()
			writeErr(w, http.StatusInternalServerError, "token error")
			return
		}
		userPath := st.GetSetting(ctx, store.SettingUserPath, "/")
		release()

		auth.ClearLoginFailures(r)
		auth.SetSessionCookie(w, r, UserCookieName, tok, userPath, 7*86400)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": user.Username})
	})

	r.Post("/api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		release := st.HoldUserPortalState()
		userPath := st.GetSetting(r.Context(), store.SettingUserPath, "/")
		release()
		auth.ClearSessionCookie(w, r, UserCookieName, userPath)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	readUserCookie := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		ck, err := r.Cookie(UserCookieName)
		if err != nil || ck.Value == "" {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return "", false
		}
		return ck.Value, true
	}

	requireUserToken := func(w http.ResponseWriter, r *http.Request, token string) (*AuthClaims, func(), bool) {
		release := st.HoldUserPortalState()
		claims, err := auth.ParseToken(token, "user")
		if err != nil || !userSessionIsCurrent(r.Context(), st, claims) {
			release()
			writeErr(w, http.StatusUnauthorized, "会话已失效，请重新登录")
			return nil, nil, false
		}
		return claims, release, true
	}

	requireUser := func(w http.ResponseWriter, r *http.Request) (*AuthClaims, func(), bool) {
		token, ok := readUserCookie(w, r)
		if !ok {
			return nil, nil, false
		}
		return requireUserToken(w, r, token)
	}

	// Protected Friend Self-Service routes.
	r.Group(func(pr chi.Router) {
		pr.Get("/api/me/usage", func(w http.ResponseWriter, r *http.Request) {
			claims, release, ok := requireUser(w, r)
			if !ok {
				return
			}
			defer release()
			serveUsage(w, r, st, claims.SubjectID, claims)
		})
		pr.Get("/api/me", func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			claims, release, ok := requireUser(w, r)
			if !ok {
				return
			}
			defer release()

			profile, err := loadPortalProfile(ctx, st, claims)
			if err != nil {
				release()
				if errors.Is(err, gorm.ErrRecordNotFound) {
					writeErr(w, http.StatusUnauthorized, "会话已失效，请重新登录")
				} else {
					writeSubscriptionReadError(w, err)
				}
				return
			}
			user, templates := profile.user, profile.templates

			// Aggregate live speed, active conns, and online IPs for this user across all online nodes.
			live := h.LiveUserTotal(user.ID)
			upBps, downBps := live.UpBps, live.DownBps
			activeConns, onlineIPs := live.ActiveConns, live.OnlineIPs

			tplItems := make([]map[string]any, 0, len(templates))
			for _, t := range templates {
				tplItems = append(tplItems, map[string]any{
					"id":            t.ID,
					"name":          t.Name,
					"client_family": t.ClientFamily,
				})
			}

			now := time.Now().UTC()
			subURL := subscriptionURL(r, &user, now)
			if subURL == "" {
				profile.nodeCount = 0
				profile.availability = nil
			}
			resetDay, resetEnabled := user.TrafficResetDay()
			daysUntilReset := 0
			if resetEnabled {
				today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
				target := store.TrafficResetDate(now, resetDay)
				ranToday := st.GetSetting(ctx, store.SettingLastTrafficResetDate, "") == today.Format("2006-01-02")
				if target.Before(today) || (target.Equal(today) && ranToday) {
					nextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
					target = store.TrafficResetDate(nextMonth, resetDay)
				}
				daysUntilReset = int(target.Sub(today) / (24 * time.Hour))
			}
			limitBytes := user.EffectiveTrafficLimit()
			alerts := buildUserPortalAlerts(&user, limitBytes, now)
			if subURL == "" && canPullSubscription(&user, now) {
				message := "管理员已暂停全站订阅下发，请稍后再试。"
				httpsRequired := subscriptionServiceEnabled(ctx, st)
				if httpsRequired {
					message = "当前仅允许通过 HTTPS 拉取订阅，请从加密入口访问用户中心或联系管理员。"
				}
				alerts = append(alerts, map[string]any{
					"level": "warning", "code": "sub_unavailable", "https_required": httpsRequired, "title": "订阅暂不可用", "message": message,
				})
			}
			respBody := map[string]any{
				"username":              user.Username,
				"nickname":              user.Nickname,
				"plan_name":             user.Plan.Name,
				"portal_access":         user.PortalAccess,
				"traffic_used_bytes":    user.TrafficUsedBytes,
				"traffic_limit_bytes":   limitBytes,
				"traffic_calc_mode":     user.Plan.TrafficCalcMode,
				"speed_limit_kbps":      user.EffectiveSpeedLimitKbps(),
				"max_connections":       user.Plan.MaxConnections,
				"max_online_ips":        user.Plan.MaxOnlineIPs,
				"over_limit_action":     user.Plan.OverLimitAction,
				"auto_renew":            user.Plan.ExpireAction == "auto_renew",
				"monthly_reset_enabled": resetEnabled,
				"reset_day":             resetDay,
				"days_until_reset":      daysUntilReset,
				"expire_at":             user.ExpireAt,
				"enabled":               user.Enabled,
				"sub_enabled":           user.SubEnabled,
				"sub_url":               subURL,
				"node_count":            profile.nodeCount,
				"availability":          profile.availability,
				"live_up_bps":           upBps,
				"live_down_bps":         downBps,
				"active_conns":          activeConns,
				"online_ips":            onlineIPs,
				"preferred_template_id": user.PreferredTemplateID,
				"available_templates":   tplItems,
				"alerts":                alerts,
			}
			release()
			writeJSON(w, http.StatusOK, respBody)
		})

		pr.Put("/api/me/template", func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			token, ok := readUserCookie(w, r)
			if !ok {
				return
			}
			var req struct {
				TemplateID uint `json:"template_id"`
			}
			bodyErr := readJSON(r, &req)

			claims, release, ok := requireUserToken(w, r, token)
			if !ok {
				return
			}
			defer release()

			if bodyErr != nil {
				release()
				writeErr(w, http.StatusBadRequest, "invalid payload")
				return
			}
			err := savePreferredTemplate(st.DB().WithContext(ctx), claims.SubjectID, claims.Epoch, req.TemplateID)
			release()
			var validErr templateValidationError
			switch {
			case errors.Is(err, errPortalDenied):
				writeErr(w, 403, err.Error())
				return
			case errors.As(err, &validErr):
				writeErr(w, http.StatusBadRequest, validErr.Error())
				return
			case errors.Is(err, errTemplateMissing):
				writeErr(w, http.StatusForbidden, "template not available")
				return
			case errors.Is(err, gorm.ErrRecordNotFound):
				writeErr(w, http.StatusUnauthorized, "会话已失效，请重新登录")
				return
			case err != nil:
				writeErr(w, http.StatusInternalServerError, "保存分流模板失败")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "preferred_template_id": req.TemplateID})
		})

		pr.Post("/api/me/password", func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			token, ok := readUserCookie(w, r)
			if !ok {
				return
			}
			var req struct {
				CurrentPassword string `json:"current_password"`
				NewPassword     string `json:"new_password"`
			}
			bodyErr := readJSON(r, &req)

			claims, release, ok := requireUserToken(w, r, token)
			if !ok {
				return
			}
			defer release()

			if bodyErr != nil {
				release()
				writeErr(w, http.StatusBadRequest, "无效的请求体")
				return
			}
			if len(req.NewPassword) < 4 {
				release()
				writeErr(w, http.StatusBadRequest, "新密码长度至少需要 4 位")
				return
			}
			if len(req.NewPassword) > 72 {
				release()
				writeErr(w, http.StatusBadRequest, "新密码长度不能超过 72 字节")
				return
			}
			key, err := auth.getSecret()
			if err != nil {
				release()
				writeErr(w, http.StatusServiceUnavailable, "读取用户会话配置失败")
				return
			}
			var user store.User
			if err := store.UserSessionScope(st.ReadDB().WithContext(ctx), claims.SubjectID, claims.Epoch).First(&user).Error; err != nil {
				release()
				if errors.Is(err, gorm.ErrRecordNotFound) {
					writeErr(w, http.StatusUnauthorized, "会话已失效，请重新登录")
					return
				}
				writeErr(w, http.StatusInternalServerError, "读取用户信息失败")
				return
			}
			if !CheckPassword(user.PasswordHash, req.CurrentPassword) {
				st.RecordAudit(ctx, user.Username, "user", "user.change_password", user.Username, "旧密码验证失败", ClientIP(r), "fail")
				release()
				writeErr(w, http.StatusBadRequest, "当前密码不正确")
				return
			}
			hash, err := HashPassword(req.NewPassword)
			if err != nil {
				release()
				writeErr(w, http.StatusInternalServerError, "密码加密失败")
				return
			}
			result := store.UserSessionScope(st.DB().WithContext(ctx), claims.SubjectID, claims.Epoch).
				Where("password_hash = ?", user.PasswordHash).
				Updates(map[string]any{
					"password_hash": hash,
					"session_epoch": gorm.Expr("session_epoch + 1"),
				})
			if result.Error != nil {
				release()
				writeErr(w, http.StatusInternalServerError, "密码保存失败")
				return
			}
			if result.RowsAffected == 0 {
				release()
				writeErr(w, http.StatusUnauthorized, "会话已失效，请重新登录")
				return
			}
			tok, err := signSessionToken(key, user.ID, user.Username, "user", claims.Epoch+1, 7*24*time.Hour)
			if err == nil {
				userPath := st.GetSetting(ctx, store.SettingUserPath, "/")
				auth.SetSessionCookie(w, r, UserCookieName, tok, userPath, 7*86400)
			}
			st.RecordAudit(ctx, user.Username, "user", "user.change_password", user.Username, "用户自助修改密码", ClientIP(r), "ok")
			release()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		pr.Post("/api/me/reset-token", func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			claims, release, ok := requireUser(w, r)
			if !ok {
				return
			}
			defer release()

			var user store.User
			if err := store.UserSessionScope(st.ReadDB().WithContext(ctx), claims.SubjectID, claims.Epoch).
				Select("id", "username", "enabled", "sub_enabled", "expire_at", "portal_access").First(&user).Error; err != nil {
				release()
				if errors.Is(err, gorm.ErrRecordNotFound) {
					writeErr(w, http.StatusUnauthorized, "会话已失效，请重新登录")
					return
				}
				writeErr(w, http.StatusInternalServerError, "读取用户信息失败")
				return
			}
			if user.PortalAccess&store.PortalReset == 0 {
				writeErr(w, 403, errPortalDenied.Error())
				return
			}
			nextTok, err := st.ResetUserSubscriptionTokenForSession(ctx, claims.SubjectID, claims.Epoch)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				release()
				writeErr(w, http.StatusUnauthorized, "会话已失效，请重新登录")
				return
			}
			if err != nil {
				release()
				writeErr(w, http.StatusInternalServerError, "重置订阅令牌失败")
				return
			}
			st.RecordAudit(ctx, user.Username, "user", "user.reset_sub_token", user.Username, "用户自助重置订阅链接", ClientIP(r), "ok")
			user.SubToken = nextTok
			subURL := subscriptionURL(r, &user, time.Now())
			release()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"sub_url": subURL,
			})
		})
	})

	return r
}

func buildUserPortalAlerts(u *store.User, limitBytes int64, now time.Time) []map[string]any {
	out := make([]map[string]any, 0, 3)
	if !u.SubEnabled {
		out = append(out, map[string]any{
			"level":   "critical",
			"code":    "sub_disabled",
			"title":   "订阅拉取通道已暂停",
			"message": "管理员暂时关闭了您的订阅通道，现有节点可能无法更新，请联系管理员恢复。",
		})
	}
	if u.ExpireAt != nil {
		autoRenew := u.Plan.ExpireAction == "auto_renew"
		rem := u.ExpireAt.UTC().Sub(now)
		if rem <= 0 {
			message := "您的订阅有效期已过，请联系管理员续期以继续使用。"
			if autoRenew {
				message = "订阅已到期，自动续期尚未完成。请稍后刷新，若仍未恢复请联系管理员。"
			}
			out = append(out, map[string]any{
				"level":   "critical",
				"code":    "expired",
				"title":   "订阅已到期",
				"message": message,
			})
		} else {
			daysLeft := int(math.Ceil(rem.Hours() / 24.0))
			if daysLeft <= 7 {
				expiresOn := u.ExpireAt.UTC().Format(time.DateOnly)
				lvl := "warning"
				if daysLeft <= 1 {
					lvl = "critical"
				}
				advice := "请提前联系管理员续期。"
				if autoRenew {
					advice = "套餐已开启自动续期，续期成功后会清零本周期用量。"
				}
				out = append(out, map[string]any{
					"level":      lvl,
					"code":       "expiring_soon",
					"days_left":  daysLeft,
					"expires_on": expiresOn,
					"title":      "订阅即将到期",
					"message":    "距离到期还剩 " + strconv.Itoa(daysLeft) + " 天（UTC 到期日 " + expiresOn + "）。" + advice,
				})
			}
		}
	}
	if limitBytes > 0 {
		pct := float64(u.TrafficUsedBytes) / float64(limitBytes) * 100.0
		if u.TrafficUsedBytes >= limitBytes {
			// --- 个人重置日优先于套餐开关，只有实际启用时才提示等待 ---
			message := "当前周期流量已达上限，未开启按月重置，请联系管理员扩容。"
			if _, enabled := u.TrafficResetDay(); enabled {
				message = "当前周期流量已达上限，请等待下次重置或联系管理员扩容。"
			}
			out = append(out, map[string]any{
				"level":   "critical",
				"code":    "quota_exceeded",
				"pct":     100,
				"title":   "本周期流量配额已耗尽",
				"message": message,
			})
		} else if pct >= 80 {
			// --- 大整数转浮点时可能舍入到 100%，耗尽状态只按字节判断 ---
			pct = min(pct, 99)
			lvl := "warning"
			if pct >= 95 {
				lvl = "critical"
			}
			out = append(out, map[string]any{
				"level":   lvl,
				"code":    "quota_warning",
				"pct":     int(pct),
				"title":   "流量配额使用提醒",
				"message": "本周期流量已使用 " + strconv.Itoa(int(pct)) + "%，请注意合理分配用量。",
			})
		}
	}
	return out
}
