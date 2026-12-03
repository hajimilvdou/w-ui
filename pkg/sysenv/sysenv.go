package sysenv

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

var standardSystemDirs = []string{
	"/usr/local/sbin",
	"/usr/local/bin",
	"/usr/sbin",
	"/usr/bin",
	"/sbin",
	"/bin",
}

// EnsureSystemPath guarantees standard Linux admin/system directories (including /sbin,
// /usr/sbin, and /usr/local/bin) are present in PATH so subprocess calls (sysctl, tc, ip,
// iptables, nft, ufw, firewall-cmd, modprobe, mkswap, swapon, dkms, brutalctl, ssctl)
// never fail on Debian/RHEL/Alpine/minimal systemd environments with stripped PATH.
func EnsureSystemPath() string {
	cur := os.Getenv("PATH")
	parts := strings.Split(cur, ":")
	seen := make(map[string]bool, len(parts)+len(standardSystemDirs))
	out := make([]string, 0, len(parts)+len(standardSystemDirs))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, d := range standardSystemDirs {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	joined := strings.Join(out, ":")
	if joined != cur {
		_ = os.Setenv("PATH", joined)
	}
	return joined
}

// RestoreSELinuxContext best-effort fixes SELinux file labels (e.g., on Rocky/Alma/RHEL/Fedora
// with SELinux Enforcing) after installing or atomically replacing a binary or service asset.
func RestoreSELinuxContext(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if rp, err := exec.LookPath("restorecon"); err == nil {
		if exec.CommandContext(ctx, rp, "-F", path).Run() == nil {
			return
		}
	}
	if cp, err := exec.LookPath("chcon"); err == nil {
		_ = exec.CommandContext(ctx, cp, "-t", "bin_t", path).Run()
	}
}
