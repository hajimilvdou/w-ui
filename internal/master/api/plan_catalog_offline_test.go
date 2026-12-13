package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"w-ui/internal/master/store"
)

func TestOfflinePlanCatalogFailure(t *testing.T) {
	for _, table := range []string{"nodes", "inbounds", "external_subs", "chain_routes"} {
		t.Run(table, func(t *testing.T) {
			st, send := offlineAdminRouter(t, registerUpdaterAndCertRoutes)
			if err := st.DB().Migrator().DropTable(table); err != nil {
				t.Fatal(err)
			}
			resp := send(http.MethodGet, "plans/catalog", "", 503)
			if strings.Contains(resp.Body.String(), `"nodes"`) || strings.Contains(resp.Body.String(), "no such table") {
				t.Fatal("查询失败不应返回残缺目录或数据库错误")
			}
		})
	}
}

func TestOfflinePlanCatalogProjection(t *testing.T) {
	st, send := offlineAdminRouter(t, registerUpdaterAndCertRoutes)
	const path = "plans/catalog"
	empty := send(http.MethodGet, path, "", 200)
	if !strings.Contains(empty.Body.String(), `"nodes":[]`) || !strings.Contains(empty.Body.String(), `"chains":[]`) {
		t.Fatal("空目录必须返回两个空列表")
	}
	node := store.Node{Name: "group", TrafficMultiplier: 1.5}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	inb := store.Inbound{NodeID: node.ID, Name: "entry", Tag: "test", Protocol: "offline", TagsJSON: `["group"]`}
	if err := st.DB().Create(&inb).Error; err != nil {
		t.Fatal(err)
	}
	chain := store.ChainRoute{Name: "route", TransitNodeID: node.ID, TransitInboundID: inb.ID, ExitHost: "hidden.invalid"}
	if err := st.DB().Create(&chain).Error; err != nil {
		t.Fatal(err)
	}
	resp := send(http.MethodGet, path, "", 200)
	var result struct {
		Nodes []struct {
			Key, Name, Protocol string
			Multiplier          float64
			Tags                []string
		}
		Chains []map[string]any
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Nodes) != 1 || result.Nodes[0].Key != "inb:1" || result.Nodes[0].Name != "entry" || result.Nodes[0].Protocol != "OFFLINE" || result.Nodes[0].Multiplier != 1.5 || len(result.Nodes[0].Tags) != 1 {
		t.Fatal("目录缺少套餐编辑所需的节点字段")
	}
	if len(result.Chains) != 1 || len(result.Chains[0]) != 4 || result.Chains[0]["ID"] != float64(chain.ID) || result.Chains[0]["Name"] != chain.Name || result.Chains[0]["ChainType"] != chain.ChainType || result.Chains[0]["DeliveryMode"] != chain.DeliveryMode {
		t.Fatal("转发链目录应只返回编辑套餐所需的四个字段")
	}
	if err := st.DB().Model(&node).Update("traffic_multiplier", 0).Error; err != nil {
		t.Fatal(err)
	}
	free := send(http.MethodGet, path, "", 200)
	if !strings.Contains(free.Body.String(), `"multiplier":0`) {
		t.Fatal("免费服务器在套餐目录中必须保持零倍率")
	}
	if err := st.DB().Model(&inb).Update("tags_json", "broken").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, path, "", 503)
}
