package api

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

// --- 只在认证中间件之后使用。主管理员由初始设置创建，不能通过管理员接口提权 ---
func requireOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c := currentAdminClaims(r); c == nil || c.OperatorRevision != 0 {
			writeErr(w, 403, "仅主管理员可执行此操作")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *AuthService) changeAdminCredentials(ctx context.Context, claims *AuthClaims, adm *store.AdminUser, changes map[string]any) (int64, error) {
	update := func(tx *gorm.DB) error {
		q := tx.Model(&store.AdminUser{}).Where("id = ? AND operator_revision = ? AND password_hash = ?", adm.ID, claims.OperatorRevision, adm.PasswordHash)
		if len(adm.TOTPSecret) > 0 {
			q = q.Where("totp_secret = ?", adm.TOTPSecret)
		} else {
			q = q.Where("totp_secret IS NULL")
		}
		res := q.Updates(changes)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	}
	if claims.OperatorRevision == 0 {
		return a.bumpAdminSessionEpoch(ctx, update)
	}
	adm.OperatorRevision = claims.OperatorRevision + 1
	changes["operator_revision"] = adm.OperatorRevision
	return claims.Epoch, update(a.store.DB().WithContext(ctx))
}

func clearOTP() map[string]any {
	return map[string]any{"totp_secret": nil, "totp_last_step": 0, "recovery_hashes": ""}
}

func registerAdminAccounts(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	registerAdminOTP(pr, deps)
	owner := pr.With(requireOwner)
	owner.Get("/api/admins", func(w http.ResponseWriter, r *http.Request) {
		var rows []struct {
			Access   map[string]string `gorm:"serializer:json" json:"access"`
			ID       uint              `json:"id"`
			Username string            `json:"username"`
			Owner    bool              `json:"owner"`
			OTP      bool              `json:"otp"`
		}
		err := st.ReadDB().WithContext(r.Context()).Model(&store.AdminUser{}).
			Select("id, username, access, operator_revision = 0 AS owner, totp_secret IS NOT NULL AS otp").Order("id").Scan(&rows).Error
		if err != nil {
			writeErr(w, 500, "读取管理员失败")
			return
		}
		writeJSON(w, 200, rows)
	})
	owner.Post("/api/admins", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Access   map[string]string `json:"access"`
			Username string            `json:"username"`
			Password string            `json:"password"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, 400, "管理员信息无效")
			return
		}
		if !validAccess(req.Access) {
			writeErr(w, 400, "管理员权限无效")
			return
		}
		username := strings.TrimSpace(req.Username)
		if len(username) < 2 || len(username) > 64 || len(req.Password) < 6 || len(req.Password) > 72 {
			writeErr(w, 400, "用户名需 2 至 64 字节，密码需 6 至 72 字节")
			return
		}
		hash, err := HashPassword(req.Password)
		if err != nil {
			writeErr(w, 500, "密码加密失败")
			return
		}
		adm := store.AdminUser{Username: username, PasswordHash: hash, OperatorRevision: 1, Access: req.Access}
		if err := st.DB().WithContext(r.Context()).Create(&adm).Error; err != nil {
			if strings.Contains(err.Error(), "UNIQUE constraint") {
				writeErr(w, 409, "管理员名称已存在")
				return
			}
			writeErr(w, 500, "创建管理员失败")
			return
		}
		st.RecordAudit(r.Context(), currentAdminName(r), "admin", "admin.create", username, "新增业务管理员", ClientIP(r), "ok")
		writeJSON(w, 201, map[string]any{"id": adm.ID})
	})

	owner.Put("/api/admins/{id}/access", updateAdminAccess(st))
	manage := func(remove bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id := parseID(chi.URLParam(r, "id"))
			db := st.DB().WithContext(r.Context())
			var target store.AdminUser
			err := db.Where("id = ? AND operator_revision > 0", id).First(&target).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				writeErr(w, 404, "未找到可管理的业务管理员")
				return
			}
			if err != nil {
				writeErr(w, 500, "读取管理员失败")
				return
			}
			action, label := "admin.reset_otp", "重置管理员二步验证"
			q := db.Where("id = ? AND operator_revision = ?", id, target.OperatorRevision)
			var result *gorm.DB
			if remove {
				action, label = "admin.delete", "删除管理员"
				result = q.Delete(&store.AdminUser{})
			} else {
				changes := clearOTP()
				changes["operator_revision"] = target.OperatorRevision + 1
				result = q.Model(&store.AdminUser{}).Updates(changes)
			}
			if err := requireSingleWrite(result); err != nil {
				writeErr(w, 409, label+"未完成，请刷新列表")
				return
			}
			st.RecordAudit(r.Context(), currentAdminName(r), "admin", action, target.Username, label, ClientIP(r), "ok")
			writeJSON(w, 200, map[string]bool{"ok": true})
		}
	}
	owner.Delete("/api/admins/{id}", manage(true))
	owner.Post("/api/admins/{id}/reset-otp", manage(false))
}

func registerAdminOTP(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	auth := deps.Auth
	pr.Get("/api/auth/otp", func(w http.ResponseWriter, r *http.Request) {
		var adm store.AdminUser
		if err := st.ReadDB().WithContext(r.Context()).First(&adm, currentAdminClaims(r).SubjectID).Error; err != nil {
			writeErr(w, 500, "读取验证器状态失败")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"enabled": len(adm.TOTPSecret) > 0, "remaining": len(strings.Fields(adm.RecoveryHashes))})
	})
	pr.Post("/api/auth/otp/setup", func(w http.ResponseWriter, r *http.Request) {
		var key [20]byte
		rand.Read(key[:])
		secret := otpEncoding.EncodeToString(key[:])
		uri := "otpauth://totp/W-UI:" + url.PathEscape(currentAdminName(r)) + "?issuer=W-UI&secret=" + secret
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]string{"secret": secret, "uri": uri})
	})
	pr.Put("/api/auth/otp", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		claims := currentAdminClaims(r)
		var req struct {
			Password string `json:"password"`
			Code     string `json:"code"`
			Secret   string `json:"secret"`
			Enabled  bool   `json:"enabled"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, 400, "二步验证请求无效")
			return
		}
		if err := auth.CheckLoginAllowed(ctx, r); err != nil {
			writeErr(w, 429, err.Error())
			return
		}
		var adm store.AdminUser
		db := st.DB().WithContext(ctx)
		if err := db.First(&adm, claims.SubjectID).Error; err != nil {
			writeErr(w, 500, "无法读取管理员")
			return
		}
		if !CheckPassword(adm.PasswordHash, req.Password) {
			auth.RecordLoginFailure(ctx, r)
			writeErr(w, 400, "当前密码不正确")
			return
		}
		if req.Enabled == (len(adm.TOTPSecret) > 0) {
			writeErr(w, 409, "二步验证状态已变化，请刷新")
			return
		}
		var codes []string
		changes := clearOTP()
		action := "关闭二步验证"
		if req.Enabled {
			secret, err := otpEncoding.DecodeString(req.Secret)
			if err != nil || len(secret) != 20 {
				writeErr(w, 400, "请重新生成验证器二维码")
				return
			}
			step, err := matchingStep(secret, strings.TrimSpace(req.Code), deps.currentTime(), 0)
			if err != nil {
				writeOTPError(w, err)
				return
			}
			encrypted, err := sealTOTP(secret, req.Password)
			if err != nil {
				writeErr(w, 500, "无法加密验证器密钥")
				return
			}
			changes["totp_secret"], changes["totp_last_step"] = encrypted, step
			codes, changes["recovery_hashes"] = recoveryCodes()
			action = "开启二步验证"
		} else if err := verifyAdminOTP(db, &adm, req.Password, req.Code, deps.currentTime()); err != nil {
			auth.RecordLoginFailure(ctx, r)
			writeOTPError(w, err)
			return
		}
		key, err := auth.getSecret()
		if err != nil {
			writeErr(w, 500, "读取会话配置失败")
			return
		}
		epoch, err := auth.changeAdminCredentials(ctx, claims, &adm, changes)
		if err != nil {
			writeErr(w, 500, "未能保存二步验证设置，请重新登录检查")
			return
		}
		auth.ClearLoginFailures(r)
		token, err := signAdminToken(key, &adm, epoch)
		if err != nil {
			writeErr(w, 500, "会话已失效，请重新登录")
			return
		}
		auth.SetSessionCookie(w, r, AdminCookieName, token, st.GetSetting(ctx, store.SettingAdminPath, "/"), 7*86400)
		st.RecordAudit(ctx, adm.Username, "admin", "admin.otp", adm.Username, action, ClientIP(r), "ok")
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"codes": codes})
	})
}
