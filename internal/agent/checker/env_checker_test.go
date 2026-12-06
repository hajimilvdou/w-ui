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
	if len(calls) != 4 || !strings.Contains(calls[2], "list chain inet w_ui_fw input") || !strings.Contains(calls[3], "udp dport 24443 accept") {
		t.Fatalf("unexpected nft calls: %+v", calls)
	}

	// Second call when rule already exists in chain must skip nft add rule
	calls = nil
	alreadyRunner := func(_ context.Context, name string, args ...string) (string, error) {
		cmd := name + " " + strings.Join(args, " ")
		calls = append(calls, cmd)
		if strings.Contains(cmd, "list chain") {
			return "table inet w_ui_fw {\n\tchain input {\n\t\tudp dport 24443 accept\n\t}\n}\n", nil
		}
		return "", nil
	}
	backend, out, err := OpenFirewallPort(context.Background(), nftEnv, 24443, "udp", alreadyRunner)
	if err != nil || backend != "nftables" || out != "already allowed" {
		t.Fatalf("expected idempotent nftables skip, got backend=%s out=%q err=%v", backend, out, err)
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 nft calls (no add rule), got %+v", calls)
	}
}
