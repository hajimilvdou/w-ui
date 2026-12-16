package api

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
	"w-ui/internal/testutil"
)

// --- 覆盖完整块、尾块与跨块换序 ---
func TestOfflineBackupBlocks(t *testing.T) {
	input := make([]byte, 2*migrationBlock+37)
	rand.Read(input)
	password := rand.Text()
	encoder, err := newMigrationStream(bytes.NewReader(input), password, int64(len(input)))
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := encoder.encrypt(&archive); err != nil {
		t.Fatal(err)
	}
	read := func() ([]byte, error) {
		reader, err := newMigrationStream(bytes.NewReader(archive.Bytes()), password, 0)
		if err != nil {
			return nil, err
		}
		return io.ReadAll(reader)
	}
	if out, err := read(); err != nil || !bytes.Equal(out, input) || int64(archive.Len()) != encoder.encodedSize() {
		t.Fatal("跨块恢复失败", err)
	}
	n := migrationBlock + encoder.aead.Overhead()
	data := archive.Bytes()[32:]
	first := bytes.Clone(data[:n])
	copy(data[:n], data[n:2*n])
	copy(data[n:2*n], first)
	if _, err := read(); err != errMigration {
		t.Fatal("换序后必须拒绝迁移")
	}
}

// --- 两个独立目录模拟新旧主控，所有请求只写入内存响应器 ---
func TestOfflineBackupMigration(t *testing.T) {
	ctx := t.Context()
	machine := func(path string) (*store.Store, *chi.Mux) {
		dir := testutil.TempDir(t)
		st, err := store.Open(filepath.Join(dir, "w-ui.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := st.Close(); err != nil {
				t.Error(err)
			}
		})
		if err := st.SetSettings(ctx, map[string]string{
			store.SettingAdminPath: "/" + path, store.SettingUserPath: "/u-" + path, store.SettingPanelDomain: path + ".invalid",
			store.SettingHTTPSListenAddr: ":" + path, store.SettingProbeSiteTitle: path,
		}); err != nil {
			t.Fatal(err)
		}
		r := chi.NewRouter()
		registerAdminSettingsRoutes(r, AdminDeps{Store: st, DataDir: dir})
		return st, r
	}
	src, old := machine("443")
	dst, fresh := machine("8443")
	post := func(method, path, body string, status int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		old.ServeHTTP(rec, httptest.NewRequest(method, "/api/backup/"+path, strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("%s %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	post("PUT", "schedule", `{"enabled":true,"hour":24,"keep":2}`, 400)
	post("PUT", "schedule", `{"enabled":true,"hour":5,"keep":2}`, 200)
	start := time.Date(2026, 1, 30, 5, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if err := src.RunScheduledBackup(ctx, start.AddDate(0, 0, i), 2); err != nil {
			t.Fatal(err)
		}
	}
	if err := src.SetSetting(ctx, store.SettingProbeSiteTitle, "after"); err != nil {
		t.Fatal(err)
	}
	if err := src.RunScheduledBackup(ctx, start.AddDate(0, 0, 2), 2); err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Dates    []string
		Schedule store.BackupSchedule
	}
	if err := json.Unmarshal(post("GET", "schedule", "", 200), &plan); err != nil || !slices.Equal(plan.Dates, []string{"2026-02-01", "2026-01-31"}) || !plan.Schedule.Enabled || plan.Schedule.Hour != 5 {
		t.Fatal(plan, err)
	}
	pwd := rand.Text()
	export := func(date string, status int) []byte {
		body, err := json.Marshal(map[string]string{"date": date, "password": pwd})
		if err != nil {
			t.Fatal(err)
		}
		return post("POST", "migration", string(body), status)
	}
	export("../w-ui.db", 404)
	archive := export("2026-02-01", 200)
	if !bytes.HasPrefix(archive, []byte(migrationMagic)) || bytes.Contains(archive, []byte("SQLite format 3")) {
		t.Fatal("迁移包格式错误")
	}
	restore := func(data []byte, password string, status int) {
		t.Helper()
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		if err := w.WriteField("password", password); err != nil {
			t.Fatal(err)
		}
		part, err := w.CreateFormFile("file", "backup.wui")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/api/backup/restore", &body)
		req.Header.Set("Content-Type", w.FormDataContentType())
		rec := httptest.NewRecorder()
		fresh.ServeHTTP(rec, req)
		if rec.Code != status || strings.Contains(rec.Body.String(), pwd) {
			t.Fatalf("恢复响应 %d", rec.Code)
		}
	}
	restore(archive, rand.Text(), 400)
	restore(archive[:len(archive)-1], pwd, 400)
	modified := bytes.Clone(archive)
	modified[len(modified)-1] ^= 1
	restore(modified, pwd, 400)
	if dst.GetSetting(ctx, store.SettingProbeSiteTitle, "") != "8443" {
		t.Fatal("损坏文件覆盖了目标库")
	}
	restore(archive, pwd, 200)
	for key, want := range map[string]string{store.SettingAdminPath: "/8443", store.SettingUserPath: "/u-8443", store.SettingPanelDomain: "8443.invalid", store.SettingHTTPSListenAddr: ":8443", store.SettingProbeSiteTitle: "443", store.SettingBackupSchedule: ""} {
		if dst.GetSetting(ctx, key, "") != want {
			t.Fatal(key)
		}
	}
	restore(export("", 200), pwd, 200)
	if dst.GetSetting(ctx, store.SettingProbeSiteTitle, "") != "after" {
		t.Fatal("未迁移最新快照")
	}
}
