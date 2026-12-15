package checker

import "testing"

func TestFirewalldPortParsing(t *testing.T) {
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

	if IsPortAllowedByFirewall(EnvCheckResult{FirewallBackend: "nftables"}, 443, "tcp") {
		t.Fatal("未知规则不能标为通过")
	}
}
