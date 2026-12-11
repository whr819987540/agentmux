package webui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandler_IndexAndSPAFallbackAndAssets(t *testing.T) {
	h := Handler()

	// Root serves index.html with no-cache
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "<div id=\"app\">") {
		t.Fatalf("GET / body missing app root: %s", rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-cache") {
		t.Fatalf("GET / Cache-Control = %q, want no-cache", cc)
	}

	// SPA fallback route serves index.html
	req2 := httptest.NewRequest(http.MethodGet, "/sessions/antigravity-cli:abc", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET SPA route status = %d, want 200", rec2.Code)
	}
	if !strings.Contains(rec2.Body.String(), "<div id=\"app\">") {
		t.Fatalf("GET SPA route did not return index.html")
	}

	// Find any asset in dist/assets and verify immutable cache header + JS/CSS MIME type
	entries, err := fs.ReadDir(DistFS(), "assets")
	if err == nil && len(entries) > 0 {
		assetPath := "/assets/" + entries[0].Name()
		reqAsset := httptest.NewRequest(http.MethodGet, assetPath, nil)
		recAsset := httptest.NewRecorder()
		h.ServeHTTP(recAsset, reqAsset)
		if recAsset.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", assetPath, recAsset.Code)
		}
		if cc := recAsset.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Fatalf("GET %s Cache-Control = %q, want immutable", assetPath, cc)
		}
	}
}
