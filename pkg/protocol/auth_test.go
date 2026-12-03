package protocol

import (
	"strconv"
	"testing"
	"time"
)

func TestHandshakeSignAndVerify(t *testing.T) {
	now := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	secret := "super-secret-node-key-12345"
	ts := now.Unix()
	sig := SignHandshake(7, ts, secret)

	if err := VerifyHandshake(7, strconv.FormatInt(ts, 10), sig, secret, now.Add(15*time.Second)); err != nil {
		t.Fatalf("expected valid signature within skew, got: %v", err)
	}

	// Expired timestamp outside ±60s replay window must be rejected.
	if err := VerifyHandshake(7, strconv.FormatInt(ts, 10), sig, secret, now.Add(90*time.Second)); err != ErrInvalidTimestamp {
		t.Fatalf("expected ErrInvalidTimestamp, got: %v", err)
	}

	// Wrong node ID or tampered signature must be rejected.
	if err := VerifyHandshake(8, strconv.FormatInt(ts, 10), sig, secret, now); err != ErrInvalidSignature {
		t.Fatalf("expected ErrInvalidSignature for wrong nodeID, got: %v", err)
	}
	if err := VerifyHandshake(7, strconv.FormatInt(ts, 10), sig+"00", secret, now); err != ErrInvalidSignature {
		t.Fatalf("expected ErrInvalidSignature for tampered sig, got: %v", err)
	}
}

func TestGenerateSecureToken(t *testing.T) {
	t1, err := GenerateSecureToken(16)
	if err != nil {
		t.Fatalf("GenerateSecureToken failed: %v", err)
	}
	t2, err := GenerateSecureToken(16)
	if err != nil {
		t.Fatalf("GenerateSecureToken failed: %v", err)
	}
	if len(t1) != 32 || len(t2) != 32 {
		t.Fatalf("expected 32-char tokens, got %d and %d", len(t1), len(t2))
	}
	if t1 == t2 {
		t.Fatal("expected distinct cryptographic tokens")
	}
}
