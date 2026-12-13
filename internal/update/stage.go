// Package update 提供主控和远端节点共用的更新包校验及替换流程。
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"w-ui/pkg/protocol"
	"w-ui/pkg/version"
)

// Binary 是通过文件格式、大小和摘要校验的候选文件。调用方负责清理或接管 Path。
type Binary struct {
	Path          string
	SHA256        string
	rollback      bool
	targetVersion string
}

// Download 要求远端包提供独立摘要。错误消息不包含带临时凭据的地址。
func Download(ctx context.Context, dir string, source protocol.BinaryUpdate, timeout time.Duration) (Binary, error) {
	// --- 确认后进程可能已重启或升级，下载前按当前程序版本复核 ---
	if source.TargetVersion != "" && version.ReleaseStatus(version.Version, source.TargetVersion) != "newer" {
		return Binary{}, errors.New("目标版本不高于当前版本或无法比较，请重新检查更新")
	}
	expected, err := protocol.RequireSHA256(source.SHA256)
	if err != nil {
		return Binary{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source.DownloadURL, nil)
	if err != nil || req.URL.Hostname() == "" || (req.URL.Scheme != "https" && req.URL.Scheme != "http") {
		return Binary{}, errors.New("更新包下载地址无效")
	}
	req.Header.Set("User-Agent", "w-ui-updater/"+version.Version)
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Binary{}, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return Binary{}, errors.New("下载更新包超时")
		}
		return Binary{}, errors.New("下载更新包失败，请检查地址和网络")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Binary{}, fmt.Errorf("更新包下载返回 HTTP %d", resp.StatusCode)
	}
	b, err := Stage(ctx, dir, resp.Body, expected)
	if err != nil {
		return Binary{}, err
	}
	b.targetVersion = source.TargetVersion
	return b, nil
}

// Stage 在目标目录独占创建临时文件，单次读取完成限长、ELF 校验和摘要计算。
func Stage(ctx context.Context, dir string, src io.Reader, expected string) (Binary, error) {
	if err := ctx.Err(); err != nil {
		return Binary{}, err
	}
	f, err := os.CreateTemp(dir, ".wui-stage-*")
	if err != nil {
		return Binary{}, fmt.Errorf("创建更新临时文件失败: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	digest := sha256.New()
	if err := protocol.CopyUpdateBinary(io.MultiWriter(f, digest), src); err != nil {
		return Binary{}, err
	}
	actual := hex.EncodeToString(digest.Sum(nil))
	if expected != "" && !strings.EqualFold(expected, actual) {
		return Binary{}, errors.New("更新包 SHA-256 校验失败")
	}
	if err := ctx.Err(); err != nil {
		return Binary{}, err
	}
	if err := f.Sync(); err != nil {
		return Binary{}, err
	}
	if err := f.Close(); err != nil {
		return Binary{}, err
	}
	keep = true
	return Binary{Path: f.Name(), SHA256: actual}, nil
}

// StageRollback 固定备份副本，后续自检和替换始终使用同一份文件。
func StageRollback(ctx context.Context, execPath string) (Binary, error) {
	path := execPath + ".bak"
	if err := regularFile(path); err != nil {
		return Binary{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return Binary{}, err
	}
	defer func() { _ = f.Close() }()
	b, err := Stage(ctx, filepath.Dir(execPath), f, "")
	b.rollback = true
	return b, err
}
