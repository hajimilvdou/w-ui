package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 每条开放路由只绑定一个权限。密钥不能充当面板账户，面板会话也不替代密钥。 ---
type openRoute struct {
	method, path, scope string
	handle              func(openRequest)
}

func openRoutes() []openRoute {
	return []openRoute{
		{"GET", "/users", "users.read", openUsers},
		{"GET", "/users/{id}", "users.read", openUser},
		{"POST", "/users", "users.create", openCreate},
		{"POST", "/users/{id}/renew", "users.renew", openRenew},
		{"PUT", "/users/{id}/enabled", "users.status", openEnabled},
		{"GET", "/plans", "plans.read", openPlans},
		{"GET", "/servers", "servers.read", openServers},
		{"GET", "/traffic", "traffic.read", openTraffic},
	}
}

func validScopes(scopes []string) bool {
	if len(scopes) == 0 {
		return false
	}
	routes := openRoutes()
	for i, s := range scopes {
		if slices.Contains(scopes[:i], s) || !slices.ContainsFunc(routes, func(r openRoute) bool { return r.scope == s }) {
			return false
		}
	}
	return true
}

func registerAPIKeys(owner chi.Router, deps AdminDeps) {
	st := deps.Store
	owner.Get("/api/keys", func(w http.ResponseWriter, r *http.Request) {
		var keys []store.APIKey
		if err := st.ReadDB().WithContext(r.Context()).Omit("Digest").Order("id desc").Find(&keys).Error; err != nil {
			writeErr(w, 500, "读取密钥列表失败")
			return
		}
		writeUserDetails(w, 200, keys)
	})
	owner.Post("/api/keys", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name      string     `json:"name"`
			Scopes    []string   `json:"scopes"`
			ExpiresAt *time.Time `json:"expires_at"`
		}
		if readJSON(r, &body) != nil || !validScopes(body.Scopes) {
			writeErr(w, 400, "请选择有效的 API 权限")
			return
		}
		name := strings.TrimSpace(body.Name)
		if name == "" || utf8.RuneCountInString(name) > 64 {
			writeErr(w, 400, "请输入 1 到 64 个字符的密钥名称")
			return
		}
		if body.ExpiresAt != nil && !body.ExpiresAt.After(deps.currentTime()) {
			writeErr(w, 400, "到期时间必须晚于现在")
			return
		}
		token, err := protocol.GenerateSecureToken(32)
		if err != nil {
			writeErr(w, 500, "生成密钥失败")
			return
		}
		token = "wui_" + token
		key := store.APIKey{Name: name, Digest: protocol.HashToken(token), Scopes: body.Scopes, ExpiresAt: body.ExpiresAt}
		if err := st.DB().WithContext(r.Context()).Create(&key).Error; err != nil {
			writeErr(w, 500, "保存密钥失败")
			return
		}
		auditAdmin(r, st, "key.create", strconv.Itoa(int(key.ID)), strings.Join(key.Scopes, ","))
		writeUserDetails(w, 201, map[string]any{"id": key.ID, "token": token})
	})
	owner.Delete("/api/keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		res := st.DB().WithContext(r.Context()).Where("id = ?", id).Delete(&store.APIKey{})
		if res.Error != nil {
			writeErr(w, 500, "撤销密钥失败")
			return
		}
		if res.RowsAffected == 0 {
			writeErr(w, 404, "未找到密钥")
			return
		}
		auditAdmin(r, st, "key.revoke", strconv.Itoa(int(id)), "撤销 API 密钥")
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
}

type openRequest struct {
	w     http.ResponseWriter
	r     *http.Request
	deps  AdminDeps
	keyID uint
	id    uint
}

// --- 业务密钥只在开放接口生效，不能借用浏览器已有的管理员会话。 ---
func rejectBusinessKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, header := range r.Header.Values("Authorization") {
			if businessToken(header) != "" {
				writeErr(w, http.StatusUnauthorized, "API keys require /api/v1/")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func businessToken(header string) string {
	scheme, token, ok := strings.Cut(header, " ")
	token = strings.TrimSpace(token)
	if ok && strings.EqualFold(scheme, "Bearer") && strings.HasPrefix(token, "wui_") {
		return token
	}
	return ""
}

func registerOpenAPI(router chi.Router, deps AdminDeps) {
	for _, route := range openRoutes() {
		router.MethodFunc(route.method, "/api/v1"+route.path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			var key store.APIKey
			token := businessToken(r.Header.Get("Authorization"))
			if token != "" && len(r.Header.Values("Authorization")) == 1 {
				err := deps.Store.ReadDB().WithContext(r.Context()).Omit("Digest").Where("digest = ?", protocol.HashToken(token)).First(&key).Error
				if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					writeErr(w, 503, "key lookup failed")
					return
				}
			}
			if key.ID == 0 || key.ExpiresAt != nil && !deps.currentTime().Before(*key.ExpiresAt) {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeErr(w, 401, "invalid or expired API key")
				return
			}
			if !slices.Contains(key.Scopes, route.scope) {
				writeErr(w, 403, "missing scope: "+route.scope)
				return
			}
			var id uint
			if raw := chi.URLParam(r, "id"); raw != "" {
				value, err := strconv.ParseUint(raw, 10, 63)
				if err != nil || value == 0 {
					writeErr(w, 400, "invalid id")
					return
				}
				id = uint(value)
			}
			route.handle(openRequest{w, r, deps, key.ID, id})
		})
	}
}
