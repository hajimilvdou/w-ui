package webui

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

//go:embed all:dist/probe
var probeFS embed.FS

//go:embed all:dist/user
var userFS embed.FS

//go:embed all:dist/admin
var adminFS embed.FS

// ProbeHandler serves the physically isolated public probe bundle (zero W-UI/proxy strings).
func ProbeHandler() http.Handler {
	sub, _ := fs.Sub(probeFS, "dist/probe")
	return newSPAHandler(sub, true)
}

// UserHandler serves the physically isolated Friend Self-Service Portal bundle.
func UserHandler() http.Handler {
	sub, _ := fs.Sub(userFS, "dist/user")
	return newSPAHandler(sub, false)
}

// AdminHandler serves the physically isolated W-UI Meow Admin Console bundle.
func AdminHandler() http.Handler {
	sub, _ := fs.Sub(adminFS, "dist/admin")
	return newSPAHandler(sub, false)
}

type cachedAsset struct {
	raw         []byte
	gz          []byte
	contentType string
}

func isCompressibleExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".js", ".mjs", ".css", ".html", ".svg", ".json", ".webmanifest", ".txt":
		return true
	default:
		return false
	}
}

func detectContentType(name string, raw []byte) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json; charset=utf-8"
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		return ct
	}
	return http.DetectContentType(raw)
}

func newSPAHandler(root fs.FS, isProbe bool) http.Handler {
	fileSrv := http.FileServer(http.FS(root))
	var cache sync.Map // cleanPath -> *cachedAsset

	loadAsset := func(clean string) (*cachedAsset, bool) {
		if v, ok := cache.Load(clean); ok {
			return v.(*cachedAsset), true
		}
		raw, err := fs.ReadFile(root, clean)
		if err != nil {
			return nil, false
		}
		entry := &cachedAsset{
			raw:         raw,
			contentType: detectContentType(clean, raw),
		}
		if isCompressibleExt(path.Ext(clean)) && len(raw) >= 256 {
			var buf bytes.Buffer
			if zw, zerr := gzip.NewWriterLevel(&buf, gzip.BestCompression); zerr == nil {
				_, _ = zw.Write(raw)
				_ = zw.Close()
				if buf.Len() > 0 && buf.Len() < len(raw) {
					entry.gz = buf.Bytes()
				}
			}
		}
		actual, _ := cache.LoadOrStore(clean, entry)
		return actual.(*cachedAsset), true
	}

	writeAsset := func(w http.ResponseWriter, r *http.Request, clean, cacheControl string, entry *cachedAsset) {
		w.Header().Set("Content-Type", entry.contentType)
		w.Header().Set("Cache-Control", cacheControl)
		w.Header().Set("Vary", "Accept-Encoding")
		if len(entry.gz) > 0 && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(len(entry.gz)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(entry.gz)
			}
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(entry.raw)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(entry.raw)
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")

		// When no custom CSS skin override is active, return empty 200 CSS for /custom-skin.css
		// so the public probe page produces zero 404 console noise.
		if isProbe && clean == "custom-skin.css" {
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			return
		}

		if clean == "" || clean == "." || clean == "index.html" {
			if entry, ok := loadAsset("index.html"); ok {
				writeAsset(w, r, "index.html", "no-store, no-cache, must-revalidate", entry)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}

		// Fast path: serve already-cached compressible assets straight from RAM without FS Open/Stat.
		if v, ok := cache.Load(clean); ok {
			cc := "no-cache"
			if strings.HasPrefix(clean, "assets/") {
				cc = "public, max-age=31536000, immutable"
			}
			writeAsset(w, r, clean, cc, v.(*cachedAsset))
			return
		}

		if f, err := root.Open(clean); err == nil {
			st, statErr := f.Stat()
			_ = f.Close()
			if statErr == nil && !st.IsDir() {
				if isCompressibleExt(path.Ext(clean)) {
					if entry, ok := loadAsset(clean); ok {
						cc := "no-cache"
						if strings.HasPrefix(clean, "assets/") {
							cc = "public, max-age=31536000, immutable"
						}
						writeAsset(w, r, clean, cc, entry)
						return
					}
				}
				if strings.HasPrefix(clean, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileSrv.ServeHTTP(w, r)
				return
			}
		}

		// SPA client-side route fallback to index.html (only for non-asset routes).
		if strings.HasPrefix(clean, "assets/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if entry, ok := loadAsset("index.html"); ok {
			writeAsset(w, r, "index.html", "no-store, no-cache, must-revalidate", entry)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
}
