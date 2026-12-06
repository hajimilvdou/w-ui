package webui

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestAdminHandlerGzipAndImmutableCache(t *testing.T) {
	h := AdminHandler()

	// 1. Index HTML served cleanly with gzip when requested.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("expected text/html content-type, got %q", rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("expected Vary: Accept-Encoding, got %q", rec.Header().Get("Vary"))
	}

	var htmlBody string
	if rec.Header().Get("Content-Encoding") == "gzip" {
		gr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatalf("invalid gzip body: %v", err)
		}
		raw, err := io.ReadAll(gr)
		_ = gr.Close()
		if err != nil {
			t.Fatalf("read gzip body: %v", err)
		}
		htmlBody = string(raw)
	} else {
		htmlBody = rec.Body.String()
	}

	// Extract a hashed JS asset URL from index.html and verify gzip + immutable cache!
	m := regexp.MustCompile(`assets/[^"']+\.js`).FindString(htmlBody)
	if m == "" {
		t.Fatalf("expected assets/*.js reference in index.html, got:\n%s", htmlBody)
	}

	reqJS := httptest.NewRequest(http.MethodGet, "/"+m, nil)
	reqJS.Header.Set("Accept-Encoding", "gzip, deflate, br")
	recJS := httptest.NewRecorder()
	h.ServeHTTP(recJS, reqJS)
	if recJS.Code != http.StatusOK {
		t.Fatalf("expected 200 for %s, got %d", m, recJS.Code)
	}
	if recJS.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding for %s, got %q", m, recJS.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(recJS.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("expected immutable Cache-Control for %s, got %q", m, recJS.Header().Get("Cache-Control"))
	}
	gr, err := gzip.NewReader(recJS.Body)
	if err != nil {
		t.Fatalf("gzip decode %s failed: %v", m, err)
	}
	rawJS, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || len(rawJS) < 1000 {
		t.Fatalf("expected valid JS payload after gunzip, got len=%d err=%v", len(rawJS), err)
	}

	// 2. Non-gzip client receives uncompressed payload.
	reqPlain := httptest.NewRequest(http.MethodGet, "/"+m, nil)
	recPlain := httptest.NewRecorder()
	h.ServeHTTP(recPlain, reqPlain)
	if recPlain.Code != http.StatusOK || recPlain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected plain 200 without Content-Encoding, got code=%d enc=%q", recPlain.Code, recPlain.Header().Get("Content-Encoding"))
	}
	if recPlain.Body.Len() != len(rawJS) {
		t.Fatalf("plain len %d != gunzipped len %d", recPlain.Body.Len(), len(rawJS))
	}
}

func TestFaviconsAndCamouflageIsolation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.Handler
		title   string
	}{
		{"admin", AdminHandler(), "<title>W-UI</title>"},
		{"user", UserHandler(), "<title>个人订阅中心</title>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s / returned %d", tc.name, rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.title) {
				t.Fatalf("%s index.html missing expected title %q", tc.name, tc.title)
			}
			if !strings.Contains(body, `rel="icon"`) || !strings.Contains(body, `data:image/svg+xml,`) {
				t.Fatalf("%s index.html missing inline SVG favicon", tc.name)
			}
			if !strings.Contains(body, `rel="apple-touch-icon"`) {
				t.Fatalf("%s index.html missing apple-touch-icon link", tc.name)
			}

			recIcon := httptest.NewRecorder()
			tc.handler.ServeHTTP(recIcon, httptest.NewRequest(http.MethodGet, "/apple-touch-icon.png", nil))
			if recIcon.Code != http.StatusOK {
				t.Fatalf("%s /apple-touch-icon.png returned %d", tc.name, recIcon.Code)
			}
			if !strings.Contains(recIcon.Header().Get("Content-Type"), "image/png") {
				t.Fatalf("%s /apple-touch-icon.png content-type=%q, want image/png", tc.name, recIcon.Header().Get("Content-Type"))
			}
			if recIcon.Body.Len() < 1000 {
				t.Fatalf("%s /apple-touch-icon.png unexpectedly small: %d bytes", tc.name, recIcon.Body.Len())
			}
		})
	}

	// Public probe bundle must remain strictly neutral (zero W-UI branding leak).
	recProbe := httptest.NewRecorder()
	ProbeHandler().ServeHTTP(recProbe, httptest.NewRequest(http.MethodGet, "/", nil))
	if recProbe.Code != http.StatusOK {
		t.Fatalf("probe / returned %d", recProbe.Code)
	}
	probeHTML := recProbe.Body.String()
	if !strings.Contains(probeHTML, "<title>Server Monitor</title>") {
		t.Fatalf("probe index.html missing neutral title")
	}
	if strings.Contains(strings.ToLower(probeHTML), "w-ui") {
		t.Fatalf("probe index.html leaked W-UI branding")
	}
}

