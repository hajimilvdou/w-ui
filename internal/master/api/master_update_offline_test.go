package api

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/testutil"
)

// --- 只提交不能通过格式或摘要检查的数据，不执行任何候选程序 ---
func TestOfflineMasterUpdateRejected(t *testing.T) {
	dir := testutil.TempDir(t)
	program := filepath.Join(dir, "master")
	original := resolveExecutablePathFn
	resolveExecutablePathFn = func() (string, error) { return program, nil }
	t.Cleanup(func() { resolveExecutablePathFn = original })
	router := chi.NewRouter()
	registerUpdaterAndCertRoutes(router, AdminDeps{})
	for _, suffix := range []string{"", ".new", ".restore", ".bak"} {
		if err := os.WriteFile(program+suffix, []byte("keep"+suffix), 0600); err != nil {
			t.Fatal(err)
		}
	}
	send := func(r *http.Request, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("状态码 %d，期望 %d", rec.Code, want)
		}
	}
	const base = "/api/system/update/"
	send(httptest.NewRequest(http.MethodPost, base+"rollback", nil), 400)
	send(httptest.NewRequest(http.MethodPost, base+"apply", strings.NewReader(`{"download_url":"invalid"}`)), 400)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "master")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("\x7fELF")); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteField("sha256", strings.Repeat("f", 64)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, base+"apply", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	send(req, 400)
	for _, suffix := range []string{"", ".new", ".restore", ".bak"} {
		data, err := os.ReadFile(program + suffix)
		if err != nil || string(data) != "keep"+suffix {
			t.Fatalf("失败请求修改了已有文件 %s, %v", suffix, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 4 {
		t.Fatalf("暂存清理异常 %v, %v", entries, err)
	}
	if err := os.Remove(program + ".bak"); err != nil {
		t.Fatal(err)
	}
	send(httptest.NewRequest(http.MethodPost, base+"rollback", nil), 404)
}
