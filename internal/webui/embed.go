package webui

import (
	"embed"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strings"
)

//go:embed all:dist
var embeddedDist embed.FS

// DistFS returns the embedded dist filesystem rooted at dist/.
func DistFS() fs.FS {
	sub, err := fs.Sub(embeddedDist, "dist")
	if err != nil {
		return embeddedDist
	}
	return sub
}

// Handler returns an HTTP handler serving the embedded Vite SPA with proper
// MIME types, cache headers, and clean fallback to index.html for SPA routes.
func Handler() http.Handler {
	subFS := DistFS()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		cleanPath := path.Clean("/" + r.URL.Path)
		relPath := strings.TrimPrefix(cleanPath, "/")
		if relPath == "" {
			relPath = "index.html"
		}

		if info, err := fs.Stat(subFS, relPath); err == nil && !info.IsDir() {
			serveStaticFile(w, r, subFS, relPath, info)
			return
		}

		// SPA fallback to index.html for client-side routes
		info, err := fs.Stat(subFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		serveStaticFile(w, r, subFS, "index.html", info)
	})
}

func serveStaticFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, relPath string, info fs.FileInfo) {
	f, err := fsys.Open(relPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	rs, ok := f.(io.ReadSeeker)
	if !ok {
		data, err := io.ReadAll(f)
		if err != nil {
			http.Error(w, "read asset error", http.StatusInternalServerError)
			return
		}
		setAssetHeaders(w, relPath)
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return
	}

	setAssetHeaders(w, relPath)
	http.ServeContent(w, r, filepath.Base(relPath), info.ModTime(), rs)
}

func setAssetHeaders(w http.ResponseWriter, relPath string) {
	ext := strings.ToLower(path.Ext(relPath))
	if ctype := mime.TypeByExtension(ext); ctype != "" {
		w.Header().Set("Content-Type", ctype)
	} else if ext == ".js" || ext == ".mjs" {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	} else if ext == ".css" {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	}

	if relPath == "index.html" || strings.HasSuffix(relPath, "/index.html") {
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	} else if strings.HasPrefix(relPath, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
}
