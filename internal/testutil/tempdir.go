// Package testutil 提供离线测试共用的临时资源管理。
package testutil

import (
	"errors"
	"os"
	"runtime"
	"testing"
	"time"
)

// TempDir 在 Windows 上为暂未释放的文件留出一次重试机会，最终清理由 testing 负责。
func TempDir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Cleanup(func() {
			if err := os.RemoveAll(dir); errors.Is(err, os.ErrExist) {
				time.Sleep(30 * time.Millisecond)
			}
		})
	}
	return dir
}
