package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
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

// LiveTerminal is a live tmux session and the conversations running in it.
type LiveTerminal struct {
	TmuxIdentity
	// AVSessionID is the conversation of the pane the session tree shows ("" if none).
	AVSessionID string
	// OtherAVSessionIDs are the conversations running in the session's other panes.
	OtherAVSessionIDs []string
}

// runs reports whether the conversation runs in t, in whichever pane.
func (t *LiveTerminal) runs(avSessionID string) bool {
	return t != nil && avSessionID != "" &&
		(t.AVSessionID == avSessionID || slices.Contains(t.OtherAVSessionIDs, avSessionID))
}

// SyncWorkspaceMembers keeps the workspace memberships attached to the live terminals
// and returns the number of rows it changed:
//
//   - A membership bound to a terminal follows the conversation the terminal shows: the
//     first one, when the membership is older than it, and each later one (/clear, /new,
//     /resume), unless the one it holds still runs in another pane of that terminal.
//   - A membership whose conversation runs in another terminal by now (revived after its
//     terminal was destroyed, or resumed elsewhere) is bound to that one and follows it
//     from there (R4-tree-01). It is not taken from a terminal still running the
//     conversation, and a terminal that lives on without it stays a member.
//   - A terminal that comes to a conversation with a membership of its own does not absorb
//     it: the conversation is still a member after the terminal has left it.
//
// live must be the complete listing. When several terminals run one conversation, the one
// the tree shows as its node comes first. A steady poll costs one SELECT (R3-L-23).
func (s *Store) SyncWorkspaceMembers(ctx context.Context, live []LiveTerminal) (int, error) {
	if s == nil {
		return 0, nil
	}
	idx := indexLiveTerminals(live)
	if len(idx.byAV) == 0 {
		return 0, nil // no conversation to follow
	}
	rows, err := listMemberRows(ctx, s.db)
	if err != nil {
		return 0, err
	}
	if len(syncMemberRows(rows, idx)) == 0 {
		return 0, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin sync workspace members tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Decide on the rows as they are now: a removal may have committed meanwhile.
	if rows, err = listMemberRows(ctx, tx); err != nil {
		return 0, err
	}
	changed := syncMemberRows(rows, idx)
	touched := make(map[string]bool)
	for _, r := range changed {
		touched[r.workspaceID] = true
		if r.storedKey == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_members WHERE workspace_id = ? AND member_key = ?`, r.workspaceID, r.storedKey); err != nil {
			return 0, fmt.Errorf("replace workspace member %s/%s: %w", r.workspaceID, r.storedKey, err)
		}
	}
	for _, r := range changed {
		if r.dropped {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO workspace_members (
    workspace_id, member_key, av_session_id, tmux_session_id, tmux_created_at, lifecycle_state, added_at
) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.workspaceID, r.MemberKey, r.AVSessionID, r.TmuxSessionID, r.TmuxCreatedAt, r.LifecycleState, r.AddedAt); err != nil {
			return 0, fmt.Errorf("write workspace member %s/%s: %w", r.workspaceID, r.MemberKey, err)
		}
	}
	for wsID := range touched {
		if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = ?`, wsID); err != nil {
			return 0, fmt.Errorf("touch workspace %s: %w", wsID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit sync workspace members: %w", err)
	}
	return len(changed), nil
}

// liveTerminals finds live terminals by tmux session ID and by the conversation they show.
type liveTerminals struct {
	byTmuxID map[string]*LiveTerminal
	byAV     map[string]*LiveTerminal
}

func indexLiveTerminals(live []LiveTerminal) liveTerminals {
	idx := liveTerminals{
		byTmuxID: make(map[string]*LiveTerminal, len(live)),
		byAV:     make(map[string]*LiveTerminal, len(live)),
	}
	for i := range live {
		t := &live[i]
		if t.TmuxSessionID == "" {
			continue
		}
		idx.byTmuxID[t.TmuxSessionID] = t
		if _, taken := idx.byAV[t.AVSessionID]; t.AVSessionID != "" && !taken {
			idx.byAV[t.AVSessionID] = t
		}
	}
	return idx
}

// memberRow is a workspace_members row being synced.
type memberRow struct {
	WorkspaceMember
	workspaceID string
	storedKey   string // its member_key in the database, "" for a new row
	changed     bool
	dropped     bool
}

func (r *memberRow) keyedByConversation() bool { return strings.HasPrefix(r.MemberKey, "av:") }

func listMemberRows(ctx context.Context, q wsQuerier) ([]*memberRow, error) {
	rows, err := q.QueryContext(ctx, `
SELECT workspace_id, member_key, av_session_id, tmux_session_id, tmux_created_at, lifecycle_state, added_at
FROM workspace_members
ORDER BY workspace_id ASC, added_at ASC, member_key ASC`)
	if err != nil {
		return nil, fmt.Errorf("list workspace members: %w", err)
	}
	defer rows.Close()
	var out []*memberRow
	for rows.Next() {
		r := &memberRow{}
		if err := rows.Scan(&r.workspaceID, &r.MemberKey, &r.AVSessionID, &r.TmuxSessionID, &r.TmuxCreatedAt, &r.LifecycleState, &r.AddedAt); err != nil {
			return nil, fmt.Errorf("scan workspace member: %w", err)
		}
		r.storedKey = r.MemberKey
		out = append(out, r)
	}
	return out, rows.Err()
}

// syncMemberRows applies the rules of SyncWorkspaceMembers to rows (grouped by workspace)
// in memory and returns the changed ones.
func syncMemberRows(rows []*memberRow, live liveTerminals) []*memberRow {
	var changed []*memberRow
	for len(rows) > 0 {
		n := 1
		for n < len(rows) && rows[n].workspaceID == rows[0].workspaceID {
			n++
		}
		w := memberSync{live: live, rows: slices.Clone(rows[:n])}
		w.rebind()
		w.follow()
		for _, r := range w.rows {
			if r.changed && !(r.dropped && r.storedKey == "") {
				changed = append(changed, r)
			}
		}
		rows = rows[n:]
	}
	return changed
}

// memberSync syncs the rows of one workspace.
type memberSync struct {
	live liveTerminals
	rows []*memberRow
}

// terminal returns the live terminal r is bound to. An unknown creation time (0) matches
// any generation only for rows keyed by their terminal: tmux reuses session IDs.
func (w *memberSync) terminal(r *memberRow) *LiveTerminal {
	if r.TmuxSessionID == "" {
		return nil
	}
	t := w.live.byTmuxID[r.TmuxSessionID]
	if t == nil || t.TmuxCreatedAt != r.TmuxCreatedAt && (r.TmuxCreatedAt != 0 || r.keyedByConversation()) {
		return nil
	}
	return t
}

func (w *memberSync) hasTerminal(t *LiveTerminal) bool {
	return slices.ContainsFunc(w.rows, func(r *memberRow) bool { return !r.dropped && w.terminal(r) == t })
}

// runningMember reports whether a member is bound to a terminal running its conversation id.
func (w *memberSync) runningMember(id string) bool {
	return slices.ContainsFunc(w.rows, func(r *memberRow) bool {
		return !r.dropped && r.AVSessionID == id && w.terminal(r).runs(id)
	})
}

func (w *memberSync) keyFree(key string) bool {
	return !slices.ContainsFunc(w.rows, func(r *memberRow) bool { return !r.dropped && r.MemberKey == key })
}

func terminalKey(t *LiveTerminal) string {
	return fmt.Sprintf("tmux:%s:%d", t.TmuxSessionID, t.TmuxCreatedAt)
}

// rekey names r after its conversation, or after t when another row has that key. A row
// left without a key is dropped: both its conversation and t have a membership already.
func (w *memberSync) rekey(r *memberRow, t *LiveTerminal) {
	r.changed = true
	r.MemberKey = ""
	if key := "av:" + r.AVSessionID; w.keyFree(key) {
		r.MemberKey = key
	} else if t != nil && w.keyFree(terminalKey(t)) {
		r.MemberKey = terminalKey(t)
	} else {
		r.dropped = true
	}
}

// keepTerminal gives t, which a membership was just taken from, one of its own if it is
// live and has no other: a shell left behind by its agent does not leave the workspace.
func (w *memberSync) keepTerminal(t *LiveTerminal, addedAt string) {
	if t == nil || w.hasTerminal(t) || !w.keyFree(terminalKey(t)) {
		return
	}
	w.rows = append(w.rows, &memberRow{
		workspaceID: w.rows[0].workspaceID,
		changed:     true,
		WorkspaceMember: WorkspaceMember{
			MemberKey:      terminalKey(t),
			TmuxSessionID:  t.TmuxSessionID,
			TmuxCreatedAt:  t.TmuxCreatedAt,
			LifecycleState: WorkspaceMemberLifecycleActive,
			AddedAt:        addedAt,
		},
	})
}

// rebind binds the memberships whose conversation runs in another terminal by now to it.
func (w *memberSync) rebind() {
	// Rows keyed by their conversation go first: a second row of it then finds them bound.
	for _, byConversation := range []bool{true, false} {
		for i := 0; i < len(w.rows); i++ {
			r := w.rows[i]
			from := w.terminal(r)
			if r.dropped || r.keyedByConversation() != byConversation || from.runs(r.AVSessionID) {
				continue
			}
			to := w.live.byAV[r.AVSessionID]
			if to == nil {
				continue
			}
			switch {
			case w.runningMember(r.AVSessionID):
				if r.TmuxSessionID == "" {
					continue // detached: see follow
				}
				r.changed, r.dropped = true, true // the terminal it runs in is a member
			case w.hasTerminal(to):
				continue // a member that has just come to the conversation: see follow
			default:
				r.TmuxSessionID, r.TmuxCreatedAt = to.TmuxSessionID, to.TmuxCreatedAt
				r.LifecycleState = WorkspaceMemberLifecycleActive
				w.rekey(r, to)
			}
			w.keepTerminal(from, r.AddedAt)
		}
	}
}

// follow moves the memberships bound to a terminal on to the conversation it shows now.
func (w *memberSync) follow() {
	var moving []*memberRow
	for _, r := range w.rows {
		t := w.terminal(r)
		if r.dropped || t == nil || t.AVSessionID == "" || t.runs(r.AVSessionID) {
			continue
		}
		moving = append(moving, r)
		if r.keyedByConversation() {
			r.MemberKey = "" // free for another row, wherever that one is in the list
		}
	}
	for _, r := range moving {
		t := w.terminal(r)
		for i := 0; i < len(w.rows); i++ {
			if q := w.rows[i]; q != r && !q.dropped && q.AVSessionID == t.AVSessionID {
				w.detach(q)
			}
		}
		r.AVSessionID = t.AVSessionID
		r.LifecycleState = WorkspaceMemberLifecycleActive
		if r.MemberKey == "" {
			w.rekey(r, t)
		} else {
			r.changed = true
		}
	}
}

// detach unbinds r from its former terminal because another member terminal comes to its
// conversation. Without a terminal it neither moves on nor merges with that one, so the
// conversation stays a member when the other terminal leaves it. A membership whose
// terminal runs a conversation stays bound to it: it is moving on itself, or runs this one.
func (w *memberSync) detach(r *memberRow) {
	from := w.terminal(r)
	if r.TmuxSessionID == "" || from.runs(r.AVSessionID) || from != nil && from.AVSessionID != "" {
		return
	}
	r.TmuxSessionID, r.TmuxCreatedAt = "", 0
	w.rekey(r, nil)
	w.keepTerminal(from, r.AddedAt)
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
