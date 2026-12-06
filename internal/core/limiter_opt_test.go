package core

import (
	"net"
	"testing"

	"w-ui/pkg/protocol"
)

func TestKickUserInboundsSelectiveAndNormalizeIP(t *testing.T) {
	tracker := NewTrafficTracker()
	enf := NewPolicyEnforcer(tracker)

	enf.SyncUsers([]protocol.UserPolicy{
		{
			UserID:         7,
			Username:       "bob",
			UUID:           "uuid-bob",
			MaxConnections: 10,
			MaxOnlineIPs:   5,
			Enabled:        true,
		},
	}, nil)

	// Open session on inbound 101 (kept) and inbound 102 (revoked).
	c1a, c1b := net.Pipe()
	defer c1b.Close()
	m1, err := enf.WrapConn(c1a, "uuid-bob", 101, "198.51.100.10:40001", false)
	if err != nil {
		t.Fatalf("wrap conn 101: %v", err)
	}
	defer m1.Close()

	c2a, c2b := net.Pipe()
	defer c2b.Close()
	m2, err := enf.WrapConn(c2a, "uuid-bob", 102, "198.51.100.10:40002", false)
	if err != nil {
		t.Fatalf("wrap conn 102: %v", err)
	}
	defer m2.Close()

	// Also open a session handle directly on inbound 102 to test lazy SessionHandle.Done() cancellation.
	sess101, err := enf.AcquireSession("uuid-bob", 101, "198.51.100.10:40003", false, nil)
	if err != nil {
		t.Fatalf("acquire 101: %v", err)
	}
	defer sess101.Release()

	sess102, err := enf.AcquireSession("uuid-bob", 102, "198.51.100.10:40004", false, nil)
	if err != nil {
		t.Fatalf("acquire 102: %v", err)
	}
	defer sess102.Release()

	done102 := sess102.Done()
	select {
	case <-done102:
		t.Fatal("expected sess102 Done() to be open before kick")
	default:
	}

	gotUUID := enf.KickUserInbounds(7, map[uint]struct{}{102: {}})
	if gotUUID != "uuid-bob" {
		t.Fatalf("expected uuid-bob, got %q", gotUUID)
	}

	// Inbound 102 session handle must be canceled, while inbound 101 must stay alive.
	select {
	case <-done102:
	default:
		t.Fatal("expected sess102 Done() to be closed after selective kick")
	}
	if sess101.Err() != nil {
		t.Fatalf("expected sess101 to remain alive, got err=%v", sess101.Err())
	}

	// m2 (inbound 102) must be closed, while m1 (inbound 101) remains usable.
	doneWrite := make(chan error, 1)
	go func() {
		_, wErr := c1b.Write([]byte("ping"))
		doneWrite <- wErr
	}()
	buf := make([]byte, 4)
	if _, err := m1.Read(buf); err != nil || string(buf) != "ping" {
		t.Fatalf("expected m1 on inbound 101 to remain alive, got %q err=%v", string(buf), err)
	}
	if wErr := <-doneWrite; wErr != nil {
		t.Fatalf("write to m1 failed: %v", wErr)
	}
	if _, err := m2.Write([]byte("x")); err == nil {
		t.Fatal("expected m2 on kicked inbound 102 to be closed")
	}

	// Verify normalizeIP handles IPv4, IPv4-with-port, bracketed IPv6, and IPv4-mapped IPv6 cleanly.
	cases := map[string]string{
		"203.0.113.5:12345":         "203.0.113.5",
		"203.0.113.5":               "203.0.113.5",
		"[2001:db8::1]:443":         "2001:db8::1",
		"[::ffff:192.0.2.8]:8080":   "192.0.2.8",
		"::ffff:192.0.2.9":          "192.0.2.9",
	}
	for in, want := range cases {
		if got := normalizeIP(in); got != want {
			t.Errorf("normalizeIP(%q) = %q, want %q", in, got, want)
		}
	}
}
