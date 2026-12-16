package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

func validAccess(access map[string]string) bool {
	if access == nil {
		return false
	}
	for feature, level := range access {
		if level != "read" && level != "write" {
			return false
		}
		switch feature {
		case "traffic":
			if level != "read" {
				return false
			}
		case "users", "plans", "nodes", "chains", "servers", "templates":
		default:
			return false
		}
	}
	return true
}

func (c *AuthClaims) allows(feature string, modify bool) bool {
	if c.OperatorRevision == 0 {
		return true
	}
	level := c.Access[feature]
	return level == "write" || (!modify && level == "read")
}

func (c *AuthClaims) fullBusiness() bool {
	for _, key := range []string{"users", "plans", "nodes", "chains", "servers", "templates"} {
		if !c.allows(key, true) {
			return false
		}
	}
	return c.allows("traffic", false)
}

// --- 使用 chi 已匹配的路由，拒绝新出现的未归类业务入口。跨模块操作同时检查相关权限。 ---
func businessAllowed(c *AuthClaims, method, route string) bool {
	if c.OperatorRevision == 0 {
		return true
	}
	write := method != http.MethodGet
	switch route {
	case "/api/analytics/dashboard", "/api/analytics/detail":
		return !write && c.allows("traffic", false)
	case "/api/analytics/users", "/api/analytics/nodes", "/api/analytics/servers":
		return !write && c.allows("traffic", false) && c.allows(strings.TrimPrefix(route, "/api/analytics/"), false)
	// --- 两种诊断共用一份报告，包含账号、线路和服务器运行状态。 ---
	case "/api/nodes/{id}/impact", "/api/users/{id}/diagnosis":
		return !write && c.allows("users", false) && c.allows("nodes", false) && c.allows("servers", false)
	case "/api/nodes/{id}/cmd":
		return c.allows("servers", true) || c.allows("nodes", true)
	case "/api/nodes/{id}/brutal/config", "/api/nodes/{id}/brutal/state":
		return c.allows("servers", true) && c.allows("nodes", true)
	case "/api/nodes/{id}":
		if method == http.MethodDelete {
			return c.allows("servers", true) && c.allows("nodes", true) && c.allows("chains", true)
		}
	case "/api/inbounds/{id}":
		if method == http.MethodDelete {
			return c.allows("nodes", true) && c.allows("chains", true)
		}
	case "/api/users/batch", "/api/wizard/check-task", "/api/wizard/preflight":
		return c.fullBusiness()
	case "/api/users/{id}/uris", "/api/users/portal", "/api/users/{id}/compatibility":
		return c.allows("users", true)
	case "/api/plans/catalog":
		return c.allows("plans", true)
	}
	area, _, _ := strings.Cut(strings.TrimPrefix(route, "/api/"), "/")
	switch area {
	case "nodes":
		return c.allows("servers", write)
	case "tools":
		return c.allows("nodes", true)
	case "inbounds", "external-subs":
		return c.allows("nodes", write)
	case "templates", "chains", "users", "plans":
		return c.allows(area, write)
	}
	return false
}

// --- 维护命令共用一条路由，按实际动作区分节点检查、主机维护和加速引擎。 ---
func (c *AuthClaims) allowsCommand(action string) bool {
	switch action {
	case "check_sni", "brutal_detect":
		return c.allows("nodes", true)
	default:
		return c.allows("servers", true) && (!strings.HasPrefix(action, "brutal_") || c.allows("nodes", true))
	}
}

func requireBusinessAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := currentAdminClaims(r)
		if !businessAllowed(c, r.Method, chi.RouteContext(r.Context()).RoutePattern()) {
			writeErr(w, 403, "当前账号没有此操作权限")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- 用于已授权业务下的关联明细。直接生成内部报表时没有管理员会话。 ---
func canView(r *http.Request, feature string) bool {
	c := currentAdminClaims(r)
	return c == nil || c.allows(feature, false)
}

func viewOnly(r *http.Request, feature string) bool {
	c := currentAdminClaims(r)
	return c != nil && !c.allows(feature, true)
}

func updateAdminAccess(st *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var body struct {
			Access map[string]string `json:"access"`
		}
		if id == 0 || readJSON(r, &body) != nil || !validAccess(body.Access) {
			writeErr(w, 400, "请选择有效的权限")
			return
		}
		data, err := json.Marshal(body.Access)
		if err != nil {
			writeErr(w, 500, "权限保存失败")
			return
		}
		result := st.DB().WithContext(r.Context()).Model(&store.AdminUser{}).Where("id = ? AND operator_revision > 0", id).Updates(map[string]any{
			"access": string(data), "operator_revision": gorm.Expr("operator_revision + 1"),
		})
		if result.Error != nil {
			writeErr(w, 500, "权限保存失败")
			return
		}
		if result.RowsAffected == 0 {
			writeErr(w, 404, "未找到可管理的业务管理员")
			return
		}
		auditAdmin(r, st, "admin.access", strconv.FormatUint(uint64(id), 10), string(data))
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}
