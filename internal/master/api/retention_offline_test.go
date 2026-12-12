package api

import (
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
	send := func(body string, status int) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("更新留存设置返回 %d，期望 %d", rec.Code, status)
		}
	}
	send(`{"probe_latency_retention_days":"106752","probe_metrics_retention_days":"15"}`, http.StatusBadRequest)
	send(`{"probe_metrics_retention_days":"1.5"}`, http.StatusBadRequest)
	send(`{"probe_traffic_retention_days":"0"}`, http.StatusBadRequest)
	ctx := t.Context()
	if st.GetSetting(ctx, store.SettingMetricsRetentionDays, "") != "7" {
		t.Fatal("校验失败不应部分保存其他设置")
	}
	send(`{"probe_latency_retention_days":" 14 ","probe_metrics_retention_days":"30","probe_traffic_retention_days":"90"}`, http.StatusOK)
	if st.GetSetting(ctx, store.SettingLatencyRetentionDays, "") != "14" || st.GetSetting(ctx, store.SettingMetricsRetentionDays, "") != "30" {
		t.Fatal("有效的留存设置未正常保存")
	}
}
