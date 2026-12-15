package scripts

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"w-ui/pkg/protocol"

	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUninstallAndInstallScriptSyntaxAndStaticGuards(t *testing.T) {
	if len(uninstallScript) < 2000 {
		t.Fatalf("uninstall.sh unexpectedly short: %d bytes", len(uninstallScript))
	}
	scriptText := string(uninstallScript)

	// Verify POSIX sh syntax of uninstall.sh and install-master.sh.
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(scriptText)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("uninstall.sh sh -n syntax error: %v\n%s", err, string(out))
	}

	masterScript, err := os.ReadFile("install-master.sh")
	if err != nil {
		t.Fatalf("read install-master.sh: %v", err)
	}
	cmdM := exec.Command("sh", "-n")
	cmdM.Stdin = strings.NewReader(string(masterScript))
	if out, err := cmdM.CombinedOutput(); err != nil {
		t.Fatalf("install-master.sh sh -n syntax error: %v\n%s", err, string(out))
	}
	// F15: install-master.sh must not rely on GNU-awk-only strtonum().
	if strings.Contains(string(masterScript), "strtonum(") {
		t.Fatal("F15: install-master.sh still uses non-POSIX GNU awk strtonum()")
	}

	// A01/F01/F02/F09 static safety checks (strip shell comment lines so documentation comments don't false-trigger):
	var codeLines []string
	for _, ln := range strings.Split(scriptText, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "#") {
			continue
		}
		codeLines = append(codeLines, ln)
	}
	codeText := strings.Join(codeLines, "\n")
	for _, forbidden := range []string{
		"pkill ",
		"killall ",
		"egress pref 4219 >/dev/null",
		"panel-*.key",
		"panel-*.pem",
		"offline_config.json",
		"skyline-speeder",
		"ssctl",
		"tc qdisc del dev",
		"ip route replace",
	} {
		if strings.Contains(codeText, forbidden) {
			t.Fatalf("uninstall.sh code still contains forbidden pattern %q", forbidden)
		}
	}

	// Verify HTTP handler serves both install-agent.sh and uninstall.sh cleanly.
	h := InstallAgentHandler()
	for _, tc := range []struct {
		path, marker string
	}{
		{"/scripts/install-agent.sh", "w-ui-agent"},
		{"/scripts/uninstall.sh", "W-UI 安全一键彻底卸载脚本"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d", tc.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), tc.marker) {
			t.Fatalf("GET %s missing expected content %q", tc.path, tc.marker)
		}
	}
}

type sandboxResult struct {
	output   string
	execLog  string
	execPath string
	err      error
}

// runHermeticUninstall executes uninstall.sh inside a 100% hermetic temporary root (A01):
// EVERY system path points inside `root` AND WUI_EXEC_RECORDER prevents ANY external host binary
// from running on the host!
func runHermeticUninstall(t *testing.T, root string, mockLines []string, extraEnv []string, args ...string) sandboxResult {
	t.Helper()
	dirs := []string{
		"etc/systemd/system",
		"run/systemd/system",
		"etc/init.d",
		"etc/local.d",
		"etc/w-ui",
		"etc/sysctl.d",
		"etc/modules-load.d",
		"etc/iptables",
		"usr/local/bin",
		"usr/src",
		"lib/modules",
		"var/log",
		"proc",
		"sys/class/net",
	}
	for _, rel := range dirs {
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	scriptPath := filepath.Join(root, "uninstall.sh")
	if err := os.WriteFile(scriptPath, uninstallScript, 0o755); err != nil {
		t.Fatal(err)
	}
	execLogPath := filepath.Join(root, "exec.log")
	_ = os.Remove(execLogPath)
	mockPath := filepath.Join(root, "mock_responses.txt")
	if len(mockLines) > 0 {
		if err := os.WriteFile(mockPath, []byte(strings.Join(mockLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(mockPath, []byte("AVAIL|docker|0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cmdArgs := append([]string{scriptPath}, args...)
	cmd := exec.Command("sh", cmdArgs...)
	cmd.Env = append(os.Environ(),
		"WUI_ALLOW_NONROOT=1",
		"WUI_EXEC_RECORDER="+filepath.ToSlash(execLogPath),
		"WUI_MOCK_RESPONSES="+filepath.ToSlash(mockPath),
		"WUI_UNIT_DIR="+filepath.ToSlash(filepath.Join(root, "etc/systemd/system")),
		"WUI_SYSTEMD_RUN_DIR="+filepath.ToSlash(filepath.Join(root, "run/systemd/system")),
		"WUI_OPENRC_DIR="+filepath.ToSlash(filepath.Join(root, "etc/init.d")),
		"WUI_LOCALD_DIR="+filepath.ToSlash(filepath.Join(root, "etc/local.d")),
		"WUI_ETC_DIR="+filepath.ToSlash(filepath.Join(root, "etc/w-ui")),
		"WUI_BIN_DIR="+filepath.ToSlash(filepath.Join(root, "usr/local/bin")),
		"WUI_LOG_DIR="+filepath.ToSlash(filepath.Join(root, "var/log")),
		"WUI_SYSCTL_DIR="+filepath.ToSlash(filepath.Join(root, "etc/sysctl.d")),
		"WUI_MODLOAD_DIR="+filepath.ToSlash(filepath.Join(root, "etc/modules-load.d")),
		"WUI_ETC_MODULES_PATH="+filepath.ToSlash(filepath.Join(root, "etc/modules")),
		"WUI_USR_SRC_DIR="+filepath.ToSlash(filepath.Join(root, "usr/src")),
		"WUI_LIB_MODULES_DIR="+filepath.ToSlash(filepath.Join(root, "lib/modules")),
		"WUI_DEFAULT_MASTER_DATA="+filepath.ToSlash(filepath.Join(root, "var/lib/w-ui")),
		"WUI_DEFAULT_AGENT_DATA="+filepath.ToSlash(filepath.Join(root, "var/lib/w-ui-agent")),
		"WUI_PROC_DIR="+filepath.ToSlash(filepath.Join(root, "proc")),
		"WUI_PROC_MODULES_PATH="+filepath.ToSlash(filepath.Join(root, "proc/modules")),
		"WUI_PROC_SWAPS_PATH="+filepath.ToSlash(filepath.Join(root, "proc/swaps")),
		"WUI_SYS_NET_DIR="+filepath.ToSlash(filepath.Join(root, "sys/class/net")),
		"WUI_FSTAB_PATH="+filepath.ToSlash(filepath.Join(root, "etc/fstab")),
		"WUI_SWAP_FILE_PATH="+filepath.ToSlash(filepath.Join(root, "swapfile")),
		"WUI_FW_MANIFEST_PATH="+filepath.ToSlash(filepath.Join(root, "etc/w-ui/firewall-manifest")),
		"WUI_NFT_CONF_PATHS="+filepath.ToSlash(filepath.Join(root, "etc/nftables.nft")),
		"WUI_IPTABLES_V4_PATHS="+filepath.ToSlash(filepath.Join(root, "etc/iptables/rules.v4")),
		"WUI_IPTABLES_V6_PATHS="+filepath.ToSlash(filepath.Join(root, "etc/iptables/rules.v6")),
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	logBytes, _ := os.ReadFile(execLogPath)
	return sandboxResult{
		output:   string(out),
		execLog:  string(logBytes),
		execPath: execLogPath,
		err:      err,
	}
}

// --- 内嵌节点的标记位于子目录，主控命令仍须接收原数据目录 ---
func TestUninstallEmbeddedFirewall(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "master-data")
	bin := filepath.Join(root, "usr/local/bin/w-ui-master")
	marker := filepath.Join(data, "local-agent/firewall-ports.json")
	for _, dir := range []string{filepath.Dir(bin), filepath.Join(data, "local-agent")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{bin, filepath.Join(data, "w-ui.db"), marker} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// --- 模拟清理失败，必须留下重试所需的程序和数据 ---
	res := runHermeticUninstall(t, root, []string{"--cleanup-firewall|1|"}, nil, "--master", "--data-dir", filepath.ToSlash(data), "--yes")
	_, path, found := strings.Cut(res.execLog, "w-ui-master --cleanup-firewall --data-dir ")
	if !found || !strings.HasSuffix(strings.TrimSpace(path), "/master-data") {
		t.Fatalf("主控清理目录错误: %s\n%s", res.execLog, res.output)
	}
	if res.err == nil {
		t.Fatal("清理失败后仍继续卸载")
	}
	for _, path := range []string{bin, marker} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("清理失败后未保留 %s: %v", path, err)
		}
	}
}

func TestUninstallHermeticSafetyBoundaries(t *testing.T) {
	t.Run("F01-reject-generic-version-json-and-preserve-panel-keys-and-foreign-local-agent", func(t *testing.T) {
		root := t.TempDir()
		// 1. Directory with ONLY generic offline_config.json {"version":1} + xray.json + geoip.dat + sing-box -> MUST be REJECTED!
		genericDir := filepath.Join(root, "third-party-proxy")
		if err := os.MkdirAll(genericDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{
			"offline_config.json": `{"version":1}`,
			"xray.json":           `{}`,
			"geoip.dat":           "data",
			"sing-box":            "bin",
		} {
			if err := os.WriteFile(filepath.Join(genericDir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		resRej := runHermeticUninstall(t, root, nil, nil, "--data-dir", filepath.ToSlash(genericDir), "--yes")
		if resRej.err == nil {
			t.Fatalf("F01: directory with only generic version/xray/sing-box files must be rejected!\n%s", resRej.output)
		}
		for _, keep := range []string{"offline_config.json", "xray.json", "geoip.dat", "sing-box"} {
			if _, err := os.Stat(filepath.Join(genericDir, keep)); err != nil {
				t.Fatalf("F01: generic foreign file %q was deleted!", keep)
			}
		}
		if strings.TrimSpace(resRej.execLog) != "" {
			t.Fatalf("expected zero host commands on rejected pre-flight, got:\n%s", resRej.execLog)
		}

		// 2. Shared Master directory: panel-other.key + unverified local-agent/xray.json MUST survive!
		sharedDir := filepath.Join(root, "my shared data")
		for _, sub := range []string{"backups", "logs", "certs", "local-agent"} {
			if err := os.MkdirAll(filepath.Join(sharedDir, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		mustWrite := func(rel, body string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(sharedDir, rel), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		mustWrite("w-ui.db", "sqlite")
		mustWrite("important.txt", "do-not-delete")
		mustWrite("backups/customer-backup.zip", "foreign-backup")
		mustWrite("backups/w-ui-auto.bak", "wui-backup")
		mustWrite("logs/other-app.log", "foreign-log")
		mustWrite("logs/w-ui-master.log", "wui-log")
		mustWrite("certs/panel-other.key", "other-panel-key")
		mustWrite("certs/w-ui-panel.pem", "wui-cert")
		mustWrite("local-agent/xray.json", "foreign-xray")

		res := runHermeticUninstall(t, root, nil, nil, "--data-dir", filepath.ToSlash(sharedDir), "--yes")
		if res.err != nil {
			t.Fatalf("shared-dir uninstall failed: %v\n%s", res.err, res.output)
		}
		for _, keep := range []string{"important.txt", "backups/customer-backup.zip", "logs/other-app.log", "certs/panel-other.key", "local-agent/xray.json"} {
			if _, err := os.Stat(filepath.Join(sharedDir, keep)); err != nil {
				t.Fatalf("F01: foreign file %q was deleted!\n%s", keep, res.output)
			}
		}
		for _, gone := range []string{"w-ui.db", "backups/w-ui-auto.bak", "logs/w-ui-master.log", "certs/w-ui-panel.pem"} {
			if _, err := os.Stat(filepath.Join(sharedDir, gone)); !os.IsNotExist(err) {
				t.Fatalf("W-UI file %q was not removed", gone)
			}
		}
	})

	t.Run("F01-symlinked-certs-subdir-never-followed", func(t *testing.T) {
		root := t.TempDir()
		masterDir := filepath.Join(root, "master-data")
		foreignCerts := filepath.Join(root, "shared-host-certs")
		if err := os.MkdirAll(masterDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(foreignCerts, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(masterDir, "w-ui.db"), []byte("sqlite"), 0o644); err != nil {
			t.Fatal(err)
		}
		// Place even a w-ui-named cert inside the foreign dir pointed to by symlink certs/!
		if err := os.WriteFile(filepath.Join(foreignCerts, "w-ui-panel.pem"), []byte("shared-cert"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(foreignCerts, "panel-other.key"), []byte("other-key"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(foreignCerts, filepath.Join(masterDir, "certs")); err != nil {
			t.Skipf("OS does not permit unprivileged symlink creation in test environment: %v", err)
		}
		res := runHermeticUninstall(t, root, nil, nil, "--data-dir", filepath.ToSlash(masterDir), "--yes")
		if res.err != nil {
			t.Fatalf("uninstall failed: %v\n%s", res.err, res.output)
		}
		for _, keep := range []string{"w-ui-panel.pem", "panel-other.key"} {
			if _, err := os.Stat(filepath.Join(foreignCerts, keep)); err != nil {
				t.Fatalf("F01: uninstall followed symlinked certs/ and deleted %q!\n%s", keep, res.output)
			}
		}
	})

	t.Run("F02-host-brutal-module-ownership-all-five-scenarios", func(t *testing.T) {
		setupBrutalFiles := func(t *testing.T, root string) (srcDir, modFile string) {
			t.Helper()
			srcDir = filepath.Join(root, "usr/src/tcp-brutal-2.0.2")
			modFile = filepath.Join(root, "lib/modules/6.8.0/extra/brutal.ko")
			if err := os.MkdirAll(srcDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(modFile), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(srcDir, "brutal.c"), []byte("c"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(modFile, []byte("ko"), 0o644); err != nil {
				t.Fatal(err)
			}
			return srcDir, modFile
		}

		// 1. Empty host (no W-UI install at all): MUST NOT touch host Brutal or TC!
		root1 := t.TempDir()
		src1, mod1 := setupBrutalFiles(t, root1)
		res1 := runHermeticUninstall(t, root1, nil, nil, "--all", "--yes")
		if res1.err != nil {
			t.Fatalf("empty host uninstall err: %v\n%s", res1.err, res1.output)
		}
		if _, err := os.Stat(src1); err != nil || strings.Contains(res1.execLog, "modprobe -r brutal") {
			t.Fatalf("F02 (empty host): touched host Brutal without any W-UI install!\n%s", res1.execLog)
		}
		if _, err := os.Stat(mod1); err != nil {
			t.Fatal("F02 (empty host): deleted brutal.ko")
		}

		// 2. Third-party pre-existing Brutal (pre_existing=true in brutal_profile.json): MUST preserve!
		root2 := t.TempDir()
		src2, mod2 := setupBrutalFiles(t, root2)
		if err := os.MkdirAll(filepath.Join(root2, "etc/w-ui"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root2, "etc/w-ui/brutal_profile.json"), []byte(`{"managed_by":"w-ui","pre_existing":true,"profile":"standard"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root2, "var/lib/w-ui-agent"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root2, "var/lib/w-ui-agent/agent_auth.json"), []byte(`{"node_id":1,"node_secret":"sec","master_ws":"wss://m/ws/agent"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		res2 := runHermeticUninstall(t, root2, nil, nil, "--agent", "--yes")
		if res2.err != nil {
			t.Fatalf("pre_existing brutal err: %v\n%s", res2.err, res2.output)
		}
		_, statSrc2 := os.Stat(src2)
		_, statMod2 := os.Stat(mod2)
		if statSrc2 != nil || statMod2 != nil || strings.Contains(res2.execLog, "modprobe -r brutal") {
			t.Fatalf("F02 (pre_existing=true): removed pre-existing third-party Brutal!\n%s", res2.execLog)
		}

		// 3. Coexisting role (--agent while Master present) -> MUST preserve!
		root3 := t.TempDir()
		src3, _ := setupBrutalFiles(t, root3)
		_ = os.MkdirAll(filepath.Join(root3, "etc/w-ui"), 0o755)
		_ = os.WriteFile(filepath.Join(root3, "etc/w-ui/brutal_profile.json"), []byte(`{"managed_by":"w-ui","pre_existing":false}`), 0o644)
		_ = os.MkdirAll(filepath.Join(root3, "etc/systemd/system"), 0o755)
		_ = os.WriteFile(filepath.Join(root3, "etc/systemd/system/w-ui-master.service"), []byte("[Service]\nExecStart=/usr/local/bin/w-ui-master\n"), 0o644)
		res3 := runHermeticUninstall(t, root3, nil, nil, "--agent", "--yes")
		if res3.err != nil || strings.Contains(res3.execLog, "modprobe -r brutal") {
			t.Fatalf("F02 (coexisting master): touched Brutal! err=%v\n%s", res3.err, res3.execLog)
		}
		if _, err := os.Stat(src3); err != nil {
			t.Fatal("F02 (coexisting master): removed Brutal source")
		}

		// 4. Running W-UI Docker container -> MUST preserve Brutal AND data!
		root4 := t.TempDir()
		src4, _ := setupBrutalFiles(t, root4)
		_ = os.MkdirAll(filepath.Join(root4, "etc/w-ui"), 0o755)
		_ = os.WriteFile(filepath.Join(root4, "etc/w-ui/brutal_profile.json"), []byte(`{"managed_by":"w-ui","pre_existing":false}`), 0o644)
		res4 := runHermeticUninstall(t, root4, []string{"AVAIL|docker|1", "docker ps|0|w-ui-master"}, nil, "--all", "--yes")
		if res4.err == nil {
			t.Fatal("F02 (running container): expected exit 2 warning")
		}
		if _, err := os.Stat(src4); err != nil || strings.Contains(res4.execLog, "modprobe -r brutal") {
			t.Fatalf("F02 (running container): touched Brutal while W-UI container is running!\n%s", res4.execLog)
		}

		// 5. Verified W-UI exclusive owner (managed_by="w-ui", pre_existing=false, no container/coexistence) -> DOES clean up!
		root5 := t.TempDir()
		src5, mod5 := setupBrutalFiles(t, root5)
		_ = os.MkdirAll(filepath.Join(root5, "etc/w-ui"), 0o755)
		ctl := filepath.Join(root5, "usr/local/bin/brutalctl")
		conf := filepath.Join(root5, "etc/modules-load.d/brutal.conf")
		write := func(path, content string) {
			t.Helper()
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		write(ctl, "replacement")
		write(conf, "brutal\nstorage-driver\n")
		write(filepath.Join(root5, "proc/modules"), "brutal 123 1 - Live 0x0\n")
		manifest, err := json.MarshalIndent(map[string]any{
			"owned_modules_load": true, "owned_brutalctl": true, "brutalctl_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("original"))),
			"managed_by": "w-ui", "pre_existing": false, "installed_ver": "2.0.2", "install_method": "dkms",
			"owned_source_dir": filepath.ToSlash(src5),
			"owned_modules":    map[string]string{filepath.ToSlash(mod5): fmt.Sprintf("%x", sha256.Sum256([]byte("ko")))},
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root5, "etc/w-ui/brutal_profile.json"), manifest, 0o644); err != nil {
			t.Fatal(err)
		}
		lab := filepath.Join(root5, "usr/src/tcp-brutal-lab")
		if err := os.Mkdir(lab, 0o755); err != nil {
			t.Fatal(err)
		}
		// --- 占用时保留清单，重试成功也不能删除已被替换的组件 ---
		busy := runHermeticUninstall(t, root5, []string{"AVAIL|docker|0", "modprobe -r brutal|1|busy"}, nil, "--all", "--yes")
		if busy.err == nil {
			t.Fatal("模块忙时不应报告卸载成功")
		}
		for _, p := range []string{mod5, filepath.Join(root5, "etc/w-ui/brutal_profile.json")} {
			if _, err := os.Stat(p); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join(root5, "proc/modules"), "")
		res5 := runHermeticUninstall(t, root5, nil, nil, "--all", "--yes")
		for path, want := range map[string]string{ctl: "replacement", conf: "brutal\nstorage-driver\n"} {
			if got, err := os.ReadFile(path); err != nil || string(got) != want {
				t.Fatalf("改动过的文件 %s 未保留: %q %v", path, got, err)
			}
		}
		if res5.err != nil {
			t.Fatalf("F02 (owned): failed: %v\n%s", res5.err, res5.output)
		}
		if !strings.Contains(res5.execLog, "modprobe -r brutal") {
			t.Fatalf("F02 (owned): did not unload W-UI-owned brutal module:\n%s", res5.execLog)
		}
		if _, err := os.Stat(lab); err != nil {
			t.Fatal("同前缀的第三方源码被删除")
		}
		if _, err := os.Stat(src5); !os.IsNotExist(err) {
			t.Fatal("F02 (owned): did not remove W-UI-owned brutal source")
		}
		if _, err := os.Stat(mod5); !os.IsNotExist(err) {
			t.Fatal("F02 (owned): did not remove W-UI-owned brutal.ko")
		}
	})

	t.Run("F03-real-agent-layout-full-vs-keep-identity-vs-keep-pending-traffic", func(t *testing.T) {
		var snapshot bytes.Buffer
		if err := (protocol.ConfigSyncPayload{NodeID: 7, Version: 12}).WriteSnapshot(&snapshot); err != nil {
			t.Fatal(err)
		}
		hexID := strings.Repeat("a1", 32) // 64 lowercase hex chars
		setupAgentDir := func(t *testing.T, root string) string {
			t.Helper()
			dir := filepath.Join(root, "real-agent")
			scoped := filepath.Join(dir, "snapshot.json.nodes", hexID)
			foreignSub := filepath.Join(dir, "snapshot.json.nodes", "not-a-hex-dir")
			for _, d := range []string{scoped, foreignSub} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{
				"agent_auth.json":                                        `{"node_id":7,"node_secret":"s3cr3t","master_ws":"wss://panel.example/ws/agent"}`,
				"w-ui-install.token":                                     "tok-123",
				"snapshot.json":                                          snapshot.String(),
				"snapshot.json.pending":                                  "",
				"snapshot.json.owner":                                    hexID,
				"pending_traffic.json":                                   `[{"user_id":1,"tx":100}]`,
				"pending_traffic.json.retry":                             `[]`,
				"firstpkt-owner.json":                                    `{"pid":1234,"prog_id":88,"link_indices":[2]}`,
				"snapshot.json.nodes/" + hexID + "/snapshot.json":        snapshot.String(),
				"snapshot.json.nodes/" + hexID + "/pending_traffic.json": `[{"user_id":1,"tx":50}]`,
				"snapshot.json.nodes/not-a-hex-dir/keep.txt":             "foreign",
			}
			for rel, body := range files {
				if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return dir
		}

		// 1. Full uninstall removes ALL real Agent credentials & snapshots so reinstall gets a fresh identity!
		rootFull := t.TempDir()
		dirFull := setupAgentDir(t, rootFull)
		resFull := runHermeticUninstall(t, rootFull, nil, nil, "--agent", "--data-dir", filepath.ToSlash(dirFull), "--yes")
		if resFull.err != nil {
			t.Fatalf("F03 full uninstall failed: %v\n%s", resFull.err, resFull.output)
		}
		for _, gone := range []string{
			"agent_auth.json", "w-ui-install.token", "snapshot.json", "snapshot.json.pending",
			"snapshot.json.owner", "pending_traffic.json", "pending_traffic.json.retry", "firstpkt-owner.json",
			"snapshot.json.nodes/" + hexID + "/snapshot.json",
			"snapshot.json.nodes/" + hexID + "/pending_traffic.json",
		} {
			if _, err := os.Stat(filepath.Join(dirFull, gone)); !os.IsNotExist(err) {
				t.Fatalf("F03 full: expected %q to be deleted", gone)
			}
		}
		if _, err := os.Stat(filepath.Join(dirFull, "snapshot.json.nodes/not-a-hex-dir/keep.txt")); err != nil {
			t.Fatal("F03 full: foreign non-hex subdir file was deleted!")
		}

		// 2. --keep-identity preserves agent_auth.json, snapshot.json.owner, and scoped dir!
		rootID := t.TempDir()
		dirID := setupAgentDir(t, rootID)
		resID := runHermeticUninstall(t, rootID, nil, nil, "--agent", "--keep-identity", "--data-dir", filepath.ToSlash(dirID), "--yes")
		if resID.err != nil {
			t.Fatalf("F03 --keep-identity failed: %v\n%s", resID.err, resID.output)
		}
		for _, keep := range []string{"agent_auth.json", "snapshot.json", "snapshot.json.pending", "snapshot.json.owner", "snapshot.json.nodes/" + hexID + "/snapshot.json"} {
			if _, err := os.Stat(filepath.Join(dirID, keep)); err != nil {
				t.Fatalf("F03 --keep-identity: expected %q to be preserved", keep)
			}
		}
		if _, err := os.Stat(filepath.Join(dirID, "w-ui-install.token")); !os.IsNotExist(err) {
			t.Fatal("F03 --keep-identity: transient install token should still be removed")
		}

		// 3. --keep-pending-traffic preserves un-ACKed traffic queues!
		rootPT := t.TempDir()
		dirPT := setupAgentDir(t, rootPT)
		resPT := runHermeticUninstall(t, rootPT, nil, nil, "--agent", "--keep-pending-traffic", "--data-dir", filepath.ToSlash(dirPT), "--yes")
		if resPT.err != nil {
			t.Fatalf("F03 --keep-pending-traffic failed: %v\n%s", resPT.err, resPT.output)
		}
		for _, keep := range []string{"pending_traffic.json", "pending_traffic.json.retry", "snapshot.json.nodes/" + hexID + "/pending_traffic.json"} {
			if _, err := os.Stat(filepath.Join(dirPT, keep)); err != nil {
				t.Fatalf("F03 --keep-pending-traffic: expected %q to be preserved", keep)
			}
		}
		if _, err := os.Stat(filepath.Join(dirPT, "agent_auth.json")); !os.IsNotExist(err) {
			t.Fatal("F03 --keep-pending-traffic: agent_auth.json should be removed")
		}
	})

	t.Run("F09-swapoff-fail-without-keep-data-preserves-marker-and-firewall-preserves-unrevoked", func(t *testing.T) {
		root := t.TempDir()
		customDir := filepath.Join(root, "agent-state")
		if err := os.MkdirAll(filepath.Join(customDir, "backups"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(customDir, "agent_auth.json"), []byte(`{"node_id":5,"node_secret":"xyz","master_ws":"wss://x/ws/agent"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(customDir, "backups/tcpfit-swap-owned")
		if err := os.WriteFile(marker, []byte("/swapfile 512M\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		swapFile := filepath.Join(root, "swapfile")
		if err := os.WriteFile(swapFile, []byte("swap"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(filepath.Join(root, "proc"), 0o755)
		_ = os.WriteFile(filepath.Join(root, "proc/swaps"), []byte(filepath.ToSlash(swapFile)+" file 524284 0 -2\n"), 0o644)

		// F09 CRITICAL: WITHOUT --keep-data! Previously PLAN_DELETE_FILES deleted marker even after swapoff failed!
		resFail := runHermeticUninstall(t, root, []string{"AVAIL|docker|0", "swapoff |1|busy"}, nil, "--agent", "--data-dir", filepath.ToSlash(customDir), "--yes")
		if resFail.err == nil {
			t.Fatal("F09: expected exit code 2 when swapoff fails")
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("F09: swap marker was deleted during default (no --keep-data) uninstall despite swapoff failure!\n%s", resFail.output)
		}

		// Retry when swapoff succeeds -> BOTH swapfile and marker cleanly removed!
		fstab := filepath.Join(root, "etc/fstab")
		_ = os.WriteFile(fstab, []byte("/dev/sda1 / ext4 defaults 0 1\n/swapfile none swap sw 0 0 # w-ui-tcpfit-swap\n"), 0o644)
		resOK := runHermeticUninstall(t, root, []string{"AVAIL|docker|0", "swapoff |0|"}, nil, "--agent", "--data-dir", filepath.ToSlash(customDir), "--yes")
		if resOK.err != nil {
			t.Fatalf("F09 retry failed: %v\n%s", resOK.err, resOK.output)
		}
		if _, err := os.Stat(swapFile); !os.IsNotExist(err) {
			t.Fatal("swapfile not removed after successful swapoff")
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatal("marker not removed after successful swapoff")
		}

		// F09 Firewall manifest: missing/inactive tools MUST preserve manifest lines (never silently wipe)!
		rootFW := t.TempDir()
		_ = os.MkdirAll(filepath.Join(rootFW, "etc/w-ui"), 0o755)
		mf := filepath.Join(rootFW, "etc/w-ui/firewall-manifest")
		initialMF := "firewalld|tcp|12889|runtime_added\nufw|tcp|8443|added\nfirewalld|tcp|9443|added\n"
		_ = os.WriteFile(mf, []byte(initialMF), 0o644)

		// Scenario A: firewall-cmd missing & ufw inactive -> ALL lines preserved!
		resFW1 := runHermeticUninstall(t, rootFW, []string{
			"AVAIL|docker|0",
			"AVAIL|firewall-cmd|0",
			"ufw status|0|Status: inactive",
		}, nil, "--master", "--yes")
		if resFW1.err == nil {
			t.Fatal("F09: expected exit 2 when firewall tools unavailable/inactive")
		}
		afterFW1, _ := os.ReadFile(mf)
		for _, want := range []string{"firewalld|tcp|12889|runtime_added", "ufw|tcp|8443|added", "firewalld|tcp|9443|added"} {
			if !strings.Contains(string(afterFW1), want) {
				t.Fatalf("F09: un-revoked manifest line %q was dropped!\ngot:\n%s", want, string(afterFW1))
			}
		}

		// Scenario B: firewalld active, 12889 succeeds, 9443 runtime succeeds while permanent fails -> 9443 narrowed to permanent_added!
		resFW2 := runHermeticUninstall(t, rootFW, []string{
			"AVAIL|docker|0",
			"AVAIL|firewall-cmd|1",
			"firewall-cmd --state|0|running",
			"firewall-cmd --remove-port=12889/tcp|0|",
			"firewall-cmd --remove-port=9443/tcp|0|",
			"firewall-cmd --permanent --remove-port=9443/tcp|1|failed",
			"ufw status|0|Status: active",
			"ufw delete allow 8443/tcp|0|",
		}, nil, "--master", "--yes")
		if resFW2.err == nil {
			t.Fatal("F09: expected exit 2 when 9443 permanent failed")
		}
		afterFW2, _ := os.ReadFile(mf)
		if strings.TrimSpace(string(afterFW2)) != "firewalld|tcp|9443|permanent_added" {
			t.Fatalf("F09: expected remaining manifest narrowed to 9443 permanent_added, got:\n%s", string(afterFW2))
		}
	})

	t.Run("A01-嵌套字段不能认领目录", func(t *testing.T) {
		root := t.TempDir()
		state := filepath.Join(root, "state")
		if err := os.Mkdir(state, 0700); err != nil {
			t.Fatal(err)
		}
		for name, contents := range map[string]string{"snapshot.json": "{\"other\":[\n{\"version\":10,\"node_id\":42}]}\n", "snapshot.json.pending": "pending"} {
			if err := os.WriteFile(filepath.Join(state, name), []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
		}
		r := runHermeticUninstall(t, root, nil, nil, "--agent", "--data-dir", filepath.ToSlash(state), "--yes")
		if r.err == nil {
			t.Fatal("不能认领外来目录")
		}
		for _, n := range []string{"snapshot.json", "snapshot.json.pending"} {
			if _, err := os.Stat(filepath.Join(state, n)); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("R06-R11-快照与恢复标记跟随实际清理结果", func(t *testing.T) {
		root := t.TempDir()
		data := filepath.Join(root, "state")
		write := func(path, body string) {
			t.Helper()
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Join(data, "local-agent"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(data, ".wui-owner-agent"), "")
		write(filepath.Join(data, "snapshot.json"), `{"foreign":
{"version":1,"node_id":7}}`)
		write(filepath.Join(data, "snapshot.json.pending"), "")
		backup := filepath.Join(data, "backups/sysctl_prev.json")
		owner := filepath.Join(data, "firstpkt-owner.json")
		write(backup, "{}")
		write(owner, `{"pid":123,"prog_id":88,"link_indices":[2]}`)
		write(filepath.Join(root, "etc/sysctl.d/99-w-ui-tuning.conf"), "")
		write(filepath.Join(root, "sys/class/net/eth0/ifindex"), "2")
		args := []string{"--agent", "--data-dir", filepath.ToSlash(data), "--yes"}
		res := runHermeticUninstall(t, root, []string{"sysctl --system|1|failure", "tc filter show|0|filter pref 4219 bpf handle 0x1 wui_firstpkt id 88 tag test", "tc filter del|1|busy"}, nil, args...)
		if res.err == nil || !strings.Contains(res.execLog, "tc filter del") {
			t.Fatalf("未匹配当前程序或未报告失败\n%s\n%s", res.output, res.execLog)
		}
		for _, path := range []string{backup, owner, filepath.Join(data, "snapshot.json"), filepath.Join(data, "snapshot.json.pending")} {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("应保留 %s: %v", path, err)
			}
		}
		res = runHermeticUninstall(t, root, []string{"tc filter show|0|filter pref 4219 bpf handle 0x1 wui_firstpkt id 89 tag test"}, nil, args...)
		if res.err != nil || !strings.Contains(res.execLog, "sysctl --system") || strings.Contains(res.execLog, "tc filter del") {
			t.Fatalf("重试未重载，或误删另一实例的规则\n%s\n%s", res.output, res.execLog)
		}
		for _, path := range []string{backup, owner} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("成功后未清理 %s", path)
			}
		}
	})

	t.Run("A01-keep-data-dry-run-plan-and-decoy-outside-root-untouched", func(t *testing.T) {
		decoyRoot := t.TempDir()
		decoySvc := filepath.Join(decoyRoot, "w-ui-master.service")
		_ = os.WriteFile(decoySvc, []byte("outside-sandbox"), 0o644)

		root := t.TempDir()
		dataDir := filepath.Join(root, "var/lib/w-ui")
		_ = os.MkdirAll(dataDir, 0o755)
		_ = os.WriteFile(filepath.Join(dataDir, "w-ui.db"), []byte("sqlite"), 0o644)
		_ = os.MkdirAll(filepath.Join(root, "etc/w-ui"), 0o755)
		_ = os.WriteFile(filepath.Join(root, "etc/w-ui/master.env"), []byte("FOO=bar\n"), 0o644)

		resDry := runHermeticUninstall(t, root, nil, nil)
		if resDry.err != nil || !strings.Contains(resDry.output, "[DRY-RUN]") || !strings.Contains(resDry.output, "w-ui.db") {
			t.Fatalf("expected dry-run per-file plan listing w-ui.db, got err=%v\n%s", resDry.err, resDry.output)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "w-ui.db")); err != nil {
			t.Fatal("dry-run deleted w-ui.db")
		}

		resKeep := runHermeticUninstall(t, root, nil, nil, "--keep-data", "--yes")
		if resKeep.err != nil {
			t.Fatalf("--keep-data failed: %v\n%s", resKeep.err, resKeep.output)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "w-ui.db")); err != nil {
			t.Fatal("--keep-data deleted w-ui.db")
		}
		if _, err := os.Stat(filepath.Join(root, "etc/w-ui/master.env")); err != nil {
			t.Fatal("--keep-data deleted master.env")
		}
		if _, err := os.Stat(decoySvc); err != nil {
			t.Fatal("decoy file outside sandbox was affected!")
		}
	})
}
