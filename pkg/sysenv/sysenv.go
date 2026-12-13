package sysenv

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

// CopyFileAtomic 安全发布一份同目录暂存的文件副本。
func CopyFileAtomic(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return publishFile(in, dst, mode)
}

// WriteFileAtomic 在目标目录中写完并同步临时文件，再替换旧文件。
func WriteFileAtomic(dst string, data []byte, mode os.FileMode) error {
	return publishFile(bytes.NewReader(data), dst, mode)
}

func publishFile(in io.Reader, dst string, mode os.FileMode) error {
	out, err := os.CreateTemp(filepath.Dir(dst), ".wui-update-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer func() { _ = os.Remove(tmp) }()
	defer func() { _ = out.Close() }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Chmod(mode); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
