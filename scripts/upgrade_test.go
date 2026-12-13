package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"w-ui/internal/testutil"
)

// --- 两份脚本需要独立分发，发布前校验生成内容和源文件一致 ---
func sharedUpgrade(t *testing.T) string {
	t.Helper()
	block := func(s string) string {
		t.Helper()
		_, rest, ok := strings.Cut(s, "# --- BEGIN shared upgrade ---")
		body, _, end := strings.Cut(rest, "# --- END shared upgrade ---")
		if !ok || !end || body == "" {
			t.Fatal("缺少升级逻辑")
		}
		return body
	}
	source, err := os.ReadFile("install-master.sh")
	if err != nil {
		t.Fatal(err)
	}
	body := block(string(source))
	if block(string(installAgentScript)) != body {
		t.Fatal("请运行 go generate ./scripts 同步安装器")
	}
	return body
}

// --- 只提取函数。服务管理和二进制自检全部替换为模拟返回，所有目标都在临时目录内 ---
func TestOfflineInstallUpgrade(t *testing.T) {
	body, _, ok := strings.Cut(sharedUpgrade(t), "ensure_downloader() {")
	if !ok {
		t.Fatal("未找到下载步骤边界")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("需要 POSIX sh")
	}
	body = strings.NewReplacer("systemctl ", "fake_systemd ", "rc-service ", "fake_openrc ", "rc-update ", "fake_enable ",
		`"$candidate" --version`, "fake_version", `"$candidate" --help`, "fake_help").Replace(body)
	const fixture = `
APP=w-ui-master
INSTALL_BIN=./program
UNIT=./service
DATA_DIR=.
if [ "$INIT" = openrc ]; then APP=w-ui-agent; INSTALL_TOKEN=$APP; fi
restore_selinux() { :; }
sleep() { :; }
fake_help() { echo -bootstrap-token; }
fake_version() {
  if [ "$FAIL" = role ]; then echo "other test"; else echo "$APP test"; fi
}
fake_enable() { [ "$FAIL" != enable ]; }
fake_systemd() {
  case "$1" in
    is-active)
      if [ "$START_ATTEMPTED" = no ]; then
        [ "$FAIL" != inactive ]
      else
        [ "$FAIL" != crash ] || [ "$(cat "$INSTALL_BIN")" = old ]
      fi ;;
    enable) fake_enable ;;
    daemon-reload) [ "$FAIL" != reload ] || [ "$(cat "$UNIT")" = old ] ;;
    restart|stop|start)
      printf '%s %s %s\n' "$1" "$(cat "$INSTALL_BIN")" "$(cat "$UNIT")" >> actions
      if [ "$FAIL" = rollback ]; then return 1; fi
      if [ "$1" = restart ] && [ "$(cat "$INSTALL_BIN")" = new ]; then
        [ "$FAIL" != restart ] && [ "$FAIL" != inactive ]
      fi ;;
    *) exit 80 ;;
  esac
}
fake_openrc() {
  if [ "$2" = status ]; then fake_systemd is-active; else fake_systemd "$2"; fi
}
begin_upgrade
printf new > "$BIN_STAGE/next"
activate_binary
if [ "$INIT" = openrc ]; then
  TOKEN_STAGE="$(mktemp -d "./pending.XXXXXXXX")"
  save_previous ./w-ui-install.token "$TOKEN_STAGE"
  TOKEN_CHANGED=yes
  printf new > ./w-ui-install.token
fi
if [ "$FAIL" = probe ]; then
  SERVICE_TOUCHED=yes
  service_action stop
  exit 72
fi
printf new > "$UNIT_STAGE/next"
activate_service
`
	for _, tc := range []struct{ init, fail, want string }{
		{"systemd", "none", "restart new new"},
		{"openrc", "none", "restart new new"},
		{"systemd", "role", ""},
		{"systemd", "reload", ""},
		{"systemd", "restart", "restart new new\nrestart old old"},
		{"systemd", "rollback", "restart new new\nrestart old old"},
		{"openrc", "restart", "restart new new\nrestart old old"},
		{"systemd", "probe", "stop new old\nrestart old old"},
		{"systemd", "crash", "restart new new\nrestart old old"},
		{"openrc", "inactive", "restart new new\nstop new new"},
		{"systemd", "enable", "restart new new\nrestart old old"},
	} {
		t.Run(tc.init+"/"+tc.fail, func(t *testing.T) {
			dir := testutil.TempDir(t)
			paths := []string{"program", "service", "actions"}
			if tc.init == "openrc" {
				paths = append(paths, "w-ui-install.token")
			}
			for _, path := range paths {
				var data []byte
				if path != "actions" {
					data = []byte("old")
				}
				if err := os.WriteFile(filepath.Join(dir, path), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
			cmd.Stdin = strings.NewReader(body + fixture)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "ENV=", "BASH_ENV=", "INIT="+tc.init, "FAIL="+tc.fail)
			out, err := cmd.CombinedOutput()
			if (err == nil) != (tc.fail == "none") {
				t.Fatalf("退出状态不符 %v %s", err, out)
			}
			want := "old"
			if tc.fail == "none" {
				want = "new"
			}
			for _, name := range paths {
				value := want
				if name == "actions" {
					value = tc.want
				}
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || strings.TrimSpace(string(data)) != value {
					t.Fatalf("%s 得到 %q，预期 %q: %v %s", name, data, value, err, out)
				}
			}
			if tc.fail == "rollback" {
				if !strings.Contains(string(out), "恢复未完成") {
					t.Fatal("旧服务恢复失败后没有提示人工检查")
				}
				return
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != len(paths) {
				t.Fatalf("遗留暂存文件 %v %v", files, err)
			}
		})
	}
}
