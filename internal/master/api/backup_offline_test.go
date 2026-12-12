package api

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/store"
)

// --- 用内存请求覆盖下载和恢复接口，不启动 HTTP 监听器 ---
func TestOfflineBackupRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "active.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	gw := gateway.NewGateway(nil, gateway.Handlers{})
	router := chi.NewRouter()
	registerAdminSettingsRoutes(router, AdminDeps{Store: st, DataDir: dir, Gateway: gw})
	if err := st.SetSetting(t.Context(), store.SettingAdminPath, "/saved/"); err != nil {
		t.Fatal(err)
	}
	download := httptest.NewRecorder()
	router.ServeHTTP(download, httptest.NewRequest(http.MethodGet, "/api/backup/download", nil))
	if download.Code != http.StatusOK || !bytes.HasPrefix(download.Body.Bytes(), []byte("SQLite format 3")) {
		t.Fatalf("下载备份失败: %d", download.Code)
	}
	if err := st.SetSetting(t.Context(), store.SettingAdminPath, "/live"); err != nil {
		t.Fatal(err)
	}
	restore := func(oversized bool) int {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("file", "snapshot.db")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(download.Body.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/backup/restore", &body)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		if oversized {
			// --- 模拟服务端解析的文件大小，避免测试在磁盘上写入 200 MiB ---
			if err := req.ParseMultipartForm(4 << 20); err != nil {
				t.Fatal(err)
			}
			req.MultipartForm.File["file"][0].Size = (200 << 20) + 1
		}
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		return resp.Code
	}
	if code := restore(true); code != http.StatusRequestEntityTooLarge || st.GetSetting(t.Context(), store.SettingAdminPath, "") != "/live" {
		t.Errorf("超限上传应在切换前被拒绝: %d", code)
	}
	// --- 恢复过程只应使用数据库旁的暂存目录 ---
	tmp := filepath.Join(dir, "tmp")
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := restore(false); code != http.StatusOK || gw.Config().AdminPath != "/saved" {
		t.Fatalf("恢复或刷新网关路径失败: %d", code)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "backups"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("恢复前快照数量不正确: %d, %v", len(entries), err)
	}
}
