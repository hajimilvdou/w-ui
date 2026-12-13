package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func TestOfflineUsageReadFailure(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	h := hub.NewHub(st)
	router := chi.NewRouter()
	registerAdminNodeRoutes(router, AdminDeps{Store: st, Hub: h})
	// --- 旧配置的大小写和空格不能让管理页、公开探针和账本使用不同口径 ---
	node := store.Node{Name: "public", PublicVisible: true, MonthlyQuotaBytes: 100, TrafficOffsetTx: 5, TrafficCalcMode: " UP_ONLY "}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	read := func(code int) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
		if rec.Code != code {
			t.Errorf("服务器列表返回 %d，预期 %d", rec.Code, code)
		}
		if code == http.StatusOK {
			var data []struct {
				Used int64  `json:"monthly_used_bytes"`
				Mode string `json:"traffic_calc_mode"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil || len(data) != 1 || data[0].Used != 5 || data[0].Mode != "up_only" {
				t.Fatalf("空账本仍应保留校正值，错误 %v", err)
			}
		}
	}
	read(http.StatusOK)
	hidden := store.Node{Name: "hidden", MonthlyQuotaBytes: 500}
	if err := st.DB().Create(&hidden).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&hidden).Update("public_visible", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Migrator().DropTable(&store.NodeTrafficDaily{}); err != nil {
		t.Fatal(err)
	}
	read(http.StatusInternalServerError)
	snap := h.BuildPublicProbeSnapshot(t.Context())
	if snap.ShowTraffic || len(snap.Nodes) != 1 || snap.Nodes[0].ID != node.ID || snap.Nodes[0].MonthlyQuotaBytes != 0 {
		t.Error("日账读取失败时应隐藏流量，保留其他节点信息")
	}
	if err := st.DB().AutoMigrate(&store.NodeTrafficDaily{}); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.NodeTrafficDaily{NodeID: node.ID, StatDate: time.Now().UTC().Format(time.DateOnly), NICTotalBytes: 35}).Error; err != nil {
		t.Fatal(err)
	}
	snap = h.BuildPublicProbeSnapshot(t.Context())
	// 旧日账的 35 字节均分后发送 18 字节，再加 5 字节校正。
	if !snap.ShowTraffic || len(snap.Nodes) != 1 || snap.Nodes[0].ID != node.ID ||
		snap.Nodes[0].TrafficCalcMode != "up_only" || snap.Nodes[0].MonthlyUsedBytes != 23 {
		t.Error("日账恢复后应自动恢复显示")
	}
	if err := st.DB().Migrator().DropTable(&store.Inbound{}); err != nil {
		t.Fatal(err)
	}
	read(http.StatusInternalServerError)
	if err := st.DB().Migrator().DropTable(&store.Node{}); err != nil {
		t.Fatal(err)
	}
	read(http.StatusInternalServerError)
}
