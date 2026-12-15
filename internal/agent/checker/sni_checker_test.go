package checker

import (
	"context"
	"net/netip"
	"testing"
)

func TestIsCloudflareIP(t *testing.T) {
	cfIPs := []string{
		"104.16.132.229",
		"104.24.10.5",
		"172.67.180.10",
		"162.159.135.42",
		"188.114.96.3",
		"2606:4700:4700::1111",
		"2a06:98c1:3120::1",
	}
	for _, ip := range cfIPs {
		if !IsCloudflareIP(ip) {
			t.Fatalf("expected %s to be detected as Cloudflare IP", ip)
		}
	}

	safeIPs := []string{
		"1.1.1.1", // CF DNS resolver, not CF orange-cloud web proxy ranges
		"13.35.125.10",
		"198.51.100.42",
		"203.0.113.21",
		"2600:9000:21f4::1",
	}
	for _, ip := range safeIPs {
		if IsCloudflareIP(ip) {
			t.Fatalf("expected %s NOT to be flagged as Cloudflare web proxy CIDR", ip)
		}
	}
}

func TestCheckDomainCDNRisk(t *testing.T) {
	ctx := context.Background()
	cf := CheckDomainCDNRisk(ctx, "www.cloudflare.com")
	if !cf.IsCloudflare || cf.RiskLevel != "danger" {
		t.Fatalf("expected www.cloudflare.com to be flagged as CF danger, got %+v", cf)
	}
	workers := CheckDomainCDNRisk(ctx, "demo.workers.dev:443")
	if !workers.IsCloudflare || workers.RiskLevel != "danger" {
		t.Fatalf("expected workers.dev to be flagged as CF danger, got %+v", workers)
	}
	apple := classifyTarget("www.apple.com", []netip.Addr{netip.MustParseAddr("1.2.3.4")})
	if apple.IsCloudflare || apple.RiskLevel != "warn" {
		t.Fatalf("expected www.apple.com to be warn (not CF), got %+v", apple)
	}
}
