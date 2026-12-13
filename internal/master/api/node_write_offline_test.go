package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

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
		}
		_, run, ok := strings.Cut(docker, "docker run")
		if !ok || strings.Contains(run, value) || !strings.Contains(run, "--bootstrap-token") || !strings.Contains(docker, "umask 077") ||
			!strings.Contains(install, "WUI_INSTALL_TOKEN="+quoteInstallArg(value)) {
			t.Fatal("安装凭据没有与常驻命令分离")
		}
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
