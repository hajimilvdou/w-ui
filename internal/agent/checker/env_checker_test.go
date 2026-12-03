package checker

import (
	"context"
	"strings"
	"testing"
)

func TestFirewalldPortParsingAndMultiBackendOpen(t *testing.T) {
	tcp, udp := parseFirewalldPortList("80/tcp 443/tcp 20000-20010/udp 8443/tcp")
	if len(tcp) != 3 || len(udp) != 1 || udp[0].Start != 20000 || udp[0].End != 20010 {
		t.Fatalf("unexpected firewalld parse result: tcp=%+v udp=%+v", tcp, udp)
	}
	env := EnvCheckResult{
		FirewalldActive:     true,
		FirewallActive:      true,
		FirewallBackend:     "firewalld",
		FirewalldAllowedTCP: tcp,
		FirewalldAllowedUDP: udp,
	}
	if !IsPortAllowedByFirewall(env, 443, "tcp") || !IsPortAllowedByFirewall(env, 20005, "udp") {
		t.Fatalf("expected allowed ports to pass firewalld check")
	}
	if IsPortAllowedByFirewall(env, 24443, "tcp") {
		t.Fatalf("expected closed port 24443/tcp to be rejected")
	}

	var calls []string
	mockRunner := func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return "success", nil
	}

	backend, _, err := OpenFirewallPort(context.Background(), env, 24443, "tcp", mockRunner)
	if err != nil || backend != "firewalld" {
		t.Fatalf("expected firewalld backend success, got backend=%s err=%v", backend, err)
	}
	if len(calls) != 2 || !strings.Contains(calls[0], "--add-port=24443/tcp") || !strings.Contains(calls[1], "--reload") {
		t.Fatalf("unexpected firewalld calls: %+v", calls)
	}

	// Test nftables fallback when neither UFW nor firewalld is active
	calls = nil
	nftEnv := EnvCheckResult{HasNFT: true, FirewallBackend: "nftables"}
	backend, _, err = OpenFirewallPort(context.Background(), nftEnv, 24443, "udp", mockRunner)
	if err != nil || backend != "nftables" {
		t.Fatalf("expected nftables backend, got backend=%s err=%v", backend, err)
	}
	if len(calls) != 3 || !strings.Contains(calls[2], "udp dport 24443 accept") {
		t.Fatalf("unexpected nft calls: %+v", calls)
	}
}
