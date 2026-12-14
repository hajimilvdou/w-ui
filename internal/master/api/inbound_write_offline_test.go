package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

// --- 仅使用内存数据库，不挂接节点、域名或通知服务 ---
func offlineInboundRouter(t *testing.T) (*store.Store, func(string, string, string, int)) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	router := chi.NewRouter()
	registerAdminInboundRoutes(router, AdminDeps{Store: st})
	send := func(method, path, body string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, "/api/inbounds"+path, strings.NewReader(body)))
		if rec.Code != want {
			t.Errorf("%s %s 返回 %d，预期 %d", method, path, rec.Code, want)
		}
		if strings.Contains(rec.Body.String(), "test-db-error") {
			t.Error("接口不应返回数据库内部错误")
		}
	}
	return st, send
}

func TestOfflineInboundWizardSummary(t *testing.T) {
	st, send := offlineAdminRouter(t, registerAdminInboundRoutes)
	db := st.DB()
	const path = "inbounds?summary=1"
	for i := 1; i <= 2; i++ {
		node := store.Node{Name: fmt.Sprintf("offline-%d", i)}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		input := fmt.Sprintf(`{"NodeID":%d,"Tag":"run-http","Name":"demo","Protocol":"http","ListenPort":8001,"TagsJSON":"[\"run\"]","SettingsJSON":"{\"label\":\"internal-only\"}"}`, node.ID)
		created := send(http.MethodPost, path, input, 201).Body.String()
		var row map[string]any
		if json.Unmarshal([]byte(created), &row) != nil || len(row) != 8 || row["ID"] != float64(i) ||
			row["NodeID"] != float64(i) || row["Tag"] != "run-http" || row["Name"] != "demo" ||
			row["Protocol"] != "http" || row["ListenPort"] != float64(8001) ||
			row["TagsJSON"] != `["run"]` || row["Enabled"] != true {
			t.Fatal("向导回执应仅包含确认入口所需的字段")
		}
	}
	body := send(http.MethodGet, path+"&node_id=1", "", 200).Body.String()
	var list []map[string]any
	if json.Unmarshal([]byte(body), &list) != nil || len(list) != 1 || len(list[0]) != 8 ||
		list[0]["NodeID"] != float64(1) || list[0]["Tag"] != "run-http" || strings.Contains(body, "internal-only") {
		t.Fatal("摘要列表必须按服务器筛选并排除入站配置")
	}
	if !strings.Contains(send(http.MethodGet, "inbounds", "", 200).Body.String(), "internal-only") {
		t.Fatal("旧版详情列表丢失设置")
	}
	for _, id := range []string{"", "0", "-1", "1.5", "18446744073709551616"} {
		send(http.MethodGet, path+"&node_id="+id, "", 400)
	}
	if got := send(http.MethodGet, path+"&node_id=3", "", 200); strings.TrimSpace(got.Body.String()) != "[]" {
		t.Fatal("没有入站的服务器应返回空数组")
	}
	if err := db.Migrator().DropTable(&store.Inbound{}); err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, path+"&node_id=1", "", 500)
}

func TestOfflineInboundCreateAtomic(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	node := store.Node{Name: "offline", ConfigVersion: 10}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	payload := func(id uint) string {
		return fmt.Sprintf(`{"NodeID":%d,"Tag":"item","Name":"item","Protocol":"offline","ListenPort":15000,"TLSMode":"none","Enabled":false}`, id)
	}
	check := func(count, version int64) {
		t.Helper()
		var got int64
		if err := db.Model(&store.Inbound{}).Count(&got).Error; err != nil || got != count {
			t.Errorf("保存的入站记录 %d，预期 %d，错误 %v", got, count, err)
		}
		if err := db.First(&node, node.ID).Error; err != nil || node.ConfigVersion != version {
			t.Errorf("配置版本 %d，预期 %d，错误 %v", node.ConfigVersion, version, err)
		}
	}
	if err := db.Exec("CREATE TRIGGER reject_inbound_version BEFORE UPDATE OF config_version ON nodes BEGIN SELECT RAISE(ABORT, 'test-db-error'); END").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, "", payload(node.ID), http.StatusInternalServerError)
	check(0, 10)
	if err := db.Exec("DROP TRIGGER reject_inbound_version").Error; err != nil {
		t.Fatal(err)
	}
	// --- SQLite 也可能不报错但实际写入零行 ---
	for _, step := range []string{"INSERT ON inbounds", "UPDATE OF enabled ON inbounds", "UPDATE OF config_version ON nodes"} {
		if err := db.Exec("CREATE TRIGGER ignore_write BEFORE " + step + " BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
			t.Fatal(err)
		}
		send(http.MethodPost, "", payload(node.ID), http.StatusInternalServerError)
		check(0, 10)
		if err := db.Exec("DROP TRIGGER ignore_write").Error; err != nil {
			t.Fatal(err)
		}
	}
	send(http.MethodPost, "", payload(node.ID+1), http.StatusBadRequest)
	check(0, 10)
	send(http.MethodPost, "", payload(node.ID), http.StatusCreated)
	send(http.MethodPost, "", payload(node.ID), http.StatusBadRequest)
	check(1, 11)
	var saved store.Inbound
	if err := db.First(&saved).Error; err != nil || saved.Enabled {
		t.Fatalf("未保留显式停用状态 %v", err)
	}
}

func TestOfflineInboundEntryAddress(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	node := store.Node{Name: "offline", ConfigVersion: 5}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	body := func(mode string) string {
		return fmt.Sprintf(`{"NodeID":%d,"Protocol":"anytls","Tag":"entry","ListenPort":8443,"EntryIPMode":%q,"SettingsJSON":%q}`, node.ID, mode, `{"listen":"::1"}`)
	}
	send(http.MethodPost, "", body("ipv4_only"), http.StatusBadRequest)
	send(http.MethodPost, "", body("ipv6_only"), http.StatusCreated)
	var item store.Inbound
	if err := db.First(&item).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, fmt.Sprintf("/%d", item.ID), `{"entry_ip_mode":"ipv4_only"}`, http.StatusBadRequest)
	if err := db.First(&item, item.ID).Error; err != nil || item.EntryIPMode != "ipv6_only" {
		t.Fatalf("冲突编辑未回滚 %v", err)
	}
	if err := db.First(&node, node.ID).Error; err != nil || node.ConfigVersion != 6 {
		t.Fatalf("失败的写入不应增加版本号 %d，错误 %v", node.ConfigVersion, err)
	}
}

func TestOfflineInboundEntrySettings(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	node := store.Node{Name: "offline", ConfigVersion: 7}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	create := func(settings string, want int) {
		t.Helper()
		send(http.MethodPost, "", fmt.Sprintf(`{"NodeID":%d,"Tag":"local","Protocol":"anytls","ListenPort":8443,"SettingsJSON":%q}`, node.ID, settings), want)
	}
	invalid := []string{"null", `{"listen":"::1"`, `{"listen":"::1","Listen":"::"}`, `{"tlsCertSource":"custom","tlsCertSource":"self_signed"}`}
	for _, raw := range invalid {
		create(raw, http.StatusBadRequest)
	}
	prefix := fmt.Sprintf(`{"NodeID":%d,"Tag":"local","Protocol":"anytls","ListenPort":8443,`, node.ID)
	for _, bad := range []string{`"SettingsJSON":"{}","settings_json":"{}"`, `"settings_json":null`, `"EntryIPMode":"ipv6_only","entry_ip_mode":"ipv4_only"`} {
		send(http.MethodPost, "", prefix+bad+"}", http.StatusBadRequest)
	}
	send(http.MethodPost, "", prefix+`"settings_json":"{\"Listen\":\"::1\"}","entry_ip_mode":"ipv6_only"}`, http.StatusCreated)
	var item store.Inbound
	if err := db.First(&item).Error; err != nil || item.EntryIPMode != "ipv6_only" || !strings.Contains(item.SettingsJSON, `"listen":"::1"`) {
		t.Fatalf("保存时未保留回环地址，错误 %v", err)
	}
	before := item.SettingsJSON
	for _, bad := range []string{`{"SettingsJSON":"{}","settings_json":"{}"}`, `{"settings_json":null}`, `{"EntryIPMode":"ipv6_only","entry_ip_mode":"ipv4_only"}`} {
		send(http.MethodPut, fmt.Sprintf("/%d", item.ID), bad, http.StatusBadRequest)
	}
	for _, raw := range invalid {
		send(http.MethodPut, fmt.Sprintf("/%d", item.ID), fmt.Sprintf(`{"settings_json":%q}`, raw), http.StatusBadRequest)
	}
	if err := db.First(&item, item.ID).Error; err != nil || item.SettingsJSON != before {
		t.Fatalf("无效编辑覆盖了已有地址或证书，错误 %v", err)
	}
	if err := db.First(&node, node.ID).Error; err != nil || node.ConfigVersion != 8 {
		t.Fatalf("无效编辑改变了配置版本 %d，错误 %v", node.ConfigVersion, err)
	}
}

func TestOfflineInboundPortHop(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	node := store.Node{Name: "offline", ConfigVersion: 5}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	create := func(field, spec string, want int) {
		t.Helper()
		body := fmt.Sprintf(`{"NodeID":%d,"Protocol":"hysteria2","Tag":"range","ListenPort":8443,"%s":%q}`, node.ID, field, spec)
		send(http.MethodPost, "", body, want)
	}
	create("PortHopRange", "9-1", http.StatusBadRequest)
	create("port_hop_range", "1-65536", http.StatusBadRequest)
	for _, fields := range []string{`"PortHopRange":null`, `"port_hop_range":123`, `"port_hop_range":"1-2","PortHopRange":"3-4"`} {
		send(http.MethodPost, "", fmt.Sprintf(`{"NodeID":%d,"Protocol":"hysteria2","ListenPort":8443,%s}`, node.ID, fields), http.StatusBadRequest)
	}
	create("PortHopRange", " 020000 - 20010 ", http.StatusCreated)
	var item store.Inbound
	if err := db.First(&item).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/%d", item.ID)
	check := func(spec string, version int64) {
		t.Helper()
		var saved store.Inbound
		if err := db.First(&saved, item.ID).Error; err != nil || saved.PortHopRange != spec || saved.ListenPort != 8443 {
			t.Errorf("入站范围=%q 端口=%d 错误=%v", saved.PortHopRange, saved.ListenPort, err)
		}
		if err := db.First(&node, node.ID).Error; err != nil || node.ConfigVersion != version {
			t.Errorf("节点版本=%d，预期 %d，错误=%v", node.ConfigVersion, version, err)
		}
	}
	check("20000-20010", 6)
	for _, patch := range []string{
		`{"port_hop_range":"0-9","listen_port":12345}`,
		`{"PortHopRange":"5-5"}`, `{"port_hop_range":false}`, `{"port_hop_range":null}`,
		`{"PortHopRange":"1-2","port_hop_range":"3-4"}`,
	} {
		send(http.MethodPut, path, patch, http.StatusBadRequest)
	}
	check("20000-20010", 6)
	send(http.MethodPut, path, `{"PortHopRange":" 1 - 65535 "}`, http.StatusOK)
	check("1-65535", 7)
	// --- 旧数据即使范围不合法，也要允许停用、清空，然后重新启用 ---
	if err := db.Model(&item).Update("port_hop_range", "9-1").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, `{"enabled":false}`, http.StatusOK)
	send(http.MethodPut, path, `{"enabled":true}`, http.StatusBadRequest)
	check("9-1", 8)
	send(http.MethodPut, path, `{"port_hop_range":"  ","enabled":true}`, http.StatusOK)
	check("", 9)
}

func TestOfflineInboundPortHopConflict(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	nodes := []store.Node{{Name: "first", ConfigVersion: 3}, {Name: "other", ConfigVersion: 5}}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	id, other := nodes[0].ID, nodes[1].ID
	rows := []store.Inbound{
		{NodeID: id, Tag: "base", Protocol: "hysteria2", ListenPort: 8443, PortHopRange: "20000-20010", EntryIPMode: "ipv4_only"},
		{NodeID: id, Tag: "dual", Protocol: "socks5", ListenPort: 20001, SettingsJSON: `{"udp":false}`},
		{NodeID: other, Tag: "move", Protocol: "hysteria2", ListenPort: 9443, PortHopRange: "20010-20020"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	create := func(tag string, enabled bool, mode string, want int) {
		t.Helper()
		send(http.MethodPost, "", fmt.Sprintf(`{"NodeID":%d,"Tag":%q,"Protocol":"hysteria2","ListenPort":9444,"PortHopRange":"20010-20011","Enabled":%t,"EntryIPMode":%q}`, id, tag, enabled, mode), want)
	}
	create("overlap", true, "ipv4_only", http.StatusConflict)
	create("disabled", false, "ipv4_only", http.StatusCreated)
	create("separate", true, "ipv6_only", http.StatusCreated)
	edit := func(tag, body string, status int) store.Inbound {
		t.Helper()
		var item store.Inbound
		if err := db.Where("tag = ?", tag).First(&item).Error; err != nil {
			t.Fatal(err)
		}
		send(http.MethodPut, fmt.Sprintf("/%d", item.ID), body, status)
		var after store.Inbound
		if err := db.First(&after, item.ID).Error; err != nil {
			t.Fatal(err)
		}
		return after
	}
	if edit("disabled", `{"enabled":true}`, http.StatusConflict).Enabled {
		t.Error("冲突入站被启用")
	}
	if edit("separate", `{"entry_ip_mode":"dual_prefer_v4"}`, http.StatusConflict).EntryIPMode != "ipv6_only" {
		t.Error("冲突修改未回滚")
	}
	if edit("dual", `{"settings_json":"{\"udp\":true}"}`, http.StatusConflict).SettingsJSON != rows[1].SettingsJSON {
		t.Error("切换 UDP 的冲突未回滚")
	}
	if edit("move", fmt.Sprintf(`{"node_id":%d}`, id), http.StatusConflict).NodeID != other {
		t.Error("迁移未回滚")
	}
	var versions []int64
	var count int64
	if err := db.Model(&store.Inbound{}).Count(&count).Error; err != nil || count != 5 {
		t.Fatalf("冲突创建残留记录: %d %v", count, err)
	}
	if err := db.Model(&store.Node{}).Order("id").Pluck("config_version", &versions).Error; err != nil || len(versions) != 2 || versions[0] != 5 || versions[1] != 5 {
		t.Fatalf("冲突操作更改了版本: %v %v", versions, err)
	}
	edit("base", `{"enabled":false}`, http.StatusOK)
	edit("disabled", `{"enabled":true}`, http.StatusOK)
	// --- 范围覆盖已有监听时也要读取对方设置，纯 TCP 可复用相同端口 ---
	edit("dual", `{"settings_json":"{\"udp\":true}"}`, http.StatusOK)
	edit("disabled", `{"port_hop_range":"20001-20002"}`, http.StatusConflict)
	edit("dual", `{"settings_json":"{\"udp\":false}"}`, http.StatusOK)
	edit("disabled", `{"port_hop_range":"20001-20002"}`, http.StatusOK)
}

func TestOfflineInboundEditAliases(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	node := store.Node{Name: t.Name(), ConfigVersion: 5}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	row := store.Inbound{NodeID: node.ID, Tag: "sample", Protocol: "vless", TLSMode: "none", ListenPort: 8443}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/%d", row.ID)
	// --- 旧版字段名也必须在提交前补全证书；更换域名时同步更新自签指纹 ---
	check := func(version int64, domain string) string {
		t.Helper()
		var got store.Inbound
		if err := db.First(&got, row.ID).Error; err != nil || got.TLSMode != "tls" || got.SNIOrDomain != domain || got.ListenPort != row.ListenPort {
			t.Errorf("入站 TLS 或端口与提交不符: %v", err)
		}
		var settings struct{ CertSHA256 string }
		if json.Unmarshal([]byte(got.SettingsJSON), &settings) != nil || settings.CertSHA256 == "" {
			t.Error("启用 TLS 后没有生成证书指纹")
		}
		if err := db.First(&node, node.ID).Error; err != nil || node.ConfigVersion != version {
			t.Errorf("配置版本 %d，预期 %d，错误 %v", node.ConfigVersion, version, err)
		}
		return settings.CertSHA256
	}
	send(http.MethodPut, path, `{"TLSMode":"tls","SNIOrDomain":"first.invalid"}`, http.StatusOK)
	first := check(6, "first.invalid")
	send(http.MethodPut, path, `{"SNIOrDomain":"second.invalid"}`, http.StatusOK)
	second := check(7, "second.invalid")
	if first == second {
		t.Error("更换域名后仍在使用旧证书")
	}
	for _, bad := range []string{
		`{"listen_port":9001,"ListenPort":9002}`,
		fmt.Sprintf(`{"NodeID":%d,"node_id":%d}`, node.ID, node.ID),
		`{"node_id":18446744073709551615}`,
		`{"listen_port":8443.0000000000001}`,
		`{"tls_mode":"none","TLSMode":"tls"}`,
		`{"enabled":"false"}`,
		`{"settings_json":"{\"tlsCertSource\":\"custom\",\"tlsCertSource\":\"self_signed\"}"}`,
	} {
		send(http.MethodPut, path, bad, http.StatusBadRequest)
	}
	if check(7, "second.invalid") != second {
		t.Fatal("无效编辑覆盖了证书")
	}
	send(http.MethodPut, path, `{"Enabled":false}`, http.StatusOK)
	if err := db.First(&row, row.ID).Error; err != nil || row.Enabled || check(8, "second.invalid") != second {
		t.Fatalf("停用入站未保存或意外更换证书: %v", err)
	}
}

func TestOfflineInboundEditAtomic(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	nodes := []store.Node{{Name: "from", ConfigVersion: 5}, {Name: "to", ConfigVersion: 9}}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	item := store.Inbound{NodeID: nodes[0].ID, Name: "initial", Tag: "sample", Protocol: "offline", TLSMode: "none", ListenPort: 15000}
	if err := db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/%d", item.ID)
	move := fmt.Sprintf(`{"node_id":%d,"name":"moved"}`, nodes[1].ID)
	check := func(owner uint, name string, from, to int64) {
		t.Helper()
		var got store.Inbound
		if err := db.First(&got, item.ID).Error; err != nil || got.NodeID != owner || got.Name != name || got.ListenPort != item.ListenPort {
			t.Errorf("入站内容或归属与预期不符 %v", err)
		}
		var versions []int64
		if err := db.Model(&store.Node{}).Order("id").Pluck("config_version", &versions).Error; err != nil || len(versions) != 2 || versions[0] != from || versions[1] != to {
			t.Errorf("配置版本 %v，预期 %d/%d，错误 %v", versions, from, to, err)
		}
	}
	if err := db.Exec("CREATE TRIGGER reject_edit BEFORE UPDATE OF config_version ON nodes BEGIN SELECT RAISE(ABORT, 'test-db-error'); END").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, move, http.StatusInternalServerError)
	check(nodes[0].ID, "initial", 5, 9)
	if err := db.Exec("DROP TRIGGER reject_edit").Error; err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"node_id":9999}`, `{"node_id":0}`, `{"listen_port":65536}`, `{"listen_port":0}`, `{"ListenPort":1.5}`, `{"node_id":null}`} {
		send(http.MethodPut, path, body, http.StatusBadRequest)
	}
	link := store.ChainRoute{Name: "linked", TransitNodeID: nodes[0].ID, TransitInboundID: item.ID}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, move, http.StatusConflict)
	if err := db.Delete(&link).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path, `{}`, http.StatusOK)
	check(nodes[0].ID, "initial", 5, 9)
	send(http.MethodPut, path, move, http.StatusOK)
	check(nodes[1].ID, "moved", 6, 10)
	send(http.MethodPut, path, `{"name":"renamed"}`, http.StatusOK)
	check(nodes[1].ID, "renamed", 6, 11)
	if err := db.Migrator().DropTable(&store.Inbound{}); err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, "", "", http.StatusInternalServerError)
	send(http.MethodPut, path, `{"name":"new"}`, http.StatusInternalServerError)
}

func TestOfflineInboundStaleEdit(t *testing.T) {
	st, send := offlineInboundRouter(t)
	node := store.Node{Name: "offline", ConfigVersion: 4}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	entry := store.Inbound{NodeID: node.ID, Tag: "sample", Name: "initial", Protocol: "offline", TLSMode: "none", ListenPort: 15000}
	if err := st.DB().Create(&entry).Error; err != nil {
		t.Fatal(err)
	}
	// --- 首次读取完成后模拟另一次编辑抢先提交，旧请求应拒绝覆盖 ---
	updated := false
	err := st.ReadDB().Callback().Query().After("gorm:query").Register("test:edit_inbound", func(tx *gorm.DB) {
		if updated || tx.Statement.Table != "inbounds" {
			return
		}
		updated = true
		tx.AddError(st.DB().Model(&entry).Updates(map[string]any{"name": "newer", "updated_at": entry.UpdatedAt.Add(time.Second)}).Error)
	})
	if err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, fmt.Sprintf("/%d", entry.ID), `{"name":"older"}`, http.StatusConflict)
	if err := st.DB().First(&entry, entry.ID).Error; err != nil || entry.Name != "newer" {
		t.Fatalf("较新的编辑被覆盖 %v", err)
	}
	if err := st.DB().First(&node, node.ID).Error; err != nil || node.ConfigVersion != 4 {
		t.Fatalf("冲突请求修改了配置版本 %v", err)
	}
}

func TestOfflineInboundDeleteRollback(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	node := store.Node{Name: "offline", ConfigVersion: 7}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	item := store.Inbound{NodeID: node.ID, Tag: "item", Protocol: "offline", TLSMode: "none", ListenPort: 15000}
	if err := db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	link := store.ChainRoute{Name: "linked", TransitNodeID: node.ID, TransitInboundID: item.ID}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/%d", item.ID)
	check := func(want, version int64) {
		t.Helper()
		for _, model := range []any{&store.Inbound{}, &store.ChainRoute{}} {
			var count int64
			if err := db.Model(model).Count(&count).Error; err != nil || count != want {
				t.Errorf("%T 删除事务结果 %d，预期 %d，错误 %v", model, count, want, err)
			}
		}
		if err := db.First(&node, node.ID).Error; err != nil || node.ConfigVersion != version {
			t.Errorf("删除后版本 %d，预期 %d，错误 %v", node.ConfigVersion, version, err)
		}
	}
	for _, table := range []string{"inbounds", "chain_routes"} {
		if err := db.Exec("CREATE TRIGGER skip_delete BEFORE DELETE ON " + table + " BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
			t.Fatal(err)
		}
		send(http.MethodDelete, path, "", http.StatusInternalServerError)
		check(1, 7)
		if err := db.Exec("DROP TRIGGER skip_delete").Error; err != nil {
			t.Fatal(err)
		}
	}
	send(http.MethodDelete, path, "", http.StatusOK)
	send(http.MethodDelete, path, "", http.StatusOK)
	check(0, 8)
}

func TestOfflineInboundSettingsPatchAndPrecondition(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	router := chi.NewRouter()
	registerAdminInboundRoutes(router, AdminDeps{Store: st})
	doReq := func(method, path, body, ifMatch string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/inbounds"+path, strings.NewReader(body))
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s 返回 %d，预期 %d，正文=%s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec
	}

	db := st.DB()
	node := store.Node{Name: "patch-node", ConfigVersion: 1}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	origSettings := `{"extBigInt":9007199254740993,"unknownExt":{"keep":"yes"},"obfsPassword":"old","tlsCertSource":"custom","autoTlsCert":false,"certFile":"/a.pem","keyFile":"/a.key"}`
	row := store.Inbound{
		NodeID: node.ID, Tag: "hy2-patch", Name: "原名称", Protocol: "hysteria2",
		ListenPort: 8443, TLSMode: "tls", SNIOrDomain: "node.invalid", SettingsJSON: origSettings, Enabled: true,
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}

	// 读取完整列表拿到客户端版本摘要
	var list []struct {
		store.Inbound
		EditVersion string
	}
	if err := json.Unmarshal(doReq(http.MethodGet, "", "", "", http.StatusOK).Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].EditVersion == "" {
		t.Fatalf("未返回入站编辑版本: %v", err)
	}
	v1 := fmt.Sprintf("%q", list[0].EditVersion)
	path := fmt.Sprintf("/%d", row.ID)

	// 仅改名不提交 settings：保留大整数、未知扩展和手动证书
	doReq(http.MethodPut, path, `{"name":"新名称"}`, v1, http.StatusOK)
	var saved store.Inbound
	if err := db.First(&saved, row.ID).Error; err != nil || saved.Name != "新名称" || saved.SettingsJSON != origSettings {
		t.Fatalf("仅改名破坏了原始配置: name=%q settings=%s err=%v", saved.Name, saved.SettingsJSON, err)
	}

	// 旧窗口仍持有 v1：试图覆盖应返回 409 Conflict
	doReq(http.MethodPut, path, `{"settings_patch":{"obfsPassword":"stale"}}`, v1, http.StatusConflict)

	// 刷新拿到新版本，用 settings_patch 显式清空 obfsPassword 并更换手动证书，保留 64 位整数与扩展
	list = nil
	_ = json.Unmarshal(doReq(http.MethodGet, "", "", "", http.StatusOK).Body.Bytes(), &list)
	v2 := fmt.Sprintf("%q", list[0].EditVersion)
	if v2 == v1 {
		t.Fatal("修改名称后编辑版本未更新")
	}
	doReq(http.MethodPut, path, `{"settings_patch":{"obfsPassword":null,"certFile":"/b.pem","keyFile":"/b.key"}}`, v2, http.StatusOK)
	if err := db.First(&saved, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(saved.SettingsJSON, `9007199254740993`) ||
		!strings.Contains(saved.SettingsJSON, `"unknownExt":{"keep":"yes"}`) ||
		strings.Contains(saved.SettingsJSON, `"obfsPassword"`) ||
		!strings.Contains(saved.SettingsJSON, `"/b.pem"`) {
		t.Fatalf("受控补丁未能保留扩展或执行显式清空: %s", saved.SettingsJSON)
	}

	// 非法组合与未授权补丁键必须拒绝
	doReq(http.MethodPut, path, `{"settings_json":"{}","settings_patch":{"obfsPassword":"x"}}`, "", http.StatusBadRequest)
	doReq(http.MethodPut, path, `{"settings_patch":{"listen":"0.0.0.0"}}`, "", http.StatusBadRequest)
	doReq(http.MethodPut, path, `{"settings_patch":null}`, "", http.StatusBadRequest)

	// 私钥内容不参与编辑版本摘要比较
	a := store.Inbound{ID: 9, NodeID: 1, SettingsJSON: `{"tlsCertPem":"CERT-A","tlsKeyPem":"SECRET-KEY-1","streamSettings":{"realitySettings":{"privateKey":"PRIV-1"}}}`}
	b := store.Inbound{ID: 9, NodeID: 1, SettingsJSON: `{"tlsCertPem":"CERT-A","tlsKeyPem":"SECRET-KEY-2","streamSettings":{"realitySettings":{"privateKey":"PRIV-2"}}}`}
	if inboundEditVersion(&a) != inboundEditVersion(&b) {
		t.Fatal("私钥内容不应参与编辑版本比较")
	}
	c := store.Inbound{ID: 9, NodeID: 1, SettingsJSON: `{"tlsCertPem":"CERT-B","tlsKeyPem":"SECRET-KEY-2"}`}
	if inboundEditVersion(&a) == inboundEditVersion(&c) {
		t.Fatal("证书更换后编辑版本应发生变化")
	}

	// 损坏 JSON 或重复键存量数据不得静默重建
	for _, corrupt := range []string{`{broken`, `{"tlsCertSource":"custom","tlsCertSource":"self_signed"}`} {
		if err := db.Model(&saved).Update("settings_json", corrupt).Error; err != nil {
			t.Fatal(err)
		}
		doReq(http.MethodPut, path, `{"settings_patch":{"upMbps":100}}`, "", http.StatusBadRequest)
		var after store.Inbound
		if err := db.First(&after, row.ID).Error; err != nil || after.SettingsJSON != corrupt {
			t.Fatalf("损坏配置被静默改写: got=%q want=%q", after.SettingsJSON, corrupt)
		}
	}
}

func TestOfflineInboundBrutalView(t *testing.T) {
	st, send := offlineAdminRouter(t, registerAdminInboundRoutes)
	db := st.DB()
	n1, n2 := store.Node{Name: "n1"}, store.Node{Name: "n2"}
	if err := db.Create(&n1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&n2).Error; err != nil {
		t.Fatal(err)
	}
	rows := []store.Inbound{
		{
			NodeID: n1.ID, Tag: "vless-1", Name: "节点A", Protocol: "vless", ListenPort: 443, Enabled: true,
			SettingsJSON: `{"tlsKeyPem":"TOP-SECRET-KEY","tlsCertPem":"CERT-DATA","tcpBrutal":{"enabled":true,"engine":"brutal","strategy":"inherit","rate_mbps":300,"cwnd_gain":25}}`,
		},
		{
			NodeID: n2.ID, Tag: "vless-2", Name: "节点B", Protocol: "vless", ListenPort: 8443, Enabled: true,
			SettingsJSON: `{"tlsKeyPem":"OTHER-NODE-KEY"}`,
		},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}

	body := send(http.MethodGet, fmt.Sprintf("inbounds?view=brutal&node_id=%d", n1.ID), "", http.StatusOK).Body.String()
	if strings.Contains(body, "TOP-SECRET-KEY") || strings.Contains(body, "CERT-DATA") || strings.Contains(body, "OTHER-NODE-KEY") {
		t.Fatalf("brutal 视图泄露了无关证书、私钥或其他服务器入站: %s", body)
	}
	var got []brutalInboundSummary
	if err := json.Unmarshal([]byte(body), &got); err != nil || len(got) != 1 {
		t.Fatalf("brutal 视图返回条目数异常: len=%d err=%v body=%s", len(got), err, body)
	}
	if got[0].ID != rows[0].ID || !got[0].TCPBrutal.Enabled || got[0].TCPBrutal.Strategy != "" || got[0].TCPBrutal.RateMbps != 300 {
		t.Fatalf("brutal 视图字段或 inherit 策略归一化错误: %+v", got[0])
	}
	for _, bad := range []string{"", "0", "-1", "abc"} {
		send(http.MethodGet, "inbounds?view=brutal&node_id="+bad, "", http.StatusBadRequest)
	}
	if empty := strings.TrimSpace(send(http.MethodGet, "inbounds?view=brutal&node_id=999", "", http.StatusOK).Body.String()); empty != "[]" {
		t.Fatalf("空节点应返回空数组，实际: %s", empty)
	}
}

func TestOfflineInboundNoOpEditSkipsWrite(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db := st.DB()

	var writeCalls int
	if err := db.Callback().Update().Before("gorm:update").Register("test:count_noop_writes", func(tx *gorm.DB) {
		if tx.Statement.Table == "inbounds" || tx.Statement.Table == "nodes" {
			writeCalls++
		}
	}); err != nil {
		t.Fatal(err)
	}

	router := chi.NewRouter()
	registerAdminInboundRoutes(router, AdminDeps{Store: st})
	doPut := func(id uint, body, ifMatch string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/inbounds/%d", id), strings.NewReader(body))
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("PUT /%d 返回 %d，预期 %d，正文=%s", id, rec.Code, want, rec.Body.String())
		}
	}

	node := store.Node{Name: "noop-node", ConfigVersion: 10}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	fixedTS := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	item := store.Inbound{
		NodeID: node.ID, Tag: "hy2-noop", Name: "原名", Protocol: "offline",
		ListenPort: 8443, PortHopRange: "20000-20010", TLSMode: "none",
		SNIOrDomain: "a.invalid", EntryIPMode: "dual_prefer_v4", ExitIPMode: "dual_prefer_v4",
		TagsJSON: `["tag"]`, SettingsJSON: `{}`, SortOrder: 3, Enabled: true,
	}
	if err := db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&item).UpdateColumn("updated_at", fixedTS).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&item, item.ID).Error; err != nil {
		t.Fatal(err)
	}
	ver := fmt.Sprintf("%q", inboundEditVersion(&item))

	// 1. 全量提交归一化后完全相同的值（含带空格和前导零的 port_hop_range）：零写库、UpdatedAt 与版本均不变
	writeCalls = 0
	doPut(item.ID, `{"name":"原名","listen_port":8443,"port_hop_range":" 020000 - 20010 ","sni_or_domain":"a.invalid","entry_ip_mode":"dual_prefer_v4","exit_ip_mode":"dual_prefer_v4","tags_json":"[\"tag\"]","settings_json":"{}","sort_order":3,"enabled":true}`, ver, http.StatusOK)
	var after store.Inbound
	_ = db.First(&after, item.ID).Error
	_ = db.First(&node, node.ID).Error
	if writeCalls != 0 || !after.UpdatedAt.Equal(fixedTS) || node.ConfigVersion != 10 {
		t.Fatalf("无变化提交不应写库或递增版本: writes=%d updated=%v ver=%d", writeCalls, after.UpdatedAt, node.ConfigVersion)
	}

	// 2. 即使提交相同值，过期的 If-Match 仍必须返回 409 Conflict
	doPut(item.ID, `{"name":"原名"}`, `"stale-version"`, http.StatusConflict)

	// 3. 显式 false / 0 / 空字符串必须触发写入与版本递增
	doPut(item.ID, `{"enabled":false,"sort_order":0,"port_hop_range":"","sni_or_domain":""}`, "", http.StatusOK)
	_ = db.First(&after, item.ID).Error
	_ = db.First(&node, node.ID).Error
	if after.Enabled || after.SortOrder != 0 || after.PortHopRange != "" || after.SNIOrDomain != "" || node.ConfigVersion != 11 {
		t.Fatalf("显式零值未写入: %+v ver=%d", after, node.ConfigVersion)
	}

	// 4. 缺失自签证书时，即使提交同值 tls_mode 仍应补全证书并递增版本
	tlsInb := store.Inbound{
		NodeID: node.ID, Tag: "missing-cert", Name: "TLS", Protocol: "vless",
		ListenPort: 9443, TLSMode: "tls", SNIOrDomain: "cert.invalid", SettingsJSON: `{}`, Enabled: true,
	}
	if err := db.Create(&tlsInb).Error; err != nil {
		t.Fatal(err)
	}
	doPut(tlsInb.ID, `{"tls_mode":"tls"}`, "", http.StatusOK)
	_ = db.First(&tlsInb, tlsInb.ID).Error
	_ = db.First(&node, node.ID).Error
	if !strings.Contains(tlsInb.SettingsJSON, "certSha256") || node.ConfigVersion != 12 {
		t.Fatalf("缺失证书时不应跳过补全: settings=%s ver=%d", tlsInb.SettingsJSON, node.ConfigVersion)
	}
}

func TestOfflineInboundCreateEditContractParity(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	node := store.Node{Name: "contract-node", ConfigVersion: 1}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}

	// POST 支持下划线写法与显式 enabled:false，并忽略受保护字段 ID，同时应用协议归一化
	body := fmt.Sprintf(`{"id":999,"node_id":%d,"tag":"snake-create","protocol":"vless-reality","listen_port":1443,"enabled":false,"port_hop_range":" 0100 - 200 "}`, node.ID)
	send(http.MethodPost, "", body, http.StatusCreated)
	var created store.Inbound
	if err := db.Where("tag = ?", "snake-create").First(&created).Error; err != nil {
		t.Fatal(err)
	}
	if created.ID == 999 || created.Protocol != "vless" || created.TLSMode != "reality" || created.Enabled ||
		created.PortHopRange != "100-200" || created.EntryIPMode != "dual_prefer_v4" || created.TagsJSON != "[]" {
		t.Fatalf("POST 契约或协议默认值异常: %+v", created)
	}

	// POST 重复别名与非法端口/节点必须拒绝
	for _, bad := range []string{
		fmt.Sprintf(`{"NodeID":%d,"node_id":%d,"listen_port":1444}`, node.ID, node.ID),
		fmt.Sprintf(`{"node_id":%d,"ListenPort":1444,"listen_port":1445}`, node.ID),
		fmt.Sprintf(`{"node_id":%d,"listen_port":1444,"enabled":null}`, node.ID),
		`{"node_id":0,"listen_port":1444}`,
		fmt.Sprintf(`{"node_id":%d,"listen_port":70000}`, node.ID),
	} {
		send(http.MethodPost, "", bad, http.StatusBadRequest)
	}

	// PUT 不得套用 POST 的默认 enabled=true 或协议默认值
	send(http.MethodPut, fmt.Sprintf("/%d", created.ID), `{"name":"保持停用"}`, http.StatusOK)
	var edited store.Inbound
	if err := db.First(&edited, created.ID).Error; err != nil || edited.Enabled || edited.Name != "保持停用" {
		t.Fatalf("PUT 套用了 POST 默认启用值: %+v err=%v", edited, err)
	}
}
