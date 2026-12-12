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
