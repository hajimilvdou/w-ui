package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func offlineNodeEditor(t *testing.T, st *store.Store, id uint) func(map[string]any, ...uint) {
	return func(patch map[string]any, want ...uint) {
		t.Helper()
		change, err := saveNodePatch(st.DB(), id, patch)
		slices.Sort(change.syncIDs)
		if err != nil || !slices.Equal(change.syncIDs, want) {
			t.Fatalf("同步节点 %v，预期 %v，错误 %v", change.syncIDs, want, err)
		}
	}
}

func TestOfflineNodeWritePolicy(t *testing.T) {
	f := newSubscriptionFixture(t)
	id := f.inbound.NodeID
	update := offlineNodeEditor(t, f.st, id)
	if err := f.st.DB().Model(&f.plan).Update("node_tags_json", `["snapshot"]`).Error; err != nil {
		t.Fatal(err)
	}
	f.user.Plan = f.plan
	// --- 同时核对订阅、节点授权名单与本地额度，不启动代理 ---
	check := func(version, remaining int64, multiplier float64, users ...uint) {
		t.Helper()
		nodes, err := buildUserNodesIR(f.st.ReadDB(), &f.user)
		if err != nil || len(nodes) != len(users) || (len(nodes) == 1 && nodes[0].Multiplier != multiplier) {
			t.Fatalf("版本 %d 订阅可见性或倍率错误 %v", version, err)
		}
		cfg, err := hub.BuildNodeConfig(t.Context(), f.st, id)
		if err != nil || cfg.Version != version || len(cfg.Inbounds) != 1 || len(cfg.Users) != 1 {
			t.Fatalf("未生成预期版本 %d 的节点配置 %v", version, err)
		}
		if ids := cfg.Inbounds[0].UserIDs; ids == nil || !slices.Equal(ids, users) {
			t.Fatalf("版本 %d 授权名单 %v，预期 %v", version, ids, users)
		}
		policy := cfg.Users[0]
		rule := policy.QuotaRule
		wantRule := multiplier != 0 && multiplier != 1
		if policy.QuotaRemainingBytes != remaining || (rule != nil) != wantRule || (rule != nil && rule.Multiplier != multiplier) {
			t.Fatalf("版本 %d 额度或计费规则未更新", version)
		}
	}
	check(1, 1000, 1, f.user.ID)
	update(map[string]any{"name": "other"}, id)
	check(2, 1000, 1)
	update(map[string]any{"name": "SNAPSHOT"}, id)
	check(3, 1000, 1, f.user.ID)
	update(map[string]any{"traffic_multiplier": 2.0}, id)
	check(4, 500, 2, f.user.ID)
	update(map[string]any{"name": "snapshot", "traffic_multiplier": 2.0})
	check(4, 500, 2, f.user.ID)
	update(map[string]any{"traffic_multiplier": 0.0}, id)
	check(5, 0, 0, f.user.ID)
	update(map[string]any{"traffic_multiplier": 0.5}, id)
	check(6, 2000, 0.5, f.user.ID)

	// --- 纯监控节点没有代理授权和额度，恢复代理时统一下发 ---
	update(map[string]any{"monitor_only": true}, id)
	update(map[string]any{"name": "other", "traffic_multiplier": 1.0})
	update(map[string]any{"monitor_only": false}, id)
	check(8, 1000, 1)
}

func TestOfflineNodeBillingNumbers(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	node := store.Node{Name: "original", TrafficMultiplier: 0.29, BillingAmount: 1.2, ConfigVersion: 8}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"traffic_multiplier", "billing_amount"} {
		for _, raw := range []string{"1e-400", "-1E-400", "1e400", "-1", `"0"`} {
			body := fmt.Sprintf(`{"name":"invalid",%q:%s}`, field, raw)
			if send(http.MethodPost, "", body) != http.StatusBadRequest ||
				send(http.MethodPut, fmt.Sprint(node.ID), body) != http.StatusBadRequest {
				t.Fatalf("%s 接受了 %s", field, raw)
			}
		}
	}
	var rows []store.Node
	if err := st.DB().Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].Name != node.Name ||
		rows[0].TrafficMultiplier != node.TrafficMultiplier || rows[0].BillingAmount != node.BillingAmount || rows[0].ConfigVersion != 8 {
		t.Fatalf("无效输入改写了服务器或配置版本 %v", err)
	}
}

func TestOfflineNodeWriteAtomic(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	db := st.DB()
	node := store.Node{Name: "original", ConfigVersion: 8}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprint(node.ID)
	update := func(body string, status int) {
		t.Helper()
		if code := send(http.MethodPut, id, body); code != status {
			t.Errorf("编辑返回 %d，预期 %d", code, status)
		}
	}
	check := func(name string, report int, version int64) {
		t.Helper()
		var got store.Node
		if err := db.First(&got, node.ID).Error; err != nil {
			t.Fatal(err)
		}
		if got.Name != name || got.ReportSec != report || got.ConfigVersion != version {
			t.Errorf("保存结果 %s/%d/%d，预期 %s/%d/%d", got.Name, got.ReportSec, got.ConfigVersion, name, report, version)
		}
	}
	const edit = `{"name":"new","report_sec":45,"custom_targets_json":""}`
	for _, action := range []string{"RAISE(ABORT, 'test')", "RAISE(IGNORE)"} {
		if err := db.Exec("CREATE TRIGGER block_version BEFORE UPDATE OF config_version ON nodes BEGIN SELECT " + action + "; END").Error; err != nil {
			t.Fatal(err)
		}
		update(edit, http.StatusInternalServerError)
		check("original", 0, 8)
		if err := db.Exec("DROP TRIGGER block_version").Error; err != nil {
			t.Fatal(err)
		}
	}
	update(edit, http.StatusOK)
	check("new", 45, 9)
	// --- 重试同一份完整表单、仅改备注，都不应再次推送配置 ---
	update(edit, http.StatusOK)
	update(`{"remark":"edited","config_version":1}`, http.StatusOK)
	check("new", 45, 9)
	update(`{"ReportSec":30,"ConfigVersion":2}`, http.StatusOK)
	check("new", 30, 10)
	update(`{"MonthlyQuotaBytes":9007199254740993,"quota_reset_day":31,"billing_expire_at":"2028-02-29","traffic_offset_tx":-45,"public_visible":false}`, http.StatusOK)
	var saved store.Node
	if err := db.First(&saved, node.ID).Error; err != nil || saved.MonthlyQuotaBytes != 9007199254740993 ||
		saved.BillingExpireAt == nil || saved.BillingExpireAt.UTC().Format(time.DateOnly) != "2028-02-29" ||
		saved.QuotaResetDay != 28 || saved.TrafficOffsetTx != -45 || saved.PublicVisible {
		t.Fatalf("额度、日期或布尔值未正确保存 %v", err)
	}
	check("new", 30, 10)
	update(`{"BillingExpireAt":null,"TrafficMultiplier":0,"QuotaResetDay":0}`, http.StatusOK)
	var cleared store.Node
	if err := db.First(&cleared, node.ID).Error; err != nil || cleared.BillingExpireAt != nil ||
		cleared.TrafficMultiplier != 0 || cleared.QuotaResetDay != 1 {
		t.Fatalf("清空到期日期或设置零值失败 %v", err)
	}
	for _, body := range []string{
		`{"name":"bad","custom_targets_json":"["}`,
		`{"custom_targets_json":"","CustomTargetsJSON":""}`,
		`{"report_sec":1.5}`, `{"billing_expire_at":42}`, `{"quota_reset_day":"bad"}`,
		`{"monthly_quota_bytes":-1}`, `{"TrafficMultiplier":-1}`, `{"report_sec":1,"ReportSec":2}`, `{"telemetry_sec":-1}`,
	} {
		update(body, http.StatusBadRequest)
	}
	check("new", 30, 11)
	if code := send(http.MethodPut, "99999", edit); code != http.StatusNotFound {
		t.Fatalf("缺失服务器返回 %d", code)
	}
	// --- 旧版本可能存下小数，修正时不应因读取旧值失败而无法保存 ---
	if err := db.Model(&node).Update("report_sec", 30.5).Error; err != nil {
		t.Fatal(err)
	}
	update(`{"report_sec":30}`, http.StatusOK)
	check("new", 30, 12)
	if err := db.Migrator().DropTable(&store.Node{}); err != nil {
		t.Fatal(err)
	}
	update(edit, http.StatusInternalServerError)
}

func TestOfflineNodeCustomTargetsAllOrNothing(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	const saved = `[{"target_id":100001,"name":"A","host_port":"a.invalid","interval_sec":45}]`
	node := store.Node{Name: "original", ConfigVersion: 3, CustomTargetsJSON: saved, CustomTargetNextID: 100002}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprint(node.ID)
	// --- 列表中有一行不完整时，创建和更新都不能只保存剩余行 ---
	for _, raw := range []string{
		`null`, `[null]`, `[{}]`,
		`[{"name":"A","host_port":"a.invalid"},{"name":"B","host_port":" "}]`,
		`[{"name":" ","host_port":"b.invalid"}]`,
	} {
		body := fmt.Sprintf(`{"name":"changed","custom_targets_json":%q}`, raw)
		if code := send(http.MethodPut, id, body); code != http.StatusBadRequest {
			t.Fatalf("编辑时未拒绝 %s，返回 %d", raw, code)
		}
		if code := send(http.MethodPost, "", body); code != http.StatusBadRequest {
			t.Fatalf("创建时未拒绝 %s，返回 %d", raw, code)
		}
	}
	var got store.Node
	if err := st.DB().First(&got, node.ID).Error; err != nil || got.Name != node.Name ||
		got.CustomTargetsJSON != saved || got.CustomTargetNextID != node.CustomTargetNextID || got.ConfigVersion != node.ConfigVersion {
		t.Fatalf("无效更新改动了节点或线路记录 %v", err)
	}
	offlineNodeEditor(t, st, node.ID)(map[string]any{"custom_targets_json": ""}, node.ID)
	var cleared store.Node
	if err := st.DB().First(&cleared, node.ID).Error; err != nil || cleared.CustomTargetsJSON != "" ||
		cleared.CustomTargetNextID != node.CustomTargetNextID || cleared.ConfigVersion != node.ConfigVersion+1 {
		t.Fatalf("清空线路应保留序号并更新版本 %v", err)
	}
}

func TestOfflineNodeTrafficMode(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	if code := send(http.MethodPost, "", `{"name":"monthly","TrafficCalcMode":" MAX "}`); code != http.StatusCreated {
		t.Fatalf("创建服务器返回 %d", code)
	}
	var node store.Node
	if err := st.DB().First(&node).Error; err != nil || node.TrafficCalcMode != "max" {
		t.Fatalf("未保存单向最大值模式 %v", err)
	}
	id := fmt.Sprint(node.ID)
	for _, field := range []string{
		`"traffic_calc_mode":"double_2x"`, `"TrafficCalcMode":"unknown"`, `"traffic_calc_mode":" "`,
		`"traffic_calc_mode":null`, `"traffic_calc_mode":1`, `"traffic_calc_mode":"both","TrafficCalcMode":"max"`,
	} {
		body := `{"name":"invalid",` + field + `}`
		if send(http.MethodPost, "", body) != http.StatusBadRequest || send(http.MethodPut, id, body) != http.StatusBadRequest {
			t.Fatalf("未拒绝无效网卡模式 %s", field)
		}
	}
	var rows []store.Node
	if err := st.DB().Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].Name != node.Name || rows[0].TrafficCalcMode != "max" {
		t.Fatalf("无效输入改变了服务器或网卡模式 %v", err)
	}
	for mode, want := range map[string]int64{"both": 50, "up_only": 20, "down_only": 30, "max": 30} {
		body := fmt.Sprintf(`{"traffic_calc_mode":" %s "}`, strings.ToUpper(mode))
		if code := send(http.MethodPut, id, body); code != http.StatusOK {
			t.Fatalf("保存 %s 返回 %d", mode, code)
		}
		var got store.Node
		if err := st.DB().First(&got, node.ID).Error; err != nil || got.TrafficCalcMode != mode {
			t.Fatalf("网卡模式未规范保存 %s，错误 %v", mode, err)
		}
		if used, _, _ := hub.ComputeMonthlyNodeTraffic(got, 50, 30, 20); used != want {
			t.Fatalf("%s 应计 %d 字节，实际 %d", mode, want, used)
		}
	}
}

func TestOfflineNodeBillingPartialUpdate(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	for _, body := range []string{
		`{"name":"negative-quota","monthly_quota_bytes":-1}`,
		`{"name":"negative-price","billing_amount":-1}`,
	} {
		if code := send(http.MethodPost, "", body); code != http.StatusBadRequest {
			t.Fatalf("创建无效计费节点返回 %d", code)
		}
	}
	// --- 价格单独保存时，保留字节级校正和原始到期时刻 ---
	expiry := time.Date(2035, 1, 2, 13, 45, 0, 0, time.UTC)
	node := store.Node{Name: "partial", MonthlyQuotaBytes: 268435457, TrafficOffsetRx: -13,
		TrafficOffsetTx: 27, BillingExpireAt: &expiry, BillingAutoRenew: true}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprint(node.ID)
	if code := send(http.MethodPut, id, `{"billing_amount":12.5}`); code != http.StatusOK {
		t.Fatalf("修改价格返回 %d", code)
	}
	if code := send(http.MethodPut, id, `{"billing_amount":-1,"monthly_quota_bytes":0}`); code != http.StatusBadRequest {
		t.Fatalf("负价格返回 %d", code)
	}
	var got store.Node
	if err := st.DB().First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.BillingAmount != 12.5 || got.MonthlyQuotaBytes != node.MonthlyQuotaBytes ||
		got.TrafficOffsetRx != -13 || got.TrafficOffsetTx != 27 || !got.BillingAutoRenew ||
		got.BillingExpireAt == nil || !got.BillingExpireAt.Equal(expiry) {
		t.Fatal("局部保存改变了其他计费字段")
	}
}

func TestOfflineNodeWriteInstallCommands(t *testing.T) {
	r := &http.Request{Host: "panel.invalid"}
	value := t.Name()
	for _, monitor := range []bool{true, false} {
		install := buildAgentInstallCommand(r, value, monitor)
		docker := buildAgentDockerCommand(r, value, monitor)
		for _, cmd := range []string{install, docker} {
			if strings.Contains(cmd, "--token ") || strings.Count(cmd, value) != 1 || strings.Contains(cmd, "--monitor-only") != monitor {
				t.Fatal("安装参数或监控模式不正确")
			}
			if !strings.Contains(cmd, installPrivilegePrefix) || strings.Contains(cmd, "env WUI_INSTALL_TOKEN=") || strings.Contains(cmd[strings.LastIndex(cmd, installPrivilegePrefix):], value) {
				t.Fatalf("安装凭据出现在提权指令的参数中: %s", cmd)
			}
		}
		_, run, ok := strings.Cut(docker, "docker run")
		if !ok || strings.Contains(run, value) || !strings.Contains(run, "--bootstrap-token") || !strings.Contains(docker, "umask 077") ||
			!strings.Contains(install, quoteInstallArg("WUI_INSTALL_TOKEN="+quoteInstallArg(value))) {
			t.Fatal("安装凭据没有与常驻命令分离")
		}
	}

	// 在纯离线 mock POSIX sh 环境中实测 root / 非 root / 习惯性前置 sudo 三种场景。
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("需要 POSIX sh")
	}
	installCmd := buildAgentInstallCommand(r, value, false)
	for _, tc := range []struct {
		name     string
		uid      string
		cmdLine  string
		wantSudo bool
	}{
		{"root-without-sudo", "0", installCmd, false},
		{"non-root-auto-sudo", "1000", installCmd, true},
		{"non-root-prefixed-sudo-curl", "1000", "sudo " + installCmd, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness := `
set -eu
id() { printf '%s\n' "$FAKE_UID"; }
curl() { printf '%s\n' 'printf "TOK=%s ARGS=%s\n" "${WUI_INSTALL_TOKEN:-}" "$*"'; }
sudo() {
  if [ "$1" = "curl" ]; then
    "$@"
    return
  fi
  printf 'SUDO_INVOKED=1\n'
  "$@"
}
` + tc.cmdLine
			cmd := exec.CommandContext(t.Context(), sh, "-c", harness)
			cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=", "FAKE_UID="+tc.uid)
			out, err := cmd.CombinedOutput()
			got := string(out)
			if err != nil {
				t.Fatalf("模拟执行安装命令失败: %v\n%s", err, got)
			}
			if strings.Contains(got, "SUDO_INVOKED=1") != tc.wantSudo {
				t.Fatalf("sudo 触发状态不符 want=%v:\n%s", tc.wantSudo, got)
			}
			if !strings.Contains(got, "TOK="+value+" ARGS=--master ws://panel.invalid/ws/agent") {
				t.Fatalf("脚本未收到正确的令牌或参数:\n%s", got)
			}
		})
	}

	// 校验 Docker 命令语法并在临时目录模拟 root 与非 root 执行。
	dockerCmd := buildAgentDockerCommand(r, value, true)
	for _, uid := range []string{"0", "1000"} {
		t.Run("docker-uid-"+uid, func(t *testing.T) {
			dir := t.TempDir()
			patched := strings.Replace(dockerCmd, "dir=/var/lib/w-ui-agent", "dir="+filepath.ToSlash(dir), 1)
			harness := `
set -eu
id() { printf '%s\n' "$FAKE_UID"; }
sudo() { printf 'SUDO_CALL=%s\n' "$1"; "$@"; }
docker() { printf 'DOCKER_ARGS=%s\n' "$*"; }
` + patched
			cmd := exec.CommandContext(t.Context(), sh, "-c", harness)
			cmd.Env = append(os.Environ(), "BASH_ENV=", "ENV=", "FAKE_UID="+uid)
			out, err := cmd.CombinedOutput()
			got := string(out)
			if err != nil {
				t.Fatalf("模拟执行 Docker 安装命令失败: %v\n%s", err, got)
			}
			tokBytes, err := os.ReadFile(filepath.Join(dir, "w-ui-install.token"))
			if err != nil || string(tokBytes) != value+"\n" {
				t.Fatalf("Docker 引导令牌写入异常: %q %v", string(tokBytes), err)
			}
			if !strings.Contains(got, "--monitor-only --bootstrap-token") || strings.Contains(got, "DOCKER_ARGS="+value) {
				t.Fatalf("Docker 运行参数异常:\n%s", got)
			}
			if (uid == "1000") != strings.Contains(got, "SUDO_CALL=docker") {
				t.Fatalf("Docker sudo 提权不符 uid=%s:\n%s", uid, got)
			}
		})
	}
}

type fakeLocalController struct {
	st          *store.Store
	enableCalls int
	stopCalls   int
	running     bool
}

func (f *fakeLocalController) Enable(ctx context.Context) (*store.Node, bool, bool, error) {
	f.enableCalls++
	var node store.Node
	if err := f.st.DB().WithContext(ctx).First(&node, "is_standalone = ?", true).Error; err != nil {
		node = store.Node{
			Name:          "local-test",
			RegionCode:    "US",
			PublicIPv4:    "203.0.113.99",
			HasIPv4:       true,
			IsStandalone:  true,
			PublicVisible: true,
		}
		if createErr := f.st.DB().WithContext(ctx).Create(&node).Error; createErr != nil {
			return nil, false, false, createErr
		}
	}
	_ = f.st.SetSetting(ctx, store.SettingStandaloneEnabled, "true")
	already := f.running
	f.running = true
	return &node, already, true, nil
}

func (f *fakeLocalController) Stop(context.Context) error {
	f.stopCalls++
	f.running = false
	return nil
}

func (f *fakeLocalController) StopIfNodeID(_ context.Context, _ uint) error {
	f.stopCalls++
	f.running = false
	return nil
}

func (f *fakeLocalController) Running() bool { return f.running }

func TestOfflineNodeLocalEnableAndDelete(t *testing.T) {
	// 1. Nil LocalAgent returns 503 cleanly.
	_, sendNil := offlineNodeRouter(t, "nodes")
	if code := sendNil(http.MethodPost, "local", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("未注入本机节点控制器时应返回 503，实际 %d", code)
	}

	// 2. With controller: POST /api/nodes/local enables and returns sanitized node payload.
	st, err := store.Open(filepath.Join(t.TempDir(), "local-nodes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctrl := &fakeLocalController{st: st}
	r := chi.NewRouter()
	registerAdminNodeRoutes(r, AdminDeps{Store: st, LocalAgent: ctrl})

	req := httptest.NewRequest(http.MethodPost, "/api/nodes/local", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/nodes/local 返回 %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK             bool `json:"ok"`
		AlreadyRunning bool `json:"already_running"`
		Online         bool `json:"online"`
		Node           struct {
			ID           uint   `json:"id"`
			Name         string `json:"name"`
			IsStandalone bool   `json:"is_standalone"`
		} `json:"node"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析回包失败: %v", err)
	}
	if !resp.OK || resp.AlreadyRunning || !resp.Online || resp.Node.ID == 0 || !resp.Node.IsStandalone {
		t.Fatalf("异常回包: %+v", resp)
	}

	// 3. Deleting a non-standalone node must NOT stop LocalAgent or flip standalone_enabled.
	remote := store.Node{Name: "remote-vps", RegionCode: "JP"}
	if err := st.DB().Create(&remote).Error; err != nil {
		t.Fatal(err)
	}
	delRemote := httptest.NewRecorder()
	r.ServeHTTP(delRemote, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/nodes/%d", remote.ID), nil))
	if delRemote.Code != http.StatusOK || ctrl.stopCalls != 0 || st.GetSetting(t.Context(), store.SettingStandaloneEnabled, "") != "true" {
		t.Fatalf("删除远程节点不应影响本机节点状态: code=%d stops=%d setting=%q", delRemote.Code, ctrl.stopCalls, st.GetSetting(t.Context(), store.SettingStandaloneEnabled, ""))
	}

	// 4. L04: Standalone node MUST reject external install token issuance with 400!
	tokRec := httptest.NewRecorder()
	r.ServeHTTP(tokRec, asOwner(httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/nodes/%d/token", resp.Node.ID), nil)))
	if tokRec.Code != http.StatusBadRequest {
		t.Fatalf("本机内置节点应拒绝签发外置安装令牌 (400)，实际 %d: %s", tokRec.Code, tokRec.Body.String())
	}

	// 5. Deleting the standalone node stops LocalAgent and atomically persists standalone_enabled=false.
	delLocal := httptest.NewRecorder()
	r.ServeHTTP(delLocal, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/nodes/%d", resp.Node.ID), nil))
	if delLocal.Code != http.StatusOK || ctrl.stopCalls != 1 || st.GetSetting(t.Context(), store.SettingStandaloneEnabled, "") != "false" {
		t.Fatalf("删除本机节点未停机或未持久化关闭: code=%d stops=%d setting=%q", delLocal.Code, ctrl.stopCalls, st.GetSetting(t.Context(), store.SettingStandaloneEnabled, ""))
	}

	// 5. PUT /api/settings strips standalone_enabled so settings bulk writes cannot overwrite it.
	rSettings := chi.NewRouter()
	registerAdminSettingsRoutes(rSettings, AdminDeps{Store: st})
	putRec := httptest.NewRecorder()
	rSettings.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(`{"standalone_enabled":"true"}`)))
	if putRec.Code != http.StatusOK || st.GetSetting(t.Context(), store.SettingStandaloneEnabled, "") != "false" {
		t.Fatalf("PUT /api/settings 不应修改 standalone_enabled: code=%d val=%q", putRec.Code, st.GetSetting(t.Context(), store.SettingStandaloneEnabled, ""))
	}
}

func TestOfflineNodeWriteInstallToken(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	db := st.DB()
	node := store.Node{Name: "new"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	request := func(id uint, want int) {
		t.Helper()
		if got := send(http.MethodPost, fmt.Sprintf("%d/token", id), ""); got != want {
			t.Fatalf("安装令牌接口返回 %d，预期 %d", got, want)
		}
	}
	request(0, http.StatusNotFound)
	request(node.ID+1, http.StatusNotFound)
	if err := db.Exec("CREATE TRIGGER skip_token BEFORE UPDATE OF install_token_hash ON nodes BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
		t.Fatal(err)
	}
	request(node.ID, http.StatusInternalServerError)
	if err := db.Exec("DROP TRIGGER skip_token").Error; err != nil {
		t.Fatal(err)
	}
	request(node.ID, http.StatusOK)
	if err := db.First(&node, node.ID).Error; err != nil || node.InstallTokenHash == "" || node.Secret != "" {
		t.Fatal("发放令牌只应写入摘要，注册成功后再生成节点密钥")
	}
}

func TestOfflineNodeWriteDeleteRollback(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	db := st.DB()
	node := store.Node{Name: "old"}
	peer := store.Node{Name: "peer", ConfigVersion: 5}
	for _, n := range []*store.Node{&node, &peer} {
		if err := db.Create(n).Error; err != nil {
			t.Fatal(err)
		}
	}
	id := node.ID
	deps := []any{
		&store.Inbound{NodeID: id, Tag: "entry", Protocol: "offline", ListenPort: 15000},
		&store.ChainRoute{Name: "related", TransitNodeID: id, LandingNodeID: peer.ID},
		&store.AgentReportState{NodeID: id, LastSeq: 10},
		&store.AgentReportBootState{NodeID: id, XrayBootID: "sample", LastSeq: 10},
		&store.NodeMetricsHistory{NodeID: id, SampledAt: time.Now().UTC()},
		&store.NodeLatencyLog{NodeID: id, TargetID: 1, SampledAt: time.Now().UTC()},
	}
	ledger := &store.NodeTrafficDaily{NodeID: id, StatDate: "2026-03-01", NICTotalBytes: 100}
	for _, row := range append(deps, ledger) {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	check := func(status int, left int64) {
		t.Helper()
		if got := send(http.MethodDelete, fmt.Sprint(id), ""); got != status {
			t.Fatalf("删除返回 %d，预期 %d", got, status)
		}
		for _, row := range deps {
			var count int64
			if err := db.Model(row).Count(&count).Error; err != nil || count != left {
				t.Fatalf("%T 剩余 %d，预期 %d，错误 %v", row, count, left, err)
			}
		}
		var count int64
		if err := db.Model(&store.Node{}).Where("id = ?", id).Count(&count).Error; err != nil || count != left {
			t.Fatalf("服务器删除状态错误 %v", err)
		}
		if err := db.First(&peer, peer.ID).Error; err != nil || peer.ConfigVersion != 6-left {
			t.Fatalf("关联服务器配置版本不一致 %v", err)
		}
		if err := db.First(ledger, ledger.ID).Error; err != nil || ledger.NICTotalBytes != 100 {
			t.Fatalf("历史日账不应随服务器一起删除 %v", err)
		}
	}
	// --- 模拟数据库忽略任意一条删除语句 ---
	for _, table := range []string{"nodes", "inbounds", "chain_routes", "agent_report_states", "agent_report_boot_states", "node_metrics_histories", "node_latency_logs"} {
		if err := db.Exec("CREATE TRIGGER ignore_delete BEFORE DELETE ON " + table + " BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
			t.Fatal(err)
		}
		check(http.StatusInternalServerError, 1)
		if err := db.Exec("DROP TRIGGER ignore_delete").Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec("CREATE TRIGGER reject_peer BEFORE UPDATE OF config_version ON nodes BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
		t.Fatal(err)
	}
	check(http.StatusInternalServerError, 1)
	if err := db.Exec("DROP TRIGGER reject_peer").Error; err != nil {
		t.Fatal(err)
	}
	check(http.StatusOK, 0)
	check(http.StatusNotFound, 0)
}
