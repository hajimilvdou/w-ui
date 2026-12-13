package brutal

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"syscall"
	"testing"
)

// --- 只记录尝试顺序，测试不打开任何端口 ---
func TestOfflineEntryFallback(t *testing.T) {
	v4 := netip.IPv4Unspecified().String()
	for _, tc := range []struct {
		network, host string
		cause         error
		want          []string
	}{
		{"tcp6", "::", syscall.EAFNOSUPPORT, []string{"tcp6"}},
		{"tcp6", "", syscall.EADDRNOTAVAIL, []string{"tcp6"}},
		{"tcp", "::", syscall.EADDRINUSE, []string{"tcp"}},
		{"tcp", "::1", syscall.EAFNOSUPPORT, []string{"tcp"}},
		{"", v4, syscall.EADDRINUSE, []string{"tcp4"}},
		{"", "::", syscall.EAFNOSUPPORT, []string{"tcp", "tcp4"}},
		{"tcp", "", syscall.EADDRNOTAVAIL, []string{"tcp", "tcp4"}},
	} {
		var calls []string
		_, err := listenTCP(tc.network, tc.host, 443, func(network, addr string) (net.Listener, error) {
			calls = append(calls, network)
			if network == "tcp4" && addr != net.JoinHostPort(v4, "443") {
				t.Errorf("回退地址错误 %q", addr)
			}
			return nil, &net.OpError{Op: "listen", Net: network, Err: tc.cause}
		})
		if !errors.Is(err, tc.cause) || !slices.Equal(calls, tc.want) {
			t.Errorf("%q %q 监听顺序 %v，错误 %v", tc.network, tc.host, calls, err)
		}
	}
}
