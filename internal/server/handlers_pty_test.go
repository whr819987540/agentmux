package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/whr-pc/agentmux/internal/pty"
)

type fakeServerPTYSession struct {
	readCh  chan []byte
	closeCh chan struct{}
	once    sync.Once

	mu      sync.Mutex
	written []byte
}

func newFakeServerPTYSession() *fakeServerPTYSession {
	return &fakeServerPTYSession{
		readCh:  make(chan []byte, 8),
		closeCh: make(chan struct{}),
	}
}

func (f *fakeServerPTYSession) Read(p []byte) (int, error) {
	select {
	case chunk, ok := <-f.readCh:
		if !ok {
			return 0, io.EOF
		}
		return copy(p, chunk), nil
	case <-f.closeCh:
		return 0, io.EOF
	}
}

func (f *fakeServerPTYSession) Write(p []byte) (int, error) {
	f.mu.Lock()
	f.written = append(f.written, p...)
	f.mu.Unlock()
	return len(p), nil
}

func (f *fakeServerPTYSession) Resize(_, _ uint16) error { return nil }
func (f *fakeServerPTYSession) Wait() error              { return nil }
func (f *fakeServerPTYSession) Close() error {
	f.once.Do(func() { close(f.closeCh) })
	return nil
}
func (f *fakeServerPTYSession) Terminate() error { return f.Close() }

func TestHandlePTYWebSocket_AcceptsLargeFrameOver32KiB(t *testing.T) {
	fake := newFakeServerPTYSession()
	ptyMgr := pty.NewManagerWithStarter(func(_ context.Context, tmuxID string, _, _ uint16) (pty.Session, error) {
		if tmuxID != "$50" {
			t.Errorf("unexpected tmuxID %q", tmuxID)
		}
		return fake, nil
	})

	const token = "test-pty-token"
	srv := New(Deps{
		AuthToken:  token,
		PTYManager: ptyMgr,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + ts.URL[len("http"):] + "/ws/pty/$50?cols=120&rows=40&token=" + token
	client, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial /ws/pty/$50: %v", err)
	}
	defer client.CloseNow()

	// Exceed coder/websocket's 32 KiB default limit in a single binary frame.
	payload := []byte(strings.Repeat("paste-block-中文-1234567890\n", 1800))
	if len(payload) <= 32*1024 {
		t.Fatalf("payload too small: %d", len(payload))
	}
	if err := client.Write(ctx, websocket.MessageBinary, payload); err != nil {
		t.Fatalf("write >32KiB frame: %v", err)
	}

	// Verify connection remains open by round-tripping ping/pong.
	if err := client.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	mt, pongBytes, err := client.Read(ctx)
	if err != nil || mt != websocket.MessageText || !strings.Contains(string(pongBytes), `"pong"`) {
		t.Fatalf("expected pong after large frame, got mt=%v data=%q err=%v", mt, string(pongBytes), err)
	}

	fake.mu.Lock()
	got := append([]byte(nil), fake.written...)
	fake.mu.Unlock()
	if !bytes.Equal(got, payload) {
		t.Fatalf("forwarded bytes mismatch: got %d, want %d", len(got), len(payload))
	}

	_ = client.Close(websocket.StatusNormalClosure, "done")
}

// minimalValidPNG is a valid 1x1 PNG header+IHDR+IDAT+IEND payload recognized by http.DetectContentType.
var minimalValidPNG = []byte{
	0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
	0x00, 0x00, 0x00, 0x0a, 'I', 'D', 'A', 'T',
	0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
	0x0d, 0x0a, 0x2d, 0xb4,
	0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82,
}

func TestHandleUploadImage_CleansExpiredClipFilesAndPreservesFreshAndNonClip(t *testing.T) {
	dataDir := t.TempDir()
	uploadsDir := filepath.Join(dataDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	fixedNow := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	origNowFn, origTTL, origMax := uploadNowFn, uploadTTL, uploadMaxFiles
	uploadNowFn = func() time.Time { return fixedNow }
	uploadTTL = 24 * time.Hour
	uploadMaxFiles = 200
	t.Cleanup(func() {
		uploadNowFn = origNowFn
		uploadTTL = origTTL
		uploadMaxFiles = origMax
	})

	expiredClip := filepath.Join(uploadsDir, "clip-20261211-000000-11111111.png")
	freshClip := filepath.Join(uploadsDir, "clip-20261213-110000-22222222.png")
	unrelatedOld := filepath.Join(uploadsDir, "user-keep.png")
	clipSubdir := filepath.Join(uploadsDir, "clip-subdir")
	clipSymlink := filepath.Join(uploadsDir, "clip-link.png")

	for _, f := range []struct {
		path string
		age  time.Duration
	}{
		{expiredClip, 25 * time.Hour},
		{freshClip, 1 * time.Hour},
		{unrelatedOld, 72 * time.Hour},
	} {
		if err := os.WriteFile(f.path, minimalValidPNG, 0o600); err != nil {
			t.Fatal(err)
		}
		mt := fixedNow.Add(-f.age)
		if err := os.Chtimes(f.path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(clipSubdir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldDirTime := fixedNow.Add(-72 * time.Hour)
	_ = os.Chtimes(clipSubdir, oldDirTime, oldDirTime)
	if err := os.Symlink(unrelatedOld, clipSymlink); err != nil {
		t.Fatal(err)
	}

	const token = "upload-test-token"
	srv := New(Deps{
		AuthToken: token,
		DataDir:   dataDir,
	})

	// Send multipart upload request
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "clipboard.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(minimalValidPNG); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/uploads/image", &body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("upload status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var resp struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	if resp.Path == "" || filepath.Dir(resp.Path) != uploadsDir {
		t.Fatalf("unexpected uploaded path: %q", resp.Path)
	}

	// Newly uploaded file must exist with exact bytes.
	newData, err := os.ReadFile(resp.Path)
	if err != nil || !bytes.Equal(newData, minimalValidPNG) {
		t.Fatalf("uploaded file read mismatch: err=%v len=%d", err, len(newData))
	}

	// Expired clip-* file must be deleted.
	if _, err := os.Stat(expiredClip); !os.IsNotExist(err) {
		t.Fatalf("expired clip file %q still exists (err=%v)", expiredClip, err)
	}

	// Fresh clip-* file, non-clip file, subdirectory, and symlink must all be preserved.
	for _, preserved := range []string{freshClip, unrelatedOld, clipSubdir, clipSymlink} {
		if _, err := os.Lstat(preserved); err != nil {
			t.Fatalf("expected %q to be preserved, got err=%v", preserved, err)
		}
	}
}

func TestCleanupExpiredUploads_TTLBoundaryAndMaxFilesCap(t *testing.T) {
	t.Run("exact TTL boundary without max-files cap", func(t *testing.T) {
		dir := t.TempDir()
		now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

		writeWithAge := func(name string, age time.Duration) string {
			t.Helper()
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			mt := now.Add(-age)
			if err := os.Chtimes(p, mt, mt); err != nil {
				t.Fatal(err)
			}
			return p
		}

		pExpired := writeWithAge("clip-expired.png", 24*time.Hour+time.Second)
		pExactBoundary := writeWithAge("clip-boundary.png", 24*time.Hour)
		pFresh := writeWithAge("clip-fresh.png", 10*time.Minute)

		cleanupExpiredUploads(dir, now, 24*time.Hour, 0, "")

		if _, err := os.Stat(pExpired); !os.IsNotExist(err) {
			t.Fatalf("expected >24h file deleted, err=%v", err)
		}
		for _, kept := range []string{pExactBoundary, pFresh} {
			if _, err := os.Stat(kept); err != nil {
				t.Fatalf("expected %q preserved at <=24h, err=%v", kept, err)
			}
		}
	})

	t.Run("TTL plus max-files cap preserves newest clip files and all non-clip files", func(t *testing.T) {
		dir := t.TempDir()
		now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

		writeWithAge := func(name string, age time.Duration) string {
			t.Helper()
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			mt := now.Add(-age)
			if err := os.Chtimes(p, mt, mt); err != nil {
				t.Fatal(err)
			}
			return p
		}

		// Expired (>24h)
		pExpired := writeWithAge("clip-01-expired.png", 24*time.Hour+time.Second)
		// Exact boundary (==24h, not expired by TTL, but oldest among fresh files -> pruned by maxFiles=3)
		pOldestFresh := writeWithAge("clip-02-boundary.png", 24*time.Hour)
		// 4th newest (pruned by maxFiles=3)
		pFourth := writeWithAge("clip-03-fourth.png", 3*time.Hour)
		// Top 3 newest (preserved)
		pThird := writeWithAge("clip-04-third.png", 2*time.Hour)
		pSecond := writeWithAge("clip-05-second.png", 1*time.Hour)
		pNewest := writeWithAge("clip-06-newest.png", 0)
		// Unrelated non-clip files must NEVER be deleted or counted against maxFiles
		pOther1 := writeWithAge("notes.txt", 100*time.Hour)
		pOther2 := writeWithAge("diagram.png", 100*time.Hour)

		cleanupExpiredUploads(dir, now, 24*time.Hour, 3, "clip-06-newest.png")

		for _, gone := range []string{pExpired, pOldestFresh, pFourth} {
			if _, err := os.Stat(gone); !os.IsNotExist(err) {
				t.Fatalf("expected %q to be deleted, err=%v", gone, err)
			}
		}
		for _, kept := range []string{pThird, pSecond, pNewest, pOther1, pOther2} {
			if _, err := os.Stat(kept); err != nil {
				t.Fatalf("expected %q to be kept, err=%v", kept, err)
			}
		}
	})
}
