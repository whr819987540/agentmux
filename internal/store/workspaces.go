package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

var ErrNotFound = errors.New("not found")

const (
	// WorkspaceMemberLifecycleLegacy marks rows migrated from databases predating
	// inactive-tree retention; promoted to Active if seen live, ignored if already dead.
	WorkspaceMemberLifecycleLegacy = "legacy"
	// WorkspaceMemberLifecycleActive marks members of a workspace tree currently
	// (or last) observed with at least one live session.
	WorkspaceMemberLifecycleActive = "active"
	// WorkspaceMemberLifecyclePending marks members of a workspace tree whose live
	// sessions all exited and is awaiting the user's keep/remove decision.
	WorkspaceMemberLifecyclePending = "pending"
	// WorkspaceMemberLifecycleRetained marks members of an inactive workspace tree
	// the user explicitly chose to keep in the workspace.
	WorkspaceMemberLifecycleRetained = "retained"
)

func isValidWorkspaceMemberLifecycle(state string) bool {
	switch state {
	case WorkspaceMemberLifecycleLegacy,
		WorkspaceMemberLifecycleActive,
		WorkspaceMemberLifecyclePending,
		WorkspaceMemberLifecycleRetained:
		return true
	default:
		return false
	}
}

type WorkspaceMember struct {
	MemberKey      string `json:"member_key"`
	AVSessionID    string `json:"av_session_id,omitempty"`
	TmuxSessionID  string `json:"tmux_session_id,omitempty"`
	TmuxCreatedAt  int64  `json:"tmux_created_at,omitempty"`
	LifecycleState string `json:"lifecycle_state,omitempty"`
	AddedAt        string `json:"added_at,omitempty"`
}

type WorkspaceLifecycleUpdate struct {
	WorkspaceID  string
	MemberKeys   []string
	AVSessionIDs []string
	FromStates   []string
	ToState      string
}

type Workspace struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Color          string            `json:"color"`
	Description    string            `json:"description"`
	DefaultProject string            `json:"default_project"`
	DefaultCWD     string            `json:"default_cwd"`
	SortOrder      int               `json:"sort_order"`
	Members        []WorkspaceMember `json:"members"`
	CreatedAt      string            `json:"created_at"`
	UpdatedAt      string            `json:"updated_at"`
}

type WorkspacePatch struct {
	Name           *string
	Color          *string
	Description    *string
	DefaultProject *string
	DefaultCWD     *string
	Members        *[]WorkspaceMember
}

func generateWorkspaceID() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return "ws_" + hex.EncodeToString(buf)
}

func normalizeWorkspaceMember(m WorkspaceMember) (WorkspaceMember, bool) {
	m.MemberKey = strings.TrimSpace(m.MemberKey)
	m.AVSessionID = strings.TrimSpace(m.AVSessionID)
	m.TmuxSessionID = strings.TrimSpace(m.TmuxSessionID)
	m.LifecycleState = strings.TrimSpace(m.LifecycleState)
	if !isValidWorkspaceMemberLifecycle(m.LifecycleState) {
		m.LifecycleState = WorkspaceMemberLifecycleActive
	}
	if m.AVSessionID == "" && strings.HasPrefix(m.MemberKey, "av:") {
		m.AVSessionID = strings.TrimSpace(strings.TrimPrefix(m.MemberKey, "av:"))
	}
	if m.MemberKey == "" {
		if m.AVSessionID != "" {
			m.MemberKey = "av:" + m.AVSessionID
		} else if m.TmuxSessionID != "" {
			m.MemberKey = fmt.Sprintf("tmux:%s:%d", m.TmuxSessionID, m.TmuxCreatedAt)
		}
	}
	if m.MemberKey == "" {
		return m, false
	}
	return m, true
}

func (s *Store) ListWorkspaces(ctx context.Context) ([]Workspace, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, color, description, default_project, default_cwd, sort_order, created_at, updated_at
FROM workspaces
ORDER BY sort_order ASC, created_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}
	defer rows.Close()

	var workspaces []Workspace
	indexByID := make(map[string]int)
	for rows.Next() {
		var ws Workspace
		if err := rows.Scan(
			&ws.ID, &ws.Name, &ws.Color, &ws.Description,
			&ws.DefaultProject, &ws.DefaultCWD,
			&ws.SortOrder, &ws.CreatedAt, &ws.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan workspace: %w", err)
		}
		ws.Members = []WorkspaceMember{}
		indexByID[ws.ID] = len(workspaces)
		workspaces = append(workspaces, ws)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(workspaces) == 0 {
		return []Workspace{}, nil
	}

	mRows, err := s.db.QueryContext(ctx, `
SELECT workspace_id, member_key, av_session_id, tmux_session_id, tmux_created_at, lifecycle_state, added_at
FROM workspace_members
ORDER BY added_at ASC, member_key ASC`)
	if err != nil {
		return nil, fmt.Errorf("list workspace_members: %w", err)
	}
	defer mRows.Close()

	for mRows.Next() {
		var wsID string
		var m WorkspaceMember
		if err := mRows.Scan(&wsID, &m.MemberKey, &m.AVSessionID, &m.TmuxSessionID, &m.TmuxCreatedAt, &m.LifecycleState, &m.AddedAt); err != nil {
			return nil, fmt.Errorf("scan workspace_member: %w", err)
		}
		if idx, ok := indexByID[wsID]; ok {
			workspaces[idx].Members = append(workspaces[idx].Members, m)
		}
	}
	if err := mRows.Err(); err != nil {
		return nil, err
	}
	return workspaces, nil
}

func (s *Store) GetWorkspace(ctx context.Context, id string) (*Workspace, error) {
	return s.getWorkspaceWithQuerier(ctx, s.db, id)
}

type wsQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (s *Store) getWorkspaceWithQuerier(ctx context.Context, q wsQuerier, id string) (*Workspace, error) {
	var ws Workspace
	err := q.QueryRowContext(ctx, `
SELECT id, name, color, description, default_project, default_cwd, sort_order, created_at, updated_at
FROM workspaces WHERE id = ?`, id).Scan(
		&ws.ID, &ws.Name, &ws.Color, &ws.Description,
		&ws.DefaultProject, &ws.DefaultCWD,
		&ws.SortOrder, &ws.CreatedAt, &ws.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get workspace %s: %w", id, err)
	}
	ws.Members = []WorkspaceMember{}

	mRows, err := q.QueryContext(ctx, `
SELECT member_key, av_session_id, tmux_session_id, tmux_created_at, lifecycle_state, added_at
FROM workspace_members
WHERE workspace_id = ?
ORDER BY added_at ASC, member_key ASC`, id)
	if err != nil {
		return nil, fmt.Errorf("get workspace_members %s: %w", id, err)
	}
	defer mRows.Close()

	for mRows.Next() {
		var m WorkspaceMember
		if err := mRows.Scan(&m.MemberKey, &m.AVSessionID, &m.TmuxSessionID, &m.TmuxCreatedAt, &m.LifecycleState, &m.AddedAt); err != nil {
			return nil, fmt.Errorf("scan workspace_member: %w", err)
		}
		ws.Members = append(ws.Members, m)
	}
	if err := mRows.Err(); err != nil {
		return nil, err
	}
	return &ws, nil
}

func (s *Store) CreateWorkspace(ctx context.Context, ws Workspace) (*Workspace, error) {
	name := strings.TrimSpace(ws.Name)
	if name == "" {
		return nil, errors.New("workspace name cannot be empty")
	}
	id := strings.TrimSpace(ws.ID)
	if id == "" {
		id = generateWorkspaceID()
	}
	color := strings.TrimSpace(ws.Color)
	if color == "" {
		color = "#6e8efb"
	}
	desc := strings.TrimSpace(ws.Description)
	defaultProject := strings.TrimSpace(ws.DefaultProject)
	defaultCWD := strings.TrimSpace(ws.DefaultCWD)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin create workspace tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var nextOrder int
	_ = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_order) + 1, 0) FROM workspaces`).Scan(&nextOrder)
	if ws.SortOrder > 0 {
		nextOrder = ws.SortOrder
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO workspaces (id, name, color, description, default_project, default_cwd, sort_order, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'), strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
		id, name, color, desc, defaultProject, defaultCWD, nextOrder,
	); err != nil {
		return nil, fmt.Errorf("insert workspace: %w", err)
	}

	hasLegacy := false
	for _, raw := range ws.Members {
		m, ok := normalizeWorkspaceMember(raw)
		if !ok {
			continue
		}
		if m.LifecycleState == WorkspaceMemberLifecycleLegacy {
			hasLegacy = true
		}
		if err := upsertWorkspaceMemberTx(ctx, tx, id, m); err != nil {
			return nil, err
		}
	}

	created, err := s.getWorkspaceWithQuerier(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit create workspace: %w", err)
	}
	if hasLegacy {
		s.hasLegacyWorkspaceMembers.Store(true)
	}
	return created, nil
}

func (s *Store) UpdateWorkspace(ctx context.Context, id string, patch WorkspacePatch) (*Workspace, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin update workspace tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := s.getWorkspaceWithQuerier(ctx, tx, id)
	if err != nil {
		return nil, err
	}

	nextName := existing.Name
	if patch.Name != nil {
		trimmed := strings.TrimSpace(*patch.Name)
		if trimmed == "" {
			return nil, errors.New("workspace name cannot be empty")
		}
		nextName = trimmed
	}
	nextColor := existing.Color
	if patch.Color != nil && strings.TrimSpace(*patch.Color) != "" {
		nextColor = strings.TrimSpace(*patch.Color)
	}
	nextDesc := existing.Description
	if patch.Description != nil {
		nextDesc = strings.TrimSpace(*patch.Description)
	}
	nextDefaultProject := existing.DefaultProject
	if patch.DefaultProject != nil {
		nextDefaultProject = strings.TrimSpace(*patch.DefaultProject)
	}
	nextDefaultCWD := existing.DefaultCWD
	if patch.DefaultCWD != nil {
		nextDefaultCWD = strings.TrimSpace(*patch.DefaultCWD)
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE workspaces
SET name = ?, color = ?, description = ?, default_project = ?, default_cwd = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?`, nextName, nextColor, nextDesc, nextDefaultProject, nextDefaultCWD, id); err != nil {
		return nil, fmt.Errorf("update workspace %s: %w", id, err)
	}

	hasLegacy := false
	if patch.Members != nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_members WHERE workspace_id = ?`, id); err != nil {
			return nil, fmt.Errorf("clear workspace_members %s: %w", id, err)
		}
		for _, raw := range *patch.Members {
			m, ok := normalizeWorkspaceMember(raw)
			if !ok {
				continue
			}
			if m.LifecycleState == WorkspaceMemberLifecycleLegacy {
				hasLegacy = true
			}
			if err := upsertWorkspaceMemberTx(ctx, tx, id, m); err != nil {
				return nil, err
			}
		}
	}

	updated, err := s.getWorkspaceWithQuerier(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit update workspace: %w", err)
	}
	if hasLegacy {
		s.hasLegacyWorkspaceMembers.Store(true)
	}
	return updated, nil
}

func (s *Store) DeleteWorkspace(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM workspaces WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete workspace %s: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) AddWorkspaceMembers(ctx context.Context, workspaceID string, members []WorkspaceMember) (*Workspace, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin add workspace members tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := s.getWorkspaceWithQuerier(ctx, tx, workspaceID); err != nil {
		return nil, err
	}

	hasLegacy := false
	for _, raw := range members {
		m, ok := normalizeWorkspaceMember(raw)
		if !ok {
			continue
		}
		if m.LifecycleState == WorkspaceMemberLifecycleLegacy {
			hasLegacy = true
		}
		if err := upsertWorkspaceMemberTx(ctx, tx, workspaceID, m); err != nil {
			return nil, err
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = ?`, workspaceID); err != nil {
		return nil, fmt.Errorf("touch workspace %s: %w", workspaceID, err)
	}

	updated, err := s.getWorkspaceWithQuerier(ctx, tx, workspaceID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit add workspace members: %w", err)
	}
	if hasLegacy {
		s.hasLegacyWorkspaceMembers.Store(true)
	}
	return updated, nil
}

// parseTmuxMemberSpec parses a tmux session specifier in one of three forms:
//   - "tmux:$1:1700000001" -> ("$1", 1700000001, true)
//   - "$1:1700000001"      -> ("$1", 1700000001, true)
//   - "$1"                 -> ("$1", 0, false)
//
// Returns ("", 0, false) on empty input or a malformed created_at suffix.
func parseTmuxMemberSpec(raw string) (string, int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0, false
	}
	s = strings.TrimPrefix(s, "tmux:")
	if idx := strings.IndexByte(s, ':'); idx >= 0 {
		tid := strings.TrimSpace(s[:idx])
		tsStr := strings.TrimSpace(s[idx+1:])
		if tid == "" || tsStr == "" {
			return "", 0, false
		}
		ts, err := strconv.ParseInt(tsStr, 10, 64)
		if err != nil || ts < 0 {
			return "", 0, false
		}
		return tid, ts, true
	}
	return s, 0, false
}

func (s *Store) RemoveWorkspaceMembers(ctx context.Context, workspaceID string, memberKeys, avSessionIDs, tmuxSessionIDs []string) (*Workspace, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin remove workspace members tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := s.getWorkspaceWithQuerier(ctx, tx, workspaceID); err != nil {
		return nil, err
	}

	// Collect explicit tmux_created_at hints from member_keys ("tmux:<tid>:<created>")
	// and qualified tmuxSessionIDs ("<tid>:<created>" / "tmux:<tid>:<created>") so
	// deleting by tmux_session_id never wipes rows belonging to a different recycled session.
	createdHints := make(map[string][]int64)
	hintSeen := make(map[TmuxIdentity]bool)
	addHint := func(tid string, ts int64) {
		if tid == "" || ts <= 0 {
			return
		}
		ident := TmuxIdentity{TmuxSessionID: tid, TmuxCreatedAt: ts}
		if hintSeen[ident] {
			return
		}
		hintSeen[ident] = true
		createdHints[tid] = append(createdHints[tid], ts)
	}
	for _, key := range memberKeys {
		key = strings.TrimSpace(key)
		if strings.HasPrefix(key, "tmux:") {
			if tid, ts, ok := parseTmuxMemberSpec(key); ok && ts > 0 {
				addHint(tid, ts)
			}
		}
	}
	for _, raw := range tmuxSessionIDs {
		if tid, ts, ok := parseTmuxMemberSpec(raw); ok && ts > 0 {
			addHint(tid, ts)
		}
	}

	for _, key := range memberKeys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_members WHERE workspace_id = ? AND member_key = ?`, workspaceID, key); err != nil {
			return nil, fmt.Errorf("remove workspace member key %s: %w", key, err)
		}
	}
	for _, avID := range avSessionIDs {
		avID = strings.TrimSpace(avID)
		if avID == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_members WHERE workspace_id = ? AND (av_session_id = ? OR member_key = ?)`, workspaceID, avID, "av:"+avID); err != nil {
			return nil, fmt.Errorf("remove workspace member av %s: %w", avID, err)
		}
	}
	for _, raw := range tmuxSessionIDs {
		tid, createdAt, hasCreatedAt := parseTmuxMemberSpec(raw)
		if tid == "" {
			continue
		}
		switch {
		case hasCreatedAt && createdAt > 0:
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM workspace_members WHERE workspace_id = ? AND tmux_session_id = ? AND (tmux_created_at = ? OR tmux_created_at = 0)`,
				workspaceID, tid, createdAt,
			); err != nil {
				return nil, fmt.Errorf("remove workspace member tmux %s: %w", raw, err)
			}
		case !hasCreatedAt && len(createdHints[tid]) > 0:
			for _, ts := range createdHints[tid] {
				if _, err := tx.ExecContext(ctx,
					`DELETE FROM workspace_members WHERE workspace_id = ? AND tmux_session_id = ? AND (tmux_created_at = ? OR tmux_created_at = 0)`,
					workspaceID, tid, ts,
				); err != nil {
					return nil, fmt.Errorf("remove workspace member tmux %s: %w", raw, err)
				}
			}
		default:
			// Bare tmux session ID with no created_at hint (or explicit 0): only remove
			// legacy rows lacking tmux_created_at so recycled sessions are never wiped.
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM workspace_members WHERE workspace_id = ? AND tmux_session_id = ? AND tmux_created_at = 0`,
				workspaceID, tid,
			); err != nil {
				return nil, fmt.Errorf("remove workspace member tmux %s: %w", raw, err)
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = ?`, workspaceID); err != nil {
		return nil, fmt.Errorf("touch workspace %s: %w", workspaceID, err)
	}

	updated, err := s.getWorkspaceWithQuerier(ctx, tx, workspaceID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit remove workspace members: %w", err)
	}
	return updated, nil
}

// WorkspaceMemberTmuxBinding describes a workspace_members row whose live
// tmux session can backfill or update its AgentsView session ID.
type WorkspaceMemberTmuxBinding struct {
	TmuxSessionID string
	TmuxCreatedAt int64
	AVSessionID   string
}

// WorkspaceMembersTrackableByTmux returns tmux-bound workspace members that still lack an
// AgentsView session ID, are keyed by tmux identity, or are keyed by a conversation but
// bound to a known tmux generation, so conversation switches like /clear or /new in the
// same terminal stay synced (see SyncWorkspaceMemberAVID).
func (s *Store) WorkspaceMembersTrackableByTmux(ctx context.Context) ([]WorkspaceMemberTmuxBinding, error) {
	if s == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT tmux_session_id, tmux_created_at, av_session_id
FROM workspace_members
WHERE tmux_session_id <> ''
  AND (av_session_id = '' OR member_key LIKE 'tmux:%' OR (member_key LIKE 'av:%' AND tmux_created_at > 0))`)
	if err != nil {
		return nil, fmt.Errorf("list trackable tmux workspace members: %w", err)
	}
	defer rows.Close()
	var out []WorkspaceMemberTmuxBinding
	for rows.Next() {
		var b WorkspaceMemberTmuxBinding
		if err := rows.Scan(&b.TmuxSessionID, &b.TmuxCreatedAt, &b.AVSessionID); err != nil {
			return nil, fmt.Errorf("scan trackable tmux workspace member: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// WorkspaceMembersAwaitingAVID returns the tmux identities of workspace members still
// without an AgentsView session ID, the only ones BackfillWorkspaceMemberAVID can
// change (R3-L-23: the poller used to send one UPDATE per live agent every tick,
// almost always matching nothing). A created-at of 0 matches any generation.
func (s *Store) WorkspaceMembersAwaitingAVID(ctx context.Context) ([]TmuxIdentity, error) {
	if s == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT tmux_session_id, tmux_created_at FROM workspace_members
WHERE av_session_id = '' AND tmux_session_id <> ''`)
	if err != nil {
		return nil, fmt.Errorf("list workspace members awaiting av id: %w", err)
	}
	defer rows.Close()
	var out []TmuxIdentity
	for rows.Next() {
		var id TmuxIdentity
		if err := rows.Scan(&id.TmuxSessionID, &id.TmuxCreatedAt); err != nil {
			return nil, fmt.Errorf("scan workspace member awaiting av id: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SyncWorkspaceMemberAVID enriches transient tmux-only workspace memberships
// (and keeps tmux-keyed rows aligned if the session switches conversations) with
// the discovered av_session_id, returning the number of rows updated.
//
// Memberships keyed by a conversation ("av:<id>") move on with their terminal as well:
// after /clear the workspace holds the conversation the session runs now, not the one it
// left. They must match the exact tmux generation, because tmux reuses session IDs.
func (s *Store) SyncWorkspaceMemberAVID(ctx context.Context, tmuxSessionID string, tmuxCreatedAt int64, avSessionID string) (int64, error) {
	if s == nil || tmuxSessionID == "" || avSessionID == "" {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE workspace_members
SET av_session_id = ?
WHERE tmux_session_id = ?
  AND (tmux_created_at = ? OR tmux_created_at = 0)
  AND (av_session_id = '' OR member_key LIKE 'tmux:%')
  AND av_session_id <> ?`,
		avSessionID, tmuxSessionID, tmuxCreatedAt, avSessionID,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if tmuxCreatedAt > 0 {
		// OR REPLACE: the new conversation may already be a member of the workspace.
		res, err := s.db.ExecContext(ctx, `
UPDATE OR REPLACE workspace_members
SET member_key = ?, av_session_id = ?, lifecycle_state = ?
WHERE tmux_session_id = ? AND tmux_created_at = ?
  AND member_key LIKE 'av:%' AND member_key <> ?`,
			"av:"+avSessionID, avSessionID, WorkspaceMemberLifecycleActive,
			tmuxSessionID, tmuxCreatedAt, "av:"+avSessionID,
		)
		if err != nil {
			return n, fmt.Errorf("move workspace members to conversation %s: %w", avSessionID, err)
		}
		moved, _ := res.RowsAffected()
		n += moved
	}
	if n > 0 {
		_, _ = s.db.ExecContext(ctx, `
UPDATE workspaces
SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id IN (
    SELECT DISTINCT workspace_id FROM workspace_members
    WHERE tmux_session_id = ? AND (tmux_created_at = ? OR tmux_created_at = 0) AND av_session_id = ?
)`, tmuxSessionID, tmuxCreatedAt, avSessionID)
	}
	return n, nil
}

// BackfillWorkspaceMemberAVID enriches transient tmux-only workspace memberships
// with their discovered av_session_id so membership persists across node_key upgrades.
func (s *Store) BackfillWorkspaceMemberAVID(ctx context.Context, tmuxSessionID string, tmuxCreatedAt int64, avSessionID string) error {
	_, err := s.SyncWorkspaceMemberAVID(ctx, tmuxSessionID, tmuxCreatedAt, avSessionID)
	return err
}

// PromoteLiveLegacyWorkspaceMembers upgrades migrated 'legacy' workspace members
// that match currently live sessions to 'active' so they will prompt properly if
// those sessions exit before the next tree Build(). Steady state skips SQL once
// no 'legacy' rows remain.
func (s *Store) PromoteLiveLegacyWorkspaceMembers(ctx context.Context, memberKeys, avSessionIDs []string, tmuxIDs []TmuxIdentity) (int64, error) {
	if s == nil || !s.hasLegacyWorkspaceMembers.Load() {
		return 0, nil
	}
	if len(memberKeys) == 0 && len(avSessionIDs) == 0 && len(tmuxIDs) == 0 {
		return 0, nil
	}
	var matchParts []string
	var args []any
	args = append(args, WorkspaceMemberLifecycleActive, WorkspaceMemberLifecycleLegacy)

	if len(memberKeys) > 0 {
		matchParts = append(matchParts, "member_key IN ("+sqlPlaceholders(len(memberKeys))+")")
		for _, k := range memberKeys {
			args = append(args, k)
		}
	}
	if len(avSessionIDs) > 0 {
		matchParts = append(matchParts, "(av_session_id <> '' AND av_session_id IN ("+sqlPlaceholders(len(avSessionIDs))+"))")
		for _, id := range avSessionIDs {
			args = append(args, id)
		}
	}
	if len(tmuxIDs) > 0 {
		tmuxParts := make([]string, 0, len(tmuxIDs))
		for _, id := range tmuxIDs {
			if id.TmuxSessionID == "" {
				continue
			}
			tmuxParts = append(tmuxParts, "(tmux_session_id = ? AND (tmux_created_at = ? OR tmux_created_at = 0))")
			args = append(args, id.TmuxSessionID, id.TmuxCreatedAt)
		}
		if len(tmuxParts) > 0 {
			matchParts = append(matchParts, "("+strings.Join(tmuxParts, " OR ")+")")
		}
	}
	if len(matchParts) == 0 {
		return 0, nil
	}

	query := "UPDATE workspace_members SET lifecycle_state = ? WHERE lifecycle_state = ? AND (" + strings.Join(matchParts, " OR ") + ")"
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("promote live legacy workspace members: %w", err)
	}
	n, _ := res.RowsAffected()

	var remaining int
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workspace_members WHERE lifecycle_state = ?)`, WorkspaceMemberLifecycleLegacy).Scan(&remaining); err == nil && remaining == 0 {
		s.hasLegacyWorkspaceMembers.Store(false)
	}
	return n, nil
}

// workspaceMemberMatches reports whether membership m covers node n (the identity of
// one tree node), following memberMatchesNode in the web UI: the same member key, the
// same AgentsView session, or the same tmux session of a compatible generation (a
// created-at of 0 on either side matches any generation).
func workspaceMemberMatches(m, n WorkspaceMember) bool {
	if m.MemberKey != "" && m.MemberKey == n.MemberKey {
		return true
	}
	if m.AVSessionID != "" && m.AVSessionID == n.AVSessionID {
		return true
	}
	if m.TmuxSessionID != "" && m.TmuxSessionID == n.TmuxSessionID {
		return m.TmuxCreatedAt == 0 || n.TmuxCreatedAt == 0 || m.TmuxCreatedAt == n.TmuxCreatedAt
	}
	return false
}

func workspaceMembersCover(members []WorkspaceMember, n WorkspaceMember) bool {
	for _, m := range members {
		if workspaceMemberMatches(m, n) {
			return true
		}
	}
	return false
}

// ExpandWorkspaceTrees keeps workspace membership covering whole session trees. Each
// entry of trees lists the identities of every node of one top-level session tree; when
// any of them is already a member of a workspace, the tree's nodes that workspace does not
// cover yet are added to it. A tree then stays in its workspace after one of its nodes
// (the root, typically) is killed and the rest of the tree falls apart into separate
// trees. Nothing is written while every tree is covered. It returns the IDs of the
// workspaces that gained members.
//
// The members are read and extended in one transaction: if another writer (a removal,
// say) commits in between, the write fails instead of re-adding what it removed.
func (s *Store) ExpandWorkspaceTrees(ctx context.Context, trees [][]WorkspaceMember) ([]string, error) {
	if s == nil || len(trees) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin expand workspace trees tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
SELECT workspace_id, member_key, av_session_id, tmux_session_id, tmux_created_at
FROM workspace_members
ORDER BY workspace_id ASC, added_at ASC, member_key ASC`)
	if err != nil {
		return nil, fmt.Errorf("list workspace members: %w", err)
	}
	byWS := make(map[string][]WorkspaceMember)
	var order []string
	for rows.Next() {
		var wsID string
		var m WorkspaceMember
		if err := rows.Scan(&wsID, &m.MemberKey, &m.AVSessionID, &m.TmuxSessionID, &m.TmuxCreatedAt); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan workspace member: %w", err)
		}
		if _, seen := byWS[wsID]; !seen {
			order = append(order, wsID)
		}
		byWS[wsID] = append(byWS[wsID], m)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(order) == 0 {
		return nil, nil
	}

	changed := make(map[string]bool)
	var changedOrder []string
	for _, raw := range trees {
		nodes := make([]WorkspaceMember, 0, len(raw))
		for _, n := range raw {
			if nm, ok := normalizeWorkspaceMember(n); ok {
				nodes = append(nodes, nm)
			}
		}
		if len(nodes) < 2 {
			continue
		}
		for _, wsID := range order {
			members := byWS[wsID]
			inTree := false
			for _, n := range nodes {
				if workspaceMembersCover(members, n) {
					inTree = true
					break
				}
			}
			if !inTree {
				continue
			}
			for _, n := range nodes {
				if workspaceMembersCover(members, n) {
					continue
				}
				if err := upsertWorkspaceMemberTx(ctx, tx, wsID, n); err != nil {
					return nil, err
				}
				members = append(members, n)
				if !changed[wsID] {
					changed[wsID] = true
					changedOrder = append(changedOrder, wsID)
				}
			}
			byWS[wsID] = members
		}
	}
	if len(changedOrder) == 0 {
		return nil, nil
	}
	for _, wsID := range changedOrder {
		if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = ?`, wsID); err != nil {
			return nil, fmt.Errorf("touch workspace %s: %w", wsID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit expand workspace trees: %w", err)
	}
	return changedOrder, nil
}

func upsertWorkspaceMemberTx(ctx context.Context, tx *sql.Tx, workspaceID string, m WorkspaceMember) error {
	lifecycle := strings.TrimSpace(m.LifecycleState)
	if !isValidWorkspaceMemberLifecycle(lifecycle) {
		lifecycle = WorkspaceMemberLifecycleActive
	}
	const q = `
INSERT INTO workspace_members (
    workspace_id, member_key, av_session_id, tmux_session_id, tmux_created_at, lifecycle_state, added_at
) VALUES (
    ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now')
)
ON CONFLICT(workspace_id, member_key) DO UPDATE SET
    av_session_id = CASE WHEN excluded.av_session_id <> '' THEN excluded.av_session_id ELSE workspace_members.av_session_id END,
    tmux_session_id = CASE WHEN excluded.tmux_session_id <> '' THEN excluded.tmux_session_id ELSE workspace_members.tmux_session_id END,
    tmux_created_at = CASE WHEN excluded.tmux_created_at <> 0 THEN excluded.tmux_created_at ELSE workspace_members.tmux_created_at END,
    lifecycle_state = CASE WHEN excluded.lifecycle_state <> '' THEN excluded.lifecycle_state ELSE workspace_members.lifecycle_state END;`
	if _, err := tx.ExecContext(ctx, q, workspaceID, m.MemberKey, m.AVSessionID, m.TmuxSessionID, m.TmuxCreatedAt, lifecycle); err != nil {
		return fmt.Errorf("upsert workspace_member (%s, %s): %w", workspaceID, m.MemberKey, err)
	}
	return nil
}

// SetWorkspaceMembersLifecycle sets lifecycle_state on workspace members matching any
// of memberKeys or avSessionIDs (explicit user action, e.g. keeping an inactive tree).
func (s *Store) SetWorkspaceMembersLifecycle(
	ctx context.Context,
	workspaceID string,
	memberKeys, avSessionIDs []string,
	targetState string,
) (*Workspace, error) {
	if !isValidWorkspaceMemberLifecycle(targetState) || targetState == WorkspaceMemberLifecycleLegacy {
		return nil, fmt.Errorf("invalid workspace member lifecycle state: %q", targetState)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin set workspace members lifecycle tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := s.getWorkspaceWithQuerier(ctx, tx, workspaceID); err != nil {
		return nil, err
	}

	changed, err := updateWorkspaceMembersLifecycleTx(ctx, tx, WorkspaceLifecycleUpdate{
		WorkspaceID:  workspaceID,
		MemberKeys:   memberKeys,
		AVSessionIDs: avSessionIDs,
		ToState:      targetState,
	})
	if err != nil {
		return nil, err
	}
	if changed {
		if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = ?`, workspaceID); err != nil {
			return nil, fmt.Errorf("touch workspace %s: %w", workspaceID, err)
		}
	}

	updated, err := s.getWorkspaceWithQuerier(ctx, tx, workspaceID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit set workspace members lifecycle: %w", err)
	}
	return updated, nil
}

// SyncWorkspaceMemberLifecycles applies a batch of guarded lifecycle transitions in a
// single transaction, returning the IDs of workspaces where at least one row changed.
func (s *Store) SyncWorkspaceMemberLifecycles(ctx context.Context, updates []WorkspaceLifecycleUpdate) ([]string, error) {
	if s == nil || len(updates) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin sync workspace member lifecycles tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	changedSet := make(map[string]bool)
	var changedOrder []string
	for _, u := range updates {
		changed, err := updateWorkspaceMembersLifecycleTx(ctx, tx, u)
		if err != nil {
			return nil, err
		}
		if changed && !changedSet[u.WorkspaceID] {
			changedSet[u.WorkspaceID] = true
			changedOrder = append(changedOrder, u.WorkspaceID)
		}
	}
	if len(changedOrder) == 0 {
		return nil, nil
	}
	for _, wsID := range changedOrder {
		if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = ?`, wsID); err != nil {
			return nil, fmt.Errorf("touch workspace %s: %w", wsID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit sync workspace member lifecycles: %w", err)
	}
	return changedOrder, nil
}

func updateWorkspaceMembersLifecycleTx(ctx context.Context, tx *sql.Tx, u WorkspaceLifecycleUpdate) (bool, error) {
	wsID := strings.TrimSpace(u.WorkspaceID)
	if wsID == "" || !isValidWorkspaceMemberLifecycle(u.ToState) {
		return false, nil
	}
	keys := make([]string, 0, len(u.MemberKeys)+len(u.AVSessionIDs))
	keySeen := make(map[string]struct{})
	for _, raw := range u.MemberKeys {
		if k := strings.TrimSpace(raw); k != "" {
			if _, dup := keySeen[k]; !dup {
				keySeen[k] = struct{}{}
				keys = append(keys, k)
			}
		}
	}
	avIDs := make([]string, 0, len(u.AVSessionIDs))
	avSeen := make(map[string]struct{})
	for _, raw := range u.AVSessionIDs {
		if id := strings.TrimSpace(raw); id != "" {
			if _, dup := avSeen[id]; !dup {
				avSeen[id] = struct{}{}
				avIDs = append(avIDs, id)
				avKey := "av:" + id
				if _, dup := keySeen[avKey]; !dup {
					keySeen[avKey] = struct{}{}
					keys = append(keys, avKey)
				}
			}
		}
	}
	if len(keys) == 0 && len(avIDs) == 0 {
		return false, nil
	}

	var args []any
	args = append(args, u.ToState, wsID)

	var matchParts []string
	if len(keys) > 0 {
		matchParts = append(matchParts, "member_key IN ("+sqlPlaceholders(len(keys))+")")
		for _, k := range keys {
			args = append(args, k)
		}
	}
	if len(avIDs) > 0 {
		matchParts = append(matchParts, "(av_session_id <> '' AND av_session_id IN ("+sqlPlaceholders(len(avIDs))+"))")
		for _, id := range avIDs {
			args = append(args, id)
		}
	}

	query := "UPDATE workspace_members SET lifecycle_state = ? WHERE workspace_id = ? AND (" + strings.Join(matchParts, " OR ") + ") AND lifecycle_state <> ?"
	args = append(args, u.ToState)

	if len(u.FromStates) > 0 {
		validFrom := make([]string, 0, len(u.FromStates))
		for _, fs := range u.FromStates {
			if isValidWorkspaceMemberLifecycle(fs) {
				validFrom = append(validFrom, fs)
			}
		}
		if len(validFrom) == 0 {
			return false, nil
		}
		query += " AND lifecycle_state IN (" + sqlPlaceholders(len(validFrom)) + ")"
		for _, fs := range validFrom {
			args = append(args, fs)
		}
	}

	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("update workspace_members lifecycle (%s -> %s): %w", wsID, u.ToState, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func sqlPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}
