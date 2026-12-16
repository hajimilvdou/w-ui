package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

const (
	AdminCookieName = "wui_admin_sess"
	UserCookieName  = "wui_user_sess"
	jwtSettingKey   = store.SettingJWTSecret
)

type AuthClaims struct {
	Access           map[string]string `json:"-"`
	OperatorRevision int64             `json:"op,omitempty"`
	SubjectID        uint              `json:"sid"`
	Username         string            `json:"usr"`
	Role             string            `json:"role"` // admin | user
	Epoch            int64             `json:"ep,omitempty"`
	jwt.RegisteredClaims
}

// AuthService handles bcrypt passwords, JWT session cookies with strict Path isolation,
// session epoch revocation, and in-memory IP brute-force / subscription rate limiting honoring NeverBanLocalIP.
type AuthService struct {
	store *store.Store

	mu            sync.Mutex
	loginFailures map[string][]time.Time
	lockedUntil   map[string]time.Time
	subHits       map[string][]time.Time
}

func NewAuthService(st *store.Store) (*AuthService, error) {
	ctx := context.Background()
	sec := st.GetSetting(ctx, jwtSettingKey, "")
	if sec == "" {
		var err error
		sec, err = protocol.GenerateSecureToken(32)
		if err != nil {
			return nil, err
		}
		if err := st.SetSetting(ctx, jwtSettingKey, sec); err != nil {
			return nil, err
		}
	}
	return &AuthService{
		store:         st,
		loginFailures: make(map[string][]time.Time),
		lockedUntil:   make(map[string]time.Time),
		subHits:       make(map[string][]time.Time),
	}, nil
}

func (a *AuthService) getSecret() ([]byte, error) {
	if a.store == nil {
		return nil, errors.New("JWT 签名密钥未初始化")
	}
	key := a.store.GetSetting(context.Background(), jwtSettingKey, "")
	if key == "" {
		return nil, errors.New("JWT 签名密钥未初始化")
	}
	return []byte(key), nil
}

// AdminSessionEpoch returns the current monotonically increasing session epoch for admin JWT validation.
func (a *AuthService) AdminSessionEpoch(ctx context.Context) int64 {
	if a.store == nil {
		return 0
	}
	raw := strings.TrimSpace(a.store.GetSetting(ctx, store.SettingAdminSessionEpoch, "0"))
	ep, _ := strconv.ParseInt(raw, 10, 64)
	return ep
}

// BumpAdminSessionEpoch increments the admin session epoch atomically inside SQLite,
// immediately revoking all previously issued admin cookies.
func (a *AuthService) BumpAdminSessionEpoch(ctx context.Context) (int64, error) {
	return a.bumpAdminSessionEpoch(ctx, nil)
}

func (a *AuthService) bumpAdminSessionEpoch(ctx context.Context, change func(*gorm.DB) error) (int64, error) {
	var next int64
	values := make(map[string]string, 1)
	err := a.store.UpdateWithSettings(ctx, values, func(tx *gorm.DB) error {
		var row store.SystemSetting
		err := tx.First(&row, "key = ?", store.SettingAdminSessionEpoch).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var current int64
		if err == nil {
			current, err = strconv.ParseInt(strings.TrimSpace(row.Value), 10, 64)
			if err != nil || current < 0 || current == (1<<63)-1 {
				return errors.New("管理员会话代数无效")
			}
		}
		if change != nil {
			if err := change(tx); err != nil {
				return err
			}
		}
		next = current + 1
		values[store.SettingAdminSessionEpoch] = strconv.FormatInt(next, 10)
		return nil
	})
	return next, err
}

func (a *AuthService) adminSessionSigningState() ([]byte, int64, error) {
	settings := a.store.AllSettings()
	key := settings[jwtSettingKey]
	rawEpoch := strings.TrimSpace(settings[store.SettingAdminSessionEpoch])
	if rawEpoch == "" {
		rawEpoch = "0"
	}
	epoch, err := strconv.ParseInt(rawEpoch, 10, 64)
	if key == "" || err != nil || epoch < 0 {
		return nil, 0, errors.New("管理员会话配置无效")
	}
	return []byte(key), epoch, nil
}

func signSessionToken(key []byte, id uint, username, role string, epoch int64, ttl time.Duration) (string, error) {
	return signClaims(key, AuthClaims{SubjectID: id, Username: username, Role: role, Epoch: epoch}, ttl)
}

func signAdminToken(key []byte, adm *store.AdminUser, epoch int64) (string, error) {
	return signClaims(key, AuthClaims{SubjectID: adm.ID, Username: adm.Username, Role: "admin", Epoch: epoch, OperatorRevision: adm.OperatorRevision}, 7*24*time.Hour)
}

func signClaims(key []byte, claims AuthClaims, ttl time.Duration) (string, error) {
	now := time.Now().UTC()
	claims.RegisteredClaims = jwt.RegisteredClaims{
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(key)
}

// ClientIP returns the verified request source IP for audit logging.
func ClientIP(r *http.Request) string {
	ip, _ := gateway.RequestClientIP(r)
	return ip
}

func (a *AuthService) limitKey(ctx context.Context, r *http.Request) (string, bool) {
	ip, missing := gateway.RequestClientIP(r)
	return ip, !missing && a.isExemptLocalIP(ctx, ip)
}

func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	return string(b), err
}

func CheckPassword(hash, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

func (a *AuthService) ParseToken(tokenStr, expectedRole string) (*AuthClaims, error) {
	secret, err := a.getSecret()
	if err != nil {
		return nil, err
	}
	tok, err := jwt.ParseWithClaims(tokenStr, &AuthClaims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("unexpected signing method")
		}
		return secret, nil
	})
	if err != nil || !tok.Valid {
		return nil, errors.New("invalid or expired token")
	}
	claims, ok := tok.Claims.(*AuthClaims)
	if !ok || claims.Role != expectedRole {
		return nil, errors.New("role mismatch")
	}
	if expectedRole == "admin" {
		if curEpoch := a.AdminSessionEpoch(context.Background()); claims.Epoch != curEpoch {
			return nil, errors.New("session revoked")
		}
		if claims.OperatorRevision != 0 {
			var adm store.AdminUser
			if err := a.store.ReadDB().Select("operator_revision", "access").First(&adm, claims.SubjectID).Error; err != nil || adm.OperatorRevision != claims.OperatorRevision {
				return nil, errors.New("管理员会话已失效")
			}
			claims.Access = adm.Access
		}
	}
	return claims, nil
}

// SetSessionCookie scopes the HttpOnly session cookie strictly to zonePath (e.g. /{AdminPath}),
// preventing third-party probe skin JS on `/` from accessing or abusing admin credentials.
func (a *AuthService) SetSessionCookie(w http.ResponseWriter, r *http.Request, name, token, zonePath string, maxAge int) {
	if zonePath == "" {
		zonePath = "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    token,
		Path:     zonePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   gateway.RequestIsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}

func (a *AuthService) ClearSessionCookie(w http.ResponseWriter, r *http.Request, name, zonePath string) {
	a.SetSessionCookie(w, r, name, "", zonePath, -1)
}

const maxRateLimitEntries = 10000

func (a *AuthService) evictExpiredLocked(now time.Time) {
	if len(a.lockedUntil) > 1024 {
		for k, until := range a.lockedUntil {
			if !now.Before(until) {
				delete(a.lockedUntil, k)
			}
		}
	}
	if len(a.loginFailures) > 1024 {
		cut := now.Add(-30 * time.Minute)
		for k, list := range a.loginFailures {
			if len(list) == 0 || !list[len(list)-1].After(cut) {
				delete(a.loginFailures, k)
			}
		}
	}
	if len(a.subHits) > 1024 {
		cut := now.Add(-2 * time.Minute)
		for k, list := range a.subHits {
			if len(list) == 0 || !list[len(list)-1].After(cut) {
				delete(a.subHits, k)
			}
		}
	}
	// Hard cap to prevent OOM under randomized source floods.
	if len(a.loginFailures) > maxRateLimitEntries {
		clear(a.loginFailures)
	}
	if len(a.subHits) > maxRateLimitEntries {
		clear(a.subHits)
	}
}

func (a *AuthService) CheckLoginAllowed(ctx context.Context, r *http.Request) error {
	ip, exempt := a.limitKey(ctx, r)
	if exempt {
		return nil
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if until, ok := a.lockedUntil[ip]; ok {
		if now.Before(until) {
			return errors.New("too many failed login attempts; temporarily locked")
		}
		delete(a.lockedUntil, ip)
	}
	return nil
}

func (a *AuthService) RecordLoginFailure(ctx context.Context, r *http.Request) {
	ip, exempt := a.limitKey(ctx, r)
	if exempt {
		return
	}
	maxAttempts, _ := strconv.Atoi(a.store.GetSetting(ctx, store.SettingLoginMaxAttempts, "5"))
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	lockMins, _ := strconv.Atoi(a.store.GetSetting(ctx, store.SettingLoginLockMinutes, "15"))
	if lockMins <= 0 {
		lockMins = 15
	}

	now := time.Now()
	cutoff := now.Add(-time.Duration(lockMins) * time.Minute)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.evictExpiredLocked(now)

	hist := a.loginFailures[ip]
	kept := hist[:0]
	for _, ts := range hist {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	a.loginFailures[ip] = kept
	if len(kept) >= maxAttempts {
		a.lockedUntil[ip] = now.Add(time.Duration(lockMins) * time.Minute)
		delete(a.loginFailures, ip)
	}
}

func (a *AuthService) ClearLoginFailures(r *http.Request) {
	ip := ClientIP(r)
	a.mu.Lock()
	delete(a.loginFailures, ip)
	delete(a.lockedUntil, ip)
	a.mu.Unlock()
}

// AllowSubscriptionPull enforces per-IP per-minute subscription pull rate limits.
func (a *AuthService) AllowSubscriptionPull(ctx context.Context, r *http.Request) bool {
	ip, exempt := a.limitKey(ctx, r)
	if exempt {
		return true
	}
	limit, _ := strconv.Atoi(a.store.GetSetting(ctx, store.SettingSubRateLimitPerMin, "60"))
	if limit <= 0 {
		return true
	}
	now := time.Now()
	cutoff := now.Add(-1 * time.Minute)

	a.mu.Lock()
	defer a.mu.Unlock()
	a.evictExpiredLocked(now)

	hist := a.subHits[ip]
	kept := hist[:0]
	for _, ts := range hist {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		a.subHits[ip] = kept
		return false
	}
	a.subHits[ip] = append(kept, now)
	return true
}

func (a *AuthService) isExemptLocalIP(ctx context.Context, ipStr string) bool {
	if !strings.EqualFold(a.store.GetSetting(ctx, store.SettingNeverBanLocalIP, "true"), "true") {
		return false
	}
	return isLocalOrPrivateIP(ipStr)
}

func isLocalOrPrivateIP(ipStr string) bool {
	addr, err := netip.ParseAddr(strings.Trim(strings.TrimSpace(ipStr), "[]"))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast()
}

// Shared JSON response helpers.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

// --- 完整读取后才解析，不能让合法前缀掩盖超限、截断或拼接的请求 ---
func readJSON(r *http.Request, dst any) error {
	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 2<<20))
	if err != nil {
		return err
	}
	if len(bytes.Trim(data, " \t\r\n")) == 0 {
		return io.EOF
	}
	return protocol.UnmarshalUniqueObject(data, dst)
}

// --- 旧版客户端允许省略参数，仅空正文可以使用服务端默认值 ---
func readOptionalJSON(r *http.Request, dst any) error {
	err := readJSON(r, dst)
	if err == io.EOF {
		return nil
	}
	return err
}
