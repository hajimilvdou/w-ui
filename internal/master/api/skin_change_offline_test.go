package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
	"w-ui/internal/testutil"
)

func TestOfflineSkinSwitchAtomic(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	mgr, err := skin.NewManager(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	sk, err := mgr.InstallCSS([]byte("body{color:blue}"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.ProbeSkin{ID: sk.ID, Name: "测试", Kind: sk.Kind, DirPath: sk.DirPath}).Error; err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	registerAdminSettingsRoutes(router, AdminDeps{Store: st, Skins: mgr})
	send := func(method, path, body string, status int) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, "/api/probe-skins"+path, strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("%s 返回 %d，期望 %d", path, rec.Code, status)
		}
		var reply map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	check := func(id, theme string) {
		t.Helper()
		var row store.ProbeSkin
		if err := st.DB().First(&row, "id = ?", sk.ID).Error; err != nil {
			t.Fatal(err)
		}
		live := ""
		if active := mgr.Active(); active != nil {
			live = active.ID
		}
		if row.Active != (id != "") || live != id ||
			st.GetSetting(t.Context(), store.SettingActiveProbeSkin, "missing") != id ||
			st.GetSetting(t.Context(), store.SettingProbeTheme, "") != theme ||
			send(http.MethodGet, "", "", http.StatusOK)["active_skin_id"] != id {
			t.Fatalf("皮肤状态不一致，期望启用 %q，内置主题 %q", id, theme)
		}
	}
	activate := "/" + sk.ID + "/activate"
	send(http.MethodPost, activate, "", http.StatusOK)
	check(sk.ID, "classic")
	send(http.MethodPost, "/builtin", `{"theme":"rose-bento"}`, http.StatusBadRequest)
	send(http.MethodPost, "/builtin", `{"theme":"unknown","expected_active_skin_id":""}`, http.StatusBadRequest)
	send(http.MethodPost, "/builtin", `{"theme":"rose-bento","expected_active_skin_id":""}`, http.StatusConflict)
	check(sk.ID, "classic")

	// --- 强制在更新启用标记后写入失败，验证数据库、缓存和运行时一起回滚 ---
	body := fmt.Sprintf(`{"theme":"rose-bento","expected_active_skin_id":%q}`, sk.ID)
	if err := st.DB().Exec(`CREATE TRIGGER refuse_theme BEFORE UPDATE OF value ON system_settings
 WHEN OLD.key='probe_builtin_theme' BEGIN SELECT RAISE(ABORT,'test'); END`).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, "/builtin", body, http.StatusInternalServerError)
	check(sk.ID, "classic")
	if err := st.DB().Exec("DROP TRIGGER refuse_theme").Error; err != nil {
		t.Fatal(err)
	}
	reply := send(http.MethodPost, "/builtin", body, http.StatusOK)
	if reply["ok"] != true || reply["active_skin_id"] != "" || reply["probe_builtin_theme"] != "rose-bento" {
		t.Fatal("缺少内置皮肤切换确认")
	}
	check("", "rose-bento")
	send(http.MethodPost, activate, "", http.StatusOK)
	send(http.MethodPost, "/reset-default", "", http.StatusOK)
	check("", "rose-bento")
	send(http.MethodPost, activate, "", http.StatusOK)
	if send(http.MethodDelete, "/missing", "", http.StatusOK)["active_skin_id"] != sk.ID {
		t.Fatal("重复删除不应清除已启用的皮肤")
	}
	if send(http.MethodDelete, "/"+sk.ID, "", http.StatusOK)["active_skin_id"] != "" || mgr.Active() != nil {
		t.Fatal("删除当前皮肤后未恢复内置主题")
	}
	if err := st.DB().Migrator().DropTable(&store.ProbeSkin{}); err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, "", "", http.StatusInternalServerError)
}
