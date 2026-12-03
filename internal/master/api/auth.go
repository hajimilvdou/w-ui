package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

const (
	AdminCookieName = "wui_admin_sess"
	UserCookieName  = "wui_user_sess"
	jwtSettingKey   = "internal_jwt_secret"
)

type AuthClaims struct {
	SubjectID uint   `json:"sid"`
	Username  string `json:"usr"`
	Role      string `json:"role"` // admin | user
	Epoch     int64  `json:"ep,omitempty"`
	jwt.RegisteredClaims
}

// AuthService handles bcrypt passwords, JWT session cookies with strict Path isolation,
// session epoch revocation, and in-memory IP brute-force / subscription rate limiting honoring NeverBanLocalIP.
type AuthService struct {
	store     *store.Store
	secretMu  sync.RWMutex
	jwtSecret []byte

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
		jwtSecret:     []byte(sec),
		loginFailures: make(map[string][]time.Time),
		lockedUntil:   make(map[string]time.Time),
		subHits:       make(map[string][]time.Time),
	}, nil
}

// ReloadSecret reloads the JWT signing secret from SQLite (e.g. after a live backup restore).
func (a *AuthService) ReloadSecret(ctx context.Context) {
	if a.store == nil {
		return
	}
	if sec := strings.TrimSpace(a.store.GetSetting(ctx, jwtSettingKey, "")); sec != "" {
		a.secretMu.Lock()
		a.jwtSecret = []byte(sec)
		a.secretMu.Unlock()
	}
}

func (a *AuthService) getSecret() []byte {
	a.secretMu.RLock()
	defer a.secretMu.RUnlock()
	cp := make([]byte, len(a.jwtSecret))
	copy(cp, a.jwtSecret)
	return cp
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

// BumpAdminSessionEpoch increments the admin session epoch, immediately revoking all previously issued admin cookies.
func (a *AuthService) BumpAdminSessionEpoch(ctx context.Context) (int64, error) {
	next := a.AdminSessionEpoch(ctx) + 1
	if next <= 0 {
		next = 1
	}
	if err := a.store.SetSetting(ctx, store.SettingAdminSessionEpoch, strconv.FormatInt(next, 10)); err != nil {
		return 0, err
	}
	return next, nil
}

// ClientIP extracts the real client IP address respecting trusted proxy hops.
func ClientIP(r *http.Request) string {
	return extractClientIP(r)
}

func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	return string(b), err
}

func CheckPassword(hash, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

func (a *AuthService) IssueToken(id uint, username, role string, ttl time.Duration) (string, error) {
	now := time.Now().UTC()
	var ep int64
	if role == "admin" {
		ep = a.AdminSessionEpoch(context.Background())
	}
	claims := AuthClaims{
		SubjectID: id,
		Username:  username,
		Role:      role,
		Epoch:     ep,
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(a.getSecret())
}

func (a *AuthService) ParseToken(tokenStr, expectedRole string) (*AuthClaims, error) {
	secret := a.getSecret()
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
		if minEpoch := a.AdminSessionEpoch(context.Background()); claims.Epoch < minEpoch {
			return nil, errors.New("session revoked")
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
		Secure:   r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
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
	ip := extractClientIP(r)
	if a.isExemptLocalIP(ctx, ip) {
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
	ip := extractClientIP(r)
	if a.isExemptLocalIP(ctx, ip) {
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
	ip := extractClientIP(r)
	a.mu.Lock()
	delete(a.loginFailures, ip)
	delete(a.lockedUntil, ip)
	a.mu.Unlock()
}

// AllowSubscriptionPull enforces per-IP per-minute subscription pull rate limits.
func (a *AuthService) AllowSubscriptionPull(ctx context.Context, r *http.Request) bool {
	ip := extractClientIP(r)
	if a.isExemptLocalIP(ctx, ip) {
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

func extractClientIP(r *http.Request) string {
	remote := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(remote); err == nil {
		remote = h
	}
	remote = strings.Trim(remote, "[]")

	// Only trust X-Forwarded-For when the immediate peer is a local/private reverse proxy (e.g. Nginx/Caddy).
	// Walk from right to left so client-spoofed leftmost entries cannot bypass rate limiting or spoof 127.0.0.1.
	if isLocalOrPrivateIP(remote) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			var fallback string
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.Trim(strings.TrimSpace(parts[i]), "[]")
				addr, err := netip.ParseAddr(cand)
				if err != nil {
					continue
				}
				addr = addr.Unmap()
				if fallback == "" {
					fallback = addr.String()
				}
				if !addr.IsLoopback() && !addr.IsPrivate() && !addr.IsLinkLocalUnicast() {
					return addr.String()
				}
			}
			if fallback != "" {
				return fallback
			}
		}
	}
	return remote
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

func readJSON(r *http.Request, dst any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 2<<20)).Decode(dst)
}
