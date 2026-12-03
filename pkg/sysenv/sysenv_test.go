package sysenv

import (
	"os"
	"strings"
	"testing"
)

func TestEnsureSystemPath(t *testing.T) {
	orig := os.Getenv("PATH")
	defer func() { _ = os.Setenv("PATH", orig) }()

	_ = os.Setenv("PATH", "/usr/bin:/bin")
	got := EnsureSystemPath()
	for _, want := range []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/sbin", "/usr/bin", "/bin"} {
		if !strings.Contains(":"+got+":", ":"+want+":") {
			t.Fatalf("EnsureSystemPath() = %q, missing %q", got, want)
		}
	}
	// Ensure no duplicates when called again
	got2 := EnsureSystemPath()
	if got2 != got {
		t.Fatalf("EnsureSystemPath() not idempotent: %q vs %q", got, got2)
	}
}
