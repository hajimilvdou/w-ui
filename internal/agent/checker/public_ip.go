package checker

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// PublicIPInfo holds auto-detected global IPv4, IPv6, and optional ISO country code for a VPS.
type PublicIPInfo struct {
	IPv4        string
	IPv6        string
	CountryCode string
}

// DetectCountryCode performs a lightweight 2s ISO-3166 alpha-2 country lookup for AUTO region assignment.
func DetectCountryCode(ctx context.Context) string {
	c, cancel := context.WithTimeout(ctx, 2200*time.Millisecond)
	defer cancel()
	cli := &http.Client{Timeout: 2 * time.Second}
	for _, endpoint := range []string{"https://ipinfo.io/country", "https://ifconfig.co/country-iso"} {
		req, err := http.NewRequestWithContext(c, http.MethodGet, endpoint, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", "curl/8.0")
		resp, err := cli.Do(req)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 32))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			continue
		}
		s := strings.ToUpper(strings.TrimSpace(string(b)))
		if len(s) == 2 && s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'A' && s[1] <= 'Z' {
			return s
		}
	}
	return ""
}

var (
	cgnatPrefix     = netip.MustParsePrefix("100.64.0.0/10")
	benchmarkPrefix = netip.MustParsePrefix("198.18.0.0/15")
)

func isPublicRoutableAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() {
		return false
	}
	if addr.Is4() && (cgnatPrefix.Contains(addr) || benchmarkPrefix.Contains(addr)) {
		return false
	}
	return true
}

func isVirtualOrTunnelIface(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, p := range []string{"lo", "docker", "veth", "br-", "virbr", "tun", "tap", "wg", "warp", "tailscale", "zt", "cni", "flannel", "cali", "podman"} {
		if lower == p || strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// DetectPublicIPs inspects global non-private local NIC interfaces first and falls back to
// fast 2.5s external IPv4/IPv6 echo checks (for NAT cloud VPSes such as AWS/GCP/Alibaba).
func DetectPublicIPs(ctx context.Context) PublicIPInfo {
	var info PublicIPInfo

	// 1. Inspect local global unicast NIC addresses on UP non-tunnel interfaces first (zero network latency).
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagPointToPoint != 0 {
				continue
			}
			if isVirtualOrTunnelIface(iface.Name) {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok || ipNet.IP == nil {
					continue
				}
				addr, ok := netip.AddrFromSlice(ipNet.IP)
				if !ok {
					continue
				}
				addr = addr.Unmap()
				if !isPublicRoutableAddr(addr) {
					continue
				}
				if addr.Is4() && info.IPv4 == "" {
					info.IPv4 = addr.String()
				} else if addr.Is6() && info.IPv6 == "" {
					info.IPv6 = addr.String()
				}
			}
		}
	}

	// 2. Fallback for NAT cloud VPSes where public IP is mapped externally.
	c, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	done := make(chan struct{}, 2)
	if info.IPv4 == "" {
		go func() {
			info.IPv4 = fetchEchoIP(c, "tcp4", "https://api4.ipify.org")
			done <- struct{}{}
		}()
	} else {
		done <- struct{}{}
	}
	if info.IPv6 == "" {
		go func() {
			info.IPv6 = fetchEchoIP(c, "tcp6", "https://api6.ipify.org")
			done <- struct{}{}
		}()
	} else {
		done <- struct{}{}
	}
	<-done
	<-done

	return info
}

func fetchEchoIP(ctx context.Context, network, endpoint string) string {
	d := &net.Dialer{Timeout: 2 * time.Second}
	tr := &http.Transport{
		DialContext: func(c context.Context, _, addr string) (net.Conn, error) {
			return d.DialContext(c, network, addr)
		},
	}
	defer tr.CloseIdleConnections()
	cli := &http.Client{Transport: tr, Timeout: 2200 * time.Millisecond}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ""
	}
	resp, err := cli.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
	s := strings.TrimSpace(string(b))
	if addr, err := netip.ParseAddr(s); err == nil && isPublicRoutableAddr(addr) {
		return addr.Unmap().String()
	}
	return ""
}
