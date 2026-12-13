package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"w-ui/internal/master/store"
)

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
	check("new", 30, 10)
	if code := send(http.MethodPut, "99999", edit); code != http.StatusNotFound {
		t.Fatalf("缺失服务器返回 %d", code)
	}
	// --- 旧版本可能存下小数，修正时不应因读取旧值失败而无法保存 ---
	if err := db.Model(&node).Update("report_sec", 30.5).Error; err != nil {
		t.Fatal(err)
	}
	update(`{"report_sec":30}`, http.StatusOK)
	check("new", 30, 11)
	if err := db.Migrator().DropTable(&store.Node{}); err != nil {
		t.Fatal(err)
	}
	update(edit, http.StatusInternalServerError)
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
