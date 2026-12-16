package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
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
	claims, _ := r.Context().Value(adminCtxKey{}).(*AuthClaims)
	return claims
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

// LocalAgentController manages the in-process embedded standalone Agent lifecycle.
type LocalAgentController interface {
	Enable(ctx context.Context) (node *store.Node, alreadyRunning bool, online bool, err error)
	Stop(ctx context.Context) error
	StopIfNodeID(ctx context.Context, nodeID uint) error
	Running() bool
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
	LocalAgent        LocalAgentController
	DataDir           string
	RequestHotRestart func(execPath string)
	certIssuer        certIssuer
	now               func() time.Time
}

func (d AdminDeps) effectiveCertIssuer() certIssuer {
	if d.certIssuer != nil {
		return d.certIssuer
	}
	if d.TLS != nil {
		return d.TLS
	}
	return nil
}

func (d AdminDeps) currentTime() time.Time {
	if d.now != nil {
		return d.now().UTC()
	}
	return time.Now().UTC()
}

// NewAdminRouter constructs the complete W-UI Admin REST API mounted under /{AdminPath}/api/*.
func NewAdminRouter(deps AdminDeps) http.Handler {
	r := chi.NewRouter()
	st := deps.Store
	h := deps.Hub
	auth := deps.Auth
	analytics := NewAnalyticsHandler(st, h)

	// ---- Public Bootstrap & Auth Endpoints (inside /{AdminPath}/api/) ----
	registerOpenAPI(r, deps)
	panel := r.With(rejectBusinessKey)
	registerAdminPublicAuthRoutes(panel, deps)

	// ---- Authenticated Admin Routes ----
	panel.Group(func(pr chi.Router) {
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
		registerAdminAccounts(pr, deps)
		registerAPIKeys(pr.With(requireOwner), deps)

		// --- 业务路由统一检查已匹配的路由与方法。账号安全和主控管理各自独立。 ---
		owner := pr.With(requireOwner)
		pr = pr.With(requireBusinessAccess)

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
		registerDiagnostics(pr, deps)
		// --- 系统配置、更新、证书私钥和备份只向主管理员开放 ---
		registerAdminSettingsRoutes(owner, deps)
		registerUpdaterAndCertRoutes(owner, deps)
		registerCertAndDNSRoutes(r, owner, deps)
		registerSubIPCertRoutes(owner, deps)
	})

	return r
}

func parseID(s string) uint {
	v, _ := strconv.ParseUint(s, 10, 64)
	return uint(v)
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

// --- 安装命令中的参数只作为单个 shell 字符串，不参与变量或命令展开 ---
func quoteInstallArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func agentInstallArgs(r *http.Request, monitorOnly bool) (string, string) {
	wsScheme, httpScheme := "wss", "https"
	if !gateway.RequestIsHTTPS(r) {
		wsScheme, httpScheme = "ws", "http"
	}
	args := "--master " + quoteInstallArg(wsScheme+"://"+r.Host+"/ws/agent")
	if monitorOnly {
		args += " --monitor-only"
	}
	return quoteInstallArg(httpScheme + "://" + r.Host + "/scripts/install-agent.sh"), args
}

// --- 安装脚本和 Docker 数据目录需要管理员权限，自动兼容 root（无 sudo）与非 root（自动提权） ---
const installPrivilegePrefix = `$([ "$(id -u)" -eq 0 ] || echo sudo)`

func buildAgentInstallCommand(r *http.Request, installToken string, monitorOnly bool) string {
	script, args := agentInstallArgs(r, monitorOnly)
	// --- 令牌作为脚本首行从标准输入送入，不进入 sudo / env 的参数 ---
	assignment := "WUI_INSTALL_TOKEN=" + quoteInstallArg(installToken)
	return fmt.Sprintf(`curl -fsSL %s | { printf '%%s\n' %s; cat; } | %s sh -s -- %s`,
		script, quoteInstallArg(assignment), installPrivilegePrefix, args)
}

func buildAgentDockerCommand(r *http.Request, installToken string, monitorOnly bool) string {
	_, args := agentInstallArgs(r, monitorOnly)
	// --- 宿主机先写私有文件，容器的参数、环境和重启配置均不保存令牌；自动兼容 root 与非 root sudo ---
	return fmt.Sprintf(`printf '%%s\n' %s | %s sh -eu -c 'umask 077
  IFS= read -r WUI_INSTALL_TOKEN
  dir=/var/lib/w-ui-agent
  mkdir -p "$dir"
  file="$dir/w-ui-install.token"
  test ! -d "$file"
  tmp=$(mktemp "$file.XXXXXXXX")
  trap '\''rm -f "$tmp"'\'' EXIT
  printf '\''%%s\n'\'' "$WUI_INSTALL_TOKEN" > "$tmp"
  mv -f "$tmp" "$file"' && %s docker run -d --name w-ui-agent --restart=always --network=host --pid=host \
  -v /var/lib/w-ui-agent:/data \
  -v /usr/local/bin/w-ui-agent:/usr/local/bin/w-ui-agent:ro \
  debian:bookworm-slim /usr/local/bin/w-ui-agent --data-dir /data %s --bootstrap-token`,
		quoteInstallArg(installToken), installPrivilegePrefix, installPrivilegePrefix, args)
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
	return readSubscriptionBody(resp.Body)
}

func readSubscriptionBody(body io.Reader) (string, error) {
	// --- 多读一个字节识别截断，禁止用不完整的列表覆盖上次同步 ---
	const limit = 4 << 20
	b, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return "", err
	}
	if len(b) > limit {
		return "", &http.MaxBytesError{Limit: limit}
	}
	return string(b), nil
}
