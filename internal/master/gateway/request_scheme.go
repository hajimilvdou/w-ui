package gateway

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type forwardedRequestKey struct{}

type forwardedRequest struct {
	https  bool
	client netip.Addr
}

func requestPeer(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, _ := netip.ParseAddr(strings.Trim(host, "[]"))
	return addr.Unmap()
}

// RequestIsHTTPS reports whether r arrived over native TLS or via a registered trusted HTTPS reverse proxy.
func RequestIsHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	meta, _ := r.Context().Value(forwardedRequestKey{}).(forwardedRequest)
	return r.TLS != nil || meta.https
}

// RequestClientIP returns the trusted client IP and whether a registered reverse proxy failed to supply
// a verifiable client address (so callers can apply conservative shared-bucket rate limiting).
func RequestClientIP(r *http.Request) (ip string, missingProxyClient bool) {
	if r == nil {
		return "", false
	}
	peer := requestPeer(r)
	fallback := r.RemoteAddr
	if peer.IsValid() {
		fallback = peer.String()
	}
	if meta, ok := r.Context().Value(forwardedRequestKey{}).(forwardedRequest); ok {
		if meta.client.IsValid() {
			return meta.client.String(), false
		}
		return fallback, true
	}
	return fallback, false
}

// WithTrustedHTTPSProxies trusts X-Forwarded-Proto and X-Forwarded-For only when the direct TCP peer IP
// is explicitly registered in peers.
func WithTrustedHTTPSProxies(next http.Handler, peers map[netip.Addr]struct{}) http.Handler {
	if len(peers) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, trusted := peers[requestPeer(r)]; trusted {
			proto := r.Header.Values("X-Forwarded-Proto")
			meta := forwardedRequest{
				https:  len(proto) == 1 && strings.EqualFold(strings.TrimSpace(proto[0]), "https"),
				client: forwardedClient(r.Header.Values("X-Forwarded-For"), peers),
			}
			r = r.WithContext(context.WithValue(r.Context(), forwardedRequestKey{}, meta))
		}
		next.ServeHTTP(w, r)
	})
}

func forwardedClient(headers []string, peers map[netip.Addr]struct{}) netip.Addr {
	for i := len(headers) - 1; i >= 0; i-- {
		items := strings.Split(headers[i], ",")
		for j := len(items) - 1; j >= 0; j-- {
			addr, err := netip.ParseAddr(strings.TrimSpace(items[j]))
			if err != nil {
				return netip.Addr{}
			}
			addr = addr.Unmap()
			if _, trusted := peers[addr]; !trusted {
				return addr
			}
		}
	}
	return netip.Addr{}
}
