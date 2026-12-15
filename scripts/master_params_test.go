package scripts

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"w-ui/internal/testutil"
)

func loadMasterParamsBody(t *testing.T) string {
	t.Helper()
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
	body = strings.NewReplacer(
		"firewall-cmd", "fake_firewall",
		"ufw", "fake_ufw",
		" ss ", " fake_ss ",
		" netstat ", " fake_netstat ",
		" nft ", " fake_nft ",
		" iptables ", " fake_iptables ",
		" ip6tables ", " fake_ip6tables ",
		" iptables-save ", " fake_iptables_save ",
		" ip6tables-save ", " fake_ip6tables_save ",
		" netfilter-persistent ", " fake_netfilter_persistent ",
	).Replace(body)
	return params + "\n" + body
}

// --- 只取参数处理部分。服务、系统监听查询和防火墙均不接触宿主机 ---
func TestOfflineMasterParams(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("需要 POSIX sh")
	}
	body := loadMasterParamsBody(t)
	const fixture = `
DATA_DIR=state
LISTEN_ADDR=:12889
ENABLE_TLS=false
HTTPS_ADDR=:443
HTTP_ADDR=:80
PWD=/opt/panel
SYSTEMD_UNIT_PATH=/nonexistent/systemd.unit
OPENRC_UNIT_PATH=/nonexistent/openrc.unit
NFT_CONF_PATHS=/nonexistent/nftables.conf
IPTABLES_V4_PATHS=/nonexistent/rules.v4
IPTABLES_V6_PATHS=/nonexistent/rules.v6
NFTABLES_SERVICE_ACTIVE=no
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
			cmd.Stdin = strings.NewReader(fixture + tc.setup + "\n" + body + run)
			out, err := cmd.CombinedOutput()
			got := string(out)
			if (err != nil) != tc.invalid || !strings.Contains(got, tc.want) || tc.reject != "" && strings.Contains(got, tc.reject) {
				t.Fatalf("结果异常 %v\n%s", err, got)
			}
		})
	}
}

// --- 验证首次安装默认随机端口、已有端口避让、以及升级保留既有监听端口 ---
func TestOfflineMasterPortSelection(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("需要 POSIX sh")
	}
	body := loadMasterParamsBody(t)
	runCase := func(t *testing.T, dir, setup string) string {
		t.Helper()
		script := `
DATA_DIR=./state
PWD=/opt/panel
LISTEN_ADDR=""
LISTEN_EXPLICIT=false
ENABLE_TLS=false
HTTPS_ADDR=:443
HTTP_ADDR=:80
SYSTEMD_UNIT_PATH=./missing.service
OPENRC_UNIT_PATH=./missing.openrc
fake_ss() { echo 'LISTEN 0 4096 *:22 *:*'; }
` + setup + "\n" + body + "\nprintf 'PORT=%s\\n' \"$LISTEN_ADDR\"\n"
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("端口解析失败: %v\n%s", err, out)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if port, ok := strings.CutPrefix(strings.TrimSpace(line), "PORT="); ok {
				return port
			}
		}
		t.Fatalf("未输出 PORT= 行:\n%s", out)
		return ""
	}

	t.Run("fresh-random-port", func(t *testing.T) {
		dir := testutil.TempDir(t)
		got := runCase(t, dir, "")
		if !strings.HasPrefix(got, ":") {
			t.Fatalf("首次安装应为通配随机端口，实际: %q", got)
		}
		n, err := strconv.Atoi(strings.TrimPrefix(got, ":"))
		if err != nil || n < 10000 || n >= 32000 {
			t.Fatalf("首次安装随机端口超出安全区间 [10000,31999]: %q", got)
		}
	})

	t.Run("preserve-systemd-port-on-upgrade", func(t *testing.T) {
		dir := testutil.TempDir(t)
		unit := "[Service]\nExecStart=/usr/local/bin/w-ui-master --data-dir /var/lib/w-ui --listen :24831 --standalone\n"
		if err := os.WriteFile(filepath.Join(dir, "w-ui-master.service"), []byte(unit), 0644); err != nil {
			t.Fatal(err)
		}
		got := runCase(t, dir, "SYSTEMD_UNIT_PATH=./w-ui-master.service")
		if got != ":24831" {
			t.Fatalf("升级未保留已有 systemd 监听端口: got=%q want=:24831", got)
		}
	})

	t.Run("preserve-openrc-port-on-upgrade", func(t *testing.T) {
		dir := testutil.TempDir(t)
		unit := "#!/sbin/openrc-run\ncommand=\"/usr/local/bin/w-ui-master\"\ncommand_args=\"--data-dir /var/lib/w-ui --listen :29876 --standalone\"\n"
		if err := os.WriteFile(filepath.Join(dir, "w-ui-master.openrc"), []byte(unit), 0755); err != nil {
			t.Fatal(err)
		}
		got := runCase(t, dir, "OPENRC_UNIT_PATH=./w-ui-master.openrc")
		if got != ":29876" {
			t.Fatalf("升级未保留已有 OpenRC 监听端口: got=%q want=:29876", got)
		}
	})

	t.Run("preserve-legacy-port-when-db-exists", func(t *testing.T) {
		dir := testutil.TempDir(t)
		if err := os.MkdirAll(filepath.Join(dir, "state"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state", "w-ui.db"), []byte("db"), 0600); err != nil {
			t.Fatal(err)
		}
		got := runCase(t, dir, "")
		if got != ":12889" {
			t.Fatalf("已有旧库但无服务单元时应回退保留 :12889，实际: %q", got)
		}
		busy := runCase(t, dir, "fake_ss() { echo 'LISTEN 0 4096 *:12889 *:*'; }")
		if busy == ":12889" || busy == "" {
			t.Fatalf("旧库回退选到了已占用端口 %q", busy)
		}
	})

	t.Run("explicit-random-overrides-existing-unit", func(t *testing.T) {
		dir := testutil.TempDir(t)
		unit := "[Service]\nExecStart=/usr/local/bin/w-ui-master --data-dir /var/lib/w-ui --listen :12889\n"
		if err := os.WriteFile(filepath.Join(dir, "w-ui-master.service"), []byte(unit), 0644); err != nil {
			t.Fatal(err)
		}
		got := runCase(t, dir, "SYSTEMD_UNIT_PATH=./w-ui-master.service\nLISTEN_ADDR=RANDOM\nLISTEN_EXPLICIT=true")
		n, err := strconv.Atoi(strings.TrimPrefix(got, ":"))
		if err != nil || n < 10000 || n >= 32000 {
			t.Fatalf("显式 --listen random 应生成区间内随机端口: %q", got)
		}
	})

	t.Run("explicit-port-overrides-existing-unit", func(t *testing.T) {
		dir := testutil.TempDir(t)
		unit := "[Service]\nExecStart=/usr/local/bin/w-ui-master --data-dir /var/lib/w-ui --listen :24831\n"
		if err := os.WriteFile(filepath.Join(dir, "w-ui-master.service"), []byte(unit), 0644); err != nil {
			t.Fatal(err)
		}
		got := runCase(t, dir, "SYSTEMD_UNIT_PATH=./w-ui-master.service\nLISTEN_ADDR=19000\nLISTEN_EXPLICIT=true")
		if got != ":19000" {
			t.Fatalf("显式 --listen 未覆盖已有端口: got=%q want=:19000", got)
		}
	})
}

// --- 验证首次安装默认开启本机一体模式 (--standalone)，升级保留原设置，并支持显式覆盖 ---
func TestOfflineMasterStandaloneDefault(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("需要 POSIX sh")
	}
	body := loadMasterParamsBody(t)
	runCase := func(t *testing.T, dir, setup string) string {
		t.Helper()
		script := `
DATA_DIR=./state
PWD=/opt/panel
LISTEN_ADDR=:24831
LISTEN_EXPLICIT=true
STANDALONE=""
STANDALONE_EXPLICIT=false
ENABLE_TLS=false
HTTPS_ADDR=:443
HTTP_ADDR=:80
SYSTEMD_UNIT_PATH=./missing.service
OPENRC_UNIT_PATH=./missing.openrc
fake_ss() { echo 'LISTEN 0 4096 *:22 *:*'; }
` + setup + "\n" + body + "\nprintf 'SA=%s\\n' \"$STANDALONE\"\n"
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("standalone 解析失败: %v\n%s", err, out)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if sa, ok := strings.CutPrefix(strings.TrimSpace(line), "SA="); ok {
				return sa
			}
		}
		t.Fatalf("未输出 SA= 行:\n%s", out)
		return ""
	}

	t.Run("fresh-defaults-standalone-true", func(t *testing.T) {
		if got := runCase(t, testutil.TempDir(t), ""); got != "true" {
			t.Fatalf("首次安装应默认开启 standalone，实际: %q", got)
		}
	})

	t.Run("upgrade-preserves-systemd-standalone-true", func(t *testing.T) {
		dir := testutil.TempDir(t)
		unit := "[Service]\nExecStart=/usr/local/bin/w-ui-master --data-dir /var/lib/w-ui --listen :24831 --standalone\n"
		if err := os.WriteFile(filepath.Join(dir, "w-ui-master.service"), []byte(unit), 0644); err != nil {
			t.Fatal(err)
		}
		if got := runCase(t, dir, "SYSTEMD_UNIT_PATH=./w-ui-master.service"); got != "true" {
			t.Fatalf("升级未保留已有 --standalone: got=%q", got)
		}
	})

	t.Run("upgrade-preserves-systemd-standalone-false", func(t *testing.T) {
		dir := testutil.TempDir(t)
		unit := "[Service]\nExecStart=/usr/local/bin/w-ui-master --data-dir /var/lib/w-ui --listen :24831\n"
		if err := os.WriteFile(filepath.Join(dir, "w-ui-master.service"), []byte(unit), 0644); err != nil {
			t.Fatal(err)
		}
		if got := runCase(t, dir, "SYSTEMD_UNIT_PATH=./w-ui-master.service"); got != "false" {
			t.Fatalf("升级未保留已有纯主控模式: got=%q", got)
		}
	})

	t.Run("upgrade-preserves-openrc-standalone-true", func(t *testing.T) {
		dir := testutil.TempDir(t)
		unit := "#!/sbin/openrc-run\ncommand=\"/usr/local/bin/w-ui-master\"\ncommand_args=\"--data-dir /var/lib/w-ui --listen :29876 --standalone\"\n"
		if err := os.WriteFile(filepath.Join(dir, "w-ui-master.openrc"), []byte(unit), 0755); err != nil {
			t.Fatal(err)
		}
		if got := runCase(t, dir, "OPENRC_UNIT_PATH=./w-ui-master.openrc"); got != "true" {
			t.Fatalf("升级未保留 OpenRC --standalone: got=%q", got)
		}
	})

	t.Run("explicit-no-standalone-overrides-existing-unit", func(t *testing.T) {
		dir := testutil.TempDir(t)
		unit := "[Service]\nExecStart=/usr/local/bin/w-ui-master --data-dir /var/lib/w-ui --listen :24831 --standalone\n"
		if err := os.WriteFile(filepath.Join(dir, "w-ui-master.service"), []byte(unit), 0644); err != nil {
			t.Fatal(err)
		}
		if got := runCase(t, dir, "SYSTEMD_UNIT_PATH=./w-ui-master.service\nSTANDALONE=false\nSTANDALONE_EXPLICIT=true"); got != "false" {
			t.Fatalf("显式 --no-standalone 未覆盖已有设置: got=%q", got)
		}
	})

	t.Run("explicit-standalone-overrides-master-only-unit", func(t *testing.T) {
		dir := testutil.TempDir(t)
		unit := "[Service]\nExecStart=/usr/local/bin/w-ui-master --data-dir /var/lib/w-ui --listen :24831\n"
		if err := os.WriteFile(filepath.Join(dir, "w-ui-master.service"), []byte(unit), 0644); err != nil {
			t.Fatal(err)
		}
		if got := runCase(t, dir, "SYSTEMD_UNIT_PATH=./w-ui-master.service\nSTANDALONE=true\nSTANDALONE_EXPLICIT=true"); got != "true" {
			t.Fatalf("显式 --standalone 未覆盖已有设置: got=%q", got)
		}
	})

	t.Run("existing-db-without-unit-stays-conservative-false", func(t *testing.T) {
		dir := testutil.TempDir(t)
		if err := os.MkdirAll(filepath.Join(dir, "state"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state", "w-ui.db"), []byte("db"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := runCase(t, dir, ""); got != "false" {
			t.Fatalf("已有旧库但无服务单元时应保守保持 false: got=%q", got)
		}
	})
}

// --- 验证原生 nftables / iptables / ip6tables 的识别、精准开口、不干扰已有规则与持久化 ---
func TestOfflineMasterNativeFirewall(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("需要 POSIX sh")
	}
	body := loadMasterParamsBody(t)

	baseFixture := `
DATA_DIR=./state
PWD=/opt/panel
LISTEN_ADDR=:24831
LISTEN_EXPLICIT=true
ENABLE_TLS=false
HTTPS_ADDR=:443
HTTP_ADDR=:80
SYSTEMD_UNIT_PATH=./missing.service
OPENRC_UNIT_PATH=./missing.openrc
NFT_CONF_PATHS=./nftables.conf
IPTABLES_V4_PATHS=./rules.v4
IPTABLES_V6_PATHS=./rules.v6
NFTABLES_SERVICE_ACTIVE=no
fake_ss() {
  echo 'LISTEN 0 4096 [::]:24831 [::]:* users:(("w-ui-master",pid=42,fd=5))'
}
fake_firewall() { return 1; }
fake_ufw() {
  if [ "$1" = status ]; then echo 'Status: inactive'; else return 1; fi
}
exec 3>&1
`
	runTail := `
configure_firewall
printf 'NOTES<<%s>>\nPORTS<<%s>>\n' "$FW_NOTES" "$FW_TARGET_PORTS"
`

	t.Run("nftables-policy-drop-and-persist", func(t *testing.T) {
		dir := testutil.TempDir(t)
		nftConf := `#!/usr/sbin/nft -f
flush ruleset

table inet filter {
	chain input {
		type filter hook input priority filter; policy drop;
		iif "lo" accept
		ip saddr 1.2.3.4 drop
		tcp dport 22 accept
	}
}
`
		confPath := filepath.Join(dir, "nftables.conf")
		if err := os.WriteFile(confPath, []byte(nftConf), 0644); err != nil {
			t.Fatal(err)
		}
		setup := `
NFTABLES_SERVICE_ACTIVE=yes
fake_nft() {
  if [ "$1" = -a ] && [ "$2" = list ]; then
    cat <<'NFT'
table inet filter {
	chain input { # handle 1
		type filter hook input priority filter; policy drop;
		iif "lo" accept # handle 2
		ip saddr 1.2.3.4 drop # handle 3
		tcp dport 22 accept # handle 4
	}
}
NFT
    return 0
  fi
  if [ "$1" = -c ] && [ "$2" = -f ]; then
    echo "NFT_CHECK $3" >&3
    return 0
  fi
  echo "NFT_CMD $*" >&3
  return 0
}
`
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(baseFixture + setup + body + runTail)
		out, err := cmd.CombinedOutput()
		got := string(out)
		if err != nil {
			t.Fatalf("执行失败: %v\n%s", err, got)
		}
		if !strings.Contains(got, `NFT_CMD add rule inet filter input tcp dport 24831 accept comment "w-ui-master"`) {
			t.Fatalf("未按预期追加 nftables 放行规则:\n%s", got)
		}
		if !strings.Contains(got, "NFT_CHECK ") || !strings.Contains(got, "已写入 ./nftables.conf") || !strings.Contains(got, "PORTS<<24831/tcp>>") {
			t.Fatalf("缺少 nft -c 校验或持久化/端口摘要:\n%s", got)
		}
		persisted, err := os.ReadFile(confPath)
		if err != nil {
			t.Fatal(err)
		}
		pStr := string(persisted)
		banIdx := strings.Index(pStr, "ip saddr 1.2.3.4 drop")
		allowIdx := strings.Index(pStr, `tcp dport 24831 accept comment "w-ui-master"`)
		if banIdx < 0 || allowIdx < 0 || allowIdx < banIdx {
			t.Fatalf("持久化规则位置错误（不得越过已有黑名单）:\n%s", pStr)
		}
	})

	t.Run("nftables-catchall-reject-insert-before-handle", func(t *testing.T) {
		dir := testutil.TempDir(t)
		nftConf := `table inet filter {
	chain input {
		type filter hook input priority 0; policy accept;
		iifname "lo" accept
		ip saddr 9.9.9.9 drop
		tcp dport 2483 accept
		counter packets 5 bytes 300 reject with icmpx type admin-prohibited
	}
}
`
		confPath := filepath.Join(dir, "nftables.conf")
		if err := os.WriteFile(confPath, []byte(nftConf), 0644); err != nil {
			t.Fatal(err)
		}
		setup := `
NFTABLES_SERVICE_ACTIVE=yes
fake_nft() {
  if [ "$1" = -a ] && [ "$2" = list ]; then
    cat <<'NFT'
table inet filter {
	chain input { # handle 1
		type filter hook input priority 0; policy accept;
		iifname "lo" accept # handle 2
		ip saddr 9.9.9.9 drop # handle 3
		tcp dport 2483 accept # handle 4
		counter packets 5 bytes 300 reject with icmpx type admin-prohibited # handle 9
	}
}
NFT
    return 0
  fi
  if [ "$1" = -c ] && [ "$2" = -f ]; then return 0; fi
  echo "NFT_CMD $*" >&3
  return 0
}
`
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(baseFixture + setup + body + runTail)
		out, err := cmd.CombinedOutput()
		got := string(out)
		if err != nil {
			t.Fatalf("执行失败: %v\n%s", err, got)
		}
		if !strings.Contains(got, `NFT_CMD insert rule inet filter input position 9 tcp dport 24831 accept comment "w-ui-master"`) {
			t.Fatalf("未在兜底 reject(handle 9) 之前精准插入规则（且不应被前缀端口 2483 误判）:\n%s", got)
		}
		persisted, err := os.ReadFile(confPath)
		if err != nil {
			t.Fatal(err)
		}
		pStr := string(persisted)
		allowIdx := strings.Index(pStr, `tcp dport 24831 accept comment "w-ui-master"`)
		rejIdx := strings.Index(pStr, "reject with icmpx type admin-prohibited")
		banIdx := strings.Index(pStr, "ip saddr 9.9.9.9 drop")
		if banIdx < 0 || allowIdx < 0 || rejIdx < 0 || !(banIdx < allowIdx && allowIdx < rejIdx) {
			t.Fatalf("持久化规则应位于黑名单之后、兜底 reject 之前:\n%s", pStr)
		}
	})

	t.Run("nftables-check-failure-preserves-conf-and-cleans-tmp", func(t *testing.T) {
		dir := testutil.TempDir(t)
		orig := "table inet filter {\n\tchain input {\n\t\ttype filter hook input priority 0; policy drop;\n\t}\n}\n"
		confPath := filepath.Join(dir, "nftables.conf")
		if err := os.WriteFile(confPath, []byte(orig), 0644); err != nil {
			t.Fatal(err)
		}
		setup := `
NFTABLES_SERVICE_ACTIVE=yes
fake_nft() {
  if [ "$1" = -a ] && [ "$2" = list ]; then
    cat <<'NFT'
table inet filter {
	chain input { # handle 1
		type filter hook input priority 0; policy drop;
	}
}
NFT
    return 0
  fi
  if [ "$1" = -c ] && [ "$2" = -f ]; then return 1; fi
  echo "NFT_CMD $*" >&3
  return 0
}
`
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(baseFixture + setup + body + runTail)
		out, err := cmd.CombinedOutput()
		got := string(out)
		if err != nil {
			t.Fatalf("执行失败: %v\n%s", err, got)
		}
		if !strings.Contains(got, "runtime only") {
			t.Fatalf("nft -c 校验失败时应提示仅运行时生效:\n%s", got)
		}
		after, err := os.ReadFile(confPath)
		if err != nil || string(after) != orig {
			t.Fatalf("nft -c 校验失败不应改写原 nftables.conf:\n%s", string(after))
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("失败后遗留了临时文件: %v", entries)
		}
	})

	t.Run("nftables-already-allowed-in-set", func(t *testing.T) {
		dir := testutil.TempDir(t)
		setup := `
NFTABLES_SERVICE_ACTIVE=yes
fake_nft() {
  if [ "$1" = -a ] && [ "$2" = list ]; then
    cat <<'NFT'
table inet filter {
	chain input { # handle 1
		type filter hook input priority 0; policy drop;
		tcp dport { 22, 24831, 443 } accept # handle 2
	}
}
NFT
    return 0
  fi
  echo "UNEXPECTED_NFT $*" >&3
  return 0
}
`
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(baseFixture + setup + body + runTail)
		out, err := cmd.CombinedOutput()
		got := string(out)
		if err != nil || strings.Contains(got, "UNEXPECTED_NFT") || !strings.Contains(got, "already allowed 24831/tcp") {
			t.Fatalf("已存在放行集合时应保持原状不重复写入: %v\n%s", err, got)
		}
	})

	t.Run("oracle-iptables-nft-coexistence-and-netfilter-persistent", func(t *testing.T) {
		dir := testutil.TempDir(t)
		setup := `
NFTABLES_SERVICE_ACTIVE=no
fake_nft() {
  if [ "$1" = -a ] && [ "$2" = list ]; then
    cat <<'NFT'
table ip filter {
	chain INPUT { # handle 1
		type filter hook input priority filter; policy accept;
		reject with icmp type host-prohibited # handle 5
	}
}
NFT
    return 0
  fi
  echo "UNEXPECTED_NFT $*" >&3
  return 0
}
fake_iptables() {
  if [ "$1" = -S ]; then
    cat <<'IPT'
-P INPUT ACCEPT
-A INPUT -m state --state RELATED,ESTABLISHED -j ACCEPT
-A INPUT -p icmp -j ACCEPT
-A INPUT -i lo -j ACCEPT
-A INPUT -s 10.0.0.0/8 -p tcp --dport 24831 -j ACCEPT
-A INPUT -j REJECT --reject-with icmp-host-prohibited
-A INPUT -p tcp --dport 24831 -j ACCEPT
IPT
    return 0
  fi
  echo "IPT4 $*" >&3
  return 0
}
fake_ip6tables() {
  if [ "$1" = -S ]; then
    cat <<'IPT6'
-P INPUT ACCEPT
-A INPUT -m state --state RELATED,ESTABLISHED -j ACCEPT
-A INPUT -j REJECT --reject-with icmp6-adm-prohibited
IPT6
    return 0
  fi
  echo "IPT6 $*" >&3
  return 0
}
fake_netfilter_persistent() {
  echo "NFP $*" >&3
  return 0
}
`
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(baseFixture + setup + body + runTail)
		out, err := cmd.CombinedOutput()
		got := string(out)
		if err != nil {
			t.Fatalf("执行失败: %v\n%s", err, got)
		}
		if strings.Contains(got, "UNEXPECTED_NFT") {
			t.Fatalf("iptables-nft 兼容表应交由 iptables 处理，不应被 nft 重复修改:\n%s", got)
		}
		if !strings.Contains(got, "IPT4 -I INPUT 5 -p tcp --dport 24831 -m comment --comment w-ui-master -j ACCEPT") {
			t.Fatalf("未在 Oracle 风格兜底 REJECT(第 5 条) 前精准插入 IPv4 放行规则:\n%s", got)
		}
		if !strings.Contains(got, "IPT6 -I INPUT 2 -p tcp --dport 24831 -m comment --comment w-ui-master -j ACCEPT") {
			t.Fatalf("未在兜底 REJECT(第 2 条) 前精准插入 IPv6 放行规则:\n%s", got)
		}
		if !strings.Contains(got, "NFP save") || !strings.Contains(got, "persisted via netfilter-persistent") {
			t.Fatalf("未调用 netfilter-persistent save 持久化:\n%s", got)
		}
	})

	t.Run("iptables-drop-policy-with-fail2ban-and-file-persist", func(t *testing.T) {
		dir := testutil.TempDir(t)
		v4File := filepath.Join(dir, "rules.v4")
		v6File := filepath.Join(dir, "rules.v6")
		if err := os.WriteFile(v4File, []byte("old-v4\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(v6File, []byte("old-v6\n"), 0600); err != nil {
			t.Fatal(err)
		}
		setup := `
fake_iptables() {
  if [ "$1" = -S ]; then
    cat <<'IPT'
-P INPUT DROP
-A INPUT -s 9.9.9.9/32 -j DROP
-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT
IPT
    return 0
  fi
  echo "IPT4 $*" >&3
  return 0
}
fake_ip6tables() {
  if [ "$1" = -S ]; then
    printf '%s\n' '-P INPUT ACCEPT'
    return 0
  fi
  echo "UNEXPECTED_IPT6 $*" >&3
  return 0
}
fake_iptables_save() { echo "*filter-saved-v4"; }
`
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(baseFixture + setup + body + runTail)
		out, err := cmd.CombinedOutput()
		got := string(out)
		if err != nil {
			t.Fatalf("执行失败: %v\n%s", err, got)
		}
		if !strings.Contains(got, "IPT4 -A INPUT -p tcp --dport 24831 -m comment --comment w-ui-master -j ACCEPT") {
			t.Fatalf("DROP 默认策略且无兜底 REJECT 时应使用 -A 追加到黑名单之后:\n%s", got)
		}
		if strings.Contains(got, "UNEXPECTED_IPT6") {
			t.Fatalf("IPv6 为 ACCEPT 且无拦截规则时不应改动 ip6tables:\n%s", got)
		}
		saved4, _ := os.ReadFile(v4File)
		saved6, _ := os.ReadFile(v6File)
		if strings.TrimSpace(string(saved4)) != "*filter-saved-v4" || strings.TrimSpace(string(saved6)) != "old-v6" {
			t.Fatalf("持久化文件写入异常: v4=%q v6=%q", string(saved4), string(saved6))
		}
	})

	t.Run("iptables-fail2ban-only-accept-policy-untouched", func(t *testing.T) {
		dir := testutil.TempDir(t)
		setup := `
fake_iptables() {
  if [ "$1" = -S ]; then
    cat <<'IPT'
-P INPUT ACCEPT
-A INPUT -p tcp -m multiport --dports 22 -j f2b-sshd
-A INPUT -s 5.6.7.8/32 -j DROP
-A INPUT -m conntrack --ctstate INVALID -j DROP
IPT
    return 0
  fi
  echo "UNEXPECTED_IPT4 $*" >&3
  return 0
}
`
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(baseFixture + setup + body + runTail)
		out, err := cmd.CombinedOutput()
		got := string(out)
		if err != nil {
			t.Fatalf("执行失败: %v\n%s", err, got)
		}
		if strings.Contains(got, "UNEXPECTED_IPT4") {
			t.Fatalf("仅存在 fail2ban/IP黑名单且默认 ACCEPT 时不应改动防火墙:\n%s", got)
		}
		if !strings.Contains(got, "未检测到拦截 24831/tcp 的本机防火墙规则") || !strings.Contains(got, "PORTS<<24831/tcp>>") {
			t.Fatalf("未输出本机无拦截与云安全组端口提醒:\n%s", got)
		}
	})

	t.Run("iptables-multiport-already-allowed-and-ipv4-only-skips-ip6tables", func(t *testing.T) {
		dir := testutil.TempDir(t)
		setup := `
LISTEN_ADDR=0.0.0.0:24831
fake_iptables() {
  if [ "$1" = -S ]; then
    cat <<'IPT'
-P INPUT DROP
-A INPUT -p tcp -m multiport --dports 22,24831,443 -j ACCEPT
IPT
    return 0
  fi
  echo "UNEXPECTED_IPT4 $*" >&3
  return 0
}
fake_ip6tables() {
  echo "UNEXPECTED_IPT6 $*" >&3
  return 0
}
`
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(baseFixture + setup + body + runTail)
		out, err := cmd.CombinedOutput()
		got := string(out)
		if err != nil || strings.Contains(got, "UNEXPECTED_IPT4") || strings.Contains(got, "UNEXPECTED_IPT6") || !strings.Contains(got, "already allowed 24831/tcp") {
			t.Fatalf("multiport 已放行或仅 IPv4 绑定时行为异常: %v\n%s", err, got)
		}
	})

	t.Run("iptables-runtime-only-honest-warning-when-no-persistence", func(t *testing.T) {
		dir := testutil.TempDir(t)
		setup := `
fake_iptables() {
  if [ "$1" = -S ]; then
    printf '%s\n' '-P INPUT DROP'
    return 0
  fi
  echo "IPT4 $*" >&3
  return 0
}
`
		cmd := exec.CommandContext(t.Context(), sh, "-eu", "-s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=")
		cmd.Stdin = strings.NewReader(baseFixture + setup + body + runTail)
		out, err := cmd.CombinedOutput()
		got := string(out)
		if err != nil {
			t.Fatalf("执行失败: %v\n%s", err, got)
		}
		if !strings.Contains(got, "IPT4 -A INPUT") || !strings.Contains(got, "未检测到持久化服务") {
			t.Fatalf("无持久化机制时应诚实提示仅运行时放行:\n%s", got)
		}
	})
}
