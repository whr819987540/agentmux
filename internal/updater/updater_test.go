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
	"strings"
	"sync"
	"sync/atomic"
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
	// R3-M-19: the replaced version is kept for `agentmux --rollback`.
	if prev, err := os.ReadFile(PreviousPath(exePath)); err != nil || !bytes.Equal(prev, origContent) {
		t.Fatalf("%s = %q (%v), want the old binary", PreviousPath(exePath), prev, err)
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

func TestManagerConcurrentCheckAndStartApplyGuard(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "agentmux")
	if err := os.WriteFile(exePath, append([]byte{0x7f, 'E', 'L', 'F'}, []byte("old")...), 0o755); err != nil {
		t.Fatalf("write mock exe: %v", err)
	}

	assetName := "agentmux_0.1.3_linux_amd64.tar.gz"
	archiveBytes, archiveSHA := buildTestTarGz(t, "agentmux_0.1.3_linux_amd64/agentmux", append([]byte{0x7f, 'E', 'L', 'F'}, []byte("new")...))

	var (
		mu          sync.Mutex
		reqNum      int
		srvURL      string
		inSecondReq = make(chan struct{})
		releaseReq2 = make(chan struct{})
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			mu.Lock()
			reqNum++
			n := reqNum
			mu.Unlock()

			switch n {
			case 1:
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName: "v0.1.3",
					Name:    "AgentMux v0.1.3",
					Assets: []githubAsset{
						{Name: assetName, Size: int64(len(archiveBytes)), BrowserDownloadURL: srvURL + "/dl/" + assetName},
						{Name: "SHA256SUMS.txt", Size: 80, BrowserDownloadURL: srvURL + "/dl/SHA256SUMS.txt"},
					},
				})
			case 2:
				close(inSecondReq)
				<-releaseReq2
				w.WriteHeader(http.StatusInternalServerError)
			default:
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName: "v0.1.3",
					Name:    "AgentMux v0.1.3",
					Assets: []githubAsset{
						{Name: assetName, Size: int64(len(archiveBytes)), BrowserDownloadURL: srvURL + "/dl/" + assetName},
						{Name: "SHA256SUMS.txt", Size: 80, BrowserDownloadURL: srvURL + "/dl/SHA256SUMS.txt"},
					},
				})
			}
		case "/dl/" + assetName:
			_, _ = w.Write(archiveBytes)
		case "/dl/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", archiveSHA, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	srvURL = ts.URL

	mgr := NewManager(Options{
		CurrentVersion:        "v0.1.2",
		Repo:                  "owner/repo",
		APIBaseURL:            ts.URL,
		GOOS:                  "linux",
		GOARCH:                "amd64",
		ExecutablePath:        exePath,
		AllowInsecureDownload: true,
	})

	// Initial check succeeds and populates v0.1.3 metadata.
	st, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("initial Check failed: %v", err)
	}
	if st.State != StateAvailable || !st.UpdateAvailable {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	// Start a second check that blocks on the HTTP request.
	type checkRes struct {
		st  Status
		err error
	}
	check2Done := make(chan checkRes, 1)
	go func() {
		s, e := mgr.Check(context.Background())
		check2Done <- checkRes{st: s, err: e}
	}()

	select {
	case <-inSecondReq:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for second check request")
	}

	// Concurrent Check must be rejected with ErrUpdateInProgress and not send another HTTP request.
	if st3, err3 := mgr.Check(context.Background()); !errors.Is(err3, ErrUpdateInProgress) {
		t.Fatalf("concurrent Check error = %v, want ErrUpdateInProgress (st=%+v)", err3, st3)
	}

	// Concurrent StartApply during in-flight Check must also be rejected with ErrUpdateInProgress.
	if stApply, errApply := mgr.StartApply("v0.1.3"); !errors.Is(errApply, ErrUpdateInProgress) {
		t.Fatalf("StartApply during Check error = %v, want ErrUpdateInProgress (st=%+v)", errApply, stApply)
	}

	// Release second check (HTTP 500): prev metadata must be preserved and checking cleared.
	close(releaseReq2)
	res2 := <-check2Done
	if res2.err == nil {
		t.Fatalf("expected second check to fail with HTTP 500")
	}
	if res2.st.State != StateError {
		t.Fatalf("second check final state = %q, want %q", res2.st.State, StateError)
	}
	if !res2.st.UpdateAvailable || res2.st.LatestVersion != "v0.1.3" {
		t.Fatalf("prev metadata corrupted after concurrent check failure: %+v", res2.st)
	}

	// Verify only 2 HTTP requests hit GitHub during the concurrent checks.
	mu.Lock()
	gotReqs := reqNum
	mu.Unlock()
	if gotReqs != 2 {
		t.Fatalf("expected 2 GitHub requests, got %d", gotReqs)
	}

	// Subsequent check after reset succeeds cleanly.
	st4, err4 := mgr.Check(context.Background())
	if err4 != nil {
		t.Fatalf("post-error Check failed: %v", err4)
	}
	if st4.State != StateAvailable || st4.LatestVersion != "v0.1.3" {
		t.Fatalf("unexpected post-error status: %+v", st4)
	}
}

func TestManagerCheckDoesNotOverwriteActiveApply(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "agentmux")
	if err := os.WriteFile(exePath, append([]byte{0x7f, 'E', 'L', 'F'}, []byte("old")...), 0o755); err != nil {
		t.Fatalf("write mock exe: %v", err)
	}

	newBinary := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("new-v0.1.3")...)
	assetName := "agentmux_0.1.3_linux_amd64.tar.gz"
	archiveBytes, archiveSHA := buildTestTarGz(t, "agentmux_0.1.3_linux_amd64/agentmux", newBinary)

	// Part 1: Verify end-to-end StartApply blocks concurrent Check calls under -race.
	inDownload := make(chan struct{})
	releaseDownload := make(chan struct{})
	var srvURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.1.3",
				Name:    "AgentMux v0.1.3",
				Assets: []githubAsset{
					{Name: assetName, Size: int64(len(archiveBytes)), BrowserDownloadURL: srvURL + "/dl/" + assetName},
					{Name: "SHA256SUMS.txt", Size: 80, BrowserDownloadURL: srvURL + "/dl/SHA256SUMS.txt"},
				},
			})
		case "/dl/" + assetName:
			select {
			case <-inDownload:
			default:
				close(inDownload)
			}
			<-releaseDownload
			_, _ = w.Write(archiveBytes)
		case "/dl/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", archiveSHA, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	srvURL = ts.URL

	restartCh := make(chan string, 1)
	mgr := NewManager(Options{
		CurrentVersion:        "v0.1.2",
		Repo:                  "owner/repo",
		APIBaseURL:            ts.URL,
		GOOS:                  "linux",
		GOARCH:                "amd64",
		ExecutablePath:        exePath,
		AllowInsecureDownload: true,
		OnRestart: func(p string) {
			restartCh <- p
		},
	})

	if _, err := mgr.Check(context.Background()); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if _, err := mgr.StartApply("v0.1.3"); err != nil {
		t.Fatalf("StartApply failed: %v", err)
	}

	select {
	case <-inDownload:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for download start")
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := mgr.Check(context.Background())
			if !errors.Is(err, ErrUpdateInProgress) {
				t.Errorf("Check during active apply err = %v, want ErrUpdateInProgress (st=%+v)", err, st)
			}
		}()
	}
	wg.Wait()

	if st := mgr.Status(); st.State != StateDownloading {
		t.Fatalf("state during download = %q, want %q", st.State, StateDownloading)
	}

	close(releaseDownload)
	select {
	case <-restartCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for restart; status=%+v", mgr.Status())
	}
	if st := mgr.Status(); st.State != StateRestarting {
		t.Fatalf("final state = %q, want %q", st.State, StateRestarting)
	}

	// Part 2: Defense-in-depth re-check of m.active before write-back in Check()
	// (both success and error write-back paths).
	for _, tc := range []struct {
		name       string
		statusCode int
	}{
		{name: "success_path", statusCode: http.StatusOK},
		{name: "error_path", statusCode: http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inReq := make(chan struct{})
			releaseReq := make(chan struct{})
			ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(inReq)
				<-releaseReq
				if tc.statusCode != http.StatusOK {
					w.WriteHeader(tc.statusCode)
					return
				}
				_ = json.NewEncoder(w).Encode(githubRelease{TagName: "v0.1.2"})
			}))
			defer ts2.Close()

			var notifyMu sync.Mutex
			var notifiedStates []string
			m2 := NewManager(Options{
				CurrentVersion:        "v0.1.2",
				Repo:                  "owner/repo",
				APIBaseURL:            ts2.URL,
				GOOS:                  "linux",
				GOARCH:                "amd64",
				ExecutablePath:        exePath,
				AllowInsecureDownload: true,
				OnStatusChange: func(st Status) {
					notifyMu.Lock()
					notifiedStates = append(notifiedStates, st.State)
					notifyMu.Unlock()
				},
			})

			errCh := make(chan error, 1)
			go func() {
				_, err := m2.Check(context.Background())
				errCh <- err
			}()

			<-inReq
			m2.mu.Lock()
			m2.active = true
			m2.status.State = StateInstalling
			m2.assetURL = "https://github.com/owner/repo/releases/download/v0.1.3/a.tar.gz"
			m2.checksumsURL = "https://github.com/owner/repo/releases/download/v0.1.3/SHA256SUMS.txt"
			m2.mu.Unlock()

			close(releaseReq)
			if err := <-errCh; !errors.Is(err, ErrUpdateInProgress) {
				t.Fatalf("Check err = %v, want ErrUpdateInProgress", err)
			}

			m2.mu.Lock()
			gotState := m2.status.State
			gotAsset := m2.assetURL
			gotChecksums := m2.checksumsURL
			gotChecking := m2.checking
			m2.mu.Unlock()

			if gotState != StateInstalling {
				t.Fatalf("status state overwritten to %q, want %q", gotState, StateInstalling)
			}
			if gotAsset == "" || gotChecksums == "" {
				t.Fatalf("asset/checksums URLs overwritten: asset=%q checksums=%q", gotAsset, gotChecksums)
			}
			if gotChecking {
				t.Fatalf("checking flag was not reset")
			}

			notifyMu.Lock()
			gotNotified := append([]string(nil), notifiedStates...)
			notifyMu.Unlock()
			if len(gotNotified) != 1 || gotNotified[0] != StateChecking {
				t.Fatalf("unexpected OnStatusChange notifications after active transition: %v", gotNotified)
			}
		})
	}
}

// R2-L-01: a stalled GitHub API must not keep the manager in "checking"
// (which rejects StartApply with ErrUpdateInProgress and skips periodic
// checks) for longer than the check budget, whatever the caller's context.
func TestManagerCheckIsBoundedWhenAPIStalls(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "agentmux")
	_ = os.WriteFile(exePath, []byte{0x7f, 'E', 'L', 'F'}, 0o755)

	stall := make(chan struct{})
	defer close(stall)
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			select { // never answer the first request
			case <-stall:
			case <-r.Context().Done():
			}
			return
		}
		_ = json.NewEncoder(w).Encode(githubRelease{TagName: "v0.1.2"})
	}))
	defer ts.Close()

	mgr := NewManager(Options{
		CurrentVersion: "v0.1.2",
		Repo:           "owner/repo",
		APIBaseURL:     ts.URL,
		GOOS:           "linux",
		GOARCH:         "amd64",
		ExecutablePath: exePath,
		CheckTimeout:   200 * time.Millisecond,
	})

	done := make(chan error, 1)
	go func() {
		_, err := mgr.Check(context.Background()) // no caller deadline
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected stalled check to fail")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Check did not honour its own timeout")
	}
	if st := mgr.Status(); st.State != StateError || st.LastError == "" {
		t.Fatalf("expected error state after stalled check, got %+v", st)
	}
	if _, err := mgr.StartApply(""); errors.Is(err, ErrUpdateInProgress) {
		t.Fatal("StartApply still blocked by a finished (timed-out) check")
	}
	st, err := mgr.Check(context.Background())
	if err != nil || st.State != StateUpToDate {
		t.Fatalf("follow-up check = (%+v, %v), want up_to_date", st, err)
	}
}

func TestDefaultHTTPClientBoundsResponseHeaders(t *testing.T) {
	mgr := NewManager(Options{CurrentVersion: "v0.1.2", Repo: "owner/repo"})
	tr, ok := mgr.opts.HTTPClient.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout <= 0 {
		t.Fatalf("default HTTP client must set ResponseHeaderTimeout, got transport %#v", mgr.opts.HTTPClient.Transport)
	}
	if mgr.opts.HTTPClient.Timeout != 0 {
		t.Fatalf("client-wide Timeout would cut large archive downloads short: %v", mgr.opts.HTTPClient.Timeout)
	}
}

func TestManagerFallsBackToGitHubReleasesLatestOnRateLimit(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "agentmux")
	if err := os.WriteFile(exePath, []byte("\x7fELF-old"), 0o755); err != nil {
		t.Fatalf("write old binary: %v", err)
	}

	newBin := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("-fallback-v1.0.2")...)
	archiveBytes, sumHex := buildTestTarGz(t, "agentmux_1.0.2_linux_amd64/agentmux", newBin)

	assetName := "agentmux_1.0.2_linux_amd64.tar.gz"
	var tsURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/agentmux/releases/latest":
			w.Header().Set("X-RateLimit-Remaining", "0")
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
		case "/owner/agentmux/releases/latest":
			w.Header().Set("Location", tsURL+"/owner/agentmux/releases/tag/v1.0.2")
			w.WriteHeader(http.StatusFound)
		case "/owner/agentmux/releases/download/v1.0.2/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
		case "/owner/agentmux/releases/download/v1.0.2/" + assetName:
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	tsURL = ts.URL

	restarted := make(chan string, 1)
	mgr := NewManager(Options{
		CurrentVersion:        "v1.0.1",
		Repo:                  "owner/agentmux",
		APIBaseURL:            ts.URL,
		WebBaseURL:            ts.URL,
		GOOS:                  "linux",
		GOARCH:                "amd64",
		ExecutablePath:        exePath,
		AllowInsecureDownload: true,
		OnRestart: func(p string) {
			restarted <- p
		},
	})

	st, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("Check via web fallback failed: %v", err)
	}
	if !st.UpdateAvailable || st.LatestVersion != "v1.0.2" || st.State != StateAvailable {
		t.Fatalf("unexpected fallback status: %+v", st)
	}
	if !st.CanSelfUpdate || st.AssetName != assetName {
		t.Fatalf("expected self-update ready with %s, got %+v", assetName, st)
	}
	if st.ReleaseURL != ts.URL+"/owner/agentmux/releases/tag/v1.0.2" {
		t.Fatalf("unexpected release_url: %q", st.ReleaseURL)
	}

	if _, err := mgr.StartApply("v1.0.2"); err != nil {
		t.Fatalf("StartApply after web fallback failed: %v", err)
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for self-update restart")
	}
	got, err := os.ReadFile(exePath)
	if err != nil || !bytes.Equal(got, newBin) {
		t.Fatalf("replaced binary mismatch: err=%v", err)
	}
}

func TestManagerWebFallbackUpToDateSkipsChecksumsAndRejectsUntrustedRedirect(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "agentmux")
	_ = os.WriteFile(exePath, []byte("\x7fELF"), 0o755)

	checksumsRequested := false
	var tsURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/agentmux/releases/latest":
			w.Header().Set("X-RateLimit-Remaining", "0")
			http.Error(w, "rate limited", http.StatusForbidden)
		case "/owner/agentmux/releases/latest":
			w.Header().Set("Location", tsURL+"/owner/agentmux/releases/tag/v1.0.1")
			w.WriteHeader(http.StatusFound)
		case "/owner/agentmux/releases/download/v1.0.1/SHA256SUMS.txt":
			checksumsRequested = true
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	tsURL = ts.URL

	mgr := NewManager(Options{
		CurrentVersion:        "v1.0.1",
		Repo:                  "owner/agentmux",
		APIBaseURL:            ts.URL,
		WebBaseURL:            ts.URL,
		GOOS:                  "linux",
		GOARCH:                "amd64",
		ExecutablePath:        exePath,
		AllowInsecureDownload: true,
	})
	st, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("up-to-date web fallback failed: %v", err)
	}
	if st.UpdateAvailable || st.State != StateUpToDate || st.LatestVersion != "v1.0.1" {
		t.Fatalf("unexpected up-to-date status: %+v", st)
	}
	if checksumsRequested {
		t.Fatal("up-to-date fallback should not fetch SHA256SUMS.txt")
	}

	// Untrusted redirect target must be rejected when AllowInsecureDownload is false.
	tag, _, err := parseReleaseTagFromRedirectLocation(
		"https://evil.example.com/owner/agentmux/releases/tag/v1.0.2",
		"https://github.com/owner/agentmux/releases/latest",
		"owner/agentmux",
	)
	if err != nil || tag != "v1.0.2" {
		t.Fatalf("parseReleaseTagFromRedirectLocation = (%q, %v)", tag, err)
	}
	strictMgr := NewManager(Options{CurrentVersion: "v1.0.1", Repo: "owner/agentmux"})
	if err := strictMgr.validateDownloadURL("https://evil.example.com/owner/agentmux/releases/tag/v1.0.2"); err == nil {
		t.Fatal("expected strict validateDownloadURL to reject evil.example.com")
	}
}

// An API connection that hangs (packets dropped, no answer) must not use up the whole check:
// github.com may well be reachable.
func TestManagerWebFallbackWhenAPIHangs(t *testing.T) {
	assetName := "agentmux_1.0.6_linux_amd64.tar.gz"
	var tsURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/agentmux/releases/latest":
			<-r.Context().Done()
		case "/owner/agentmux/releases/latest":
			w.Header().Set("Location", tsURL+"/owner/agentmux/releases/tag/v1.0.6")
			w.WriteHeader(http.StatusFound)
		case "/owner/agentmux/releases/download/v1.0.6/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", strings.Repeat("a", 64), assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	tsURL = ts.URL

	exePath := filepath.Join(t.TempDir(), "agentmux")
	_ = os.WriteFile(exePath, []byte("\x7fELF"), 0o755)
	mgr := NewManager(Options{
		CurrentVersion:        "v1.0.5",
		Repo:                  "owner/agentmux",
		APIBaseURL:            ts.URL,
		WebBaseURL:            ts.URL,
		GOOS:                  "linux",
		GOARCH:                "amd64",
		ExecutablePath:        exePath,
		AllowInsecureDownload: true,
		CheckTimeout:          5 * time.Second,
	})
	st, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("Check with a hanging API: %v", err)
	}
	if !st.UpdateAvailable || st.LatestVersion != "v1.0.6" || st.AssetName != assetName {
		t.Fatalf("status = %+v, want v1.0.6 found through github.com", st)
	}
}

func TestManagerWebFallbackRetriesTransientChecksumsAndSynthesizesOnFailure(t *testing.T) {
	t.Run("retries once on transient 502", func(t *testing.T) {
		tmpDir := t.TempDir()
		exePath := filepath.Join(tmpDir, "agentmux")
		_ = os.WriteFile(exePath, []byte("\x7fELF"), 0o755)
		assetName := "agentmux_1.0.5_linux_amd64.tar.gz"
		_, sumHex := buildTestTarGz(t, "agentmux_1.0.5_linux_amd64/agentmux", []byte("\x7fELF-new"))

		var attempts int
		var tsURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/agentmux/releases/latest":
				w.Header().Set("X-RateLimit-Remaining", "0")
				http.Error(w, "rate limited", http.StatusForbidden)
			case "/owner/agentmux/releases/latest":
				w.Header().Set("Location", tsURL+"/owner/agentmux/releases/tag/v1.0.5")
				w.WriteHeader(http.StatusFound)
			case "/owner/agentmux/releases/download/v1.0.5/SHA256SUMS.txt":
				attempts++
				if attempts == 1 {
					http.Error(w, "bad gateway", http.StatusBadGateway)
					return
				}
				_, _ = fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()
		tsURL = ts.URL

		mgr := NewManager(Options{
			CurrentVersion:        "v1.0.4",
			Repo:                  "owner/agentmux",
			APIBaseURL:            ts.URL,
			WebBaseURL:            ts.URL,
			GOOS:                  "linux",
			GOARCH:                "amd64",
			ExecutablePath:        exePath,
			AllowInsecureDownload: true,
		})
		st, err := mgr.Check(context.Background())
		if err != nil {
			t.Fatalf("Check failed: %v", err)
		}
		if attempts != 2 {
			t.Fatalf("expected 2 SHA256SUMS.txt attempts, got %d", attempts)
		}
		if !st.CanSelfUpdate || st.AssetName != assetName {
			t.Fatalf("expected CanSelfUpdate=true with %s, got %+v", assetName, st)
		}
	})

	t.Run("synthesizes canonical asset when SHA256SUMS suffers transient 503", func(t *testing.T) {
		tmpDir := t.TempDir()
		exePath := filepath.Join(tmpDir, "agentmux")
		_ = os.WriteFile(exePath, []byte("\x7fELF-old"), 0o755)
		newBin := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("-v1.0.5")...)
		archiveBytes, sumHex := buildTestTarGz(t, "agentmux_1.0.5_linux_amd64/agentmux", newBin)
		assetName := "agentmux_1.0.5_linux_amd64.tar.gz"

		var checksumsFail bool = true
		var tsURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/agentmux/releases/latest":
				w.Header().Set("X-RateLimit-Remaining", "0")
				http.Error(w, "rate limited", http.StatusForbidden)
			case "/owner/agentmux/releases/latest":
				w.Header().Set("Location", tsURL+"/owner/agentmux/releases/tag/v1.0.5")
				w.WriteHeader(http.StatusFound)
			case "/owner/agentmux/releases/download/v1.0.5/SHA256SUMS.txt":
				if checksumsFail {
					http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
					return
				}
				_, _ = fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
			case "/owner/agentmux/releases/download/v1.0.5/" + assetName:
				_, _ = w.Write(archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()
		tsURL = ts.URL

		restarted := make(chan string, 1)
		mgr := NewManager(Options{
			CurrentVersion:        "v1.0.4",
			Repo:                  "owner/agentmux",
			APIBaseURL:            ts.URL,
			WebBaseURL:            ts.URL,
			GOOS:                  "linux",
			GOARCH:                "amd64",
			ExecutablePath:        exePath,
			AllowInsecureDownload: true,
			OnRestart: func(p string) {
				restarted <- p
			},
		})
		st, err := mgr.Check(context.Background())
		if err != nil {
			t.Fatalf("Check failed: %v", err)
		}
		if !st.UpdateAvailable || !st.CanSelfUpdate || st.AssetName != assetName {
			t.Fatalf("expected canonical asset fallback with CanSelfUpdate=true, got %+v", st)
		}

		// Once transient error clears, StartApply verifies SHA256SUMS.txt and updates cleanly.
		checksumsFail = false
		if _, err := mgr.StartApply("v1.0.5"); err != nil {
			t.Fatalf("StartApply failed: %v", err)
		}
		select {
		case <-restarted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for self-update restart")
		}
	})

	t.Run("does not synthesize assets on explicit 404 SHA256SUMS", func(t *testing.T) {
		tmpDir := t.TempDir()
		exePath := filepath.Join(tmpDir, "agentmux")
		_ = os.WriteFile(exePath, []byte("\x7fELF"), 0o755)

		var attempts int
		var tsURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/agentmux/releases/latest":
				w.Header().Set("X-RateLimit-Remaining", "0")
				http.Error(w, "rate limited", http.StatusForbidden)
			case "/owner/agentmux/releases/latest":
				w.Header().Set("Location", tsURL+"/owner/agentmux/releases/tag/v1.0.5")
				w.WriteHeader(http.StatusFound)
			case "/owner/agentmux/releases/download/v1.0.5/SHA256SUMS.txt":
				attempts++
				http.NotFound(w, r)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()
		tsURL = ts.URL

		mgr := NewManager(Options{
			CurrentVersion:        "v1.0.4",
			Repo:                  "owner/agentmux",
			APIBaseURL:            ts.URL,
			WebBaseURL:            ts.URL,
			GOOS:                  "linux",
			GOARCH:                "amd64",
			ExecutablePath:        exePath,
			AllowInsecureDownload: true,
		})
		st, err := mgr.Check(context.Background())
		if err != nil {
			t.Fatalf("Check failed: %v", err)
		}
		if attempts != 1 {
			t.Fatalf("HTTP 404 must not retry; got %d attempts", attempts)
		}
		if st.CanSelfUpdate {
			t.Fatalf("expected CanSelfUpdate=false on 404 SHA256SUMS, got %+v", st)
		}
	})
}
