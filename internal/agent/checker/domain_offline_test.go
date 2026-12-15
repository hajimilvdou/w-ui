package checker

import (
	"net/netip"
	"testing"
)

func TestOfflineTarget(t *testing.T) {
	for _, tc := range []struct {
		host  string
		ips   []string
		level string
	}{
		{"invalid", nil, "unknown"},
		{"a.invalid", []string{"1.2.3.4", "2606:4700::1"}, "danger"},
		{"b.invalid", []string{"1.2.3.4", "::ffff:127.0.0.1"}, "unknown"},
		{"demo.workers.dev", nil, "danger"},
		{"a.cloudfront.net", []string{"1.2.3.4"}, "warn"},
		{"example.org", []string{"1.2.3.4"}, "safe"},
	} {
		var ips []netip.Addr
		for _, v := range tc.ips {
			ips = append(ips, netip.MustParseAddr(v))
		}
		if r := classifyTarget(tc.host, ips); r.RiskLevel != tc.level {
			t.Fatalf("%+v", r)
		}
	}
}
