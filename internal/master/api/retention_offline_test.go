package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
)

func TestOfflineRetentionSettingsAtomicValidation(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	router := chi.NewRouter()
	registerAdminSettingsRoutes(router, AdminDeps{Store: st})
	send := func(body string, status int) map[string]string {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("更新留存设置返回 %d，期望 %d", rec.Code, status)
		}
		var reply struct {
			Normalized map[string]string `json:"normalized"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Normalized
	}
	send(`{"probe_latency_retention_days":"106752","probe_metrics_retention_days":"15"}`, http.StatusBadRequest)
	send(`{"probe_metrics_retention_days":"1.5"}`, http.StatusBadRequest)
	send(`{"probe_traffic_retention_days":"0"}`, http.StatusBadRequest)
	ctx := t.Context()
	if st.GetSetting(ctx, store.SettingMetricsRetentionDays, "") != "7" {
		t.Fatal("校验失败不应部分保存其他设置")
	}
	values := send(`{"probe_latency_retention_days":" 14 ","probe_metrics_retention_days":"030","probe_traffic_retention_days":"90","probe_site_title":"demo"}`, http.StatusOK)
	if len(values) != 3 || values[store.SettingLatencyRetentionDays] != "14" || values[store.SettingMetricsRetentionDays] != "30" || values[store.SettingTrafficRetentionDays] != "90" {
		t.Fatal("回执应仅包含服务端确认的规范化留存值")
	}
	if st.GetSetting(ctx, store.SettingLatencyRetentionDays, "") != "14" || st.GetSetting(ctx, store.SettingMetricsRetentionDays, "") != "30" {
		t.Fatal("有效的留存设置未正常保存")
	}
}
