package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/whr-pc/agentmux/internal/store"
)

const (
	// uploadPartialPrefix names the temp file a streaming upload is written to before it
	// is renamed to its final `clip-*` name. It does not start with uploadFilePrefix, so a
	// half-written upload is never counted (or reported) as an upload.
	uploadPartialPrefix = ".clip-partial-"
	// uploadMultipartOverhead is the slack allowed on top of the file limit for the
	// multipart boundaries and part headers.
	uploadMultipartOverhead = 1 << 20
	// maxUploadNameBytes bounds the sanitized original filename kept in the stored name.
	maxUploadNameBytes = 128
	// maxUploadExtBytes is the longest extension kept when a long name is shortened.
	maxUploadExtBytes = 16
)

// uploadLimitMB returns the per-file upload limit configured in the preferences (MiB).
func (s *Server) uploadLimitMB(ctx context.Context) int {
	if s.deps.Store != nil {
		if prefs, err := s.deps.Store.GetPreferences(ctx); err == nil && prefs.UploadMaxMB > 0 {
			return prefs.UploadMaxMB
		}
	}
	return store.DefaultUploadMaxMB
}

// handleUploadFile stores one file of any type that was dropped or pasted into a terminal
// and returns its server-side path, which the Web UI types into the terminal.
//
// The body must be multipart/form-data with the file in the `file` field. The file is
// streamed to disk (never buffered whole in memory) and capped by the `upload_max_mb`
// preference. It is kept as `uploads/clip-<UTC time>-<random>-<sanitized name>` and pruned
// by the same TTL / max-files rules as pasted images.
func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	if s.deps.DataDir == "" {
		writeJSONError(w, http.StatusServiceUnavailable, "data_dir unavailable")
		return
	}

	limitMB := s.uploadLimitMB(r.Context())
	limit := int64(limitMB) << 20
	tooLarge := fmt.Sprintf("file exceeds the upload limit of %d MB", limitMB)

	r.Body = http.MaxBytesReader(w, r.Body, limit+uploadMultipartOverhead)
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "multipart/form-data body with a 'file' field is required")
		return
	}

	uploadsDir := filepath.Join(s.deps.DataDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o700); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("create uploads dir: %v", err))
		return
	}

	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if isBodyTooLarge(err) {
				writeJSONError(w, http.StatusRequestEntityTooLarge, tooLarge)
				return
			}
			writeJSONError(w, http.StatusBadRequest, "invalid multipart payload")
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}

		name := sanitizeUploadName(part.FileName())
		tmp, err := os.CreateTemp(uploadsDir, uploadPartialPrefix+"*")
		if err != nil {
			_ = part.Close()
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("create upload file: %v", err))
			return
		}
		tmpPath := tmp.Name()
		n, copyErr := io.Copy(tmp, io.LimitReader(part, limit+1))
		closeErr := tmp.Close()
		_ = part.Close()
		if copyErr != nil || n > limit || closeErr != nil {
			_ = os.Remove(tmpPath)
			switch {
			case n > limit || isBodyTooLarge(copyErr):
				writeJSONError(w, http.StatusRequestEntityTooLarge, tooLarge)
			case copyErr != nil:
				writeJSONError(w, http.StatusBadRequest, "read upload body: "+copyErr.Error())
			default:
				writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("write upload file: %v", closeErr))
			}
			return
		}

		now := uploadNowFn().UTC()
		randSuffix := make([]byte, 4)
		_, _ = rand.Read(randSuffix)
		filename := fmt.Sprintf("%s%s-%s-%s", uploadFilePrefix, now.Format("20060102-150405"), hex.EncodeToString(randSuffix), name)
		fullPath := filepath.Join(uploadsDir, filename)
		if err := os.Rename(tmpPath, fullPath); err != nil {
			_ = os.Remove(tmpPath)
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("store upload file: %v", err))
			return
		}

		cleanupExpiredUploads(uploadsDir, now, uploadTTL, uploadMaxFiles, filename)

		writeJSON(w, http.StatusOK, map[string]any{
			"path": fullPath,
			"name": name,
			"size": n,
		})
		return
	}

	writeJSONError(w, http.StatusBadRequest, "multipart field 'file' is required")
}

func isBodyTooLarge(err error) bool {
	if err == nil {
		return false
	}
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

// sanitizeUploadName turns a client-supplied filename into a single safe path component
// that can be typed into a shell unquoted: letters and digits of any script (so CJK names
// survive) plus `. - _ + @ , =`; every other run of characters (whitespace, quotes, shell
// metacharacters, separators, control characters) becomes one `_`. Leading and trailing
// `.`, `_` and `-` are dropped, and long names are shortened on a rune boundary while the
// extension is kept.
func sanitizeUploadName(raw string) string {
	if i := strings.LastIndexAny(raw, `/\`); i >= 0 {
		raw = raw[i+1:]
	}
	var b strings.Builder
	pendingSep := false
	var last rune
	for _, r := range raw {
		keep := r != utf8.RuneError &&
			(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || strings.ContainsRune(".-_+@,=", r))
		if !keep {
			pendingSep = true
			continue
		}
		// "report (1).pdf" -> "report_1.pdf": no separator at the start, next to an
		// existing `. - _`, or right before one.
		if pendingSep && b.Len() > 0 && !strings.ContainsRune("._-", last) && !strings.ContainsRune("._-", r) {
			b.WriteByte('_')
		}
		pendingSep = false
		b.WriteRune(r)
		last = r
	}
	name := strings.Trim(b.String(), "._-")
	if name == "" {
		return "file"
	}
	if len(name) <= maxUploadNameBytes {
		return name
	}

	ext := filepath.Ext(name)
	if len(ext) > maxUploadExtBytes || ext == name {
		ext = ""
	}
	stem := truncateUTF8(strings.TrimSuffix(name, ext), maxUploadNameBytes-len(ext))
	stem = strings.TrimRight(stem, "._-")
	if stem == "" {
		stem = "file"
	}
	return stem + ext
}

// truncateUTF8 cuts s to at most maxBytes bytes without splitting a rune.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
