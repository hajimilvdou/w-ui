package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"w-ui/internal/master/store"
)

const chainInput = `{"Name":"first","TransitNodeID":1,"TransitInboundID":1,"LandingNodeID":2,"LandingInboundID":2}`

// --- 只注册离线路由，使用相同编号的虚拟服务器和入站，便于核对版本 ---
func offlineChainRouter(t *testing.T) (*store.Store, func(string, string, string, int) string, func(...int)) {
	t.Helper()
	st, request := offlineAdminRouter(t, registerAdminInboundRoutes)
	db := st.DB()
	for i := 1; i <= 4; i++ {
		node := store.Node{Name: fmt.Sprintf("host-%d", i), ConfigVersion: 1}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		inbound := store.Inbound{NodeID: node.ID, Name: node.Name, Tag: node.Name, Protocol: "offline", ListenPort: 1000 + i, Enabled: true}
		if err := db.Create(&inbound).Error; err != nil {
			t.Fatal(err)
		}
	}
	send := func(method, path, body string, code int) string {
		t.Helper()
		resp := request(method, "chains"+path, body, code)
		if strings.Contains(resp.Body.String(), "test-db-error") || strings.Contains(resp.Body.String(), "UNIQUE constraint") {
			t.Fatal("接口返回了数据库内部错误")
		}
		return strings.TrimSpace(resp.Body.String())
	}
	versions := func(want ...int) {
		t.Helper()
		var got []int
		if err := db.Model(&store.Node{}).Order("id").Pluck("config_version", &got).Error; err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("服务器配置版本 %v，预期 %v", got, want)
		}
	}
	return st, send, versions
}

func TestOfflineChainBatch(t *testing.T) {
	st, send, versions := offlineChainRouter(t)
	const entries = `"TransitNodeID":1,"Entries":[{"Name":"first","TransitInboundID":1},{"Name":"second","TransitInboundID":3}]`
	const local = `{` + entries + `,"LandingNodeID":2,"LandingInboundID":2,"HideLandingNode":true}`
	const external = `{` + entries + `,"ChainType":"node_to_http","ExitHost":"exit.invalid","ExitPort":80,"ExitUsername":"demo-user"}`
	post := func(body string, status int) string {
		t.Helper()
		return send(http.MethodPost, "/batch", body, status)
	}
	// --- 第二个入口不属于同一台服务器时，首条必须随事务回滚 ---
	post(local, 400)
	db := st.DB()
	var count int64
	if err := db.Model(&store.ChainRoute{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("错误的批次留下了部分路由")
	}
	if err := db.Model(&store.Inbound{}).Where("id = ?", 3).Update("node_id", 1).Error; err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"{}", strings.Replace(local, "second", "first", 1),
		strings.Replace(local, `"TransitInboundID":3`, `"TransitInboundID":1`, 1),
		strings.Replace(local, "{", `{"Enabled":false,`, 1),
		strings.Replace(local, "{", `{"DeliveryMode":"client_dialer",`, 1),
	} {
		post(bad, 400)
	}
	versions(1, 1, 1, 1)
	if err := db.Exec("CREATE TRIGGER batch_version BEFORE UPDATE ON nodes WHEN OLD.id = 2 BEGIN SELECT RAISE(ABORT, 'test-db-error'); END").Error; err != nil {
		t.Fatal(err)
	}
	post(local, 500)
	versions(1, 1, 1, 1)
	if err := db.Model(&store.ChainRoute{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("版本更新失败后应撤销整批路由")
	}
	if err := db.Exec("DROP TRIGGER batch_version").Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if post(local, 200) != `{"ids":[1,2]}` {
			t.Fatal("两次保存的链路编号应保持一致")
		}
		versions(2, 2, 1, 1)
	}
	post(external, 400)
	versions(2, 2, 1, 1)
	send(http.MethodDelete, "/1", "", 200)
	send(http.MethodDelete, "/2", "", 200)
	for range 2 {
		if post(external, 200) != `{"ids":[3,4]}` {
			t.Fatal("外部落地回执只应按提交顺序包含链路编号")
		}
		versions(5, 4, 1, 1)
	}
	post(strings.Replace(external, "demo-user", "changed", 1), 400)
	versions(5, 4, 1, 1)
}

func TestOfflineChainMove(t *testing.T) {
	_, send, versions := offlineChainRouter(t)
	send(http.MethodPost, "", chainInput, 201)
	versions(2, 2, 1, 1)
	send(http.MethodPut, "/1", `{"transit_node_id":3,"transit_inbound_id":3,"landing_node_id":4,"landing_inbound_id":4}`, 200)
	versions(3, 3, 2, 2)
	send(http.MethodPut, "/1", `{"Enabled":true}`, 200)
	versions(3, 3, 2, 2)
	send(http.MethodPut, "/1", `{"enabled":false}`, 200)
	versions(3, 3, 3, 3)
	send(http.MethodDelete, "/1", "", 200)
	send(http.MethodDelete, "/1", "", 200)
	versions(3, 3, 4, 4)
}

func TestOfflineChainAtomic(t *testing.T) {
	st, send, versions := offlineChainRouter(t)
	db := st.DB()
	exec := func(sql string) {
		t.Helper()
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	send(http.MethodPost, "", chainInput, 201)
	for _, op := range []struct{ method, body string }{
		{http.MethodPut, `{"enabled":false}`}, {http.MethodDelete, ""},
	} {
		action := "UPDATE"
		if op.method == http.MethodDelete {
			action = "DELETE"
		}
		exec("CREATE TRIGGER skip_write BEFORE " + action + " ON chain_routes BEGIN SELECT RAISE(IGNORE); END")
		send(op.method, "/1", op.body, 500)
		exec("DROP TRIGGER skip_write")
		versions(2, 2, 1, 1)
	}
	exec("CREATE TRIGGER fail_version BEFORE UPDATE ON nodes WHEN OLD.id = 1 BEGIN SELECT RAISE(ABORT, 'test-db-error'); END")
	send(http.MethodPut, "/1", `{"TransitNodeID":3,"TransitInboundID":3}`, 500)
	send(http.MethodDelete, "/1", "", 500)
	versions(2, 2, 1, 1)
	var row store.ChainRoute
	if err := db.First(&row, 1).Error; err != nil || !row.Enabled || row.TransitNodeID != 1 {
		t.Fatal("版本更新失败后未回滚路由")
	}
}

func TestOfflineChainListFailure(t *testing.T) {
	st, send, _ := offlineChainRouter(t)
	if err := st.DB().Migrator().DropTable(&store.ChainRoute{}); err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, "", "", 500)
	send(http.MethodGet, "?summary=1", "", 500)
}

func TestOfflineChainConflict(t *testing.T) {
	st, send, versions := offlineChainRouter(t)
	send(http.MethodPost, "", chainInput, 201)
	second := strings.Replace(chainInput, "first", "second", 1)
	send(http.MethodPost, "", second, 400)
	send(http.MethodPost, "", strings.Replace(second, "}", `,"enabled":false}`, 1), 201)
	var ch store.ChainRoute
	if err := st.DB().First(&ch, 2).Error; err != nil || ch.Enabled {
		t.Fatal("停用的备用链路不应占用入口")
	}
	send(http.MethodPut, "/2", `{"enabled":true}`, 400)
	versions(3, 3, 1, 1)
	send(http.MethodPut, "/2", `{"enabled":true,"delivery_mode":"client_dialer"}`, 200)
	send(http.MethodPut, "/2", `{"DeliveryMode":"server_xray"}`, 400)
	send(http.MethodPut, "/1", `{"enabled":false}`, 200)
	send(http.MethodPut, "/2", `{"DeliveryMode":"server_xray"}`, 200)
	versions(6, 6, 1, 1)
}

func TestOfflineChainSummary(t *testing.T) {
	st, send := offlineAdminRouter(t, registerAdminChainRoutes)
	const path = "chains?summary=1"
	const input = `{"Name":"external","ChainType":"node_to_http","TransitNodeID":1,"TransitInboundID":1,"Enabled":false,"ExitHost":"exit.invalid","ExitPort":80,"ExitUsername":"demo-user"}`
	if strings.TrimSpace(send(http.MethodPost, path, input, 201).Body.String()) != `{"ID":1}` {
		t.Fatal("精简创建回执只应包含编号")
	}
	summary := send(http.MethodGet, path, "", 200).Body.String()
	if !strings.Contains(summary, `"HasAuth":true`) || strings.Contains(summary, "ExitUsername") ||
		strings.Contains(summary, "ExitPassword") || strings.Contains(summary, "demo-user") {
		t.Fatal("摘要应只返回认证状态")
	}
	if !strings.Contains(send(http.MethodGet, "chains", "", 200).Body.String(), "demo-user") {
		t.Fatal("旧版列表不兼容")
	}
	send(http.MethodPut, "chains/1", `{"ChainType":"node_to_node","LandingNodeID":2,"LandingInboundID":2}`, 200)
	var row store.ChainRoute
	if err := st.DB().First(&row, 1).Error; err != nil || row.ExitHost != "" || row.ExitUsername != "" || row.ExitPort != 0 {
		t.Fatal("改用自建落地后仍残留外部出口数据")
	}
	send(http.MethodPut, "chains/1", `{"ChainType":"node_to_http","ExitHost":"exit.invalid","ExitPort":80}`, 200)
	if err := st.DB().First(&row, 1).Error; err != nil || row.LandingNodeID != 0 || row.LandingInboundID != 0 {
		t.Fatal("改用外部落地后仍关联旧入站")
	}
}

func TestOfflineChainHost(t *testing.T) {
	st, send, versions := offlineChainRouter(t)
	const input = `{"Name":"external","ChainType":"node_to_http","TransitNodeID":1,"TransitInboundID":1,"ExitHost":"[2001:db8::1]","ExitPort":80}`
	send(http.MethodPost, "", input, 201)
	for _, host := range []string{"example.invalid:80", "[invalid]", "[::1]:80", "a b", "a/b", "a?tls=1", "user@example", "[]"} {
		send(http.MethodPut, "/1", fmt.Sprintf(`{"exit_host":%q}`, host), 400)
	}
	var row store.ChainRoute
	if err := st.DB().First(&row, 1).Error; err != nil || row.ExitHost != "2001:db8::1" || row.ExitPort != 80 {
		t.Fatal("IPv6 出口应去除方括号并单独保存端口")
	}
	versions(2, 1, 1, 1)
}

func TestOfflineChainValidation(t *testing.T) {
	st, send, versions := offlineChainRouter(t)
	send(http.MethodPost, "", chainInput, 201)
	for _, patch := range []string{
		`{"name":"  "}`, `{"DeliveryMode":"unknown"}`, `{"enabled":null}`, `{"enabled":0}`,
		`{"TransitNodeID":2}`, `{"landing_inbound_id":1,"landing_node_id":1}`,
		`{"LandingNodeID":2,"landing_node_id":3}`, `{"ExitPort":2.1}`,
	} {
		send(http.MethodPut, "/1", patch, 400)
	}
	versions(2, 2, 1, 1)
	if err := st.DB().Model(&store.Inbound{}).Where("id = ?", 2).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, "/1", `{"enabled":false}`, 200)
	send(http.MethodPut, "/1", `{"enabled":true}`, 400)
	versions(3, 3, 1, 1)
}
