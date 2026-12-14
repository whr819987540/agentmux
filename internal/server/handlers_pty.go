package server

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/whr-pc/agentmux/internal/pty"
	"github.com/whr-pc/agentmux/internal/tmux"
)

const (
	maxImageUploadBytes   = 15 << 20 // 15 MiB
	defaultUploadTTL      = 24 * time.Hour
	defaultUploadMaxFiles = 200
	uploadFilePrefix      = "clip-"
)

var (
	uploadNowFn    = time.Now
	uploadTTL      = defaultUploadTTL
	uploadMaxFiles = defaultUploadMaxFiles
)

func (s *Server) handlePTYWebSocket(w http.ResponseWriter, r *http.Request) {
	tmuxID := r.PathValue("tmuxID")
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.PTYManager == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "pty manager unavailable")
		return
	}

	colsInt, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rowsInt, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	cols, rows := pty.ClampTerminalSize(colsInt, rowsInt)

	if err := checkWebSocketOrigin(r, s.deps.AllowedOrigins); err != nil {
		writeJSONError(w, http.StatusForbidden, "forbidden: "+err.Error())
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The Origin was verified by checkWebSocketOrigin above, which also
		// honours the configured allowlist, X-Forwarded-Host and loopback dev
		// proxies that coder/websocket's host-only check cannot express.
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(pty.DefaultWebSocketReadLimit)

	detachOthers := false
	if s.deps.Store != nil {
		if prefs, err := s.deps.Store.GetPreferences(r.Context()); err == nil {
			detachOthers = prefs.DetachOtherClients
		}
	}

	_ = s.deps.PTYManager.BridgeWebSocketWithOptions(
		r.Context(),
		conn,
		tmuxID,
		cols,
		rows,
		s.deps.StateMachine,
		pty.AttachOptions{DetachOthers: detachOthers},
	)
}

func (s *Server) handleUploadImage(w http.ResponseWriter, r *http.Request) {
	if s.deps.DataDir == "" {
		writeJSONError(w, http.StatusServiceUnavailable, "data_dir unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxImageUploadBytes+512*1024)
	contentType := r.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(contentType)

	var imgData []byte

	if strings.HasPrefix(mediaType, "multipart/form-data") {
		boundary := params["boundary"]
		if boundary == "" {
			writeJSONError(w, http.StatusBadRequest, "missing multipart boundary")
			return
		}
		mr := multipart.NewReader(r.Body, boundary)
		var found bool
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid multipart payload")
				return
			}
			if part.FormName() == "file" {
				found = true
				data, err := readBounded(part, maxImageUploadBytes)
				_ = part.Close()
				if err != nil {
					writeJSONError(w, http.StatusRequestEntityTooLarge, err.Error())
					return
				}
				imgData = data
				break
			}
			_ = part.Close()
		}
		if !found {
			writeJSONError(w, http.StatusBadRequest, "multipart field 'file' is required")
			return
		}
	} else {
		data, err := readBounded(r.Body, maxImageUploadBytes)
		if err != nil {
			writeJSONError(w, http.StatusRequestEntityTooLarge, err.Error())
			return
		}
		imgData = data
	}

	if len(imgData) == 0 {
		writeJSONError(w, http.StatusBadRequest, "empty image payload")
		return
	}

	ext, ok := resolveImageExt(imgData)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "unsupported or non-image content type")
		return
	}

	uploadsDir := filepath.Join(s.deps.DataDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o700); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("create uploads dir: %v", err))
		return
	}

	now := uploadNowFn().UTC()
	randSuffix := make([]byte, 4)
	_, _ = rand.Read(randSuffix)
	filename := fmt.Sprintf("%s%s-%s%s", uploadFilePrefix, now.Format("20060102-150405"), hex.EncodeToString(randSuffix), ext)
	fullPath := filepath.Join(uploadsDir, filename)

	if err := os.WriteFile(fullPath, imgData, 0o600); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("write uploaded image: %v", err))
		return
	}

	cleanupExpiredUploads(uploadsDir, now, uploadTTL, uploadMaxFiles, filename)

	writeJSON(w, http.StatusOK, map[string]string{"path": fullPath})
}

type uploadFileCandidate struct {
	name    string
	modTime time.Time
}

// cleanupExpiredUploads prunes expired or excess regular `clip-*` files inside uploadsDir,
// plus `.clip-partial-*` temp files a crashed streaming upload left behind for over ttl.
// Non-regular entries (subdirectories, symlinks) and files without those prefixes are untouched.
func cleanupExpiredUploads(uploadsDir string, now time.Time, ttl time.Duration, maxFiles int, keepName string) {
	entries, err := os.ReadDir(uploadsDir)
	if err != nil {
		return
	}

	var kept []uploadFileCandidate
	for _, entry := range entries {
		name := entry.Name()
		partial := strings.HasPrefix(name, uploadPartialPrefix)
		if !partial && !strings.HasPrefix(name, uploadFilePrefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if partial {
			// An upload in progress keeps touching its temp file, so only abandoned ones age out.
			if ttl > 0 && now.Sub(info.ModTime()) > ttl {
				_ = os.Remove(filepath.Join(uploadsDir, name))
			}
			continue
		}
		if name != keepName && ttl > 0 && now.Sub(info.ModTime()) > ttl {
			_ = os.Remove(filepath.Join(uploadsDir, name))
			continue
		}
		kept = append(kept, uploadFileCandidate{
			name:    name,
			modTime: info.ModTime(),
		})
	}

	if maxFiles <= 0 || len(kept) <= maxFiles {
		return
	}

	sort.Slice(kept, func(i, j int) bool {
		if !kept[i].modTime.Equal(kept[j].modTime) {
			return kept[i].modTime.Before(kept[j].modTime)
		}
		return kept[i].name < kept[j].name
	})

	excess := len(kept) - maxFiles
	for _, cand := range kept {
		if excess <= 0 {
			break
		}
		if cand.name == keepName {
			continue
		}
		_ = os.Remove(filepath.Join(uploadsDir, cand.name))
		excess--
	}
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read upload body: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("image exceeds max size of %d bytes", limit)
	}
	return data, nil
}

func resolveImageExt(data []byte) (string, bool) {
	detected := strings.ToLower(http.DetectContentType(data))
	mt, _, _ := mime.ParseMediaType(detected)
	switch mt {
	case "image/png":
		return ".png", true
	case "image/jpeg":
		return ".jpg", true
	case "image/gif":
		return ".gif", true
	case "image/webp":
		return ".webp", true
	case "image/bmp":
		return ".bmp", true
	}
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return ".webp", true
	}
	if len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) &&
		(bytes.Equal(data[8:12], []byte("avif")) || bytes.Equal(data[8:12], []byte("avis"))) {
		return ".avif", true
	}
	return "", false
}
