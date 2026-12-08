package firewall

import (
	"errors"
	"strings"
	"testing"
)

func TestParsePortRangeAndNftablesScript(t *testing.T) {
	s, e, err := ParsePortRange("20000-29999")
	if err != nil || s != 20000 || e != 29999 {
		t.Fatalf("unexpected parse result: %d-%d err=%v", s, e, err)
	}
	if _, _, err := ParsePortRange("30000-20000"); err == nil {
		t.Fatal("expected error for reversed range")
	}

	script := BuildNftablesScript([]HopRule{
		{StartPort: 20000, EndPort: 29999, ListenPort: 443, EnableIPv6: true},
	})
	if !strings.Contains(script, "meta nfproto ipv4 udp dport 20000-29999 redirect to :443") ||
		!strings.Contains(script, "meta nfproto ipv6 udp dport 20000-29999 redirect to :443") {
		t.Fatalf("unexpected nftables script:\n%s", script)
	}

	// Verify Sync selects nftables when available and falls back to iptables cleanly.
	var capturedStdin string
	mgr := &Manager{
		lookPath: func(file string) (string, error) {
			if file == "nft" {
				return "/usr/sbin/nft", nil
			}
			return "", errors.New("not found")
		},
		runCmd: func(stdin string, name string, args ...string) (string, error) {
			if stdin != "" {
				capturedStdin = stdin
			}
			return "", nil
		},
	}
	backend, err := mgr.Sync([]HopRule{{StartPort: 20000, EndPort: 29999, ListenPort: 443}})
	if err != nil || backend != "nftables" || !strings.Contains(capturedStdin, "w_ui_hy2") {
		t.Fatalf("expected nftables sync success, got backend=%s err=%v", backend, err)
	}
}

func TestSyncPropagatesIP6TablesFailure(t *testing.T) {
	mgr := NewManagerWithExec(
		func(file string) (string, error) {
			if file == "iptables" || file == "ip6tables" {
				return "/usr/sbin/" + file, nil
			}
			return "", errors.New("not found")
		},
		func(stdin string, name string, args ...string) (string, error) {
			if name == "ip6tables" && len(args) > 0 && strings.Contains(strings.Join(args, " "), "REDIRECT") {
				return "ip6tables nat module unavailable", errors.New("exit status 1")
			}
			return "", nil
		},
	)
	backend, err := mgr.Sync([]HopRule{{
		StartPort:  20000,
		EndPort:    29999,
		ListenPort: 8443,
		EnableIPv6: true,
	}})
	if err == nil || backend != "iptables" || !strings.Contains(err.Error(), "ip6tables") {
		t.Fatalf("expected ip6tables error propagated, got backend=%q err=%v", backend, err)
	}
}
