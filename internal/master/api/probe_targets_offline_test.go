package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func asOwner(req *http.Request) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), adminCtxKey{}, &AuthClaims{SubjectID: 1, Role: "admin"}))
}

// --- 只调用内存中的管理路由，不创建监听器或连接节点 ---
func offlineNodeRouter(t *testing.T, base string) (*store.Store, func(method, path, body string) int) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	router := chi.NewRouter()
	registerAdminNodeRoutes(router, AdminDeps{Store: st, Hub: hub.NewHub(st)})
	send := func(method, path, body string) int {
		rec := httptest.NewRecorder()
		url := strings.TrimSuffix("/api/"+base+"/"+path, "/")
		router.ServeHTTP(rec, asOwner(httptest.NewRequest(method, url, strings.NewReader(body))))
		return rec.Code
	}
	return st, send
}

func TestOfflineTargetEditsRollback(t *testing.T) {
	st, send := offlineNodeRouter(t, "probe-targets")
	var targets []store.ProbeTarget
	if err := st.DB().Order("sort_order").Find(&targets).Error; err != nil || len(targets) < 2 {
		t.Fatalf("读取测点失败: %v", err)
	}
	first, second := targets[0], targets[1]
	row := store.NodeLatencyLog{NodeID: 1, TargetID: first.ID, RTTMs: 17, SampledAt: time.Now().UTC()}
	if err := st.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	exec := func(query string) {
		t.Helper()
		if err := st.DB().Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER reject_removal BEFORE DELETE ON probe_targets BEGIN SELECT RAISE(ABORT, 'test'); END")
	if code := send(http.MethodDelete, fmt.Sprint(first.ID), ""); code != http.StatusInternalServerError {
		t.Errorf("删除失败返回 %d", code)
	}
	exec("DROP TRIGGER reject_removal")
	var count int64
	if err := st.DB().Model(&store.NodeLatencyLog{}).Count(&count).Error; err != nil || count != 1 {
		t.Errorf("删除失败后历史记录没有保留: %d, %v", count, err)
	}
	ids := make([]string, len(targets))
	for i, target := range targets {
		ids[i] = fmt.Sprint(target.ID)
	}
	ids[0], ids[1] = ids[1], ids[0]
	if code := send(http.MethodPost, "reorder", fmt.Sprintf(`{"ids":[%d,%d]}`, first.ID, first.ID)); code != http.StatusBadRequest {
		t.Errorf("重复 ID 返回 %d", code)
	}
	if code := send(http.MethodPost, "reorder", fmt.Sprintf(`{"ids":[%d,999999]}`, second.ID)); code != http.StatusNotFound {
		t.Errorf("已过期的排序列表返回 %d", code)
	}
	body := `{"ids":[` + strings.Join(ids, ",") + `]}`
	exec(fmt.Sprintf("CREATE TRIGGER reject_order BEFORE UPDATE OF sort_order ON probe_targets WHEN OLD.id = %d BEGIN SELECT RAISE(ABORT, 'test'); END", first.ID))
	if code := send(http.MethodPost, "reorder", body); code != http.StatusInternalServerError {
		t.Errorf("排序失败返回 %d", code)
	}
	exec("DROP TRIGGER reject_order")
	var got store.ProbeTarget
	if err := st.DB().First(&got, second.ID).Error; err != nil || got.SortOrder != second.SortOrder {
		t.Errorf("排序失败后出现部分更新: %d, %v", got.SortOrder, err)
	}
	if code := send(http.MethodPost, "reorder", body); code != http.StatusOK {
		t.Fatalf("排序重试返回 %d", code)
	}
	if err := st.DB().First(&got, second.ID).Error; err != nil || got.SortOrder != 1 {
		t.Fatalf("排序未生效: %d, %v", got.SortOrder, err)
	}
	exec("CREATE TRIGGER reject_history BEFORE DELETE ON node_latency_logs BEGIN SELECT RAISE(ABORT, 'test'); END")
	if code := send(http.MethodDelete, fmt.Sprint(first.ID), ""); code != http.StatusInternalServerError {
		t.Errorf("历史清理失败返回 %d", code)
	}
	exec("DROP TRIGGER reject_history")
	if code := send(http.MethodDelete, fmt.Sprint(first.ID), ""); code != http.StatusOK {
		t.Fatalf("删除重试返回 %d", code)
	}
	if err := st.DB().Model(&store.NodeLatencyLog{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("删除后仍有历史记录: %d, %v", count, err)
	}
	if code := send(http.MethodDelete, fmt.Sprint(first.ID), ""); code != http.StatusNotFound {
		t.Errorf("删除不存在的测点返回 %d", code)
	}
}

func TestOfflineTargetCreateEditAndImport(t *testing.T) {
	st, send := offlineNodeRouter(t, "probe-targets")
	const body = `{"Name":"offline","HostPort":"example.invalid:443"}`
	if code := send(http.MethodPost, "", body); code != http.StatusCreated {
		t.Fatalf("新增测点返回 %d", code)
	}
	if code := send(http.MethodPost, "", body); code != http.StatusBadRequest {
		t.Errorf("同名测点返回 %d", code)
	}
	var pt store.ProbeTarget
	if err := st.DB().Where("name = ?", "offline").First(&pt).Error; err != nil {
		t.Fatal(err)
	}
	if code := send(http.MethodPut, fmt.Sprint(pt.ID), `{"Name":"renamed","Enabled":false}`); code != http.StatusOK {
		t.Fatalf("修改测点返回 %d", code)
	}
	if err := st.DB().First(&pt, pt.ID).Error; err != nil || pt.Name != "renamed" || pt.Enabled {
		t.Fatalf("停用或重命名失败: %v", err)
	}
	// --- 确保三个预设都是新记录，并在第二条模拟写入失败 ---
	if err := st.DB().Where("name <> ?", pt.Name).Delete(&store.ProbeTarget{}).Error; err != nil {
		t.Fatal(err)
	}
	const preset = `{"preset":"global_icmp"}`
	checkImport := func(status int, want int64) {
		t.Helper()
		if code := send(http.MethodPost, "presets", preset); code != status {
			t.Errorf("预设导入返回 %d，期望 %d", code, status)
		}
		var count int64
		if err := st.DB().Model(&store.ProbeTarget{}).Count(&count).Error; err != nil || count != want {
			t.Errorf("导入后有 %d 个测点，期望 %d: %v", count, want, err)
		}
	}
	if err := st.DB().Exec("CREATE TRIGGER reject_preset BEFORE INSERT ON probe_targets WHEN (SELECT COUNT(*) FROM probe_targets) = 2 BEGIN SELECT RAISE(ABORT, 'test'); END").Error; err != nil {
		t.Fatal(err)
	}
	checkImport(http.StatusInternalServerError, 1)
	if err := st.DB().Exec("DROP TRIGGER reject_preset").Error; err != nil {
		t.Fatal(err)
	}
	checkImport(http.StatusOK, 4)
	checkImport(http.StatusOK, 4)
}
