package client

import (
	"bytes"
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
	var head [4]byte
	if _, err := io.ReadFull(resp.Body, head[:]); err != nil || !bytes.Equal(head[:], []byte{0x7f, 'E', 'L', 'F'}) {
		_ = f.Close()
		_ = os.Remove(newPath)
		return "", "", fmt.Errorf("invalid ELF binary header")
	}
	_, _ = h.Write(head[:])
	_, _ = f.Write(head[:])
	if _, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 128<<20)); err != nil {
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

	// Backup current binary before atomic rename.
	if in, berr := os.Open(ep); berr == nil {
		if bout, cerr := os.OpenFile(ep+".bak", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755); cerr == nil {
			_, _ = io.Copy(bout, in)
			_ = bout.Close()
		}
		_ = in.Close()
	}

	if err := os.Chmod(newPath, 0o755); err != nil {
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
