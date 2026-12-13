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
	"w-ui/pkg/protocol"
	"w-ui/pkg/version"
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
	source := protocol.BinaryUpdate{DownloadURL: "https" + "://agent.invalid/update?ref=" + t.Name()}
	for _, sha := range []string{"", "bad"} {
		source.SHA256 = sha
		if _, err := Download(t.Context(), dir, source, time.Second); err == nil || calls != 0 {
			t.Fatal("摘要无效时不应下载")
		}
	}
	source.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(nextBinary)))
	oldVersion := version.Version
	version.Version = "v2.2.10"
	t.Cleanup(func() { version.Version = oldVersion })
	for _, target := range []string{"v2.2.10", "2.2.10+build", "v2.2.9", "dev"} {
		source.TargetVersion = target
		if _, err := Download(t.Context(), dir, source, time.Second); err == nil || calls != 0 {
			t.Fatalf("过期或未知目标 %s 不应触发下载", target)
		}
	}
	source.TargetVersion = ""
	if _, err := Download(t.Context(), dir, source, time.Second); err == nil || strings.Contains(err.Error(), t.Name()) {
		t.Fatalf("下载错误泄露地址 %v", err)
	}
	checkCount(t, dir, 0)
	source.TargetVersion = "v2.2.11-rc.2+build.1"
	b, err := Download(t.Context(), dir, source, time.Second)
	if err != nil || calls != 2 {
		t.Fatalf("下载失败 %v", err)
	}
	checkFile(t, b.Path, nextBinary)
	// --- 模拟版本输出，禁止执行下载文件 ---
	for _, role := range []string{"w-ui-master", "w-ui-agent"} {
		for _, tag := range []string{"v2.2.10", "v2.2.12", "v2.2.11-rc.1+build.1", "v2.2.11-rc.2+build.2", "v2.2.11-rc.2"} {
			if _, err := CheckVersion(role+" "+tag+" (test)", role, b.targetVersion); err == nil {
				t.Fatalf("%s 错误放行 %s", role, tag)
			}
		}
		if _, err := CheckVersion(role+" 2.2.11-rc.2+build.1 (test)", role, b.targetVersion); err != nil {
			t.Fatal(err)
		}
	}
	manual, err := Stage(t.Context(), dir, strings.NewReader(oldBinary), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckVersion("w-ui-master dev (test)", "w-ui-master", manual.targetVersion); err != nil {
		t.Fatal("未指定清单版本的手动上传应继续按角色自检")
	}
}
