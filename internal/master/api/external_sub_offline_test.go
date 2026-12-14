package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
)

func TestOfflineExternalBodyLimit(t *testing.T) {
	const limit = 4 << 20
	body := strings.Repeat("x", limit)
	if raw, err := readSubscriptionBody(strings.NewReader(body)); err != nil || raw != body {
		t.Fatal("刚好达到上限的订阅应完整读取")
	}
	if raw, err := readSubscriptionBody(strings.NewReader(body + "x")); err == nil || raw != "" {
		t.Fatal("超限不能返回截断内容")
	}
}

func TestOfflineExternalRefresh(t *testing.T) {
	const source = "external-subs"
	const syncPath = source + "/1/sync"
	const payload = `{"name":"demo","source_type":"sub_url","url_or_uri":"https://feed.invalid/list","tags":["group"]}`
	const valid = "socks5://example.invalid:1080#item"
	// --- 所有拉取都由内存函数代替，无监听、无出站请求 ---
	raw := valid
	var failure error
	var onFetch func()
	st, send := offlineAdminRouter(t, func(router chi.Router, deps AdminDeps) {
		registerExternalSubRoutes(router, deps.Store, func(context.Context, string, string) (string, error) {
			if onFetch != nil {
				onFetch()
			}
			return raw, failure
		})
	})
	db := st.DB()
	exec := func(sql string) {
		t.Helper()
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	load := func() store.ExternalSub {
		t.Helper()
		var row store.ExternalSub
		if err := db.First(&row, 1).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	send(http.MethodPost, source, payload, 201)
	first := load()
	if first.LastSyncAt == nil || !strings.Contains(first.ParsedNodesJSON, "group") {
		t.Fatal("未保存同步时间或节点标签")
	}
	checkUnchanged := func() {
		t.Helper()
		got := load()
		if got.ParsedNodesJSON != first.ParsedNodesJSON || got.LastSyncAt == nil || !got.LastSyncAt.Equal(*first.LastSyncAt) {
			t.Fatal("失败时覆盖了上次成功同步的节点或时间")
		}
	}
	for _, content := range []string{"", "<html>error</html>", valid + "到期", "socks5://", valid + "\nsocks5://example.invalid:65536"} {
		raw = content
		send(http.MethodPost, syncPath, "", 502)
		checkUnchanged()
	}
	// --- 第一条节点可用，第二条配置损坏时也必须保留完整旧快照 ---
	raw = valid + "-changed\n# comment\nsocks5://private-source-detail.invalid:bad"
	if rec := send(http.MethodPost, syncPath, "", 502); !strings.Contains(rec.Body.String(), "第 3 行") || strings.Contains(rec.Body.String(), "private-source-detail") {
		t.Fatal("错误消息应定位到行号且不能泄露原文")
	}
	checkUnchanged()
	raw = `proxies:
  - {name: first, type: http, server: first.invalid, port: 80}
  - {name: private-source-detail, type: http, server: next.invalid, port: 80, port: 81}`
	if rec := send(http.MethodPost, syncPath, "", 502); strings.Contains(rec.Body.String(), "private-source-detail") {
		t.Fatal("解析失败泄露了节点配置")
	}
	checkUnchanged()
	failure = errors.New("private-fetch-detail")
	if rec := send(http.MethodPost, syncPath, "", 502); strings.Contains(rec.Body.String(), failure.Error()) {
		t.Fatal("泄露了上游请求详情")
	}
	failure = nil
	raw = valid + "-new"
	exec("CREATE TRIGGER block_sync BEFORE UPDATE ON external_subs BEGIN SELECT RAISE(ABORT, 'test-db-error'); END")
	if rec := send(http.MethodPost, syncPath, "", 500); strings.Contains(rec.Body.String(), "test-db-error") {
		t.Fatal("泄露了数据库详情")
	}
	checkUnchanged()
	exec("DROP TRIGGER block_sync")
	// --- 在旧请求等待期间，另一次刷新已经提交 ---
	onFetch = func() {
		onFetch = nil
		send(http.MethodPost, syncPath, "", 200)
		raw = valid + "-stale"
	}
	send(http.MethodPost, syncPath, "", 409)
	if current := load(); !strings.Contains(current.ParsedNodesJSON, "item-new") {
		t.Fatal("迟到的响应覆盖了较新的刷新结果")
	}
	exec("UPDATE external_subs SET tags_json = 'broken'")
	onFetch = func() { t.Fatal("标签损坏时不应拉取") }
	send(http.MethodPost, syncPath, "", 500)
	send(http.MethodDelete, source+"/1", "", 200)
	send(http.MethodDelete, source+"/1", "", 404)
	send(http.MethodPost, syncPath, "", 404)
}

func TestOfflineExternalFilterValidation(t *testing.T) {
	st, send := offlineAdminRouter(t, func(router chi.Router, deps AdminDeps) {
		registerAdminSettingsRoutes(router, deps)
		registerExternalSubRoutes(router, deps.Store, nil)
	})
	ctx := context.Background()
	old := st.GetSetting(ctx, store.SettingExternalNodeFilter, "")
	const malformed = `{"external_node_filter_regex":"[","panel_domain":"changed.invalid"}`
	send(http.MethodPut, "settings", malformed, 400)
	if st.GetSetting(ctx, store.SettingExternalNodeFilter, "") != old || st.GetSetting(ctx, store.SettingPanelDomain, "") == "changed.invalid" {
		t.Fatal("无效正则导致设置部分写入")
	}
	// --- 模拟旧版已经保存的无效表达式，不能按无过滤规则继续导入 ---
	if err := st.SetSetting(ctx, store.SettingExternalNodeFilter, "["); err != nil {
		t.Fatal(err)
	}
	const input = `{"raw":"socks5://node.invalid#demo"}`
	send(http.MethodPost, "external-subs/parse-preview", input, 400)
	send(http.MethodPut, "settings", `{"external_node_filter_regex":"^demo$"}`, 200)
	if rec := send(http.MethodPost, "external-subs/parse-preview", input, 200); !strings.Contains(rec.Body.String(), `"count":0`) {
		t.Fatal("修复后的表达式未生效")
	}
}

func TestOfflineExternalSummary(t *testing.T) {
	st, send := offlineAdminRouter(t, func(router chi.Router, deps AdminDeps) {
		registerExternalSubRoutes(router, deps.Store, nil)
	})
	const list = "external-subs?summary=1"
	const preview = "external-subs/parse-preview"
	const sample = `{"raw":"socks5://example.invalid#detail"}`
	const entry = `{"name":"demo","url_or_uri":"socks5://example.invalid#detail","tags":["hidden"]}`
	check := func(method, path, body string, status int, want string) {
		t.Helper()
		rec := send(method, path, body, status)
		var got, expected any
		if json.Unmarshal(rec.Body.Bytes(), &got) != nil || json.Unmarshal([]byte(want), &expected) != nil {
			t.Fatal("摘要必须返回有效 JSON")
		}
		if !reflect.DeepEqual(got, expected) {
			t.Error("摘要字段或数量错误", path)
		}
	}
	check(http.MethodGet, list, "", 200, "[]")
	for path, body := range map[string]string{
		preview + "?summary=1": `{"raw":"\n\nsocks5://example.invalid:0"}`,
		list:                   `{"name":"demo","url_or_uri":"\n\nsocks5://example.invalid:0"}`,
	} {
		if !strings.Contains(send(http.MethodPost, path, body, 400).Body.String(), "第 3 行") {
			t.Fatal("预览和保存应按粘贴原文定位错误")
		}
	}
	check(http.MethodPost, preview+"?summary=1", sample, 200, `{"count":1}`)
	check(http.MethodPost, list, entry, 201, `{"external_sub":{"ID":1},"parsed_count":1}`)
	check(http.MethodGet, list, "", 200, `[{"ID":1,"Name":"demo","SourceType":"manual_uri","ParsedCount":1}]`)
	// --- 旧接口仍返回原始数据，摘要查询不会修改订阅 ---
	if !strings.Contains(send(http.MethodGet, "external-subs", "", 200).Body.String(), "example.invalid") ||
		!strings.Contains(send(http.MethodPost, preview, sample, 200).Body.String(), "example.invalid") {
		t.Fatal("旧版列表或预览不兼容")
	}
	for _, raw := range []string{"broken", "null", "{}"} {
		if err := st.DB().Model(&store.ExternalSub{}).Where("id = ?", 1).Update("parsed_nodes_json", raw).Error; err != nil {
			t.Fatal(err)
		}
		check(http.MethodGet, list, "", 200, `[{"ID":1,"Name":"demo","SourceType":"manual_uri","ParsedCount":null}]`)
	}
}

func TestOfflineExternalImport(t *testing.T) {
	const source = "external-subs"
	st, send := offlineAdminRouter(t, func(router chi.Router, deps AdminDeps) {
		registerExternalSubRoutes(router, deps.Store, func(context.Context, string, string) (string, error) {
			return "", nil
		})
	})
	send(http.MethodPost, source+"/parse-preview", `{"raw":"invalid"}`, 200)
	send(http.MethodPost, source+"/parse-preview", `{"raw":"socks5://one.invalid\nsocks5://two.invalid:0"}`, 400)
	send(http.MethodPost, source, `{"name":"manual","source_type":"manual_uri","url_or_uri":"socks5://one.invalid\nsocks5://two.invalid:bad"}`, 400)
	send(http.MethodPost, source, `{"name":"unknown","source_type":"other","url_or_uri":"https://feed.invalid/"}`, 400)
	send(http.MethodPost, source, `{"name":"bad","source_type":"manual_uri","url_or_uri":"invalid"}`, 400)
	send(http.MethodPost, source, `{"name":"empty","source_type":"sub_url","url_or_uri":"https://feed.invalid/"}`, 502)
	const item = `{"name":"manual","source_type":"manual_uri","url_or_uri":"socks5://example.invalid"}`
	send(http.MethodPost, source, item, 201)
	send(http.MethodPost, source, item, 400)
	send(http.MethodPost, source+"/1/sync", "", 200)
	send(http.MethodGet, source, "", 200)
	if err := st.DB().Migrator().DropTable(&store.ExternalSub{}); err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, source, "", 500)
	send(http.MethodGet, source+"?summary=1", "", 500)
	send(http.MethodPost, source+"/1/sync", "", 500)
	send(http.MethodDelete, source+"/1", "", 500)
	send(http.MethodPost, source, item, 500)
}
