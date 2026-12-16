package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

func registerAdminPublicAuthRoutes(r chi.Router, deps AdminDeps) {
	st := deps.Store
	auth := deps.Auth
	alreadyInitialized := errors.New("panel already initialized")

	// ---- Public Bootstrap & Auth Endpoints (inside /{AdminPath}/api/) ----
	r.Get("/api/auth/status", func(w http.ResponseWriter, r *http.Request) {
		var cnt int64
		if err := st.ReadDB().WithContext(r.Context()).Model(&store.AdminUser{}).Count(&cnt).Error; err != nil {
			writeErr(w, http.StatusServiceUnavailable, "读取初始化状态失败")
			return
		}
		var access map[string]string
		authed, owner := false, false
		username := ""
		if ck, err := r.Cookie(AdminCookieName); err == nil && ck.Value != "" {
			if claims, err := auth.ParseToken(ck.Value, "admin"); err == nil {
				authed = true
				owner = claims.OperatorRevision == 0
				username = claims.Username
				access = claims.Access
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"initialized": cnt > 0,
			"authed":      authed, "owner": owner,
			"username": username, "access": access,
			"panel_theme": st.GetSetting(r.Context(), store.SettingPanelTheme, "classic"),
			"panel_night": strings.EqualFold(st.GetSetting(r.Context(), store.SettingPanelNight, "false"), "true"),
		})
	})

	r.Post("/api/auth/setup", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := readJSON(r, &req); err != nil || len(strings.TrimSpace(req.Username)) < 2 || len(req.Password) < 6 {
			writeErr(w, http.StatusBadRequest, "用户名至少 2 位，密码至少 6 位")
			return
		}
		if len(req.Password) > 72 {
			writeErr(w, http.StatusBadRequest, "密码长度不能超过 72 字节")
			return
		}
		var adm store.AdminUser
		var token, adminPath string
		err := st.UpdateWithSettings(ctx, nil, func(tx *gorm.DB) error {
			var count int64
			if err := tx.Model(&store.AdminUser{}).Count(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				return alreadyInitialized
			}
			key, epoch, err := auth.adminSessionSigningState()
			if err != nil {
				return err
			}
			hash, err := HashPassword(req.Password)
			if err != nil {
				return err
			}
			adm = store.AdminUser{Username: strings.TrimSpace(req.Username), PasswordHash: hash}
			if err := tx.Create(&adm).Error; err != nil {
				return err
			}
			token, err = signAdminToken(key, &adm, epoch)
			if err != nil {
				return err
			}
			adminPath = st.AllSettings()[store.SettingAdminPath]
			return nil
		})
		if errors.Is(err, alreadyInitialized) {
			writeErr(w, http.StatusConflict, alreadyInitialized.Error())
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "初始化管理员失败")
			return
		}
		auth.SetSessionCookie(w, r, AdminCookieName, token, adminPath, 7*86400)
		st.RecordAudit(ctx, adm.Username, "admin", "admin.setup", adm.Username, "初始化创建首个管理员账户", ClientIP(r), "ok")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": adm.Username, "owner": adm.OperatorRevision == 0, "access": adm.Access})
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
			Code     string `json:"code"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid payload")
			return
		}
		signingKey, epoch, err := auth.adminSessionSigningState()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		var adm store.AdminUser
		if err := st.ReadDB().WithContext(ctx).First(&adm, "username = ?", strings.TrimSpace(req.Username)).Error; err != nil || !CheckPassword(adm.PasswordHash, req.Password) {
			auth.RecordLoginFailure(ctx, r)
			st.RecordAudit(ctx, strings.TrimSpace(req.Username), "admin", "admin.login", strings.TrimSpace(req.Username), "用户名或密码错误", ClientIP(r), "fail")
			writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		if len(adm.TOTPSecret) > 0 {
			if req.Code == "" {
				writeJSON(w, http.StatusOK, map[string]any{"requires_otp": true})
				return
			}
			if err := verifyAdminOTP(st.DB().WithContext(ctx), &adm, req.Password, req.Code, deps.currentTime()); err != nil {
				auth.RecordLoginFailure(ctx, r)
				st.RecordAudit(ctx, adm.Username, "admin", "admin.login", adm.Username, "二步验证失败", ClientIP(r), "fail")
				writeOTPError(w, err)
				return
			}
		}
		auth.ClearLoginFailures(r)
		tok, err := signAdminToken(signingKey, &adm, epoch)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "token failed")
			return
		}
		adminPath := st.GetSetting(ctx, store.SettingAdminPath, "/")
		auth.SetSessionCookie(w, r, AdminCookieName, tok, adminPath, 7*86400)
		st.RecordAudit(ctx, adm.Username, "admin", "admin.login", adm.Username, "管理员登录成功", ClientIP(r), "ok")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": adm.Username, "owner": adm.OperatorRevision == 0, "access": adm.Access})
	})

	r.Post("/api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		adminPath := st.GetSetting(r.Context(), store.SettingAdminPath, "/")
		auth.ClearSessionCookie(w, r, AdminCookieName, adminPath)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

}

func registerAdminProtectedAuthAndAuditRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	auth := deps.Auth

	// U1: Admin self-service password change (verifies old password, bumps session epoch atomically, re-issues fresh cookie for current session).
	pr.Post("/api/auth/change-password", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		claims := currentAdminClaims(r)
		if claims == nil {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req struct {
			CurrentPassword string `json:"current_password"`
			NewPassword     string `json:"new_password"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "无效的请求体")
			return
		}
		if len(req.NewPassword) < 6 {
			writeErr(w, http.StatusBadRequest, "新管理员密码长度至少需要 6 位")
			return
		}
		if len(req.NewPassword) > 72 {
			writeErr(w, http.StatusBadRequest, "新管理员密码长度不能超过 72 字节")
			return
		}
		signingKey, _, err := auth.adminSessionSigningState()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		var adm store.AdminUser
		if err := st.DB().WithContext(ctx).First(&adm, claims.SubjectID).Error; err != nil {
			writeErr(w, http.StatusNotFound, "管理员账户不存在")
			return
		}
		if !CheckPassword(adm.PasswordHash, req.CurrentPassword) {
			st.RecordAudit(ctx, adm.Username, "admin", "admin.change_password", adm.Username, "当前密码验证失败", ClientIP(r), "fail")
			writeErr(w, http.StatusBadRequest, "当前密码不正确")
			return
		}
		hash, err := HashPassword(req.NewPassword)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "密码加密失败")
			return
		}
		changes := map[string]any{"password_hash": hash}
		if len(adm.TOTPSecret) > 0 {
			secret, err := openTOTP(adm.TOTPSecret, req.CurrentPassword)
			if err != nil {
				writeErr(w, 500, "无法读取二步验证密钥")
				return
			}
			changes["totp_secret"], err = sealTOTP(secret, req.NewPassword)
			if err != nil {
				writeErr(w, 500, "无法更新二步验证密钥")
				return
			}
		}
		epoch, err := auth.changeAdminCredentials(ctx, claims, &adm, changes)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusConflict, "管理员密码已变化，请重新登录")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "改密和吊销会话失败")
			return
		}
		tok, err := signAdminToken(signingKey, &adm, epoch)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "签发新会话失败")
			return
		}
		adminPath := st.GetSetting(ctx, store.SettingAdminPath, "/")
		auth.SetSessionCookie(w, r, AdminCookieName, tok, adminPath, 7*86400)
		st.RecordAudit(ctx, adm.Username, "admin", "admin.change_password", adm.Username, "修改管理员密码并吊销其余设备会话", ClientIP(r), "ok")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// U1: Force-revoke all admin sessions across every browser/device immediately.
	pr.With(requireOwner).Post("/api/auth/revoke-sessions", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		actor := currentAdminName(r)
		epoch, err := auth.BumpAdminSessionEpoch(ctx)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		adminPath := st.GetSetting(ctx, store.SettingAdminPath, "/")
		auth.ClearSessionCookie(w, r, AdminCookieName, adminPath)
		st.RecordAudit(ctx, actor, "admin", "admin.revoke_sessions", "all_sessions", "强制下线全部管理员会话 (epoch="+strconv.FormatInt(epoch, 10)+")", ClientIP(r), "ok")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "epoch": epoch})
	})

	// U3: Operation Audit Logs listing & filtering.
	pr.With(requireOwner).Get("/api/audit-logs", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		rows, total, err := st.QueryAuditLogs(r.Context(), store.AuditQueryOptions{
			Action: strings.TrimSpace(r.URL.Query().Get("action")),
			Actor:  strings.TrimSpace(r.URL.Query().Get("actor")),
			Role:   strings.TrimSpace(r.URL.Query().Get("role")),
			Query:  strings.TrimSpace(r.URL.Query().Get("q")),
			Limit:  limit,
			Offset: offset,
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items": rows,
			"total": total,
		})
	})
}
