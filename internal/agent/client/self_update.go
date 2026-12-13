package client

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"w-ui/internal/update"
)

func performAgentSelfUpdate(ctx context.Context, downloadURL, expectedSHA string) (newVer, execPath string, err error) {
	ep, err := os.Executable()
	if err != nil {
		return "", "", fmt.Errorf("resolve executable: %w", err)
	}
	if rp, err := filepath.EvalSymlinks(ep); err == nil {
		ep = rp
	}

	candidate, err := update.Download(ctx, filepath.Dir(ep), downloadURL, expectedSHA, 90*time.Second)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.Remove(candidate.Path) }()
	version, err := candidate.Probe(ctx, "w-ui-agent")
	if err != nil {
		return "", "", err
	}
	if err := candidate.Install(ctx, ep); err != nil {
		return "", "", fmt.Errorf("替换节点程序失败: %w", err)
	}
	return version, ep, nil
}
