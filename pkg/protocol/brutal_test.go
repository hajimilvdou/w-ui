package protocol

import "testing"

func TestNodeBrutalIndependentToggles(t *testing.T) {
	for _, tc := range []struct {
		raw                 string
		protect, redundancy bool
	}{
		{`{}`, true, true},
		{`{"auto_protect":false}`, false, true},
		{`{"skyline_redundancy":false}`, true, false},
		{`{"auto_protect":true,"skyline_redundancy":false}`, true, false},
		{`{"skyline_redundancy":true,"auto_protect":false}`, false, true},
	} {
		cfg := ParseNodeBrutalConfig(tc.raw)
		if *cfg.AutoProtect != tc.protect || *cfg.SkylineRedundancy != tc.redundancy {
			t.Errorf("%s 解析后自动保护=%v，冗余=%v", tc.raw, *cfg.AutoProtect, *cfg.SkylineRedundancy)
		}
	}
}

func TestNodeBrutalRateConfiguredInference(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
		rate int
	}{
		{"", false, 200},
		{"{}", false, 200},
		{"null", false, 200},
		{`{"auto_protect":false}`, false, 200},
		{`{"default_engine":"skyline","rate_configured":false,"total_rate_mbps":200}`, false, 200},
		// Legacy saved server configs without rate_configured flag must stay configured (no second setup).
		{`{"total_rate_mbps":500}`, true, 500},
		{`{"enabled":true}`, true, 200},
		{`{"rate_configured":true,"total_rate_mbps":4061}`, true, 4061},
	}
	for _, tc := range cases {
		cfg := ParseNodeBrutalConfig(tc.raw)
		if cfg.RateConfigured != tc.want || cfg.TotalRateMbps != tc.rate {
			t.Errorf("ParseNodeBrutalConfig(%s) => configured=%v rate=%d, want configured=%v rate=%d",
				tc.raw, cfg.RateConfigured, cfg.TotalRateMbps, tc.want, tc.rate)
		}
	}
}
