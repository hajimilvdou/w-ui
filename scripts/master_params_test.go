package scripts

import (
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"

	"w-ui/internal/testutil"
)

// --- 只取参数处理部分。服务、系统监听查询和防火墙均不接触宿主机 ---
func TestOfflineMasterParams(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("需要 POSIX sh")
	}
	src, err := os.ReadFile("install-master.sh")
	if err != nil {
		t.Fatal(err)
	}
	params, _, ok := strings.Cut(sharedUpgrade(t), "service_active() {")
	_, rest, begin := strings.Cut(string(src), "# --- END shared upgrade ---")
	body, _, end := strings.Cut(rest, "APP=w-ui-master")
	if !ok || !begin || !end || !strings.Contains(body, "normalize_data_dir\nLISTEN_ADDR=") {
		t.Fatal("缺少安装参数检查")
	}
	body = strings.NewReplacer("firewall-cmd", "fake_firewall", "ufw", "fake_ufw", " ss ", " fake_ss ", " netstat ", " fake_netstat ").Replace(body)
	const fixture = `
DATA_DIR=state
LISTEN_ADDR=:12889
ENABLE_TLS=false
HTTPS_ADDR=:443
HTTP_ADDR=:80
PWD=/opt/panel
fake_ss() {
  echo 'LISTEN 0 4096 *:12889 *:* users:(("w-ui-master",pid=12,fd=1))'
  echo 'LISTEN 0 4096 [::]:443 [::]:* users:(("w-ui-master",pid=12,fd=2))'
  echo 'LISTEN 0 4096 *:80 *:* users:(("other",pid=11,fd=3))'
  echo 'LISTEN 0 4096 *:8443 *:* users:(("w-ui-master",pid=12,fd=4))'
}
fake_netstat() { echo 'tcp6 0 0 :::12889 :::* LISTEN 12/w-ui-master'; }
fake_firewall() { return 1; }
fake_ufw() {
  if [ "$1" = status ]; then echo 'Status: active'; else echo "$*" >&3; fi
}
exec 3>&1
`
	const run = `
[ "$DATA_DIR" = /opt/panel/state ] || exit 2
configure_firewall
`
	for _, tc := range []struct {
		name, setup, want, reject string
		invalid                   bool
	}{
		{"defaults", "", "allow 12889/tcp", "", false},
		{"tls", "ENABLE_TLS=true", "allow 443/tcp", "allow 80/tcp", false},
		{"custom-https", "ENABLE_TLS=true; HTTPS_ADDR=8443; HTTP_ADDR=:443", "allow 8443/tcp", "allow 443/tcp", false},
		{"ipv6", "LISTEN_ADDR='[::]:00443'", "allow 443/tcp", "", false},
		{"ipv4", "LISTEN_ADDR=" + net.IPv4zero.String() + ":12889", "allow 12889/tcp", "", false},
		{"loopback", "LISTEN_ADDR=" + net.IPv4(127, 0, 0, 1).String() + ":12889", "跳过全局放行", "allow ", false},
		{"loopback6", "LISTEN_ADDR='[::1]:12889'", "跳过全局放行", "allow ", false},
		{"hostname", "LISTEN_ADDR=localhost:65535", "跳过全局放行", "allow ", false},
		{"netstat", "unset -f fake_ss", "allow 12889/tcp", "", false},
		{"no-list", "fake_ss() { return 1; }", "无法获取监听信息", "allow ", false},
		{"port-prefix", "LISTEN_ADDR=:1288", "未确认主控监听", "allow ", false},
		{"firewalld", "fake_firewall() { echo \"$*\" >&3; }", "--permanent --add-port=12889/tcp", "--reload", false},
		{"partial", "fake_firewall() { [ \"$1\" != --permanent ]; }", "未能完整放行", "allowed", false},
		{"ufw-failure", "fake_ufw() { [ \"$1\" = status ] && echo 'Status: active'; }", "未能完整放行", "allowed", false},
		{"zero", "LISTEN_ADDR=:0", "--listen", "allow ", true},
		{"overflow", "ENABLE_TLS=true; HTTPS_ADDR=:65536", "--https-addr", "allow ", true},
		{"negative", "ENABLE_TLS=true; HTTP_ADDR=:-1", "--http-addr", "allow ", true},
		{"missing-port", "LISTEN_ADDR=localhost", "--listen", "allow ", true},
		{"unbracketed", "LISTEN_ADDR=::1:80", "--listen", "allow ", true},
		{"extra-args", "LISTEN_ADDR=':12 --standalone :80'", "--listen", "allow ", true},
		{"line-break", "LISTEN_ADDR='host\n:80'", "--listen", "allow ", true},
		{"expansion", "LISTEN_ADDR='$(false):80'", "--listen", "allow ", true},
		{"empty-dir", "DATA_DIR=''", "数据目录", "allow ", true},
		{"unsafe-dir", "DATA_DIR='state%h'", "数据目录", "allow ", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
			cmd.Dir = testutil.TempDir(t)
			cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
			cmd.Stdin = strings.NewReader(params + fixture + tc.setup + "\n" + body + run)
			out, err := cmd.CombinedOutput()
			got := string(out)
			if (err != nil) != tc.invalid || !strings.Contains(got, tc.want) || tc.reject != "" && strings.Contains(got, tc.reject) {
				t.Fatalf("结果异常 %v\n%s", err, got)
			}
		})
	}
}
