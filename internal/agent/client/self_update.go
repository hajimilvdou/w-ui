package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"w-ui/pkg/protocol"
	"w-ui/pkg/sysenv"
)

func performAgentSelfUpdate(ctx context.Context, downloadURL, expectedSHA string) (newVer, execPath string, err error) {
	expectedSHA, err = protocol.RequireSHA256(expectedSHA)
	if err != nil {
		return "", "", err
	}
	if !strings.HasPrefix(downloadURL, "https://") && !strings.HasPrefix(downloadURL, "http://") {
		return "", "", fmt.Errorf("download_url must start with http:// or https://")
	}
	ep, err := os.Executable()
	if err != nil {
		return "", "", fmt.Errorf("resolve executable: %w", err)
	}
	if rp, err := filepath.EvalSymlinks(ep); err == nil {
		ep = rp
	}
	newPath := ep + ".new"
	_ = os.Remove(newPath)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", "", err
	}
	hc := &http.Client{Timeout: 90 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("download agent binary: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(newPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	if err := protocol.CopyUpdateBinary(io.MultiWriter(f, h), resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(newPath)
		return "", "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(newPath)
		return "", "", err
	}

	actualSHA := hex.EncodeToString(h.Sum(nil))
	if expectedSHA != "" && !strings.EqualFold(expectedSHA, actualSHA) {
		_ = os.Remove(newPath)
		return "", "", fmt.Errorf("sha256 mismatch: expected %s got %s", expectedSHA, actualSHA)
	}

	sysenv.RestoreSELinuxContext(newPath)
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, newPath, "--version").CombinedOutput()
	if err != nil || !strings.Contains(strings.ToLower(string(out)), "w-ui-agent") {
		_ = os.Remove(newPath)
		return "", "", fmt.Errorf("new agent --version self-check failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	// Backup current binary atomically before renaming the replacement into place.
	if err := sysenv.CopyFileAtomic(ep, ep+".bak", 0o755); err != nil {
		_ = os.Remove(newPath)
		return "", "", fmt.Errorf("备份当前 Agent 失败: %w", err)
	}

	if err := os.Chmod(newPath, 0o755); err != nil {
		_ = os.Remove(newPath)
		return "", "", err
	}
	// --- 替换前仍可取消，替换成功后由主循环负责重启 ---
	if err := ctx.Err(); err != nil {
		_ = os.Remove(newPath)
		return "", "", err
	}
	if err := os.Rename(newPath, ep); err != nil {
		_ = os.Remove(newPath)
		return "", "", err
	}
	sysenv.RestoreSELinuxContext(ep)
	return strings.TrimSpace(string(out)), ep, nil
}
