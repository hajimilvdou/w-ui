package sysenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCopyFileAtomicSuccessAndMode(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "w-ui-agent")
	dst := filepath.Join(dir, "w-ui-agent.bak")
	want := []byte("ELF-test-binary-payload-v229")
	if err := os.WriteFile(src, want, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := CopyFileAtomic(src, dst, 0o755); err != nil {
		t.Fatalf("CopyFileAtomic failed: %v", err)
	}

	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("dst content mismatch: got %q want %q", got, want)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("stat dst: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("expected mode 0755, got %#o", info.Mode().Perm())
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".wui-update-") {
			t.Fatalf("unexpected leftover temp file: %s", e.Name())
		}
	}
}

func TestCopyFileAtomicMissingSourcePreservesExistingDest(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "existing.bak")
	original := []byte("keep-previous-backup")
	if err := os.WriteFile(dst, original, 0o755); err != nil {
		t.Fatal(err)
	}

	err := CopyFileAtomic(filepath.Join(dir, "does-not-exist"), dst, 0o755)
	if err == nil {
		t.Fatal("expected error for missing source file")
	}

	got, readErr := os.ReadFile(dst)
	if readErr != nil {
		t.Fatalf("read existing dst: %v", readErr)
	}
	if string(got) != string(original) {
		t.Fatalf("existing dst was corrupted: got %q want %q", got, original)
	}
}

func TestCopyFileAtomicReadOnlyDirPreservesExistingDest(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores read-only directory permissions")
	}
	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "src.bin")
	if err := os.WriteFile(src, []byte("new-version"), 0o755); err != nil {
		t.Fatal(err)
	}

	dstDir := filepath.Join(t.TempDir(), "ro")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dstDir, "agent.bak")
	original := []byte("previous-good-backup")
	if err := os.WriteFile(dst, original, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dstDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dstDir, 0o755) })

	if err := CopyFileAtomic(src, dst, 0o755); err == nil {
		t.Fatal("expected CopyFileAtomic to fail in read-only directory")
	}

	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst after failed copy: %v", err)
	}
	if string(got) != string(original) {
		t.Fatalf("existing backup altered on failure: got %q want %q", got, original)
	}
}
