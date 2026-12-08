package skin

import (
	"archive/zip"
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func buildTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInstallZipHotSwapAndRollback(t *testing.T) {
	mgr, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	builtIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("BUILTIN_PROBE"))
	})
	handler := mgr.WrapStaticHandler(builtIn, func(*http.Request) bool { return true })

	// Default serves built-in probe.
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Body.String() != "BUILTIN_PROBE" {
		t.Fatalf("expected built-in probe, got %q", rr.Body.String())
	}

	// Install valid zip wrapped in a single folder (typical user export).
	validZip := buildTestZip(t, map[string]string{
		"my-skin/index.html": "<html>CUSTOM_SKIN_HTML</html>",
		"my-skin/style.css":  "body{color:pink;}",
	})
	sk, err := mgr.InstallZip("My Custom Skin", validZip)
	if err != nil {
		t.Fatalf("InstallZip valid skin failed: %v", err)
	}
	mgr.Activate(sk)

	rr2 := httptest.NewRecorder()
	handler.ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rr2.Body.String(), "CUSTOM_SKIN_HTML") {
		t.Fatalf("expected custom skin HTML, got %q", rr2.Body.String())
	}

	// One-click rollback to built-in skin.
	mgr.Activate(nil)
	rr3 := httptest.NewRecorder()
	handler.ServeHTTP(rr3, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr3.Body.String() != "BUILTIN_PROBE" {
		t.Fatalf("expected rollback to built-in probe, got %q", rr3.Body.String())
	}
}

func TestInstallZipRejectsSecurityViolations(t *testing.T) {
	mgr, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Zip-slip traversal attack must fail.
	traversalZip := buildTestZip(t, map[string]string{
		"index.html":   "<html>ok</html>",
		"../evil.html": "pwned",
	})
	if _, err := mgr.InstallZip("bad", traversalZip); !errors.Is(err, ErrInvalidSkinPath) {
		t.Fatalf("expected ErrInvalidSkinPath, got %v", err)
	}

	// 2. Disallowed executable/script extension (.sh) must fail.
	execZip := buildTestZip(t, map[string]string{
		"index.html": "<html>ok</html>",
		"run.sh":     "#!/bin/sh",
	})
	if _, err := mgr.InstallZip("bad-ext", execZip); !errors.Is(err, ErrDisallowedExtension) {
		t.Fatalf("expected ErrDisallowedExtension, got %v", err)
	}

	// 3. Missing index.html must fail.
	noIndexZip := buildTestZip(t, map[string]string{
		"style.css": "body{}",
	})
	if _, err := mgr.InstallZip("no-index", noIndexZip); !errors.Is(err, ErrMissingIndexHTML) {
		t.Fatalf("expected ErrMissingIndexHTML, got %v", err)
	}
}

func TestInstallCSSOverride(t *testing.T) {
	mgr, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sk, err := mgr.InstallCSS([]byte("body { background: #111; }"))
	if err != nil {
		t.Fatalf("InstallCSS failed: %v", err)
	}
	mgr.Activate(sk)

	builtIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("BUILTIN_HTML"))
	})
	handler := mgr.WrapStaticHandler(builtIn, nil)

	rrCSS := httptest.NewRecorder()
	handler.ServeHTTP(rrCSS, httptest.NewRequest(http.MethodGet, "/custom-skin.css", nil))
	if !strings.Contains(rrCSS.Body.String(), "#111") {
		t.Fatalf("expected custom CSS body, got %q", rrCSS.Body.String())
	}

	rrRoot := httptest.NewRecorder()
	handler.ServeHTTP(rrRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if rrRoot.Body.String() != "BUILTIN_HTML" {
		t.Fatalf("expected built-in HTML when CSS override is active, got %q", rrRoot.Body.String())
	}
}

func TestZipSkinPathTraversalAndSecurityHeaders(t *testing.T) {
	baseDir := t.TempDir()
	mgr, err := NewManager(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	validZip := buildTestZip(t, map[string]string{
		"index.html": "<html>SAFE_SKIN</html>",
		"app.css":    "body{color:teal;}",
	})
	sk, err := mgr.InstallZip("SafeSkin", validZip)
	if err != nil {
		t.Fatalf("InstallZip failed: %v", err)
	}
	mgr.Activate(sk)

	handler := mgr.WrapStaticHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("BUILTIN"))
	}), func(*http.Request) bool { return true })

	// Valid asset must return 200 with security headers
	rrOk := httptest.NewRecorder()
	handler.ServeHTTP(rrOk, httptest.NewRequest(http.MethodGet, "/app.css", nil))
	if rrOk.Code != http.StatusOK || !strings.Contains(rrOk.Body.String(), "teal") {
		t.Fatalf("expected 200 app.css, got %d %q", rrOk.Code, rrOk.Body.String())
	}
	if rrOk.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing X-Content-Type-Options: nosniff")
	}
	if rrOk.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("missing Content-Security-Policy header on zip skin response")
	}

	// Traversal attempts must return 404 and never leak host files
	for _, attack := range []string{
		"/../../../etc/passwd",
		"/..%2f..%2fetc/passwd",
		"/sub/../../etc/passwd",
		"/..\\..\\etc\\passwd",
	} {
		req := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
		req.URL.Path = attack
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("attack path %q expected 404, got %d (body=%q)", attack, rr.Code, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), "root:") {
			t.Fatalf("CRITICAL: host file leaked via %q", attack)
		}
	}
}

func TestZipSkinFallbackWhenAllowZipDenies(t *testing.T) {
	mgr, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sk, err := mgr.InstallZip("ZipTest", buildTestZip(t, map[string]string{
		"index.html": "<html>ZIP_ONLY</html>",
	}))
	if err != nil {
		t.Fatal(err)
	}
	mgr.Activate(sk)

	builtIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("BUILTIN_UI"))
	})

	for name, allow := range map[string]func(*http.Request) bool{
		"nil":   nil,
		"false": func(*http.Request) bool { return false },
	} {
		rr := httptest.NewRecorder()
		mgr.WrapStaticHandler(builtIn, allow).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
		if rr.Body.String() != "BUILTIN_UI" {
			t.Fatalf("allowZip=%s: expected fallback to BUILTIN_UI, got %q", name, rr.Body.String())
		}
	}
}

