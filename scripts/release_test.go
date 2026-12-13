package scripts

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"w-ui/internal/testutil"
)

// --- 仅在临时目录模拟编译和校验，不执行产物、不下载依赖、不运行安装器 ---
func TestOfflineReleaseBuild(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("需要 Bash 执行发布脚本")
	}
	script, err := os.ReadFile("build-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	const mock = `
set -eu
npm() { exit 80; }
sha256sum() {
  if [[ "$FAIL_AT" == checksum && "$1" == -c ]]; then return 83; fi
  command sha256sum "$@"
}
go() (
  if [[ "$1" == -C ]]; then cd "$2"; shift 2; fi
  while [[ $# -gt 1 && "$1" != -o ]]; do shift; done
  [[ "$1" == -o && "$2" == */"${3##*/}-linux-$GOARCH" ]] || exit 81
  if [[ "$FAIL_AT" == agent && "$2" == *w-ui-agent-linux-* ]]; then exit 82; fi
  printf '%s' "$GOARCH" > "$2"
)
source ../scripts/build-release.sh
`
	for _, tc := range []struct {
		name, arches, failAt string
	}{
		{"relative", "amd64 arm64", ""},
		{"stale", "amd64", ""},
		{"partial", "amd64", "agent"},
		{"bad-checksum", "amd64", "checksum"},
		{"missing-web", "amd64", "web"},
		{"empty", "   ", "arches"},
		{"duplicate", "amd64 amd64", "arches"},
		{"wildcard", "*", "arches"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testutil.TempDir(t)
			write := func(name string, data []byte) {
				t.Helper()
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("scripts/build-release.sh", script)
			for _, app := range []string{"probe", "admin", "user"} {
				if tc.failAt == "web" && app == "user" {
					continue
				}
				write("internal/master/webui/dist/"+app+"/index.html", []byte("fixture"))
			}
			out := filepath.Join(root, "artifacts")
			arg := filepath.ToSlash(out)
			if tc.name == "relative" {
				out = filepath.Join(root, "release files")
				arg = "../release files"
			}
			for _, name := range []string{"SHA256SUMS", "w-ui-master-linux-amd64", "w-ui-agent-linux-amd64", "w-ui-agent-linux-old"} {
				write(filepath.Join(filepath.Base(out), name), []byte("prior"))
			}
			// --- 从仓库子目录启动，模拟 go -C 对相对输出路径的影响 ---
			cmd := exec.CommandContext(t.Context(), bash, "--noprofile", "--norc", "-c", mock)
			cmd.Dir = filepath.Join(root, "scripts")
			cmd.Env = append(os.Environ(), "BASH_ENV=", "COMMIT=offline", "VERSION=test", "BUILD_TIME=test",
				"SKIP_WEB=true", "OUT_DIR="+arg, "ARCHES="+tc.arches, "FAIL_AT="+tc.failAt)
			log, err := cmd.CombinedOutput()
			if (err != nil) != (tc.failAt != "") {
				t.Fatalf("发布状态不符 %v\n%s", err, log)
			}
			if tc.failAt == "agent" || tc.failAt == "checksum" {
				code := 82
				if tc.failAt == "checksum" {
					code = 83
				}
				if cmd.ProcessState.ExitCode() != code {
					t.Fatalf("未触发指定的失败路径 %v\n%s", err, log)
				}
			}
			check := func(name, want string) {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(out, name))
				if err != nil || string(data) != want {
					t.Fatalf("%s 内容不符 %q: %v", name, data, err)
				}
			}
			check("w-ui-agent-linux-old", "prior")
			if tc.failAt != "" {
				check("SHA256SUMS", "prior")
				check("w-ui-master-linux-amd64", "prior")
				check("w-ui-agent-linux-amd64", "prior")
			} else {
				var sums strings.Builder
				for _, role := range []string{"master", "agent"} {
					for _, arch := range strings.Fields(tc.arches) {
						name := "w-ui-" + role + "-linux-" + arch
						check(name, arch)
						fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256([]byte(arch)), name)
					}
				}
				check("SHA256SUMS", sums.String())
			}
			entries, err := os.ReadDir(out)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
					t.Errorf("发布后遗留临时文件 %s", entry.Name())
				}
			}
		})
	}
}
