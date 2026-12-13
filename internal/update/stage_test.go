package update

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"w-ui/internal/testutil"
)

func TestPrivateStage(t *testing.T) {
	dir := testutil.TempDir(t)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(nextBinary)))
	for _, tc := range []struct{ payload, expected string }{
		{"not ELF", ""}, {nextBinary, strings.Repeat("0", 64)}, {"", ""},
	} {
		if _, err := Stage(t.Context(), dir, strings.NewReader(tc.payload), tc.expected); err == nil {
			t.Fatal("错误文件校验通过")
		}
		checkCount(t, dir, 0)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Stage(ctx, dir, strings.NewReader(nextBinary), ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	checkCount(t, dir, 0)
	first, err := Stage(t.Context(), dir, strings.NewReader(nextBinary), strings.ToUpper(digest))
	if err != nil || first.SHA256 != digest {
		t.Fatalf("摘要错误 %v", err)
	}
	second, err := Stage(t.Context(), dir, strings.NewReader(oldBinary), "")
	if err != nil || first.Path == second.Path {
		t.Fatalf("暂存文件冲突 %v", err)
	}
	checkFile(t, first.Path, nextBinary)
	checkFile(t, second.Path, oldBinary)
	if info, err := os.Stat(first.Path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0177 != 0 {
		t.Fatal("暂存文件权限异常")
	}
	checkCount(t, dir, 2)
}

// --- 内存传输替代真实网络。失败消息不能包含临时地址或凭据 ---
type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOfflineDownload(t *testing.T) {
	dir := testutil.TempDir(t)
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	calls := 0
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return nil, errors.New(r.URL.String())
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(nextBinary))}, nil
	})
	url := "https" + "://agent.invalid/update?ref=" + t.Name()
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(nextBinary)))
	for _, sha := range []string{"", "bad"} {
		if _, err := Download(t.Context(), dir, url, sha, time.Second); err == nil || calls != 0 {
			t.Fatal("摘要无效时不应下载")
		}
	}
	if _, err := Download(t.Context(), dir, url, digest, time.Second); err == nil || strings.Contains(err.Error(), t.Name()) {
		t.Fatalf("下载错误泄露地址 %v", err)
	}
	checkCount(t, dir, 0)
	b, err := Download(t.Context(), dir, url, digest, time.Second)
	if err != nil || calls != 2 {
		t.Fatalf("下载失败 %v", err)
	}
	checkFile(t, b.Path, nextBinary)
}
