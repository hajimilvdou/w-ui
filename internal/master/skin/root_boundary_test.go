package skin

import (
	"archive/zip"
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestSkinZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSkinRootBoundaryLoadServeAndRemove(t *testing.T) {
	outerDir := t.TempDir()
	outsideSecret := filepath.Join(outerDir, "outside-secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("DO_NOT_LEAK_OR_DELETE"), 0o600); err != nil {
		t.Fatal(err)
	}

	baseDir := filepath.Join(outerDir, "probe-skins")
	mgr, err := NewManager(baseDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Install a valid zip skin and CSS skin.
	zipBytes := makeTestSkinZip(t, map[string]string{
		"index.html":   "<html><body>CUSTOM_ZIP_OK</body></html>",
		"assets/a.js":  "console.log('ok')",
	})
	zipSkin, err := mgr.InstallZip("demo", zipBytes)
	if err != nil {
		t.Fatalf("InstallZip: %v", err)
	}
	cssSkin, err := mgr.InstallCSS([]byte("body{color:red;}"))
	if err != nil {
		t.Fatalf("InstallCSS: %v", err)
	}

	// 2. Load derives directory strictly from (id, kind) inside baseDir.
	loadedZip, err := mgr.Load(zipSkin.ID, "zip")
	if err != nil || loadedZip.DirPath != zipSkin.DirPath {
		t.Fatalf("Load zip failed: %v %+v", err, loadedZip)
	}
	loadedCSS, err := mgr.Load(cssSkin.ID, "css")
	if err != nil || string(loadedCSS.CSSBody) != "body{color:red;}" {
		t.Fatalf("Load css failed: %v %+v", err, loadedCSS)
	}

	// 3. Invalid IDs / traversal IDs are rejected by Load and Remove without touching outer files.
	for _, badID := range []string{"../outside", "0123456789ABCDEF", "short", "../../etc"} {
		if _, err := mgr.Load(badID, "zip"); !errors.Is(err, ErrInvalidSkinPath) {
			t.Fatalf("expected ErrInvalidSkinPath for Load(%q), got %v", badID, err)
		}
		if err := mgr.Remove(badID, "zip"); !errors.Is(err, ErrInvalidSkinPath) {
			t.Fatalf("expected ErrInvalidSkinPath for Remove(%q), got %v", badID, err)
		}
	}

	// 4. Forged DirPath on ActiveSkin pointing outside baseDir cannot escape os.OpenRoot(m.baseDir).
	mgr.Activate(&ActiveSkin{
		ID:      zipSkin.ID,
		Kind:    "zip",
		DirPath: outerDir, // Forged path from another deployment!
	})
	// Plant an escaping symlink & a disallowed .db file inside the skin dir to verify os.OpenRoot + ext guard.
	if err := os.Symlink(outsideSecret, filepath.Join(zipSkin.DirPath, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(zipSkin.DirPath, "secret.db"), []byte("SQLITE"), 0o600); err != nil {
		t.Fatal(err)
	}

	handler := mgr.WrapStaticHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("BUILTIN_FALLBACK"))
	}), func(*http.Request) bool { return true })

	// Valid index & JS still serve from baseDir/skin-<id>.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "CUSTOM_ZIP_OK") {
		t.Fatalf("expected custom zip index.html, got %d %q", rec.Code, rec.Body.String())
	}
	recJS := httptest.NewRecorder()
	handler.ServeHTTP(recJS, httptest.NewRequest("GET", "/assets/a.js", nil))
	if recJS.Code != 200 || !strings.Contains(recJS.Body.String(), "console.log") {
		t.Fatalf("expected asset a.js, got %d %q", recJS.Code, recJS.Body.String())
	}
	// Unknown SPA route falls back to index.html.
	recSPA := httptest.NewRecorder()
	handler.ServeHTTP(recSPA, httptest.NewRequest("GET", "/node/42", nil))
	if recSPA.Code != 200 || !strings.Contains(recSPA.Body.String(), "CUSTOM_ZIP_OK") {
		t.Fatalf("expected SPA fallback to index.html, got %d %q", recSPA.Code, recSPA.Body.String())
	}
	// Escaping symlink and disallowed .db extension MUST return 404 (never leak outside file!).
	recSym := httptest.NewRecorder()
	handler.ServeHTTP(recSym, httptest.NewRequest("GET", "/escape.txt", nil))
	if recSym.Code != 404 || strings.Contains(recSym.Body.String(), "DO_NOT_LEAK") {
		t.Fatalf("expected symlink escape to 404, got %d %q", recSym.Code, recSym.Body.String())
	}
	recDB := httptest.NewRecorder()
	handler.ServeHTTP(recDB, httptest.NewRequest("GET", "/secret.db", nil))
	if recDB.Code != 404 {
		t.Fatalf("expected disallowed .db extension to 404, got %d", recDB.Code)
	}

	// 5. Remove deletes only the derived skin directory and preserves outsideSecret.
	if err := mgr.Remove(zipSkin.ID, "zip"); err != nil {
		t.Fatalf("Remove zip: %v", err)
	}
	if _, err := os.Stat(zipSkin.DirPath); !os.IsNotExist(err) {
		t.Fatalf("expected zip skin dir deleted, stat err=%v", err)
	}
	if _, err := os.Stat(outsideSecret); err != nil {
		t.Fatalf("outsideSecret must remain untouched: %v", err)
	}
	if _, err := mgr.Load(zipSkin.ID, "zip"); err == nil {
		t.Fatal("expected Load on deleted skin to fail")
	}
}
