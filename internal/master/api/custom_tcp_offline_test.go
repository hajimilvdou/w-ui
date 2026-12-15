package api

import (
	"fmt"
	"net/http"
	"testing"

	"w-ui/internal/master/store"
)

const customTCPFixture = `{"total_rate_mbps":100,"custom_ports":[{"enabled":true,"listen_port":15001,"target_addr":"service.invalid:443"}]}`

func TestOfflineCustomTCPInboundWrite(t *testing.T) {
	st, send := offlineInboundRouter(t)
	db := st.DB()
	nodes := []store.Node{
		{Name: "reserved", ConfigVersion: 3, BrutalConfigJSON: customTCPFixture},
		{Name: "free", ConfigVersion: 5},
	}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	id, other := nodes[0].ID, nodes[1].ID
	create := func(node uint, tag, proto string, enabled bool, status int) {
		t.Helper()
		send(http.MethodPost, "", fmt.Sprintf(`{"NodeID":%d,"Tag":%q,"Protocol":%q,"ListenPort":15001,"Enabled":%t,"TLSMode":"none"}`, node, tag, proto, enabled), status)
	}
	create(id, "conflict", "http", true, http.StatusConflict)
	create(id, "disabled", "http", false, http.StatusCreated)
	create(id, "udp", "hysteria2", true, http.StatusCreated)
	create(other, "move", "http", true, http.StatusCreated)

	for tag, patch := range map[string]string{
		"disabled": `{"enabled":true}`,
		"udp":      `{"protocol":"vless"}`,
		"move":     fmt.Sprintf(`{"node_id":%d}`, id),
	} {
		var item store.Inbound
		if err := db.Where("tag = ?", tag).First(&item).Error; err != nil {
			t.Fatal(err)
		}
		send(http.MethodPut, fmt.Sprintf("/%d", item.ID), patch, http.StatusConflict)
		var after store.Inbound
		if err := db.First(&after, item.ID).Error; err != nil || after.NodeID != item.NodeID || after.Enabled != item.Enabled || after.Protocol != item.Protocol {
			t.Errorf("%s 冲突编辑未回滚: %v", tag, err)
		}
	}
	var versions []int64
	if err := db.Model(&store.Node{}).Order("id").Pluck("config_version", &versions).Error; err != nil || len(versions) != 2 || versions[0] != 5 || versions[1] != 6 {
		t.Errorf("节点版本不符: %v %v", versions, err)
	}
}

func TestOfflineCustomTCPBatch(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	node := store.Node{Name: "batch", ConfigVersion: 3, BrutalConfigJSON: `{"rate_configured":true,"total_rate_mbps":100}`}
	db := st.DB()
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	row := store.Inbound{NodeID: node.ID, Tag: "udp", Protocol: "ss2022", ListenPort: 15001, SettingsJSON: `{"network":"udp"}`}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%d/brutal/config", node.ID)
	post := func(body string, want int) {
		t.Helper()
		if status := send(http.MethodPost, path, body); status != want {
			t.Errorf("批量保存返回 %d，预期 %d", status, want)
		}
	}
	post(`{"config":`+customTCPFixture+`}`, http.StatusOK)
	var before store.Node
	if err := db.First(&before, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"service.invalid:0", "service.invalid:65536", "user@entry:80", "localhost:15002"} {
		post(fmt.Sprintf(`{"config":{"custom_ports":[{"enabled":true,"listen_port":15002,"target_addr":%q}]}}`, target), http.StatusBadRequest)
	}
	post(`{"config":{"custom_ports":[{"enabled":true,"listen_port":15002,"target_addr":"[::1]:15003"},{"enabled":true,"listen_port":15003,"target_addr":"localhost:15002"}]}}`, http.StatusBadRequest)
	post(`{"config":{"custom_ports":[{"enabled":false,"listen_port":15001,"target_addr":"entry:0"}]}}`, http.StatusBadRequest)
	post(`{"toggle_all_tcp":true}`, http.StatusBadRequest)
	var saved store.Inbound
	if err := db.First(&saved, row.ID).Error; err != nil || saved.SettingsJSON != row.SettingsJSON {
		t.Errorf("批量开启 TCP 接管未回滚: %v", err)
	}
	post(`{"config":{"custom_ports":[{"id":"dup","enabled":true,"listen_port":15002,"target_addr":"a.invalid:443"},{"id":" dup ","enabled":true,"listen_port":15003,"target_addr":"b.invalid:443"}]}}`, http.StatusBadRequest)
	var got store.Node
	if err := db.First(&got, node.ID).Error; err != nil || got.ConfigVersion != 4 || got.BrutalConfigJSON != before.BrutalConfigJSON {
		t.Errorf("错误配置未回滚，节点版本 %d: %v", got.ConfigVersion, err)
	}
	// --- 同一笔操作可以释放接管的 TCP 端口并交给自定义转发 ---
	post(`{"config":{"total_rate_mbps":100},"toggle_all_tcp":true}`, http.StatusOK)
	post(`{"config":`+customTCPFixture+`}`, http.StatusBadRequest)
	post(`{"config":`+customTCPFixture+`,"toggle_all_tcp":false}`, http.StatusOK)
}
