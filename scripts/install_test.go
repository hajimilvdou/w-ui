package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"w-ui/internal/testutil"
)

// --- 只运行安装方式选择函数。不给测试脚本任何安装、端口探测或服务管理命令 ---
func TestOfflineFirstInstallProfiles(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("需要 POSIX sh")
	}
	data, err := os.ReadFile("install-master.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), "choose_first_install() {")
	fn, _, end := strings.Cut(body, "\n}")
	if !ok || !end {
		t.Fatal("未找到首次安装选择")
	}
	script := "set -eu\nLISTEN_ADDR=:12345; DATA_DIR=.; STANDALONE=true; custom_install=false\nchoose_first_install() {" + fn + "\n}\nchoose_first_install\necho \"$STANDALONE/$custom_install\""
	for input, want := range map[string]string{"\n": "true/false", "1\n": "true/false", "2\n": "false/false", "3\n": "true/true", "x\n": "", "": ""} {
		cmd := exec.CommandContext(t.Context(), sh, "-c", script)
		cmd.Stdin = strings.NewReader(input)
		result, err := cmd.Output()
		if (err == nil) != (want != "") || !strings.HasSuffix(strings.TrimSpace(string(result)), want) {
			t.Errorf("输入 %q，结果 %s，错误 %v", input, result, err)
		}
	}
}

// --- 只抽取参数检查及文件写入函数，禁止执行安装、联网和服务管理步骤 ---
func TestOfflineInstallBootstrap(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("需要 POSIX sh")
	}
	script := string(installAgentScript)
	_, part, ok := strings.Cut(script, "case \"$MASTER_URL\" in")
	body, _, end := strings.Cut(part, "# --- BEGIN shared upgrade ---")
	if !ok || !end || !strings.Contains(body, "write_install_token() (") {
		t.Fatal("缺少安装文件处理函数")
	}
	_, service, ok := strings.Cut(script, "  unset INSTALL_TOKEN")
	if !ok || !strings.Contains(service, "--bootstrap-token") || strings.Contains(service, "$INSTALL_TOKEN") || strings.Contains(service, "${INSTALL_TOKEN}") || strings.Contains(service, "--token ") {
		t.Fatal("服务定义或启动提示仍包含明文凭据")
	}
	dir := testutil.TempDir(t)
	run := func(master string, wantOK bool) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), sh, "-c", "set -eu\nDATA_DIR=$(pwd)\ncase \"$MASTER_URL\" in"+body+"\nwrite_install_token")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=", "MASTER_URL="+master, "INSTALL_TOKEN="+t.Name())
		output, err := cmd.CombinedOutput()
		if (err == nil) != wantOK || strings.Contains(string(output), t.Name()) {
			t.Fatalf("令牌文件写入结果异常: %v", err)
		}
	}
	run("panel.invalid\ninvalid", false)
	run("ws"+"://[::1]/ws/agent", true)
	path := filepath.Join(dir, "w-ui-install.token")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != t.Name()+"\n" {
		t.Fatal("安装凭据写入失败")
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("令牌权限异常")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal("安装目录遗留临时文件")
	}
	if !strings.Contains(script, "sudo env WUI_INSTALL_TOKEN=") || !strings.Contains(script, "写在 | 后面") {
		t.Fatal("非 root 提示未说明管道 sudo 的正确位置")
	}
}
