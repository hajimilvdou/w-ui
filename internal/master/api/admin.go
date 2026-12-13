package api

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/agent/checker"
	"w-ui/internal/master/alert"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
)

type adminCtxKey struct{}

func currentAdminClaims(r *http.Request) *AuthClaims {
	if c, ok := r.Context().Value(adminCtxKey{}).(*AuthClaims); ok && c != nil {
		return c
	}
	return nil
}

func currentAdminName(r *http.Request) string {
	if c := currentAdminClaims(r); c != nil && c.Username != "" {
		return c.Username
	}
	return "admin"
}

func auditAdmin(r *http.Request, st *store.Store, action, target, detail string) {
	if st == nil {
		return
	}
	st.RecordAudit(r.Context(), currentAdminName(r), "admin", action, target, detail, ClientIP(r), "ok")
}

// stripProtectedKeys removes mass-assignment-sensitive keys regardless of snake_case or CamelCase spelling.
func stripProtectedKeys(patch map[string]any, canonicalBlocked ...string) {
	blocked := make(map[string]bool, len(canonicalBlocked))
	for _, b := range canonicalBlocked {
		blocked[strings.ToLower(strings.ReplaceAll(b, "_", ""))] = true
	}
	for k := range patch {
		norm := strings.ToLower(strings.ReplaceAll(k, "_", ""))
		if blocked[norm] {
			delete(patch, k)
		}
	}
}

// validatePortalPath normalizes and validates custom AdminPath / UserPath values.
func validatePortalPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("入口路径不能为空")
	}
	if strings.ContainsAny(p, " \t\r\n\\?#") || strings.Contains(p, "..") {
		return "", fmt.Errorf("入口路径不能包含空格、斜杠穿越或特殊查询字符")
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = strings.TrimRight(p, "/")
	if p == "" || p == "/" {
		return "", fmt.Errorf("入口路径不能为根路径 /")
	}
	low := strings.ToLower(p)
	for _, reserved := range []string{"/api", "/ws", "/s", "/scripts", "/assets", "/manifest.webmanifest"} {
		if low == reserved || strings.HasPrefix(low, reserved+"/") {
			return "", fmt.Errorf("入口路径不能使用系统保留前缀 %s", reserved)
		}
	}
	return p, nil
}

// AdminDeps aggregates Master dependencies injected into the Admin REST API router.
type AdminDeps struct {
	Store             *store.Store
	Hub               *hub.Hub
	Auth              *AuthService
	Gateway           *gateway.Gateway
	TLS               *gateway.TLSManager
	HTTPSRuntime      *gateway.HTTPSRuntime
	SubIPCert         *SubIPCertManager
	Skins             *skin.Manager
	AlertEngine       *alert.Engine
	DataDir           string
	RequestHotRestart func(execPath string)
}

// NewAdminRouter constructs the complete W-UI Admin REST API mounted under /{AdminPath}/api/*.
func NewAdminRouter(deps AdminDeps) http.Handler {
	r := chi.NewRouter()
	st := deps.Store
	h := deps.Hub
	auth := deps.Auth
	analytics := NewAnalyticsHandler(st, h)

	// ---- Public Bootstrap & Auth Endpoints (inside /{AdminPath}/api/) ----
	registerAdminPublicAuthRoutes(r, deps)

	// ---- Authenticated Admin Routes ----
	r.Group(func(pr chi.Router) {
		pr.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ck, err := r.Cookie(AdminCookieName)
				if err != nil || ck.Value == "" {
					writeErr(w, http.StatusUnauthorized, "unauthorized")
					return
				}
				claims, err := auth.ParseToken(ck.Value, "admin")
				if err != nil {
					writeErr(w, http.StatusUnauthorized, "unauthorized")
					return
				}
				ctx := context.WithValue(r.Context(), adminCtxKey{}, claims)
				next.ServeHTTP(w, r.WithContext(ctx))
			})
		})

		// Auth management (U1) & Operation Audit Logs (U3)
		registerAdminProtectedAuthAndAuditRoutes(pr, deps)

		// Analytics (4-Tab 流量信息 + 3-Layer 流量明细)
		pr.Get("/api/analytics/dashboard", analytics.HandleDashboard)
		pr.Get("/api/analytics/users", analytics.HandleUsersAnalytics)
		pr.Get("/api/analytics/nodes", analytics.HandleNodesAnalytics)
		pr.Get("/api/analytics/servers", analytics.HandleServersAnalytics)
		pr.Get("/api/analytics/detail", analytics.HandleTrafficDetail)

		// Crypto Tools (REALITY X25519 + SS2022 PSK + SNI Probe)
		pr.Get("/api/tools/gen-reality-keys", func(w http.ResponseWriter, r *http.Request) {
			kp, err := hub.GenerateRealityKeyPair()
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, kp)
		})
		pr.Get("/api/tools/gen-ss2022-key", func(w http.ResponseWriter, r *http.Request) {
			bits, _ := strconv.Atoi(r.URL.Query().Get("bits"))
			k, err := hub.GenerateSS2022Key(bits)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"key": k})
		})
		pr.Get("/api/tools/check-sni", func(w http.ResponseWriter, r *http.Request) {
			raw := strings.TrimSpace(r.URL.Query().Get("domains"))
			var domains []string
			if raw != "" {
				for _, d := range strings.Split(raw, ",") {
					if t := strings.TrimSpace(d); t != "" {
						domains = append(domains, t)
					}
				}
			}
			if len(domains) == 0 {
				domains = []string{"aws.amazon.com", "learn.microsoft.com", "addons.mozilla.org", "www.yahoo.com"}
			}
			res := checker.CheckBatch(r.Context(), domains, 4*time.Second)
			writeJSON(w, http.StatusOK, res)
		})

		// Domain route registrars
		registerWizardRoutes(pr, deps)
		registerAdminNodeRoutes(pr, deps)
		registerAdminInboundRoutes(pr, deps)
		registerAdminPlanRoutes(pr, deps)
		registerAdminUserRoutes(pr, deps)
		registerAdminSettingsRoutes(pr, deps)
		registerUpdaterAndCertRoutes(pr, deps)
		registerCertAndDNSRoutes(r, pr, deps)
		registerSubIPCertRoutes(pr, deps)
	})

	return r
}

func parseID(s string) uint {
	v, _ := strconv.ParseUint(s, 10, 64)
	return uint(v)
}

func bumpNodeVersionAndSync(ctx context.Context, st *store.Store, h *hub.Hub, nodeID uint) {
	_ = st.DB().WithContext(ctx).Exec("UPDATE nodes SET config_version = config_version + 1 WHERE id = ?", nodeID).Error
	if h != nil {
		go func() {
			pushCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := h.PushConfigSync(pushCtx, nodeID); err != nil {
				log.Printf("[api] 推送节点 %d 配置同步失败: %v", nodeID, err)
			}
		}()
	}
}

func bumpAffectedNodeVersions(tx *gorm.DB, nodeIDs map[uint]struct{}) ([]uint, error) {
	ids := make([]uint, 0, len(nodeIDs))
	for id := range nodeIDs {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	slices.Sort(ids)
	result := tx.Model(&store.Node{}).Where("id IN ?", ids).
		Update("config_version", gorm.Expr("config_version + 1"))
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected != int64(len(ids)) {
		// --- 删除旧记录时允许原服务器已不存在，仍在库的服务器必须全部更新 ---
		var present []uint
		if err := tx.Model(&store.Node{}).Where("id IN ?", ids).Order("id").Pluck("id", &present).Error; err != nil {
			return nil, err
		}
		if result.RowsAffected != int64(len(present)) {
			return nil, fmt.Errorf("配置版本仅更新 %d/%d 台服务器", result.RowsAffected, len(present))
		}
		return present, nil
	}
	return ids, nil
}

func pushAffectedNodeConfigs(h *hub.Hub, nodeIDs []uint) {
	if h == nil || len(nodeIDs) == 0 {
		return
	}
	for _, nodeID := range nodeIDs {
		go func(id uint) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := h.PushConfigSync(ctx, id); err != nil {
				log.Printf("[api] 推送节点 %d 配置同步失败: %v", id, err)
			}
		}(nodeID)
	}
}

// syncNodesWithStaticAuthInbounds triggers a config sync ONLY on nodes hosting SOCKS5 or HTTP
// direct proxy inbounds (which do not implement Xray's dynamic proxy.UserManager interface).
func syncNodesWithStaticAuthInbounds(ctx context.Context, st *store.Store, h *hub.Hub) {
	var nodeIDs []uint
	if err := st.ReadDB().WithContext(ctx).
		Model(&store.Inbound{}).
		Distinct("node_id").
		Where("enabled = ? AND lower(protocol) IN ?", true, []string{"socks5", "socks", "http"}).
		Pluck("node_id", &nodeIDs).Error; err != nil {
		return
	}
	for _, nid := range nodeIDs {
		bumpNodeVersionAndSync(ctx, st, h, nid)
	}
}

// --- 单条写入必须实际命中一行，不能将数据库忽略的写入判为成功 ---
func requireSingleWrite(result *gorm.DB) error {
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("预期写入一条记录，实际写入 %d 条", result.RowsAffected)
	}
	return nil
}

// --- 创建与显式零值覆盖一起提交，避免暂时暴露模型的非零默认值 ---
func createWithOverrides(db *gorm.DB, model any, overrides map[string]any) error {
	if len(overrides) == 0 {
		return requireSingleWrite(db.Create(model))
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := requireSingleWrite(tx.Create(model)); err != nil {
			return err
		}
		return requireSingleWrite(tx.Model(model).Updates(overrides))
	})
}

func buildAgentInstallCommand(r *http.Request, installToken string, monitorOnly bool) string {
	wsScheme, httpScheme := "wss", "https"
	if !gateway.RequestIsHTTPS(r) {
		wsScheme, httpScheme = "ws", "http"
	}
	wsEndpoint := fmt.Sprintf("%s://%s/ws/agent", wsScheme, r.Host)
	extra := ""
	if monitorOnly {
		extra = " --monitor-only"
	}
	return fmt.Sprintf("curl -fsSL %s://%s/scripts/install-agent.sh | sh -s -- --master %q --token %q%s", httpScheme, r.Host, wsEndpoint, installToken, extra)
}

func buildAgentDockerCommand(r *http.Request, installToken string, monitorOnly bool) string {
	wsScheme := "wss"
	if !gateway.RequestIsHTTPS(r) {
		wsScheme = "ws"
	}
	wsEndpoint := fmt.Sprintf("%s://%s/ws/agent", wsScheme, r.Host)
	monFlag := ""
	if monitorOnly {
		monFlag = " --monitor-only"
	}
	return fmt.Sprintf(`docker run -d --name w-ui-agent --restart=always --network=host --pid=host \
  -v /var/lib/w-ui-agent:/data \
  -v /usr/local/bin/w-ui-agent:/usr/local/bin/w-ui-agent:ro \
  debian:bookworm-slim /usr/local/bin/w-ui-agent --data-dir /data --master %q --token %q%s`, wsEndpoint, installToken, monFlag)
}

func fetchRemoteSubscription(ctx context.Context, subURL, ua string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, subURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", ua)
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return string(b), err
}
