package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

func TestOfflinePlanCatalogFailure(t *testing.T) {
	for _, table := range []string{"nodes", "inbounds", "external_subs", "chain_routes"} {
		t.Run(table, func(t *testing.T) {
			st, send := offlineAdminRouter(t, registerAdminPlanRoutes)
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

func TestOfflinePlanCatalogDialers(t *testing.T) {
	st, send := offlineAdminRouter(t, registerAdminPlanRoutes)
	// --- 两个来源使用同一组名称，且落地节点排在入口之前 ---
	nodes := []sub.ProxyNodeIR{
		{Name: "last", CatalogRef: "nL", DialerProxy: "middle", Protocol: "http", Server: "hidden.invalid", Port: 80},
		{Name: "middle", CatalogRef: "nM", DialerProxy: "entry", Protocol: "http", Server: "hidden.invalid", Port: 80},
		{Name: "entry", CatalogRef: "nE", Protocol: "http", Server: "hidden.invalid", Port: 80},
	}
	for _, name := range []string{"first", "second"} {
		source := store.ExternalSub{Name: name, Enabled: true, ParsedNodesJSON: sub.MarshalParsedNodes(nodes)}
		if err := st.DB().Create(&source).Error; err != nil {
			t.Fatal(err)
		}
	}
	rec := send(http.MethodGet, "plans/catalog", "", 200)
	var result struct {
		Nodes []struct {
			Key       string
			DialerKey string `json:"dialer_key"`
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || len(result.Nodes) != 6 ||
		strings.Contains(rec.Body.String(), "hidden.invalid") {
		t.Fatal("外部链路目录不完整或包含连接详情")
	}
	for i, prefix := range []string{"ext:1:", "ext:2:"} {
		group := result.Nodes[i*3 : i*3+3]
		if group[0].Key != prefix+"nL" || group[0].DialerKey != prefix+"nM" ||
			group[1].DialerKey != prefix+"nE" || group[2].DialerKey != "" {
			t.Fatal("目录未按来源提供准确的直接前置引用")
		}
	}
}

func TestOfflinePlanCatalogProjection(t *testing.T) {
	st, send := offlineAdminRouter(t, registerAdminPlanRoutes)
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
	if len(result.Chains) != 1 || len(result.Chains[0]) != 6 || result.Chains[0]["Enabled"] != chain.Enabled || result.Chains[0]["TransitInboundID"] != float64(inb.ID) || result.Chains[0]["ID"] != float64(chain.ID) || result.Chains[0]["Name"] != chain.Name || result.Chains[0]["ChainType"] != chain.ChainType || result.Chains[0]["DeliveryMode"] != chain.DeliveryMode {
		t.Fatal("转发链目录应只返回编辑套餐所需的四个字段")
	}
	// --- 只有启用并隐藏落地的链路影响自动分配，停用后立即移除提示 ---
	for _, enabled := range []bool{true, false} {
		if err := st.DB().Model(&chain).Updates(map[string]any{
			"enabled": enabled, "hide_landing_node": true, "landing_inbound_id": inb.ID,
		}).Error; err != nil {
			t.Fatal(err)
		}
		body := send(http.MethodGet, path, "", 200).Body.String()
		if strings.Contains(body, `"hidden_landing":true`) != enabled || strings.Contains(body, "LandingInboundID") {
			t.Fatal("目录应仅标记自动分配时隐藏的落地节点")
		}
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
