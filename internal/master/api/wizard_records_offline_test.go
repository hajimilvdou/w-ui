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
)

// --- 模拟成功回执丢失，同一任务只复用配置完全匹配的记录 ---
func TestOfflineWizardRecords(t *testing.T) {
	st, send := offlinePlanRouter(t)
	const template = `{"Name":"demo (drool-abcdefghijklmnop)","ClientFamily":"clash","RuleSource":"loyalsoldier"}`
	check := func(resource, input, changed string) uint {
		t.Helper()
		path := resource + "?wizard=1"
		first := send(http.MethodPost, path, input, 201)
		again := send(http.MethodPost, path, input, 200)
		var result, replay struct{ ID uint }
		if json.Unmarshal(first.Body.Bytes(), &result) != nil || json.Unmarshal(again.Body.Bytes(), &replay) != nil ||
			result.ID == 0 || result.ID != replay.ID {
			t.Fatalf("%s 重试必须返回原编号", resource)
		}
		send(http.MethodPost, path, changed, 409)
		send(http.MethodPost, resource, input, 400)
		return result.ID
	}
	templateID := check("templates", template, strings.Replace(template, "loyalsoldier", "blackmatrix7", 1))
	plan := fmt.Sprintf(`{"Name":"demo","DefaultTemplateID":%d,"DefaultExpireDays":0,"TrafficLimitBytes":1024,"NodeTagsJSON":"[\"drool-abcdefghijklmnop\"]"}`, templateID)
	planID := check("plans", plan, strings.Replace(plan, "1024", "2048", 1))
	send(http.MethodPost, "plans?wizard=1", strings.Replace(plan, "abcdefghijklmnop", "ponmlkjihgfedcba", 1), 409)
	send(http.MethodPost, "plans?wizard=1", strings.Replace(plan, "demo", "other", 1), 409)
	send(http.MethodPost, "plans?wizard=1", `{"Name":"missing"}`, 400)
	var plans []store.Plan
	if err := st.DB().Find(&plans).Error; err != nil || len(plans) != 1 || plans[0].DefaultExpireDays != 0 || plans[0].TrafficLimitBytes != 1024 {
		t.Fatal("失败的重试不应新增套餐或改写原额度")
	}
	if err := st.DB().Model(&store.Plan{}).Where("id = ?", planID).Update("monthly_reset_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, "plans?wizard=1", plan, 409)
	send(http.MethodPost, "templates?wizard=1", `{"Name":"ordinary"}`, 400)
	if err := st.DB().Migrator().DropTable(&store.Plan{}); err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, "plans?wizard=1", plan, 500)
}

func TestOfflineWizardRecordExternal(t *testing.T) {
	calls := 0
	st, send := offlineAdminRouter(t, func(r chi.Router, deps AdminDeps) {
		registerExternalSubRoutes(r, deps.Store, func(context.Context, string, string) (string, error) {
			calls++
			return "socks5://example.invalid:1080#demo", nil
		})
	})
	const path = "external-subs?summary=1&wizard=1"
	const input = `{"name":"demo","source_type":"sub_url","url_or_uri":"feed.invalid","tags":["drool-abcdefghijklmnop","外部"]}`
	send(http.MethodPost, "external-subs?wizard=1", input, 400)
	send(http.MethodPost, path, strings.Replace(input, "drool-", "other-", 1), 400)
	first := send(http.MethodPost, path, input, 201)
	again := send(http.MethodPost, path, input, 200)
	if first.Body.String() != again.Body.String() || strings.TrimSpace(again.Body.String()) != `{"external_sub":{"ID":1},"parsed_count":1}` {
		t.Fatal("重试应只返回原编号和节点数")
	}
	for _, changed := range []string{
		strings.Replace(input, "feed.invalid", "other.invalid", 1),
		strings.Replace(input, "abcdefghijklmnop", "ponmlkjihgfedcba", 1),
		strings.Replace(input, "demo", "changed", 1),
	} {
		if rec := send(http.MethodPost, path, changed, 409); strings.Contains(rec.Body.String(), ".invalid") {
			t.Fatal("冲突响应不应包含来源地址")
		}
	}
	if err := st.DB().Model(&store.ExternalSub{}).Where("id = 1").Update("parsed_nodes_json", "[]").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, path, input, 409)
	if err := st.DB().Migrator().DropTable(&store.ExternalSub{}); err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, path, input, 500)
	if calls != 1 {
		t.Fatalf("重试不应重复拉取，实际调用 %d 次", calls)
	}
}
