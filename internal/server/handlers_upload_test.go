package server

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/store"
)

func multipartFileBody(t *testing.T, field, filename string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	// A leading non-file field must be skipped, not mistaken for the upload.
	if err := mw.WriteField("note", "ignored"); err != nil {
		t.Fatal(err)
	}
	part, err := mw.CreateFormFile(field, filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, mw.FormDataContentType()
}

func postUploadFile(t *testing.T, h http.Handler, token, field, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := multipartFileBody(t, field, filename, data)
	req := httptest.NewRequest(http.MethodPost, "/api/uploads/file", body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type uploadFileResponse struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func listUploads(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestHandleUploadFile_StoresAnyTypeUnderSanitizedOriginalName(t *testing.T) {
	env := setupTestEnv(t)
	uploadsDir := filepath.Join(env.dataDir, "uploads")
	payload := []byte("%PDF-1.7\nnot really a pdf, any bytes are accepted\x00\x01")

	rec := postUploadFile(t, env.handler, env.token, "file", "季度 报告 (final).pdf", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var resp uploadFileResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if filepath.Dir(resp.Path) != uploadsDir {
		t.Fatalf("path %q not inside %q", resp.Path, uploadsDir)
	}
	if resp.Name != "季度_报告_final.pdf" || resp.Size != int64(len(payload)) {
		t.Fatalf("unexpected response %+v", resp)
	}
	if ok := regexp.MustCompile(`^clip-\d{8}-\d{6}-[0-9a-f]{8}-季度_报告_final\.pdf$`).MatchString(filepath.Base(resp.Path)); !ok {
		t.Fatalf("unexpected stored name %q", filepath.Base(resp.Path))
	}
	got, err := os.ReadFile(resp.Path)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("stored bytes mismatch: err=%v len=%d", err, len(got))
	}
	if info, err := os.Stat(resp.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stored file mode = %v (err=%v), want 0600", info.Mode().Perm(), err)
	}
	if names := listUploads(t, uploadsDir); len(names) != 1 {
		t.Fatalf("expected exactly the stored file, got %v", names)
	}

	// Zero-byte files are legitimate uploads too.
	rec = postUploadFile(t, env.handler, env.token, "file", "empty.txt", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty upload = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestHandleUploadFile_EnforcesConfiguredLimitAndLeavesNothingBehind(t *testing.T) {
	env := setupTestEnv(t)
	uploadsDir := filepath.Join(env.dataDir, "uploads")
	if _, err := env.st.UpdatePreferences(context.Background(), map[string]any{"upload_max_mb": 1}); err != nil {
		t.Fatal(err)
	}

	exact := bytes.Repeat([]byte{'a'}, 1<<20)
	if rec := postUploadFile(t, env.handler, env.token, "file", "exact.bin", exact); rec.Code != http.StatusOK {
		t.Fatalf("upload at the limit = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	for _, size := range []int{1<<20 + 1, 3 << 20} {
		rec := postUploadFile(t, env.handler, env.token, "file", "big.bin", bytes.Repeat([]byte{'b'}, size))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("upload of %d bytes = %d, want 413 (body=%s)", size, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "1 MB") {
			t.Fatalf("413 body should name the configured limit, got %s", rec.Body.String())
		}
	}

	names := listUploads(t, uploadsDir)
	if len(names) != 1 || !strings.HasSuffix(names[0], "-exact.bin") {
		t.Fatalf("rejected uploads must leave no files behind, got %v", names)
	}

	// Raising the limit takes effect on the next request without a restart.
	if _, err := env.st.UpdatePreferences(context.Background(), map[string]any{"upload_max_mb": 4}); err != nil {
		t.Fatal(err)
	}
	if rec := postUploadFile(t, env.handler, env.token, "file", "big.bin", bytes.Repeat([]byte{'b'}, 3<<20)); rec.Code != http.StatusOK {
		t.Fatalf("upload under the raised limit = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestHandleUploadFile_RejectsBadRequests(t *testing.T) {
	env := setupTestEnv(t)

	if rec := postUploadFile(t, env.handler, "", "file", "a.txt", []byte("x")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated upload = %d, want 401", rec.Code)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/uploads/file", strings.NewReader("raw body"))
	req.Header.Set("Authorization", "Bearer "+env.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-multipart upload = %d, want 400", rec.Code)
	}

	if rec := postUploadFile(t, env.handler, env.token, "other", "a.txt", []byte("x")); rec.Code != http.StatusBadRequest {
		t.Fatalf("upload without a 'file' field = %d, want 400", rec.Code)
	}
}

func TestUploadLimitMB_DefaultsTo100WithoutStore(t *testing.T) {
	srv := New(Deps{AuthToken: "t", DataDir: t.TempDir()})
	if got := srv.uploadLimitMB(context.Background()); got != store.DefaultUploadMaxMB {
		t.Fatalf("uploadLimitMB without store = %d, want 100", got)
	}
}

func TestSanitizeUploadName(t *testing.T) {
	long := strings.Repeat("长", 60) + ".tar.gz" // 180 bytes of stem
	for _, tc := range []struct {
		in, want string
	}{
		{"report.pdf", "report.pdf"},
		{"report (1).pdf", "report_1.pdf"},
		{"my file\twith  spaces.txt", "my_file_with_spaces.txt"},
		{"季度报告.docx", "季度报告.docx"},
		{`C:\Users\me\Desktop\notes.md`, "notes.md"},
		{"../../etc/passwd", "passwd"},
		{"..", "file"},
		{"", "file"},
		{".bashrc", "bashrc"},
		{"$(rm -rf ~);`x`'\"|&<>.sh", "rm-rf_x.sh"},
		{"a\x00b\nc.txt", "a_b_c.txt"},
		{"invalid-\xff-utf8.bin", "invalid--utf8.bin"},
		{"v1.2+build@host,x=y.log", "v1.2+build@host,x=y.log"},
		{"😀😀.png", "png"},
	} {
		if got := sanitizeUploadName(tc.in); got != tc.want {
			t.Errorf("sanitizeUploadName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	got := sanitizeUploadName(long)
	if len(got) > maxUploadNameBytes || !strings.HasSuffix(got, ".gz") || !strings.HasPrefix(got, "长") {
		t.Fatalf("long name shortened badly: %q (%d bytes)", got, len(got))
	}
	if strings.ContainsRune(got, '\uFFFD') {
		t.Fatalf("long name split a rune: %q", got)
	}
}

func TestCleanupExpiredUploads_PrunesAbandonedPartialsOnly(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	files := map[string]time.Duration{
		uploadPartialPrefix + "old":           48 * time.Hour,
		uploadPartialPrefix + "fresh":         time.Minute,
		"clip-20261214-115900-aaaaaaaa-a.txt": time.Minute,
	}
	for name, age := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	// maxFiles=1 counts only finished clip-* files, so the in-progress partial survives.
	cleanupExpiredUploads(dir, now, 24*time.Hour, 1, "")

	got := strings.Join(listUploads(t, dir), ",")
	want := uploadPartialPrefix + "fresh,clip-20261214-115900-aaaaaaaa-a.txt"
	if got != want {
		t.Fatalf("after cleanup: %s, want %s", got, want)
	}
}
