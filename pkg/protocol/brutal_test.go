package protocol

import "testing"

func TestNodeBrutalIndependentToggles(t *testing.T) {
	for _, tc := range []struct {
		raw            string
		protect, first bool
	}{
		{`{}`, true, false},
		{`{"auto_protect":false}`, false, false},
		{`{"first_packet_redundancy":true}`, true, true},
		{`{"auto_protect":false,"first_packet_redundancy":true}`, false, true},
		{`{"auto_protect":true,"first_packet_redundancy":false}`, true, false},
	} {
		cfg := ParseNodeBrutalConfig(tc.raw)
		if cfg.AutoProtectEnabled() != tc.protect || cfg.FirstPacketRedundancyEnabled() != tc.first {
			t.Errorf("%s 解析后自动保护=%v，首包双发=%v", tc.raw, cfg.AutoProtectEnabled(), cfg.FirstPacketRedundancyEnabled())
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
		{`{"rate_configured":false,"total_rate_mbps":200}`, false, 200},
		// F04: rate_configured=true WITHOUT explicit valid total_rate_mbps MUST NOT be treated as confirmed 200!
		{`{"rate_configured":true}`, false, 200},
		{`{"rate_configured":true,"total_rate_mbps":0}`, false, 200},
		{`{"rate_configured":true,"total_rate_mbps":4}`, false, 200},
		// C03: enabled=true or total_rate_mbps=0 without explicit rate must NOT be misclassified as confirmed 200 Mbps!
		{`{"enabled":true}`, false, 200},
		{`{"total_rate_mbps":0}`, false, 200},
		// Saved server configs with valid rate >= 5 Mbps stay configured (including 5 Mbps low tier!).
		{`{"total_rate_mbps":5}`, true, 5},
		{`{"total_rate_mbps":500}`, true, 500},
		{`{"rate_configured":true,"total_rate_mbps":4061}`, true, 4061},
		{`{"rate_configured":true,"total_rate_mbps":5}`, true, 5},
	}
	for _, tc := range cases {
		cfg := ParseNodeBrutalConfig(tc.raw)
		if cfg.RateConfigured != tc.want || cfg.TotalRateMbps != tc.rate {
			t.Errorf("ParseNodeBrutalConfig(%s) => configured=%v rate=%d, want configured=%v rate=%d",
				tc.raw, cfg.RateConfigured, cfg.TotalRateMbps, tc.want, tc.rate)
		}
		if cfg.DefaultEngine != BrutalEngineBrutal {
			t.Errorf("expected unified BrutalEngineBrutal, got %q", cfg.DefaultEngine)
		}
	}

	on := ParseNodeBrutalConfig(`{"first_packet_redundancy":true}`)
	cp := on.Clone()
	*cp.FirstPacketRedundancy = false
	if !on.FirstPacketRedundancyEnabled() {
		t.Fatalf("Clone must not alias FirstPacketRedundancy pointer")
	}
}

func TestPortBrutalRateValidationAndLegacyPreservation(t *testing.T) {
	// R02: 0 (inherit) and 5..20000 (independent) are valid; negative, 1..4, >20000 are rejected.
	for _, valid := range []int{0, 5, 20, 100, 20000} {
		if err := ValidatePortBrutalRate(valid); err != nil {
			t.Errorf("ValidatePortBrutalRate(%d) unexpected err: %v", valid, err)
		}
	}
	for _, invalid := range []int{-5, -1, 1, 2, 3, 4, 20001, 50000} {
		if err := ValidatePortBrutalRate(invalid); err == nil {
			t.Errorf("ValidatePortBrutalRate(%d) = nil, want error", invalid)
		}
	}
	if !IsInvalidLegacyPortRate(3) || IsInvalidLegacyPortRate(0) || IsInvalidLegacyPortRate(5) {
		t.Fatalf("IsInvalidLegacyPortRate boundary mismatch")
	}

	// Legacy DB containing rate_mbps=3 must be preserved (NOT silently normalized to 0/shared pool).
	spec := ParseInboundBrutalSpec([]byte(`{"tcpBrutal":{"enabled":true,"rate_mbps":3}}`))
	if spec.RateMbps != 3 || !IsInvalidLegacyPortRate(spec.RateMbps) {
		t.Fatalf("legacy inbound rate_mbps=3 must stay 3 for safe fallback, got %d", spec.RateMbps)
	}
	cfg := ParseNodeBrutalConfig(`{"rate_configured":true,"total_rate_mbps":100,"custom_ports":[{"id":"c1","enabled":true,"listen_port":2443,"target_addr":"127.0.0.1:22","rate_mbps":3}]}`)
	if len(cfg.CustomPorts) != 1 || cfg.CustomPorts[0].RateMbps != 3 {
		t.Fatalf("legacy custom_port rate_mbps=3 must stay 3 for safe fallback, got %+v", cfg.CustomPorts)
	}
}
