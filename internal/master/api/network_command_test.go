package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/hub"
)

func TestOfflineNetworkCommand(t *testing.T) {
	// --- 空主控没有节点。合法请求到达转发层后应报告离线，非法请求必须提前被拒绝 ---
	router := chi.NewRouter()
	registerAdminNodeRoutes(router, AdminDeps{Hub: hub.NewHub(nil)})
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"action":"shape_network","payload":{"rate_mbit":100}}`, http.StatusBadGateway},
		{`{"action":"shape_network","payload":{"off":true}}`, http.StatusBadGateway},
		{`{"action":"detect_network"}`, http.StatusBadGateway},
		{`{"action":"tcpfit_task_cancel_by_id","payload":{"task_id":"tf-one"}}`, http.StatusBadGateway},
		{`{"action":"tcpfit_task_cancel","payload":{}}`, http.StatusBadRequest},
		{`{"action":"tcpfit_task_cancel_by_id","payload":{"task_id":" "}}`, http.StatusBadRequest},
		{`{"action":"tcpfit_task_cancel_by_id","payload":{"task_id":"tf-one","task_id":"tf-two"}}`, http.StatusBadRequest},
		{`{"action":"shape_network"}`, http.StatusBadRequest},
		{`{"action":"shape_network","payload":{}}`, http.StatusBadRequest},
		{`{"action":"shape_network","payload":{"rate_mbit":"invalid"}}`, http.StatusBadRequest},
		{`{"action":"shape_network","payload":{"off":true,"rate_mbit":123}}`, http.StatusBadRequest},
		{`{"action":"detect_network","action":"rollback_network","payload":{}}`, http.StatusBadRequest},
		{`{"action":"shape_network","payload":{},"payload":{"off":true}}`, http.StatusBadRequest},
		{`{"action":"shape_network","payload":{"off":true}} {}`, http.StatusBadRequest},
		{`{"action":"open_firewall_port","payload":{"port":443,"protocol":"typo"}}`, http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/nodes/1/cmd", strings.NewReader(tc.body)))
		if w.Code != tc.want {
			t.Errorf("请求 %s 返回 %d，应为 %d", tc.body, w.Code, tc.want)
		}
	}
}
