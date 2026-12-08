package skin

import (
	"archive/zip"
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"

	"w-ui/pkg/protocol"
)

const (
	// MaxSkinUploadBytes caps custom probe skin archives to protect low-spec VPS disk & RAM.
	MaxSkinUploadBytes = 10 << 20 // 10 MiB
	// MaxSkinExpandedBytes prevents zip-bomb exhaustion on small VPS disks.
	MaxSkinExpandedBytes = 25 << 20 // 25 MiB
	// MaxSkinFiles limits extracted file count inside a skin zip pack.
	MaxSkinFiles = 250
)

var (
	ErrSkinTooLarge        = errors.New("probe skin exceeds maximum allowed size")
	ErrInvalidSkinPath     = errors.New("probe skin contains illegal path traversal or symlink")
	ErrDisallowedExtension = errors.New("probe skin contains disallowed file type")
	ErrMissingIndexHTML    = errors.New("zip probe skin must contain an index.html entry")
)

// Static file extensions strictly permitted inside custom public probe skins.
var allowedExtensions = map[string]bool{
	".html":  true,
	".htm":   true,
	".css":   true,
	".js":    true,
	".mjs":   true,
	".json":  true,
	".svg":   true,
	".png":   true,
	".jpg":   true,
	".jpeg":  true,
	".webp":  true,
	".gif":   true,
	".ico":   true,
	".woff":  true,
	".woff2": true,
	".ttf":   true,
	".map":   true,
	".txt":   true,
}

// ActiveSkin describes the currently mounted custom skin (nil => use embedded built-in probe).
type ActiveSkin struct {
	ID      string
	Kind    string // zip | css
	DirPath string
	CSSBody []byte // Populated when Kind == "css"
}

// Manager validates, extracts, activates, and serves custom user-uploaded probe skins with zero restart.
type Manager struct {
	baseDir string
	active  atomic.Pointer[ActiveSkin]
}

// NewManager initializes a probe skin manager storing extracted skins under baseDir.
func NewManager(baseDir string) (*Manager, error) {
	if err := os.MkdirAll(baseDir, 0o750); err != nil {
		return nil, fmt.Errorf("create probe skin dir: %w", err)
	}
	return &Manager{baseDir: baseDir}, nil
}

// InstallZip validates and extracts a user-uploaded .zip probe theme pack into an isolated directory.
// It rejects zip-slip traversals, symlinks, zip bombs, disallowed executables/scripts, and missing index.html.
func (m *Manager) InstallZip(name string, zipData []byte) (*ActiveSkin, error) {
	if int64(len(zipData)) > MaxSkinUploadBytes {
		return nil, ErrSkinTooLarge
	}

	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return nil, fmt.Errorf("parse zip archive: %w", err)
	}
	if len(zr.File) == 0 || len(zr.File) > MaxSkinFiles {
		return nil, fmt.Errorf("zip file count out of bounds (1..%d)", MaxSkinFiles)
	}

	// Normalize optional single top-level folder wrapper (common when users zip a folder).
	stripPrefix := detectSingleRootFolder(zr.File)

	id, err := protocol.GenerateSecureToken(8)
	if err != nil {
		return nil, err
	}
	relDir, err := skinDirectory(id, "zip")
	if err != nil {
		return nil, err
	}
	destDir := filepath.Join(m.baseDir, relDir)
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return nil, err
	}

	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = os.RemoveAll(destDir)
		}
	}()

	var totalExpanded int64
	hasIndex := false

	for _, f := range zr.File {
		// Reject symlinks unconditionally.
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, ErrInvalidSkinPath
		}

		rel := f.Name
		if stripPrefix != "" {
			rel = strings.TrimPrefix(rel, stripPrefix)
		}
		rel = filepath.ToSlash(rel)
		if rel == "" || rel == "/" || strings.HasPrefix(rel, "__MACOSX/") {
			continue
		}
		if strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
			return nil, ErrInvalidSkinPath
		}

		cleanRel := filepath.Clean(filepath.FromSlash(rel))
		if cleanRel == "." || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
			return nil, ErrInvalidSkinPath
		}

		targetPath := filepath.Join(destDir, cleanRel)
		absBase, _ := filepath.Abs(destDir)
		absTarget, _ := filepath.Abs(targetPath)
		if !strings.HasPrefix(absTarget, absBase+string(os.PathSeparator)) && absTarget != absBase {
			return nil, ErrInvalidSkinPath
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(targetPath, 0o750); err != nil {
				return nil, err
			}
			continue
		}

		ext := strings.ToLower(filepath.Ext(cleanRel))
		if !allowedExtensions[ext] {
			return nil, fmt.Errorf("%w: %s", ErrDisallowedExtension, ext)
		}
		if filepath.ToSlash(cleanRel) == "index.html" {
			hasIndex = true
		}

		if err := os.MkdirAll(filepath.Dir(targetPath), 0o750); err != nil {
			return nil, err
		}

		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		limited := io.LimitReader(rc, MaxSkinExpandedBytes-totalExpanded+1)
		data, readErr := io.ReadAll(limited)
		_ = rc.Close()
		if readErr != nil {
			return nil, readErr
		}
		totalExpanded += int64(len(data))
		if totalExpanded > MaxSkinExpandedBytes {
			return nil, ErrSkinTooLarge
		}

		if err := os.WriteFile(targetPath, data, 0o640); err != nil {
			return nil, err
		}
	}

	if !hasIndex {
		return nil, ErrMissingIndexHTML
	}

	cleanupOnErr = false
	return &ActiveSkin{
		ID:      id,
		Kind:    "zip",
		DirPath: destDir,
	}, nil
}

// InstallCSS stores a lightweight CSS override skin applied on top of the built-in probe page.
func (m *Manager) InstallCSS(cssData []byte) (*ActiveSkin, error) {
	if int64(len(cssData)) > 1<<20 { // 1 MiB cap for raw CSS
		return nil, ErrSkinTooLarge
	}
	id, err := protocol.GenerateSecureToken(8)
	if err != nil {
		return nil, err
	}
	relDir, err := skinDirectory(id, "css")
	if err != nil {
		return nil, err
	}
	destDir := filepath.Join(m.baseDir, relDir)
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(destDir, "custom.css"), cssData, 0o640); err != nil {
		_ = os.RemoveAll(destDir)
		return nil, err
	}
	copied := append([]byte(nil), cssData...)
	return &ActiveSkin{
		ID:      id,
		Kind:    "css",
		DirPath: destDir,
		CSSBody: copied,
	}, nil
}

func skinDirectory(id, kind string) (string, error) {
	raw, err := hex.DecodeString(id)
	if err != nil || len(raw) != 8 || id != hex.EncodeToString(raw) {
		return "", ErrInvalidSkinPath
	}
	switch kind {
	case "zip":
		return "skin-" + id, nil
	case "css":
		return "css-" + id, nil
	default:
		return "", ErrInvalidSkinPath
	}
}

// Load loads a custom skin from the current deployment's skin root directory derived strictly from id and kind.
func (m *Manager) Load(id, kind string) (*ActiveSkin, error) {
	dir, err := skinDirectory(id, kind)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(m.baseDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	act := &ActiveSkin{ID: id, Kind: kind, DirPath: filepath.Join(m.baseDir, dir)}
	if kind == "css" {
		act.CSSBody, err = root.ReadFile(filepath.Join(dir, "custom.css"))
	} else {
		var info os.FileInfo
		info, err = root.Stat(filepath.Join(dir, "index.html"))
		if err == nil && !info.Mode().IsRegular() {
			err = ErrMissingIndexHTML
		}
	}
	if err != nil {
		return nil, err
	}
	return act, nil
}

// Remove deletes only the directory derived from id and kind strictly inside the current skin root.
func (m *Manager) Remove(id, kind string) error {
	dir, err := skinDirectory(id, kind)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(m.baseDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.RemoveAll(dir)
}

// Activate atomically swaps the live custom skin without restarting Master.
// Passing nil immediately rolls back to the built-in Cloudflare Server Monitor probe skin.
func (m *Manager) Activate(s *ActiveSkin) {
	m.active.Store(s)
}

// Active returns the current custom skin, or nil when using the built-in default probe.
func (m *Manager) Active() *ActiveSkin {
	return m.active.Load()
}

func hasDotDotSegment(p string) bool {
	start := 0
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			if i-start == 2 && p[start] == '.' && p[start+1] == '.' {
				return true
			}
			start = i + 1
		}
	}
	return len(p)-start == 2 && p[start] == '.' && p[start+1] == '.'
}

// WrapStaticHandler serves the active custom .zip skin if enabled on an isolated probe host,
// or falls back to builtInHandler (exposing /custom-skin.css when a CSS override skin is active).
func (m *Manager) WrapStaticHandler(builtInHandler http.Handler, allowZip func(*http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := m.active.Load()
		if cur == nil || (cur.Kind == "zip" && (allowZip == nil || !allowZip(r))) {
			builtInHandler.ServeHTTP(w, r)
			return
		}
		if cur.Kind == "css" {
			if r.URL.Path == "/custom-skin.css" {
				w.Header().Set("Content-Type", "text/css; charset=utf-8")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Referrer-Policy", "no-referrer")
				w.Header().Set("Cache-Control", "no-cache")
				_, _ = w.Write(cur.CSSBody)
				return
			}
			builtInHandler.ServeHTTP(w, r)
			return
		}
		if cur.Kind == "zip" {
			// Reject any path containing raw or percent-encoded traversal sequences or backslashes before touching the filesystem.
			rawPath := r.URL.Path
			lowRaw := strings.ToLower(rawPath)
			lowEsc := strings.ToLower(r.URL.RawPath)
			if strings.Contains(rawPath, "\\") || strings.ContainsRune(rawPath, 0) ||
				strings.Contains(lowRaw, "%2e") || strings.Contains(lowRaw, "%2f") || strings.Contains(lowRaw, "%5c") ||
				strings.Contains(lowEsc, "%2e") || strings.Contains(lowEsc, "%2f") || strings.Contains(lowEsc, "%5c") ||
				hasDotDotSegment(rawPath) {
				http.NotFound(w, r)
				return
			}

			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", "default-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self' ws: wss:")

			clean := strings.TrimPrefix(path.Clean("/"+rawPath), "/")
			if clean == "" || clean == "." {
				clean = "index.html"
			}
			dir, err := skinDirectory(cur.ID, cur.Kind)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			root, err := os.OpenRoot(m.baseDir)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer func() { _ = root.Close() }()

			serve := func(name string) error {
				file, err := root.Open(filepath.Join(dir, filepath.FromSlash(name)))
				if err != nil {
					return err
				}
				defer func() { _ = file.Close() }()
				info, err := file.Stat()
				if err != nil {
					return err
				}
				if !info.Mode().IsRegular() {
					return os.ErrNotExist
				}
				if !allowedExtensions[strings.ToLower(filepath.Ext(name))] {
					return ErrDisallowedExtension
				}
				http.ServeContent(w, r, name, info.ModTime(), file)
				return nil
			}
			err = serve(clean)
			if errors.Is(err, os.ErrNotExist) && clean != "index.html" {
				err = serve("index.html")
			}
			if err != nil {
				http.NotFound(w, r)
			}
			return
		}
		builtInHandler.ServeHTTP(w, r)
	})
}

func detectSingleRootFolder(files []*zip.File) string {
	var root string
	for _, f := range files {
		p := filepath.ToSlash(f.Name)
		if p == "" || strings.HasPrefix(p, "__MACOSX/") {
			continue
		}
		idx := strings.IndexByte(p, '/')
		if idx <= 0 {
			// File directly at archive root => no wrapper folder.
			return ""
		}
		candidate := p[:idx+1]
		if root == "" {
			root = candidate
		} else if root != candidate {
			return ""
		}
	}
	return root
}
