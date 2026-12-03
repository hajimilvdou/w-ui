package memlimit

import "testing"

func TestComputeLimit(t *testing.T) {
	cases := []struct {
		name  string
		total int64
		want  int64
	}{
		{"unknown", 0, 64 * MiB},
		{"vps_256mb", 256 * MiB, 40 * MiB},
		{"vps_320mb", 320 * MiB, 40 * MiB},
		{"vps_384mb", 384 * MiB, 64 * MiB},
		{"vps_512mb", 512 * MiB, 64 * MiB},
		{"vps_1gb", 1024 * MiB, 256 * MiB},
		{"vps_2gb", 2048 * MiB, 512 * MiB},
		{"vps_8gb_clamped", 8192 * MiB, 512 * MiB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ComputeLimit(tc.total); got != tc.want {
				t.Fatalf("ComputeLimit(%d) = %d, want %d", tc.total, got, tc.want)
			}
		})
	}
}

func TestComputeGCPercent(t *testing.T) {
	if got := ComputeGCPercent(256 * MiB); got != 30 {
		t.Fatalf("256MiB GOGC = %d, want 30", got)
	}
	if got := ComputeGCPercent(512 * MiB); got != 45 {
		t.Fatalf("512MiB GOGC = %d, want 45", got)
	}
	if got := ComputeGCPercent(1024 * MiB); got != 80 {
		t.Fatalf("1GiB GOGC = %d, want 80", got)
	}
}
