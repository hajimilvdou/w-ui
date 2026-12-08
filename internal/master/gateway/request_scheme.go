package gateway

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type forwardedHTTPSKey struct{}

// RequestIsHTTPS reports whether r arrived over native TLS or via a registered trusted HTTPS reverse proxy.
func RequestIsHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	forwarded, _ := r.Context().Value(forwardedHTTPSKey{}).(bool)
	return r.TLS != nil || forwarded
}

// WithTrustedHTTPSProxies marks requests carrying a single "X-Forwarded-Proto: https" header
// as HTTPS only when the direct TCP peer IP is explicitly registered in peers.
func WithTrustedHTTPSProxies(next http.Handler, peers map[netip.Addr]struct{}) http.Handler {
	if len(peers) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("X-Forwarded-Proto")
		if r.TLS == nil && len(values) == 1 && strings.EqualFold(strings.TrimSpace(values[0]), "https") {
			if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
				if addr, err := netip.ParseAddr(host); err == nil {
					if _, trusted := peers[addr.Unmap()]; trusted {
						r = r.WithContext(context.WithValue(r.Context(), forwardedHTTPSKey{}, true))
					}
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
