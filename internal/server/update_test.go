package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/updater"
)

func TestUpdateEndpointsLifecycle(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	exePath := filepath.Join(dir, "agentmux")
	if err := os.WriteFile(exePath, append([]byte{0x7f, 'E', 'L', 'F'}, []byte("old")...), 0o755); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	newBin := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("v0.1.3-bin")...)
	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "agentmux_0.1.3_linux_amd64/agentmux", Mode: 0o755, Size: int64(len(newBin))})
	_, _ = tw.Write(newBin)
	_ = tw.Close()
	_ = gz.Close()
	archiveData := tarBuf.Bytes()
	archiveSum := sha256.Sum256(archiveData)
	archiveHex := hex.EncodeToString(archiveSum[:])
	assetName := "agentmux_0.1.3_linux_amd64.tar.gz"

	var mockGHURL string
	mockGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/whr819987540/agentmux/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v0.1.3",
				"name":         "AgentMux v0.1.3",
				"body":         "Release notes for v0.1.3",
				"html_url":     "https://github.com/whr819987540/agentmux/releases/tag/v0.1.3",
				"published_at": "2026-12-12T16:00:00Z",
				"assets": []map[string]any{
					{
						"name":                 assetName,
						"size":                 len(archiveData),
						"browser_download_url": mockGHURL + "/dl/" + assetName,
					},
					{
						"name":                 "SHA256SUMS.txt",
						"size":                 100,
						"browser_download_url": mockGHURL + "/dl/SHA256SUMS.txt",
					},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(archiveData)
		case "/dl/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", archiveHex, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGH.Close()
	mockGHURL = mockGH.URL

	restartCh := make(chan string, 1)
	sm := state.NewMachine(st)
	upd := updater.NewManager(updater.Options{
		CurrentVersion:        "v0.1.2",
		Repo:                  "whr819987540/agentmux",
		APIBaseURL:            mockGH.URL,
		GOOS:                  "linux",
		GOARCH:                "amd64",
		ExecutablePath:        exePath,
		AllowInsecureDownload: true,
		OnRestart: func(p string) {
			restartCh <- p
		},
	})

	srv := New(Deps{
		AuthToken:    "tok-test",
		Store:        st,
		StateMachine: sm,
		Updater:      upd,
	})
	handler := srv.Handler()

	// 1. /api/health returns version without auth
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d", rec.Code)
	}
	var health map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &health)
	if health["version"] != "v0.1.2" {
		t.Fatalf("health version = %q, want v0.1.2", health["version"])
	}

	// 2. /api/update/status requires auth
	req = httptest.NewRequest(http.MethodGet, "/api/update/status", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", rec.Code)
	}

	// 3. POST /api/update/check discovers v0.1.3
	req = httptest.NewRequest(http.MethodPost, "/api/update/check", nil)
	req.Header.Set("Authorization", "Bearer tok-test")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("check status = %d body=%s", rec.Code, rec.Body.String())
	}
	var status updater.Status
	_ = json.Unmarshal(rec.Body.Bytes(), &status)
	if !status.UpdateAvailable || status.LatestVersion != "v0.1.3" {
		t.Fatalf("unexpected check status: %+v", status)
	}

	// 4. POST /api/update/skip persists skipped version
	req = httptest.NewRequest(http.MethodPost, "/api/update/skip", bytes.NewBufferString(`{"version":"0.1.3"}`))
	req.Header.Set("Authorization", "Bearer tok-test")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("skip status = %d body=%s", rec.Code, rec.Body.String())
	}
	var skipStatus updater.Status
	_ = json.Unmarshal(rec.Body.Bytes(), &skipStatus)
	if skipStatus.SkippedVersion != "v0.1.3" {
		t.Fatalf("expected skipped_version=v0.1.3, got %q", skipStatus.SkippedVersion)
	}

	// 5. POST /api/update/apply runs async download & install
	req = httptest.NewRequest(http.MethodPost, "/api/update/apply", bytes.NewBufferString(`{"version":"v0.1.3"}`))
	req.Header.Set("Authorization", "Bearer tok-test")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply status = %d body=%s", rec.Code, rec.Body.String())
	}

	select {
	case <-restartCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for server restart hook")
	}

	after, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read replaced exe: %v", err)
	}
	if !bytes.Equal(after, newBin) {
		t.Fatalf("replaced binary mismatch")
	}
}
