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

	// 第六轮 P2 (5.3): 同名同连接重复节点不变同步时 invalidated_refs=0 且手选持续有效；缩减时明确回报失效引用数。
	refresh(b, b)
	dupKeys := keys()
	if len(dupKeys) != 2 {
		t.Fatalf("预期 2 条等价重复节点，实际 %v", dupKeys)
	}
	check(dupKeys[0], "b.invalid")
	raw = b + "\n" + b
	stableRec := send(http.MethodPost, syncPath, "", 200)
	var syncStats struct {
		ParsedCount     int `json:"parsed_count"`
		InvalidatedRefs int `json:"invalidated_refs"`
	}
	if err := json.Unmarshal(stableRec.Body.Bytes(), &syncStats); err != nil || syncStats.ParsedCount != 2 || syncStats.InvalidatedRefs != 0 {
		t.Fatalf("重复节点未变同步不应产生失效引用: body=%s", stableRec.Body.String())
	}
	check(dupKeys[0], "b.invalid")
	raw = b
	shrinkRec := send(http.MethodPost, syncPath, "", 200)
	if err := json.Unmarshal(shrinkRec.Body.Bytes(), &syncStats); err != nil || syncStats.ParsedCount != 1 || syncStats.InvalidatedRefs != 2 {
		t.Fatalf("重复节点 2->1 缩减应明确回报失效引用数量 2: body=%s", shrinkRec.Body.String())
	}
	check(dupKeys[0], "")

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

func TestOfflineExternalDialerReferences(t *testing.T) {
	// --- 三跳逆序排列，模拟前置节点晚于落地节点出现的外部订阅 ---
	const chain = `proxies:
  - {name: end, type: http, server: end.invalid, port: 80, dialer-proxy: middle}
  - {name: middle, type: http, server: two.invalid, port: 80, dialer-proxy: entry}
  - {name: entry, type: http, server: one.invalid, port: 80}
  - {name: single, type: http, server: single.invalid, port: 80}`
	old := sub.ParseURILines(chain, nil, "")
	if len(old) != 4 {
		t.Fatal("原始链路解析失败")
	}
	previous := sub.MarshalParsedNodes(old)
	refresh := func(raw string) []sub.ProxyNodeIR {
		t.Helper()
		nodes := sub.ParseURILines(raw, nil, "")
		if len(nodes) != 4 || retainExternalRefs(previous, nodes) != nil {
			t.Fatal("同步链路失败")
		}
		return nodes
	}
	renamed := refresh(strings.NewReplacer("entry", "start", "middle", "relay").Replace(chain))
	for i, node := range renamed {
		if node.CatalogRef != fmt.Sprint(i) {
			t.Errorf("前置只改名时节点 %d 不应丢失套餐引用", i)
		}
	}
	changed := refresh(strings.Replace(chain, "one.invalid", "replacement.invalid", 1))
	for i, node := range changed {
		if (i < 3 && !strings.HasPrefix(node.CatalogRef, "n")) || (i == 3 && node.CatalogRef != "3") {
			t.Errorf("前置连接已改变，应仅保留独立节点的引用，节点 %d 结果错误", i)
		}
	}
	moved := refresh(strings.Replace(chain, "dialer-proxy: entry", "dialer-proxy: single", 1))
	if moved[2].CatalogRef != "2" || moved[3].CatalogRef != "3" || moved[1].CatalogRef == "1" || moved[0].CatalogRef == "0" {
		t.Fatal("改用另一个已有入口时，原有入口应保留引用，变动的分支应重新分配")
	}
	if err := retainExternalRefs(previous, []sub.ProxyNodeIR{{Name: "loop", DialerProxy: "loop"}}); err == nil {
		t.Fatal("不可达节点不能继承历史引用")
	}
}

func TestOfflineExternalDialerCatalog(t *testing.T) {
	broken := []sub.ProxyNodeIR{
		{Name: "lost", DialerProxy: "missing"},
		{Name: "loop", DialerProxy: "loop"},
		{Name: "single", Server: "single.invalid", Port: 80, Protocol: "http"},
		{Name: "legacy-direct", Server: "1.2.3.4", Port: 443, Protocol: "direct"},
	}
	source := store.ExternalSub{ID: 1, TagsJSON: "[]", ParsedNodesJSON: sub.MarshalParsedNodes(broken)}
	items, err := planCatalogItems(nil, nil, []store.ExternalSub{source}, nil)
	if err != nil || len(items) != 1 || items[0].Key != "ext:1:2" {
		t.Fatal("目录应排除旧缓存中的失效链路与非代理出站，并保留其他节点的历史位置")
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

	// 新 P1 (4.2): 旧缓存未解析 udp: false，升级后首次重同步出 DisableUDP=true 且其余连接参数/父链完全一致时，
	// 必须保留原 CatalogRef 及下游链路引用，不得静默丢失手选授权。
	legacyFront := sub.ProxyNodeIR{Name: "HK-01", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "hk.invalid", Port: 443, CatalogRef: "ref-front"}
	legacyExit := sub.ProxyNodeIR{Name: "US-Exit", Protocol: "socks5", Server: "us.invalid", Port: 1080, DialerProxy: "HK-01", CatalogRef: "ref-exit"}
	legacyRaw := sub.MarshalParsedNodes([]sub.ProxyNodeIR{legacyFront, legacyExit})
	resynced := []sub.ProxyNodeIR{
		{Name: "HK-01", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "hk.invalid", Port: 443, DisableUDP: true},
		{Name: "US-Exit", Protocol: "socks5", Server: "us.invalid", Port: 1080, DialerProxy: "HK-01", DisableUDP: true},
	}
	if err := retainExternalRefs(legacyRaw, resynced); err != nil || resynced[0].CatalogRef != "ref-front" || resynced[1].CatalogRef != "ref-exit" {
		t.Fatalf("仅因升级新增 DisableUDP=true 时不应丢失原有 CatalogRef: err=%v refs=[%q,%q]", err, resynced[0].CatalogRef, resynced[1].CatalogRef)
	}
	// 但若同时改了端口，仍必须分配新引用，不得冒领旧授权。
	mutated := []sub.ProxyNodeIR{
		{Name: "HK-01", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "hk.invalid", Port: 8443, DisableUDP: true},
	}
	if err := retainExternalRefs(legacyRaw, mutated); err != nil || mutated[0].CatalogRef == "ref-front" || mutated[0].CatalogRef == "" {
		t.Fatalf("连接端口已变化时不应借由 DisableUDP 兼容路径继承旧引用: err=%v ref=%q", err, mutated[0].CatalogRef)
	}

	// 第三轮 P1 (5.2): 同连接新出现仅 UDP 状态不同的节点 B 时，B 不得在精确轮抢走同名旧节点 A 的引用。
	ambiguousOld := sub.MarshalParsedNodes([]sub.ProxyNodeIR{
		{Name: "A", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, CatalogRef: "ref-A"},
	})
	ambiguousNext := []sub.ProxyNodeIR{
		{Name: "A", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: true},
		{Name: "B", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: false},
	}
	if err := retainExternalRefs(ambiguousOld, ambiguousNext); err != nil || ambiguousNext[0].CatalogRef != "ref-A" || ambiguousNext[1].CatalogRef == "ref-A" || ambiguousNext[1].CatalogRef == "" {
		t.Fatalf("同连接 UDP 分化时新节点 B 不得抢走旧节点 A 的引用: err=%v refs=[%q,%q]", err, ambiguousNext[0].CatalogRef, ambiguousNext[1].CatalogRef)
	}
	// 同连接同时改名并分化 UDP 状态时，两个候选均不得静默继承旧引用（歧义时 fail-closed）。
	ambiguousRenamed := []sub.ProxyNodeIR{
		{Name: "B", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: false},
		{Name: "C", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: true},
	}
	if err := retainExternalRefs(ambiguousOld, ambiguousRenamed); err != nil || ambiguousRenamed[0].CatalogRef == "ref-A" || ambiguousRenamed[1].CatalogRef == "ref-A" {
		t.Fatalf("同连接改名并分化 UDP 状态时不得静默继承旧引用: err=%v refs=[%q,%q]", err, ambiguousRenamed[0].CatalogRef, ambiguousRenamed[1].CatalogRef)
	}
	// 升级完成（RefVersion >= 2）后，UDP 能力的启用与禁用双向变更对称处理，不再触发历史兼容继承。
	upgradedRaw := sub.MarshalParsedNodes(ambiguousNext) // ambiguousNext[0]: DisableUDP=true (ref-A, v2), [1]: DisableUDP=false (ref-B, v2)
	refB := ambiguousNext[1].CatalogRef
	toggled := []sub.ProxyNodeIR{
		{Name: "A", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: false},
		{Name: "B", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: true},
	}
	if err := retainExternalRefs(upgradedRaw, toggled); err != nil || toggled[0].CatalogRef == "ref-A" || toggled[0].CatalogRef == refB || toggled[1].CatalogRef == "ref-A" || toggled[1].CatalogRef == refB {
		t.Fatalf("升级完成后 UDP 状态双向变更应一致分配新引用: err=%v refs=[%q,%q] old=[ref-A,%q]", err, toggled[0].CatalogRef, toggled[1].CatalogRef, refB)
	}
	singleV2 := sub.MarshalParsedNodes([]sub.ProxyNodeIR{
		{Name: "Solo", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "solo.invalid", Port: 443, CatalogRef: "ref-solo", RefVersion: externalRefVersionUDP},
	})
	soloDisabled := []sub.ProxyNodeIR{
		{Name: "Solo", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "solo.invalid", Port: 443, DisableUDP: true},
	}
	if err := retainExternalRefs(singleV2, soloDisabled); err != nil || soloDisabled[0].CatalogRef == "ref-solo" || soloDisabled[0].CatalogRef == "" {
		t.Fatalf("已记录 UDP 版本的单节点后续改为禁用 UDP 时不应再触发旧升级兼容: err=%v ref=%q", err, soloDisabled[0].CatalogRef)
	}

	// 第四轮 P1 (5.1): 两侧对称检测同连接“二变一”缩减与同名重复项，禁止跨记录转移手选引用及下游引用。
	twoWithChildren := sub.MarshalParsedNodes([]sub.ProxyNodeIR{
		{Name: "A", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: true, CatalogRef: "ref-A", RefVersion: externalRefVersionUDP},
		{Name: "B", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: false, CatalogRef: "ref-B", RefVersion: externalRefVersionUDP},
		{Name: "Exit-B", Protocol: "socks5", Server: "exit.invalid", Port: 1080, DialerProxy: "B", CatalogRef: "ref-exit-B", RefVersion: externalRefVersionUDP},
	})
	// 二变一：仅剩 A 且状态改为允许 UDP -> 新 A 与其下游不得冒领旧 B 及 Exit-B 的引用。
	shrinkToA := []sub.ProxyNodeIR{
		{Name: "A", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: false},
		{Name: "Exit-B", Protocol: "socks5", Server: "exit.invalid", Port: 1080, DialerProxy: "A"},
	}
	if err := retainExternalRefs(twoWithChildren, shrinkToA); err != nil || shrinkToA[0].CatalogRef == "ref-A" || shrinkToA[0].CatalogRef == "ref-B" || shrinkToA[1].CatalogRef == "ref-exit-B" {
		t.Fatalf("二变一且名称与 UDP 状态冲突时新 A 不得继承旧 B 或下游引用: err=%v refs=[%q,%q]", err, shrinkToA[0].CatalogRef, shrinkToA[1].CatalogRef)
	}
	// 反向二变一：仅剩 B 且状态改为禁用 UDP -> 新 B 不得冒领旧 A 的引用。
	shrinkToB := []sub.ProxyNodeIR{
		{Name: "B", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: true},
	}
	if err := retainExternalRefs(twoWithChildren, shrinkToB); err != nil || shrinkToB[0].CatalogRef == "ref-A" || shrinkToB[0].CatalogRef == "ref-B" {
		t.Fatalf("反向二变一且状态冲突时新 B 不得继承旧 A 的引用: err=%v ref=%q", err, shrinkToB[0].CatalogRef)
	}
	// 真正保留 B（名称与状态均匹配）时应正常延续 ref-B 与下游 ref-exit-B。
	keptB := []sub.ProxyNodeIR{
		{Name: "B", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "same.invalid", Port: 443, DisableUDP: false},
		{Name: "Exit-B", Protocol: "socks5", Server: "exit.invalid", Port: 1080, DialerProxy: "B"},
	}
	if err := retainExternalRefs(twoWithChildren, keptB); err != nil || keptB[0].CatalogRef != "ref-B" || keptB[1].CatalogRef != "ref-exit-B" {
		t.Fatalf("二变一中名称与状态均一致的保留项应延续原引用与下游引用: err=%v refs=[%q,%q]", err, keptB[0].CatalogRef, keptB[1].CatalogRef)
	}
	// 第五轮 P1 (5.2): 同连接且完全同名的重复项在连续不变同步时应稳定保留原引用，避免手选套餐每次同步都失效；
	// 仅在数量缩减/扩张或 UDP 状态出现歧义时拒绝盲配。
	dupSameNameOld := sub.MarshalParsedNodes([]sub.ProxyNodeIR{
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443, CatalogRef: "ref-dup-1", RefVersion: externalRefVersionUDP},
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443, CatalogRef: "ref-dup-2", RefVersion: externalRefVersionUDP},
	})
	dupUnchanged1 := []sub.ProxyNodeIR{
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443},
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443},
	}
	if err := retainExternalRefs(dupSameNameOld, dupUnchanged1); err != nil || dupUnchanged1[0].CatalogRef != "ref-dup-1" || dupUnchanged1[1].CatalogRef != "ref-dup-2" {
		t.Fatalf("内容不变的同名重复项首次同步不应丢失原引用: err=%v refs=[%q,%q]", err, dupUnchanged1[0].CatalogRef, dupUnchanged1[1].CatalogRef)
	}
	dupUnchanged2 := []sub.ProxyNodeIR{
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443},
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443},
	}
	if err := retainExternalRefs(sub.MarshalParsedNodes(dupUnchanged1), dupUnchanged2); err != nil || dupUnchanged2[0].CatalogRef != "ref-dup-1" || dupUnchanged2[1].CatalogRef != "ref-dup-2" {
		t.Fatalf("内容不变的同名重复项连续二次同步不应丢失原引用: err=%v refs=[%q,%q]", err, dupUnchanged2[0].CatalogRef, dupUnchanged2[1].CatalogRef)
	}
	dupSameNameNext := []sub.ProxyNodeIR{
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443},
	}
	if err := retainExternalRefs(dupSameNameOld, dupSameNameNext); err != nil || dupSameNameNext[0].CatalogRef == "ref-dup-1" || dupSameNameNext[0].CatalogRef == "ref-dup-2" {
		t.Fatalf("同连接同名重复项缩减时不得按数组顺序任意认领旧引用: err=%v ref=%q", err, dupSameNameNext[0].CatalogRef)
	}
	dupUDPMixedOld := sub.MarshalParsedNodes([]sub.ProxyNodeIR{
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443, DisableUDP: true, CatalogRef: "ref-udp-off", RefVersion: externalRefVersionUDP},
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443, DisableUDP: false, CatalogRef: "ref-udp-on", RefVersion: externalRefVersionUDP},
	})
	dupUDPMixedShrink := []sub.ProxyNodeIR{
		{Name: "Dup", Protocol: "ss", Method: "aes-256-gcm", Password: "p", Server: "dup.invalid", Port: 443, DisableUDP: false},
	}
	if err := retainExternalRefs(dupUDPMixedOld, dupUDPMixedShrink); err != nil || dupUDPMixedShrink[0].CatalogRef == "ref-udp-on" || dupUDPMixedShrink[0].CatalogRef == "ref-udp-off" {
		t.Fatalf("同名但不同 UDP 状态的重复项缩减为一条时存在歧义，不应继承旧引用: err=%v ref=%q", err, dupUDPMixedShrink[0].CatalogRef)
	}
}
