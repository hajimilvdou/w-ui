package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

func TestOfflineExternalPlanReferences(t *testing.T) {
	const a = "socks5://a.invalid#A"
	const b = "socks5://b.invalid#B"
	const c = "socks5://c.invalid#C"
	var raw string
	st, send := offlineAdminRouter(t, func(router chi.Router, deps AdminDeps) {
		registerUpdaterAndCertRoutes(router, deps)
		registerExternalSubRoutes(router, deps.Store, func(context.Context, string, string) (string, error) {
			return raw, nil
		})
	})
	// --- 模拟升级前的记录，第二行被过滤，解析器行号与套餐下标不同 ---
	legacy := sub.ParseURILines(a+"\n# skip\n"+b, nil, "")
	source := store.ExternalSub{Name: "sample", SourceType: "sub_url", URLOrURI: "https://feed.invalid/", ParsedNodesJSON: sub.MarshalParsedNodes(legacy)}
	if err := st.DB().Create(&source).Error; err != nil {
		t.Fatal(err)
	}
	syncPath := fmt.Sprintf("external-subs/%d/sync", source.ID)
	refresh := func(lines ...string) {
		t.Helper()
		raw = strings.Join(lines, "\n")
		send(http.MethodPost, syncPath, "", 200)
	}
	keys := func() []string {
		t.Helper()
		rec := send(http.MethodGet, "plans/catalog", "", 200)
		var response struct{ Nodes []struct{ Key string } }
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(response.Nodes))
		for i, item := range response.Nodes {
			out[i] = item.Key
		}
		return out
	}
	old := keys()
	if len(old) != 2 || old[0] != "ext:1:0" || old[1] != "ext:1:1" {
		t.Fatal("旧版套餐引用不兼容")
	}
	user := store.User{Plan: store.Plan{UsePlanNodeNames: true}}
	check := func(key, server string) {
		t.Helper()
		user.Plan.NodeOverridesJSON = fmt.Sprintf(`{"selected_keys":[%q],"items":{%q:{"alias":"custom","multiplier":2.5}}}`, key, key)
		got, err := buildUserNodesIR(st.ReadDB(), &user)
		if err != nil {
			t.Fatal(err)
		}
		if server == "" {
			if len(got) != 0 {
				t.Fatal("已移除的节点仍向套餐下发其他节点")
			}
		} else if len(got) != 1 || got[0].Server != server || got[0].Name != "custom" || got[0].Multiplier != 2.5 {
			t.Fatal("套餐引用、别名或倍率与预期节点不符")
		}
	}
	check(old[0], "a.invalid")
	refresh(b, c, a+"-renamed")
	check(old[0], "a.invalid")
	check(old[1], "b.invalid")
	first := keys()
	if len(first) != 3 || first[0] != old[1] || first[2] != old[0] || first[1] == old[0] || first[1] == old[1] {
		t.Fatal("换序后目录与套餐引用不一致")
	}
	check(first[1], "c.invalid")
	refresh(c, b)
	check(old[0], "")
	check(first[1], "c.invalid")
	refresh("socks5://d.invalid#A", b, c)
	check(old[0], "")
	check(old[1], "b.invalid")
	check(first[1], "c.invalid")
	user.Plan.NodeOverridesJSON = "{}"
	if got, err := buildUserNodesIR(st.ReadDB(), &user); err != nil || len(got) != 3 || got[0].Server != "d.invalid" || got[1].Server != "b.invalid" || got[2].Server != "c.invalid" {
		t.Fatal("默认套餐应保持上游最新顺序")
	}
	// --- 同一连接有多个名称时，只继承可对应的名称，避免重复使用同一引用 ---
	refresh(b, b+"-copy")
	twins := keys()
	if len(twins) != 2 || twins[0] != old[1] || twins[1] == twins[0] {
		t.Fatal("重复连接未分配独立引用")
	}
	refresh(b+"-copy", b)
	if swapped := keys(); len(swapped) != 2 || swapped[0] != twins[1] || swapped[1] != twins[0] {
		t.Fatal("重复连接换序后名称错位")
	}
	refresh(b + "-copy")
	check(old[1], "")
	check(twins[1], "b.invalid")

	// --- 历史引用一旦重复，拒绝覆盖原记录，也不能交给编辑器保存 ---
	const broken = `[{"catalog_ref":"0"},{"catalog_ref":"0"}]`
	if err := st.DB().Model(&source).Update("parsed_nodes_json", broken).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, "plans/catalog", "", 503)
	send(http.MethodPost, syncPath, "", 500)
	if _, err := buildUserNodesIR(st.ReadDB(), &user); err == nil {
		t.Fatal("订阅输出接受了重复引用")
	}
	if err := st.DB().First(&source, source.ID).Error; err != nil || source.ParsedNodesJSON != broken {
		t.Fatal("历史数据异常时不应覆盖原记录")
	}
}

func TestOfflineExternalConnectionChange(t *testing.T) {
	original := sub.ProxyNodeIR{Name: "A", Protocol: "socks5", Server: "a.invalid", Port: 1080, CatalogRef: "0"}
	raw := sub.MarshalParsedNodes([]sub.ProxyNodeIR{original})
	changed := original
	changed.Port++
	nodes := []sub.ProxyNodeIR{changed}
	if err := retainExternalRefs(raw, nodes); err != nil || nodes[0].CatalogRef == "" || nodes[0].CatalogRef == original.CatalogRef {
		t.Fatal("同名但连接参数改变后不应继承旧套餐引用")
	}
	reappeared := []sub.ProxyNodeIR{original}
	if err := retainExternalRefs(sub.MarshalParsedNodes(nodes), reappeared); err != nil || reappeared[0].CatalogRef == original.CatalogRef || reappeared[0].CatalogRef == nodes[0].CatalogRef {
		t.Fatal("节点重新出现不应自动恢复已失效的引用")
	}
	if _, err := externalCatalogNodes(`[{"catalog_ref":"0"},{}]`); err == nil {
		t.Fatal("新旧标识混存时不应退回按位置绑定")
	}
}
