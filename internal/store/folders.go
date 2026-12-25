package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Organizational folders for categorizing session trees (root scope) and subtrees inside
// a session node (session scope). Folders support multi-level nesting within the same
// scope via ParentFolderID.
//
// Like session_order, folders and memberships are kept in memory (loaded once by migrate)
// so steady-state polls run zero SQL statements (R3-L-23), while writes commit to SQLite
// first and then replace the in-memory slices.

// MaxFolderNameRunes bounds a folder name.
const MaxFolderNameRunes = 120

var (
	// ErrFolderNameRequired means the folder name is empty after trimming.
	ErrFolderNameRequired = errors.New("folder name is required")
	// ErrFolderCycle means moving a folder under parent_folder_id would create a cycle.
	ErrFolderCycle = errors.New("cannot move a folder into itself or its descendant")
	// ErrFolderScopeMismatch means parent_folder_id belongs to a different scope.
	ErrFolderScopeMismatch = errors.New("parent folder belongs to a different scope")
	// ErrFolderNotSiblings means the two folders to reorder do not share a scope and parent folder.
	ErrFolderNotSiblings = errors.New("folders are not siblings")
	// ErrFolderSessionRef means a session reference names no av_session_id or tmux_session_id.
	ErrFolderSessionRef = errors.New("session reference needs an av_session_id or tmux_session_id")
)

// FolderScope identifies where a folder lives: empty (both AVSessionID and TmuxSessionID
// empty) means the root level (between session trees); non-empty means inside the named
// session node (categorizing its child subtrees).
type FolderScope struct {
	AVSessionID   string `json:"av_session_id,omitempty"`
	TmuxSessionID string `json:"tmux_session_id,omitempty"`
	TmuxCreatedAt int64  `json:"tmux_created_at,omitempty"`
}

// IsRoot reports whether the scope is the top-level root scope (between session trees).
func (sc FolderScope) IsRoot() bool {
	return sc.AVSessionID == "" && sc.TmuxSessionID == ""
}

func (sc FolderScope) tmux() TmuxIdentity {
	return TmuxIdentity{TmuxSessionID: sc.TmuxSessionID, TmuxCreatedAt: sc.TmuxCreatedAt}
}

// SessionFolder is a user-created folder at root level or inside a session node.
type SessionFolder struct {
	ID                 string      `json:"id"`
	Name               string      `json:"name"`
	Color              string      `json:"color,omitempty"`
	Scope              FolderScope `json:"scope"`
	ParentFolderID     string      `json:"parent_folder_id,omitempty"`
	SortOrder          int         `json:"sort_order"`
	CreatedWorkspaceID string      `json:"created_workspace_id,omitempty"`
	CreatedAt          string      `json:"created_at"`
	UpdatedAt          string      `json:"updated_at"`
}

// FolderSessionRef identifies a session node to place in or remove from a folder.
type FolderSessionRef struct {
	AVSessionID   string `json:"av_session_id,omitempty"`
	TmuxSessionID string `json:"tmux_session_id,omitempty"`
	TmuxCreatedAt int64  `json:"tmux_created_at,omitempty"`
}

func (r FolderSessionRef) tmux() TmuxIdentity {
	return TmuxIdentity{TmuxSessionID: r.TmuxSessionID, TmuxCreatedAt: r.TmuxCreatedAt}
}

// SessionFolderItem records that a session belongs to FolderID.
type SessionFolderItem struct {
	FolderID      string `json:"folder_id"`
	AVSessionID   string `json:"av_session_id,omitempty"`
	TmuxSessionID string `json:"tmux_session_id,omitempty"`
	TmuxCreatedAt int64  `json:"tmux_created_at,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

func (it SessionFolderItem) tmux() TmuxIdentity {
	return TmuxIdentity{TmuxSessionID: it.TmuxSessionID, TmuxCreatedAt: it.TmuxCreatedAt}
}

// FolderPatch lists the fields UpdateFolder changes (nil = unchanged).
type FolderPatch struct {
	Name           *string
	Color          *string
	ParentFolderID *string
}

// FolderSnapshot is the full set of folders and session memberships.
type FolderSnapshot struct {
	Folders []SessionFolder     `json:"folders"`
	Items   []SessionFolderItem `json:"items"`
}

func generateFolderID() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return "fld_" + hex.EncodeToString(buf)
}

func nowFolderTimestamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

// NormalizeFolderName trims a folder name, collapses newlines, and bounds its rune length.
func NormalizeFolderName(name string) string {
	name = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(name, "\r", " "), "\n", " "))
	if utf8.RuneCountInString(name) <= MaxFolderNameRunes {
		return name
	}
	r := []rune(name)
	return strings.TrimSpace(string(r[:MaxFolderNameRunes]))
}

// NormalizeFolderColor accepts an empty color (default icon tint) or a #RGB / #RRGGBB hex color.
func NormalizeFolderColor(raw string) string {
	c := strings.TrimSpace(raw)
	if c == "" {
		return ""
	}
	if len(c) != 4 && len(c) != 7 {
		return ""
	}
	if c[0] != '#' {
		return ""
	}
	for i := 1; i < len(c); i++ {
		ch := c[i]
		isHex := (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
		if !isHex {
			return ""
		}
	}
	return strings.ToLower(c)
}

func normalizeFolderScope(sc FolderScope) FolderScope {
	sc.AVSessionID = strings.TrimSpace(sc.AVSessionID)
	sc.TmuxSessionID = strings.TrimSpace(sc.TmuxSessionID)
	if sc.TmuxSessionID == "" {
		sc.TmuxCreatedAt = 0
	}
	return sc
}

func normalizeFolderSessionRef(ref FolderSessionRef) (FolderSessionRef, error) {
	ref.AVSessionID = strings.TrimSpace(ref.AVSessionID)
	ref.TmuxSessionID = strings.TrimSpace(ref.TmuxSessionID)
	if ref.TmuxSessionID == "" {
		ref.TmuxCreatedAt = 0
	}
	if ref.AVSessionID == "" && ref.TmuxSessionID == "" {
		return ref, ErrFolderSessionRef
	}
	return ref, nil
}

func scopesCompatible(a, b FolderScope) bool {
	if a.IsRoot() && b.IsRoot() {
		return true
	}
	if a.IsRoot() || b.IsRoot() {
		return false
	}
	if a.AVSessionID != "" && b.AVSessionID != "" {
		return a.AVSessionID == b.AVSessionID
	}
	if a.TmuxSessionID != "" && b.TmuxSessionID != "" {
		return a.TmuxSessionID == b.TmuxSessionID &&
			(a.TmuxCreatedAt == 0 || b.TmuxCreatedAt == 0 || a.TmuxCreatedAt == b.TmuxCreatedAt)
	}
	return false
}

func mergeCompatibleScopes(base, incoming FolderScope) FolderScope {
	if base.IsRoot() {
		return FolderScope{}
	}
	out := base
	if out.AVSessionID == "" && incoming.AVSessionID != "" {
		out.AVSessionID = incoming.AVSessionID
	}
	if out.TmuxSessionID == "" && incoming.TmuxSessionID != "" {
		out.TmuxSessionID = incoming.TmuxSessionID
		out.TmuxCreatedAt = incoming.TmuxCreatedAt
	} else if out.TmuxSessionID == incoming.TmuxSessionID && out.TmuxCreatedAt == 0 && incoming.TmuxCreatedAt != 0 {
		out.TmuxCreatedAt = incoming.TmuxCreatedAt
	}
	return out
}

func (s *Store) migrateFolders(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS session_folders (
    id                    TEXT PRIMARY KEY,
    name                  TEXT NOT NULL,
    color                 TEXT NOT NULL DEFAULT '',
    scope_av_session_id   TEXT NOT NULL DEFAULT '',
    scope_tmux_session_id TEXT NOT NULL DEFAULT '',
    scope_tmux_created_at INTEGER NOT NULL DEFAULT 0,
    parent_folder_id      TEXT NOT NULL DEFAULT '',
    sort_order            INTEGER NOT NULL DEFAULT 0,
    created_workspace_id  TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL,
    updated_at            TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_session_folders_scope_av ON session_folders(scope_av_session_id);
CREATE INDEX IF NOT EXISTS idx_session_folders_parent ON session_folders(parent_folder_id);

CREATE TABLE IF NOT EXISTS session_folder_items (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    folder_id       TEXT NOT NULL,
    av_session_id   TEXT NOT NULL DEFAULT '',
    tmux_session_id TEXT NOT NULL DEFAULT '',
    tmux_created_at INTEGER NOT NULL DEFAULT 0,
    updated_at      TEXT NOT NULL,
    FOREIGN KEY (folder_id) REFERENCES session_folders(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_session_folder_items_folder ON session_folder_items(folder_id);
CREATE INDEX IF NOT EXISTS idx_session_folder_items_av ON session_folder_items(av_session_id);
CREATE INDEX IF NOT EXISTS idx_session_folder_items_tmux ON session_folder_items(tmux_session_id, tmux_created_at);
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate session folders: %w", err)
	}

	folders := []SessionFolder{}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, color, scope_av_session_id, scope_tmux_session_id, scope_tmux_created_at,
       parent_folder_id, sort_order, created_workspace_id, created_at, updated_at
FROM session_folders
ORDER BY sort_order ASC, created_at ASC, id ASC`)
	if err != nil {
		return fmt.Errorf("load session folders: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var f SessionFolder
		if err := rows.Scan(
			&f.ID, &f.Name, &f.Color,
			&f.Scope.AVSessionID, &f.Scope.TmuxSessionID, &f.Scope.TmuxCreatedAt,
			&f.ParentFolderID, &f.SortOrder, &f.CreatedWorkspaceID, &f.CreatedAt, &f.UpdatedAt,
		); err != nil {
			return fmt.Errorf("scan session folder: %w", err)
		}
		folders = append(folders, f)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load session folders: %w", err)
	}
	rows.Close()

	items := []SessionFolderItem{}
	itemRows, err := s.db.QueryContext(ctx, `
SELECT folder_id, av_session_id, tmux_session_id, tmux_created_at, updated_at
FROM session_folder_items
ORDER BY id ASC`)
	if err != nil {
		return fmt.Errorf("load session folder items: %w", err)
	}
	defer itemRows.Close()
	for itemRows.Next() {
		var it SessionFolderItem
		if err := itemRows.Scan(&it.FolderID, &it.AVSessionID, &it.TmuxSessionID, &it.TmuxCreatedAt, &it.UpdatedAt); err != nil {
			return fmt.Errorf("scan session folder item: %w", err)
		}
		items = append(items, it)
	}
	if err := itemRows.Err(); err != nil {
		return fmt.Errorf("load session folder items: %w", err)
	}

	s.folderMu.Lock()
	s.folders = folders
	s.folderItems = items
	s.folderMu.Unlock()
	return nil
}

// ListFolders returns a snapshot of every folder and session-folder membership.
func (s *Store) ListFolders() FolderSnapshot {
	if s == nil {
		return FolderSnapshot{Folders: []SessionFolder{}, Items: []SessionFolderItem{}}
	}
	s.folderMu.RLock()
	defer s.folderMu.RUnlock()
	return FolderSnapshot{
		Folders: slices.Clone(s.folders),
		Items:   slices.Clone(s.folderItems),
	}
}

func (s *Store) folderIndexLocked(id string) int {
	return slices.IndexFunc(s.folders, func(f SessionFolder) bool { return f.ID == id })
}

func (s *Store) nextFolderSortOrderLocked(scope FolderScope, parentFolderID string) int {
	maxOrder := 0
	for _, f := range s.folders {
		if f.ParentFolderID == parentFolderID && scopesCompatible(f.Scope, scope) {
			if f.SortOrder > maxOrder {
				maxOrder = f.SortOrder
			}
		}
	}
	return maxOrder + 1
}

// CreateFolder stores a new folder at root scope or under a session scope, optionally
// nested inside parentFolderID (which must exist and share the same scope).
func (s *Store) CreateFolder(ctx context.Context, input SessionFolder) (*SessionFolder, error) {
	if s == nil {
		return nil, errors.New("store unavailable")
	}
	name := NormalizeFolderName(input.Name)
	if name == "" {
		return nil, ErrFolderNameRequired
	}
	color := NormalizeFolderColor(input.Color)
	scope := normalizeFolderScope(input.Scope)
	parentID := strings.TrimSpace(input.ParentFolderID)
	createdWS := strings.TrimSpace(input.CreatedWorkspaceID)

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	if parentID != "" {
		pi := s.folderIndexLocked(parentID)
		if pi < 0 {
			return nil, ErrNotFound
		}
		parent := s.folders[pi]
		if !scope.IsRoot() && !scopesCompatible(parent.Scope, scope) {
			return nil, ErrFolderScopeMismatch
		}
		if scope.IsRoot() && !parent.Scope.IsRoot() {
			// Caller omitted scope while specifying an in-tree parent folder: inherit it.
			scope = parent.Scope
		} else {
			scope = mergeCompatibleScopes(parent.Scope, scope)
		}
	}

	now := nowFolderTimestamp()
	f := SessionFolder{
		ID:                 generateFolderID(),
		Name:               name,
		Color:              color,
		Scope:              scope,
		ParentFolderID:     parentID,
		SortOrder:          s.nextFolderSortOrderLocked(scope, parentID),
		CreatedWorkspaceID: createdWS,
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	if _, err := s.db.ExecContext(ctx, `
INSERT INTO session_folders (
    id, name, color, scope_av_session_id, scope_tmux_session_id, scope_tmux_created_at,
    parent_folder_id, sort_order, created_workspace_id, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.ID, f.Name, f.Color,
		f.Scope.AVSessionID, f.Scope.TmuxSessionID, f.Scope.TmuxCreatedAt,
		f.ParentFolderID, f.SortOrder, f.CreatedWorkspaceID, f.CreatedAt, f.UpdatedAt,
	); err != nil {
		return nil, fmt.Errorf("create folder: %w", err)
	}

	next := append(slices.Clone(s.folders), f)
	sortFoldersSlice(next)
	s.folders = next
	out := f
	return &out, nil
}

// UpdateFolder renames, recolors, or reparents (nests/unnests within the same scope) a folder.
func (s *Store) UpdateFolder(ctx context.Context, id string, patch FolderPatch) (*SessionFolder, error) {
	if s == nil {
		return nil, errors.New("store unavailable")
	}
	id = strings.TrimSpace(id)

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	idx := s.folderIndexLocked(id)
	if idx < 0 {
		return nil, ErrNotFound
	}
	f := s.folders[idx]
	changed := false

	if patch.Name != nil {
		name := NormalizeFolderName(*patch.Name)
		if name == "" {
			return nil, ErrFolderNameRequired
		}
		if name != f.Name {
			f.Name = name
			changed = true
		}
	}
	if patch.Color != nil {
		color := NormalizeFolderColor(*patch.Color)
		if color != f.Color {
			f.Color = color
			changed = true
		}
	}
	if patch.ParentFolderID != nil {
		newParentID := strings.TrimSpace(*patch.ParentFolderID)
		if newParentID != f.ParentFolderID {
			if newParentID == f.ID {
				return nil, ErrFolderCycle
			}
			if newParentID != "" {
				pi := s.folderIndexLocked(newParentID)
				if pi < 0 {
					return nil, ErrNotFound
				}
				parent := s.folders[pi]
				if !scopesCompatible(f.Scope, parent.Scope) {
					return nil, ErrFolderScopeMismatch
				}
				// Cycle check: walk ancestors of newParentID.
				seen := map[string]bool{newParentID: true}
				cur := parent.ParentFolderID
				for cur != "" {
					if cur == f.ID {
						return nil, ErrFolderCycle
					}
					if seen[cur] {
						break
					}
					seen[cur] = true
					ci := s.folderIndexLocked(cur)
					if ci < 0 {
						break
					}
					cur = s.folders[ci].ParentFolderID
				}
			}
			f.ParentFolderID = newParentID
			f.SortOrder = s.nextFolderSortOrderLocked(f.Scope, newParentID)
			changed = true
		}
	}

	if !changed {
		out := f
		return &out, nil
	}

	f.UpdatedAt = nowFolderTimestamp()
	if _, err := s.db.ExecContext(ctx, `
UPDATE session_folders
SET name = ?, color = ?, parent_folder_id = ?, sort_order = ?, updated_at = ?
WHERE id = ?`,
		f.Name, f.Color, f.ParentFolderID, f.SortOrder, f.UpdatedAt, f.ID,
	); err != nil {
		return nil, fmt.Errorf("update folder %s: %w", id, err)
	}

	next := slices.Clone(s.folders)
	next[idx] = f
	sortFoldersSlice(next)
	s.folders = next
	out := f
	return &out, nil
}

// DeleteFolder dissolves a folder: direct subfolders and direct member sessions move up
// to the deleted folder's parent folder (or become ungrouped at the scope level when the
// deleted folder was top-level). Sessions themselves are never affected.
func (s *Store) DeleteFolder(ctx context.Context, id string) error {
	if s == nil {
		return errors.New("store unavailable")
	}
	id = strings.TrimSpace(id)

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	idx := s.folderIndexLocked(id)
	if idx < 0 {
		return ErrNotFound
	}
	target := s.folders[idx]
	now := nowFolderTimestamp()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete folder tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
UPDATE session_folders SET parent_folder_id = ?, updated_at = ? WHERE parent_folder_id = ?`,
		target.ParentFolderID, now, target.ID,
	); err != nil {
		return fmt.Errorf("reparent child folders: %w", err)
	}
	if target.ParentFolderID != "" {
		if _, err := tx.ExecContext(ctx, `
UPDATE session_folder_items SET folder_id = ?, updated_at = ? WHERE folder_id = ?`,
			target.ParentFolderID, now, target.ID,
		); err != nil {
			return fmt.Errorf("promote folder items: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `DELETE FROM session_folder_items WHERE folder_id = ?`, target.ID); err != nil {
			return fmt.Errorf("unassign folder items: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_folders WHERE id = ?`, target.ID); err != nil {
		return fmt.Errorf("delete folder %s: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete folder: %w", err)
	}

	nextFolders := make([]SessionFolder, 0, len(s.folders)-1)
	for _, f := range s.folders {
		if f.ID == target.ID {
			continue
		}
		if f.ParentFolderID == target.ID {
			f.ParentFolderID = target.ParentFolderID
			f.UpdatedAt = now
		}
		nextFolders = append(nextFolders, f)
	}
	sortFoldersSlice(nextFolders)

	nextItems := make([]SessionFolderItem, 0, len(s.folderItems))
	for _, it := range s.folderItems {
		if it.FolderID == target.ID {
			if target.ParentFolderID == "" {
				continue
			}
			it.FolderID = target.ParentFolderID
			it.UpdatedAt = now
		}
		nextItems = append(nextItems, it)
	}

	s.folders = nextFolders
	s.folderItems = nextItems
	return nil
}

// ReorderFolder places folderID directly before or after targetID among their sibling folders.
func (s *Store) ReorderFolder(ctx context.Context, folderID, targetID string, before bool) error {
	if s == nil {
		return errors.New("store unavailable")
	}
	folderID = strings.TrimSpace(folderID)
	targetID = strings.TrimSpace(targetID)

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	fi := s.folderIndexLocked(folderID)
	ti := s.folderIndexLocked(targetID)
	if fi < 0 || ti < 0 {
		return ErrNotFound
	}
	f := s.folders[fi]
	t := s.folders[ti]
	if f.ParentFolderID != t.ParentFolderID || !scopesCompatible(f.Scope, t.Scope) {
		return ErrFolderNotSiblings
	}
	if folderID == targetID {
		return nil
	}

	siblings := make([]SessionFolder, 0)
	for _, cur := range s.folders {
		if cur.ParentFolderID == f.ParentFolderID && scopesCompatible(cur.Scope, f.Scope) {
			siblings = append(siblings, cur)
		}
	}
	sortFoldersSlice(siblings)

	from := slices.IndexFunc(siblings, func(cur SessionFolder) bool { return cur.ID == folderID })
	to := slices.IndexFunc(siblings, func(cur SessionFolder) bool { return cur.ID == targetID })
	if from < 0 || to < 0 {
		return ErrNotFound
	}
	moved := siblings[from]
	siblings = slices.Delete(siblings, from, from+1)
	if from < to {
		to--
	}
	if !before {
		to++
	}
	siblings = slices.Insert(siblings, to, moved)

	now := nowFolderTimestamp()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reorder folder tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	updatedOrder := make(map[string]int, len(siblings))
	for i, sib := range siblings {
		order := i + 1
		updatedOrder[sib.ID] = order
		if _, err := tx.ExecContext(ctx, `UPDATE session_folders SET sort_order = ?, updated_at = ? WHERE id = ?`,
			order, now, sib.ID,
		); err != nil {
			return fmt.Errorf("update folder sort order: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reorder folder: %w", err)
	}

	next := slices.Clone(s.folders)
	for i := range next {
		if ord, ok := updatedOrder[next[i].ID]; ok {
			next[i].SortOrder = ord
			next[i].UpdatedAt = now
		}
	}
	sortFoldersSlice(next)
	s.folders = next
	return nil
}

func itemMatchesRef(it SessionFolderItem, ref FolderSessionRef) bool {
	if ref.AVSessionID != "" && it.AVSessionID != "" && it.AVSessionID == ref.AVSessionID {
		return true
	}
	if ref.TmuxSessionID != "" && it.TmuxSessionID != "" && it.TmuxSessionID == ref.TmuxSessionID {
		return ref.TmuxCreatedAt == 0 || it.TmuxCreatedAt == 0 || it.TmuxCreatedAt == ref.TmuxCreatedAt
	}
	return false
}

// AssignSessionFolder moves ref into folderID, or removes it from any folder when folderID == "".
// A session belongs to at most one folder at a time.
func (s *Store) AssignSessionFolder(ctx context.Context, folderID string, rawRef FolderSessionRef) error {
	if s == nil {
		return errors.New("store unavailable")
	}
	ref, err := normalizeFolderSessionRef(rawRef)
	if err != nil {
		return err
	}
	folderID = strings.TrimSpace(folderID)

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	if folderID != "" && s.folderIndexLocked(folderID) < 0 {
		return ErrNotFound
	}

	now := nowFolderTimestamp()
	nextItems := make([]SessionFolderItem, 0, len(s.folderItems)+1)
	for _, it := range s.folderItems {
		if itemMatchesRef(it, ref) {
			continue
		}
		nextItems = append(nextItems, it)
	}
	if folderID != "" {
		nextItems = append(nextItems, SessionFolderItem{
			FolderID:      folderID,
			AVSessionID:   ref.AVSessionID,
			TmuxSessionID: ref.TmuxSessionID,
			TmuxCreatedAt: ref.TmuxCreatedAt,
			UpdatedAt:     now,
		})
	}

	if err := s.replaceFolderItemsLocked(ctx, nextItems); err != nil {
		return err
	}
	return nil
}

// ClearSessionFolderOutsideScope removes any folder assignment for ref whose folder
// does not belong to targetParentAVID ("" for root scope). Leaving assignments that
// already match targetParentAVID keeps idempotent continuation updates harmless.
func (s *Store) ClearSessionFolderOutsideScope(ctx context.Context, rawRef FolderSessionRef, targetParentAVID string) (bool, error) {
	if s == nil {
		return false, nil
	}
	ref, err := normalizeFolderSessionRef(rawRef)
	if err != nil {
		return false, nil
	}
	targetParentAVID = strings.TrimSpace(targetParentAVID)

	s.folderMu.RLock()
	empty := len(s.folderItems) == 0
	s.folderMu.RUnlock()
	if empty {
		return false, nil
	}

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	folderByID := make(map[string]SessionFolder, len(s.folders))
	for _, f := range s.folders {
		folderByID[f.ID] = f
	}

	nextItems := make([]SessionFolderItem, 0, len(s.folderItems))
	removed := false
	for _, it := range s.folderItems {
		if itemMatchesRef(it, ref) {
			f, ok := folderByID[it.FolderID]
			matchesTarget := ok && ((targetParentAVID == "" && f.Scope.IsRoot()) ||
				(targetParentAVID != "" && f.Scope.AVSessionID == targetParentAVID))
			if !matchesTarget {
				removed = true
				continue
			}
		}
		nextItems = append(nextItems, it)
	}
	if !removed {
		return false, nil
	}
	if err := s.replaceFolderItemsLocked(ctx, nextItems); err != nil {
		return false, err
	}
	return true, nil
}

// ClearSessionFolder removes any folder assignment for ref (e.g. when the session is
// reparented to another parent session). Reports whether any assignment was removed.
func (s *Store) ClearSessionFolder(ctx context.Context, rawRef FolderSessionRef) (bool, error) {
	if s == nil {
		return false, nil
	}
	ref, err := normalizeFolderSessionRef(rawRef)
	if err != nil {
		return false, nil
	}

	s.folderMu.RLock()
	empty := len(s.folderItems) == 0
	s.folderMu.RUnlock()
	if empty {
		return false, nil
	}

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	nextItems := make([]SessionFolderItem, 0, len(s.folderItems))
	removed := false
	for _, it := range s.folderItems {
		if itemMatchesRef(it, ref) {
			removed = true
			continue
		}
		nextItems = append(nextItems, it)
	}
	if !removed {
		return false, nil
	}
	if err := s.replaceFolderItemsLocked(ctx, nextItems); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) replaceFolderItemsLocked(ctx context.Context, nextItems []SessionFolderItem) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin folder items tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM session_folder_items`); err != nil {
		return fmt.Errorf("clear folder items: %w", err)
	}
	for _, it := range nextItems {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO session_folder_items (folder_id, av_session_id, tmux_session_id, tmux_created_at, updated_at)
VALUES (?, ?, ?, ?, ?)`,
			it.FolderID, it.AVSessionID, it.TmuxSessionID, it.TmuxCreatedAt, it.UpdatedAt,
		); err != nil {
			return fmt.Errorf("write folder item: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit folder items: %w", err)
	}
	s.folderItems = nextItems
	return nil
}

// SyncFolders keeps folder scopes and session-folder memberships synced with live
// sessions as they gain AgentsView IDs, revive into new terminals, or switch conversations
// via /clear. Costs zero SQL queries when nothing changes (R3-L-23).
func (s *Store) SyncFolders(ctx context.Context, live []SessionOrderEntry) (bool, error) {
	if s == nil || len(live) == 0 {
		return false, nil
	}
	s.folderMu.RLock()
	empty := len(s.folders) == 0 && len(s.folderItems) == 0
	s.folderMu.RUnlock()
	if empty {
		return false, nil
	}

	liveTmux := make(map[TmuxIdentity]bool, len(live))
	liveByTmux := make(map[TmuxIdentity]SessionOrderEntry, len(live))
	liveByAV := make(map[string]SessionOrderEntry, len(live))
	for _, l := range live {
		if l.TmuxSessionID != "" {
			liveTmux[l.tmux()] = true
			liveByTmux[l.tmux()] = l
		}
		if l.AVSessionID != "" {
			if _, seen := liveByAV[l.AVSessionID]; !seen {
				liveByAV[l.AVSessionID] = l
			}
		}
	}

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	now := nowFolderTimestamp()
	foldersChanged := false
	nextFolders := s.folders
	editFolders := func() {
		if !foldersChanged {
			nextFolders = slices.Clone(s.folders)
			foldersChanged = true
		}
	}

	for i := range s.folders {
		f := s.folders[i]
		if f.Scope.IsRoot() {
			continue
		}
		if f.Scope.AVSessionID == "" && f.Scope.TmuxSessionID != "" {
			if l, ok := liveByTmux[f.Scope.tmux()]; ok && l.AVSessionID != "" {
				editFolders()
				nextFolders[i].Scope.AVSessionID = l.AVSessionID
				nextFolders[i].UpdatedAt = now
			}
		} else if f.Scope.AVSessionID != "" {
			if l, ok := liveByAV[f.Scope.AVSessionID]; ok && l.TmuxSessionID != "" {
				if !liveTmux[f.Scope.tmux()] && (f.Scope.TmuxSessionID != l.TmuxSessionID || f.Scope.TmuxCreatedAt != l.TmuxCreatedAt) {
					editFolders()
					nextFolders[i].Scope.TmuxSessionID = l.TmuxSessionID
					nextFolders[i].Scope.TmuxCreatedAt = l.TmuxCreatedAt
					nextFolders[i].UpdatedAt = now
				}
			}
		}
	}

	itemsChanged := false
	nextItems := s.folderItems
	editItems := func() {
		if !itemsChanged {
			nextItems = slices.Clone(s.folderItems)
			itemsChanged = true
		}
	}
	for _, l := range live {
		if l.AVSessionID == "" || l.TmuxSessionID == "" {
			continue
		}
		exact := slices.IndexFunc(nextItems, func(it SessionFolderItem) bool {
			return it.AVSessionID == l.AVSessionID && it.tmux() == l.tmux()
		})
		if exact >= 0 {
			continue
		}
		byTmux := slices.IndexFunc(nextItems, func(it SessionFolderItem) bool {
			return it.TmuxSessionID != "" && it.tmux() == l.tmux()
		})
		byAV := slices.IndexFunc(nextItems, func(it SessionFolderItem) bool {
			return it.AVSessionID == l.AVSessionID && !liveTmux[it.tmux()]
		})
		switch {
		case byTmux >= 0 && nextItems[byTmux].AVSessionID == "":
			editItems()
			nextItems[byTmux].AVSessionID = l.AVSessionID
			nextItems[byTmux].UpdatedAt = now
			if byAV >= 0 {
				nextItems = slices.Delete(nextItems, byAV, byAV+1)
			}
		case byAV >= 0:
			editItems()
			if byTmux >= 0 {
				nextItems[byTmux].TmuxSessionID, nextItems[byTmux].TmuxCreatedAt = "", 0
				nextItems[byTmux].UpdatedAt = now
			}
			nextItems[byAV].TmuxSessionID, nextItems[byAV].TmuxCreatedAt = l.TmuxSessionID, l.TmuxCreatedAt
			nextItems[byAV].UpdatedAt = now
		case byTmux >= 0:
			editItems()
			folderID := nextItems[byTmux].FolderID
			nextItems[byTmux].TmuxSessionID, nextItems[byTmux].TmuxCreatedAt = "", 0
			nextItems[byTmux].UpdatedAt = now
			nextItems = append(nextItems, SessionFolderItem{
				FolderID:      folderID,
				AVSessionID:   l.AVSessionID,
				TmuxSessionID: l.TmuxSessionID,
				TmuxCreatedAt: l.TmuxCreatedAt,
				UpdatedAt:     now,
			})
		}
	}

	if !foldersChanged && !itemsChanged {
		return false, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin sync folders tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if foldersChanged {
		for i, f := range nextFolders {
			if f == s.folders[i] {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE session_folders
SET scope_av_session_id = ?, scope_tmux_session_id = ?, scope_tmux_created_at = ?, updated_at = ?
WHERE id = ?`,
				f.Scope.AVSessionID, f.Scope.TmuxSessionID, f.Scope.TmuxCreatedAt, f.UpdatedAt, f.ID,
			); err != nil {
				return false, fmt.Errorf("sync folder scope: %w", err)
			}
		}
	}
	if itemsChanged {
		if _, err := tx.ExecContext(ctx, `DELETE FROM session_folder_items`); err != nil {
			return false, fmt.Errorf("clear folder items for sync: %w", err)
		}
		for _, it := range nextItems {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO session_folder_items (folder_id, av_session_id, tmux_session_id, tmux_created_at, updated_at)
VALUES (?, ?, ?, ?, ?)`,
				it.FolderID, it.AVSessionID, it.TmuxSessionID, it.TmuxCreatedAt, it.UpdatedAt,
			); err != nil {
				return false, fmt.Errorf("write synced folder item: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit sync folders: %w", err)
	}

	if foldersChanged {
		s.folders = nextFolders
	}
	if itemsChanged {
		s.folderItems = nextItems
	}
	return true, nil
}

// RebindFolders moves folder scopes and folder memberships from tmux generation `from`
// onto generation `to` (after restoring an archived tmux session).
func (s *Store) RebindFolders(ctx context.Context, from, to TmuxIdentity) (int64, error) {
	if s == nil || from.TmuxSessionID == "" || to.TmuxSessionID == "" || from == to {
		return 0, nil
	}
	s.folderMu.RLock()
	empty := len(s.folders) == 0 && len(s.folderItems) == 0
	s.folderMu.RUnlock()
	if empty {
		return 0, nil
	}

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	now := nowFolderTimestamp()
	moved := int64(0)
	nextFolders := slices.Clone(s.folders)
	foldersChanged := false
	for i := range nextFolders {
		if nextFolders[i].Scope.TmuxSessionID != "" && nextFolders[i].Scope.tmux() == from {
			nextFolders[i].Scope.TmuxSessionID = to.TmuxSessionID
			nextFolders[i].Scope.TmuxCreatedAt = to.TmuxCreatedAt
			nextFolders[i].UpdatedAt = now
			foldersChanged = true
			moved++
		}
	}
	nextItems := slices.Clone(s.folderItems)
	itemsChanged := false
	for i := range nextItems {
		if nextItems[i].TmuxSessionID != "" && nextItems[i].tmux() == from {
			nextItems[i].TmuxSessionID = to.TmuxSessionID
			nextItems[i].TmuxCreatedAt = to.TmuxCreatedAt
			nextItems[i].UpdatedAt = now
			itemsChanged = true
			moved++
		}
	}
	if moved == 0 {
		return 0, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin rebind folders tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if foldersChanged {
		if _, err := tx.ExecContext(ctx, `
UPDATE session_folders
SET scope_tmux_session_id = ?, scope_tmux_created_at = ?, updated_at = ?
WHERE scope_tmux_session_id = ? AND scope_tmux_created_at = ?`,
			to.TmuxSessionID, to.TmuxCreatedAt, now, from.TmuxSessionID, from.TmuxCreatedAt,
		); err != nil {
			return 0, fmt.Errorf("rebind folder scopes: %w", err)
		}
	}
	if itemsChanged {
		if _, err := tx.ExecContext(ctx, `
UPDATE session_folder_items
SET tmux_session_id = ?, tmux_created_at = ?, updated_at = ?
WHERE tmux_session_id = ? AND tmux_created_at = ?`,
			to.TmuxSessionID, to.TmuxCreatedAt, now, from.TmuxSessionID, from.TmuxCreatedAt,
		); err != nil {
			return 0, fmt.Errorf("rebind folder items: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit rebind folders: %w", err)
	}
	if foldersChanged {
		s.folders = nextFolders
	}
	if itemsChanged {
		s.folderItems = nextItems
	}
	return moved, nil
}

// PruneFolders drops tmux-only folder memberships whose tmux session is no longer in
// session_archive (mirroring PruneSessionOrder). User folders themselves are kept.
func (s *Store) PruneFolders(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.folderMu.RLock()
	hasTmuxOnly := slices.ContainsFunc(s.folderItems, func(it SessionFolderItem) bool {
		return it.AVSessionID == "" && it.TmuxSessionID != ""
	})
	s.folderMu.RUnlock()
	if !hasTmuxOnly {
		return nil
	}

	s.folderMu.Lock()
	defer s.folderMu.Unlock()

	kept := make([]SessionFolderItem, 0, len(s.folderItems))
	for _, it := range s.folderItems {
		if it.AVSessionID == "" && it.TmuxSessionID != "" {
			var known bool
			if err := s.db.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM session_archive WHERE tmux_session_id = ? AND tmux_created_at = ?)`,
				it.TmuxSessionID, it.TmuxCreatedAt,
			).Scan(&known); err != nil {
				return fmt.Errorf("check folder item archive: %w", err)
			}
			if !known {
				continue
			}
		}
		kept = append(kept, it)
	}
	if len(kept) == len(s.folderItems) {
		return nil
	}
	return s.replaceFolderItemsLocked(ctx, kept)
}

func sortFoldersSlice(folders []SessionFolder) {
	sort.SliceStable(folders, func(i, j int) bool {
		if folders[i].SortOrder != folders[j].SortOrder {
			return folders[i].SortOrder < folders[j].SortOrder
		}
		if folders[i].CreatedAt != folders[j].CreatedAt {
			return folders[i].CreatedAt < folders[j].CreatedAt
		}
		return folders[i].ID < folders[j].ID
	})
}
