package version

import "testing"

func TestReleaseStatus(t *testing.T) {
	for _, tc := range []struct{ current, remote, want string }{
		{"v2.2.14", "v2.2.9", "older"},
		{"v2.2.9", "v2.2.10", "newer"},
		{"v2.2.14", " 2.2.14+build.1 ", "same"},
		{"v2.2.14", "v2.2.14-rc.1", "older"},
		{"2.2.14-rc.1", "v2.2.14", "newer"},
		{"2.2.14-rc.9", "v2.2.14-rc.10", "newer"},
		{"v1.0.0-beta", "1.0.0-beta.1", "newer"},
		{"v1.0.0-beta.11", "1.0.0-beta.rc", "newer"},
		{"v1.0.0-rc", "1.0.0-rc", "same"},
		{"v1.0.0", "20000000000000000000000.0.0", "newer"},
		{"dev", "v2.2.13", "unknown"},
		{"v2.2.13", "v2.02.14", "unknown"},
		{"v2.2.13", "v2.2.14-rc.01", "unknown"},
		{"v2.2.13", "", "unknown"},
	} {
		if got := ReleaseStatus(tc.current, tc.remote); got != tc.want {
			t.Errorf("%s -> %s = %s，预期 %s", tc.current, tc.remote, got, tc.want)
		}
	}
}
