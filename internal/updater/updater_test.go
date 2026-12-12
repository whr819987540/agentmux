package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSemVerComparison(t *testing.T) {
	cases := []struct {
		cur    string
		latest string
		newer  bool
	}{
		{"v0.1.2", "v0.1.3", true},
		{"0.1.2", "v0.1.10", true},
		{"v0.1.2", "v0.2.0", true},
		{"v0.1.2", "v1.0.0", true},
		{"v0.1.2-rc.1", "v0.1.2", true},
		{"v0.1.2-rc.1", "v0.1.2-rc.2", true},
		{"v0.1.2-alpha.1", "v0.1.2-beta.1", true},
		{"v0.1.2", "v0.1.2", false},
		{"v0.1.2", "v0.1.2-rc.1", false},
		{"v0.1.3", "v0.1.2", false},
		{"v0.1.2+meta1", "v0.1.2+meta2", false},
		{"invalid", "v0.1.3", false},
		{"v0.1.2", "not-a-version", false},
	}

	for _, tc := range cases {
		got := IsNewerVersion(tc.cur, tc.latest)
		if got != tc.newer {
			t.Errorf("IsNewerVersion(%q, %q) = %v, want %v", tc.cur, tc.latest, got, tc.newer)
		}
	}
}

func TestParseSHA256Sums(t *testing.T) {
	raw := `
# comment
49810429366fabd6ea4460ba07b4046e5c820e4b1308f66bf7f0727f28b8c738  agentmux_0.1.3_linux_amd64.tar.gz
53EEEDFCDE1234AE92509E353F0D4E23AAAB2E3C301B7F0463E66E9169935F02 *agentmux_0.1.3_linux_arm64.tar.gz
badhash  ignored.tar.gz
`
	sums := ParseSHA256Sums(raw)
	if len(sums) != 2 {
		t.Fatalf("expected 2 valid sums, got %d (%v)", len(sums), sums)
	}
	if sums["agentmux_0.1.3_linux_amd64.tar.gz"] != "49810429366fabd6ea4460ba07b4046e5c820e4b1308f66bf7f0727f28b8c738" {
		t.Errorf("unexpected amd64 checksum: %q", sums["agentmux_0.1.3_linux_amd64.tar.gz"])
	}
	if sums["agentmux_0.1.3_linux_arm64.tar.gz"] != "53eeedfcde1234ae92509e353f0d4e23aaab2e3c301b7f0463e66e9169935f02" {
		t.Errorf("unexpected arm64 checksum: %q", sums["agentmux_0.1.3_linux_arm64.tar.gz"])
	}
}

func buildTestTarGz(t *testing.T, entryName string, payload []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	hdr := &tar.Header{
		Name: entryName,
		Mode: 0o755,
		Size: int64(len(payload)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatalf("write tar payload: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}

	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

func TestManagerCheckAndSelfUpdate(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "agentmux")
	origContent := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("old-binary-v0.1.2")...)
	if err := os.WriteFile(exePath, origContent, 0o755); err != nil {
		t.Fatalf("write mock exe: %v", err)
	}

	newBinary := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("new-binary-v0.1.3-payload")...)
	assetName := "agentmux_0.1.3_linux_amd64.tar.gz"
	archiveBytes, archiveSHA := buildTestTarGz(t, "agentmux_0.1.3_linux_amd64/agentmux", newBinary)

	var srvURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			rel := githubRelease{
				TagName:     "v0.1.3",
				Name:        "AgentMux v0.1.3",
				Body:        "Added auto-update improvements",
				HTMLURL:     "https://github.com/owner/repo/releases/tag/v0.1.3",
				PublishedAt: "2026-12-12T15:00:00Z",
				Assets: []githubAsset{
					{
						Name:               assetName,
						Size:               int64(len(archiveBytes)),
						BrowserDownloadURL: srvURL + "/downloads/" + assetName,
					},
					{
						Name:               "SHA256SUMS.txt",
						Size:               120,
						BrowserDownloadURL: srvURL + "/downloads/SHA256SUMS.txt",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(rel)
		case "/downloads/" + assetName:
			_, _ = w.Write(archiveBytes)
		case "/downloads/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", archiveSHA, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	srvURL = ts.URL

	restartCh := make(chan string, 1)
	var mu sync.Mutex
	var statesSeen []string

	mgr := NewManager(Options{
		CurrentVersion:        "v0.1.2",
		Repo:                  "owner/repo",
		APIBaseURL:            ts.URL,
		GOOS:                  "linux",
		GOARCH:                "amd64",
		ExecutablePath:        exePath,
		AllowInsecureDownload: true,
		OnStatusChange: func(st Status) {
			mu.Lock()
			statesSeen = append(statesSeen, st.State)
			mu.Unlock()
		},
		OnRestart: func(p string) {
			restartCh <- p
		},
	})

	st, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if !st.UpdateAvailable || st.LatestVersion != "v0.1.3" || !st.CanSelfUpdate {
		t.Fatalf("unexpected check status: %+v", st)
	}

	// Mismatched version is rejected
	if _, err := mgr.StartApply("v9.9.9"); !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("expected ErrVersionMismatch, got %v", err)
	}

	// Apply matching version
	applySt, err := mgr.StartApply("v0.1.3")
	if err != nil {
		t.Fatalf("StartApply failed: %v", err)
	}
	if applySt.State != StateDownloading {
		t.Fatalf("expected StateDownloading, got %q", applySt.State)
	}

	// Concurrent apply is rejected
	if _, err := mgr.StartApply("v0.1.3"); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("expected ErrUpdateInProgress, got %v", err)
	}

	select {
	case restartedPath := <-restartCh:
		if restartedPath != exePath {
			t.Errorf("OnRestart got %q, want %q", restartedPath, exePath)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for OnRestart; current status=%+v", mgr.Status())
	}

	replaced, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read replaced exe: %v", err)
	}
	if !bytes.Equal(replaced, newBinary) {
		t.Fatalf("replaced binary content mismatch: got %q, want %q", replaced, newBinary)
	}

	finalSt := mgr.Status()
	if finalSt.State != StateRestarting {
		t.Errorf("final state = %q, want %q", finalSt.State, StateRestarting)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(statesSeen) < 3 {
		t.Errorf("expected multiple state transitions, got %v", statesSeen)
	}
}

func TestManagerRejectsChecksumMismatch(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "agentmux")
	origContent := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("original")...)
	if err := os.WriteFile(exePath, origContent, 0o755); err != nil {
		t.Fatalf("write mock exe: %v", err)
	}

	newBinary := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("tampered")...)
	assetName := "agentmux_0.1.3_linux_amd64.tar.gz"
	archiveBytes, _ := buildTestTarGz(t, "agentmux_0.1.3_linux_amd64/agentmux", newBinary)

	var srvURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.1.3",
				Assets: []githubAsset{
					{Name: assetName, Size: int64(len(archiveBytes)), BrowserDownloadURL: srvURL + "/dl/" + assetName},
					{Name: "SHA256SUMS.txt", Size: 80, BrowserDownloadURL: srvURL + "/dl/SHA256SUMS.txt"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(archiveBytes)
		case "/dl/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", "0000000000000000000000000000000000000000000000000000000000000000", assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	srvURL = ts.URL

	errCh := make(chan Status, 1)
	mgr := NewManager(Options{
		CurrentVersion:        "v0.1.2",
		Repo:                  "owner/repo",
		APIBaseURL:            ts.URL,
		GOOS:                  "linux",
		GOARCH:                "amd64",
		ExecutablePath:        exePath,
		AllowInsecureDownload: true,
		OnStatusChange: func(st Status) {
			if st.State == StateError {
				select {
				case errCh <- st:
				default:
				}
			}
		},
	})

	if _, err := mgr.Check(context.Background()); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if _, err := mgr.StartApply("v0.1.3"); err != nil {
		t.Fatalf("StartApply failed: %v", err)
	}

	select {
	case st := <-errCh:
		if st.LastError == "" {
			t.Errorf("expected checksum error message")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for error status; status=%+v", mgr.Status())
	}

	after, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read original exe: %v", err)
	}
	if !bytes.Equal(after, origContent) {
		t.Fatalf("original binary was modified despite checksum mismatch!")
	}
}

func TestManagerUpToDateAndUntrustedURL(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "agentmux")
	_ = os.WriteFile(exePath, []byte{0x7f, 'E', 'L', 'F'}, 0o755)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(githubRelease{
			TagName: "v0.1.2",
			Name:    "AgentMux v0.1.2",
			HTMLURL: "https://github.com/owner/repo/releases/tag/v0.1.2",
		})
	}))
	defer ts.Close()

	mgr := NewManager(Options{
		CurrentVersion:        "v0.1.2",
		Repo:                  "owner/repo",
		APIBaseURL:            ts.URL,
		GOOS:                  "linux",
		GOARCH:                "amd64",
		ExecutablePath:        exePath,
		AllowInsecureDownload: false,
	})

	st, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if st.UpdateAvailable || st.State != StateUpToDate {
		t.Fatalf("expected up_to_date, got %+v", st)
	}
	if _, err := mgr.StartApply(""); !errors.Is(err, ErrNoUpdateAvailable) {
		t.Fatalf("expected ErrNoUpdateAvailable, got %v", err)
	}

	if err := mgr.validateDownloadURL("https://evil.example.com/agentmux.tar.gz"); err == nil {
		t.Errorf("expected untrusted host to be rejected")
	}
	if err := mgr.validateDownloadURL("http://github.com/owner/repo/releases/download/v0.1.3/a.tar.gz"); err == nil {
		t.Errorf("expected non-HTTPS GitHub URL to be rejected")
	}
	if err := mgr.validateDownloadURL("https://objects.githubusercontent.com/some/path"); err != nil {
		t.Errorf("expected GitHub CDN URL to be accepted, got %v", err)
	}
}
