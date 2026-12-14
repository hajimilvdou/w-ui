package protocol

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestRegistrationReplyIdentity(t *testing.T) {
	want := RegisterResponse{NodeID: 7, NodeSecret: t.Name()}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	prefix := strings.TrimSuffix(string(raw), "}")
	var got RegisterResponse
	if err := ReadRegistration(strings.NewReader(prefix+`,"future":{"node_id":2}}`), &got); err != nil || got != want {
		t.Fatal("扩展字段不应影响注册凭据")
	}
	for _, field := range []string{`"node_id":8`, `"NODE_ID":null`, `"node_\u0073ecret":null`, `"NODE_SECRET":""`} {
		body := prefix + "," + field + "}"
		if err := ReadRegistration(strings.NewReader(body), &got); err == nil || strings.Contains(err.Error(), want.NodeSecret) || got != want {
			t.Error("重复字段未被拒绝、回显凭据或污染已有结果")
		}
	}
	// --- 第一段完整但随后读盘或传输失败，仍不能提交凭据 ---
	interrupted := io.MultiReader(strings.NewReader(string(raw)), iotest.ErrReader(io.ErrUnexpectedEOF))
	got = RegisterResponse{}
	if err := ReadRegistration(interrupted, &got); !errors.Is(err, io.ErrUnexpectedEOF) || got != (RegisterResponse{}) {
		t.Fatal("读取中断时提前接受了注册回复")
	}
}

func TestHandshakeSignAndVerify(t *testing.T) {
	now := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	secret := t.Name()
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
