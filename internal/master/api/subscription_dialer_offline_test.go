package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

func TestOfflineSubscriptionExternalDialer(t *testing.T) {
	f := newSubscriptionFixture(t)
	// --- 落地节点先出现，入口与本地节点同名。前置引用必须在此来源内解析 ---
	raw := `proxies:
  - name: linked
    type: http
    server: destination.invalid
    port: 80
    dialer-proxy: entry-old
  - {name: entry-old, type: http, server: external.invalid, port: 80}
  - {name: second, type: http, server: second.invalid, port: 80, dialer-proxy: linked}`
	parsed := sub.ParseURILines(raw, nil, "")
	if len(parsed) != 3 || parsed[0].DialerProxy != "entry-old" || parsed[2].DialerProxy != "linked" {
		t.Fatal("导入外部订阅时丢失前置节点")
	}
	if filtered := sub.ParseURILines(raw, nil, "^entry-old$"); len(filtered) != 0 {
		t.Fatal("入口被过滤后仍将依赖它的节点写入目录")
	}
	source := store.ExternalSub{Name: "source", SourceType: "manual_uri", Enabled: true, ParsedNodesJSON: sub.MarshalParsedNodes(parsed)}
	db := f.st.DB()
	if err := db.Create(&source).Error; err != nil {
		t.Fatal(err)
	}
	key := func(ref string) string { return externalNodeKey(source.ID, ref) }
	local := fmt.Sprintf("inb:%d", f.inbound.ID)
	selectNodes := func(keys ...string) {
		t.Helper()
		explicit := true
		data, err := json.Marshal(planNodeOverridesDoc{
			ExplicitSelection: &explicit,
			SelectedKeys:      keys,
			Items:             map[string]store.PlanNodeOverride{key("1"): {Alias: "source-alias"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&f.plan).Updates(map[string]any{"use_plan_node_names": true, "node_overrides_json": string(data)}).Error; err != nil {
			t.Fatal(err)
		}
		f.user.Plan = f.plan
		if _, err := f.user.NodePolicy(); err != nil {
			t.Fatal(err)
		}
	}
	selectNodes(key("2"), local, key("0"))
	if nodes := BuildUserNodesIR(t.Context(), f.st, &f.user); len(nodes) != 1 || nodes[0].Name != f.inbound.Name {
		t.Fatal("缺少外部入口授权时误用同名本地入口或保留间接依赖")
	}
	selectNodes(key("2"), local, key("0"), key("1"))
	nodes := BuildUserNodesIR(t.Context(), f.st, &f.user)
	if len(nodes) != 4 || !nodes[0].IsExternal || nodes[0].DialerProxy != "linked" || nodes[2].DialerProxy != "source-alias" {
		t.Fatal("授权完整后顺序或入口别名未正确绑定")
	}
	if resp := f.pull("clash"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `dialer-proxy: "source-alias"`) {
		t.Fatal("外部前置节点未按授权别名输出")
	}
	// --- 用原订阅的引用下发改名后的三跳链，入口仍使用套餐别名 ---
	renamed := strings.NewReplacer("entry-old", "entry-new", "linked", "relay").Replace(raw)
	if err := db.Model(&source).Update("url_or_uri", renamed).Error; err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	registerExternalSubRoutes(router, f.st, nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/external-subs/%d/sync", source.ID), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("同步改名后的链路失败，状态码 %d", rec.Code)
	}
	nodes = BuildUserNodesIR(t.Context(), f.st, &f.user)
	if len(nodes) != 4 || nodes[0].DialerProxy != "relay" || nodes[2].DialerProxy != "source-alias" {
		t.Fatal("同步改名后套餐顺序、入口别名或下游关系发生变化")
	}
	selectNodes(key("2"), key("0"), key("1"))
	if err := db.Model(&source).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if nodes := BuildUserNodesIR(t.Context(), f.st, &f.user); len(nodes) != 0 {
		t.Fatal("停用外部来源后仍有链路被授权")
	}
}

func TestOfflineSubscriptionExternalExit(t *testing.T) {
	f := newSubscriptionFixture(t)
	f.user.Plan = f.plan
	chain := store.ChainRoute{Name: "external", ChainType: "node_to_http", DeliveryMode: "client_dialer",
		TransitNodeID: f.inbound.NodeID, TransitInboundID: f.inbound.ID, Enabled: true,
		ExitHost: "example.invalid", ExitPort: 80, ExitUsername: " sample ", ExitPassword: " a:b+% "}
	if err := f.st.DB().Create(&chain).Error; err != nil {
		t.Fatal(err)
	}
	nodes, err := buildUserNodesIR(f.st.ReadDB(), &f.user)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[1].DialerKey != nodes[0].NodeKey || nodes[1].Port != chain.ExitPort ||
		nodes[1].Username != chain.ExitUsername || nodes[1].Password != chain.ExitPassword {
		t.Fatal("客户端链路未原样保留出口配置")
	}
}

func TestOfflineSubscriptionHiddenLandingURI(t *testing.T) {
	f := newSubscriptionFixture(t)
	db := f.st.DB()
	landing := store.Inbound{NodeID: f.inbound.NodeID, Tag: "landing", Name: "landing", Protocol: "http", ListenPort: 8443, Enabled: true}
	if err := db.Create(&landing).Error; err != nil {
		t.Fatal(err)
	}
	chain := store.ChainRoute{Name: "linked", DeliveryMode: "client_dialer", TransitInboundID: f.inbound.ID,
		LandingInboundID: landing.ID, HideLandingNode: true, Enabled: true}
	if err := db.Create(&chain).Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("clash"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `dialer-proxy: "entry-old"`) {
		t.Fatal("支持前置依赖的格式未保留链路")
	}

	router := chi.NewRouter()
	registerAdminUserRoutes(router, AdminDeps{Store: f.st})
	rec := httptest.NewRecorder()
	path := fmt.Sprintf("users/%d/uris", f.user.ID)
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/"+path, nil))
	var result struct {
		Count  int               `json:"count"`
		Base64 string            `json:"base64"`
		Nodes  []sub.ProxyNodeIR `json:"nodes"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil ||
		result.Count != 1 || len(result.Nodes) != 1 || result.Nodes[0].Port != f.inbound.ListenPort {
		t.Fatal("管理员分享链接列表包含隐藏落地节点")
	}
	for _, encoded := range []string{result.Base64, f.pull("base64").Body.String()} {
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || !strings.Contains(string(decoded), f.inbound.Name) ||
			strings.Contains(string(decoded), ":8443") || strings.Contains(string(decoded), "\n") {
			t.Fatal("链路被降为独立直连链接")
		}
	}
	// --- 手动勾选的原始落地节点仍有独立授权，合成副本不应再重复导出 ---
	f.user.Plan = f.plan
	f.user.Plan.NodeOverridesJSON = fmt.Sprintf(`{"selected_keys":["inb:%d","inb:%d"]}`, f.inbound.ID, landing.ID)
	nodes := BuildUserNodesIR(t.Context(), f.st, &f.user)
	_, exported := sub.ExportURIs(nodes)
	if len(nodes) != 3 || len(exported) != 2 || exported[1].Port != landing.ListenPort {
		t.Fatal("显式授权的原始落地节点导出不正确")
	}
}
