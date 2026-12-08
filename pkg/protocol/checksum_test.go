package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"
)

type syntheticELFReader struct {
	remaining int64
	sentHead  bool
}

func (r *syntheticELFReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	n := len(p)
	if int64(n) > r.remaining {
		n = int(r.remaining)
	}
	clear(p[:n])
	if !r.sentHead {
		head := [4]byte{0x7f, 'E', 'L', 'F'}
		copied := copy(p[:n], head[:])
		if copied == 4 {
			r.sentHead = true
		} else {
			// Handle tiny reads < 4 bytes cleanly if ever used.
			r.sentHead = true
		}
	}
	r.remaining -= int64(n)
	return n, nil
}

func TestCopyUpdateBinaryBoundsAndELFValidation(t *testing.T) {
	// 1. Reject short input (< 4 bytes).
	if err := CopyUpdateBinary(io.Discard, bytes.NewReader([]byte{0x7f, 'E'})); err == nil {
		t.Fatal("expected error for truncated header")
	}

	// 2. Reject non-ELF header.
	if err := CopyUpdateBinary(io.Discard, bytes.NewReader([]byte("NOPE1234"))); err == nil || !strings.Contains(err.Error(), "ELF") {
		t.Fatalf("expected ELF validation error, got %v", err)
	}

	// 3. Accept normal small ELF binary and preserve exact content.
	payload := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("valid-binary-body")...)
	var out bytes.Buffer
	if err := CopyUpdateBinary(&out, bytes.NewReader(payload)); err != nil {
		t.Fatalf("CopyUpdateBinary valid payload failed: %v", err)
	}
	if !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("copied payload mismatch")
	}

	// 4. Accept exact MaxUpdateBinaryBytes (128 MiB) without truncating SHA-256.
	h := sha256.New()
	if err := CopyUpdateBinary(h, &syntheticELFReader{remaining: MaxUpdateBinaryBytes}); err != nil {
		t.Fatalf("expected exact 128 MiB ELF to succeed, got %v", err)
	}
	if len(hex.EncodeToString(h.Sum(nil))) != 64 {
		t.Fatal("expected valid sha256 sum")
	}

	// 5. Reject MaxUpdateBinaryBytes + 1 byte (128 MiB + 1).
	err := CopyUpdateBinary(io.Discard, &syntheticELFReader{remaining: MaxUpdateBinaryBytes + 1})
	if err == nil || !strings.Contains(err.Error(), "128 MiB") {
		t.Fatalf("expected 128 MiB limit error, got %v", err)
	}
}
