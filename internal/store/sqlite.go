package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db   *sql.DB
	path string

	// noteAnchorGen counts the writes that may have left a note anchored only by a tmux
	// identity; up to noteSettledGen none of them can still gain an AgentsView ID.
	// While the two are equal, NotesAwaitingAVID skips its query, so the poller keeps
	// its statement budget (R3-L-23). A scan settles only what was written before it
	// started (R4F-10).
	noteAnchorGen, noteSettledGen atomic.Uint64

	// hasLegacyWorkspaceMembers is true while workspace_members may still hold
	// pre-migration 'legacy' rows, so live-session promotion skips SQL once all
	// legacy rows are gone.
	hasLegacyWorkspaceMembers atomic.Bool

	// order and titles mirror session_order and session_titles (see session_order.go).
	// orderMu is held across their writes, so memory never lags behind the database.
	orderMu sync.RWMutex
	order   SessionOrder
	titles  map[string]SessionTitle

	// folders and folderItems mirror session_folders and session_folder_items (see folders.go).
	folderMu    sync.RWMutex
	folders     []SessionFolder
	folderItems []SessionFolderItem
}

// PendingContinuation is a child -> parent relation on its way to AgentsView. A tmux
// session generation has one, which follows the conversation of the pane ChildPaneID. When
// the session takes on another relation, an unsynced one of a child it no longer shows is
// detached: it is then stored under its child instead (see detachedTmuxID, R4F-08).
type PendingContinuation struct {
	ID                int64  `json:"id"`
	TmuxSessionID     string `json:"tmux_session_id"`
	TmuxSessionName   string `json:"tmux_session_name"`
	TmuxCreatedAt     int64  `json:"tmux_created_at"`
	AgentType         string `json:"agent_type"`
	ProfileID         string `json:"profile_id"`
	ChildCID          string `json:"child_cid"`
	ChildAVSessionID  string `json:"child_av_session_id"`
	ChildDetectedAt   string `json:"child_detected_at,omitempty"`
	ChildPaneID       string `json:"child_pane_id,omitempty"` // tmux pane of the child, "" if unknown
	ParentAVSessionID string `json:"parent_av_session_id"`
	Status            string `json:"status"` // "pending" | "synced" | "failed"
	ErrorMessage      string `json:"error_message"`
	CreatedAt         string `json:"created_at"`
	UpdatedAt         string `json:"updated_at"`
	SyncedAt          string `json:"synced_at,omitempty"`
}

type HiddenSession struct {
	TmuxSessionID   string `json:"tmux_session_id"`
	TmuxCreatedAt   int64  `json:"tmux_created_at"`
	TmuxSessionName string `json:"tmux_session_name"`
	HiddenAt        string `json:"hidden_at"`
}

type TmuxIdentity struct {
	TmuxSessionID string
	TmuxCreatedAt int64
}

type RuntimeState struct {
	SessionKey    string `json:"session_key"`
	AVSessionID   string `json:"av_session_id"`
	TmuxSessionID string `json:"tmux_session_id"`
	// TmuxCreatedAt is the tmux session_created of TmuxSessionID when the row was
	// written (0 if unknown, e.g. rows from before the column existed). Together with
	// TmuxSessionID it identifies one tmux session generation, so a restart can tell a
	// recycled "$N" apart from the session the state belonged to.
	TmuxCreatedAt int64  `json:"tmux_created_at"`
	AgentType     string `json:"agent_type"`
	ProfileID     string `json:"profile_id"`
	State         string `json:"state"`
	Detail        string `json:"detail"`
	UnreadDone    bool   `json:"unread_done"`
	// HasHooks records that Layer 1 hooks were seen for this session, so a restart
	// does not fall back to the hookless Layer 3 heuristics for a hooked agent.
	HasHooks bool `json:"has_hooks"`
	// Highlighted marks a session manually highlighted by the user (e.g. long-running
	// background work monitored from a quiet shell).
	Highlighted bool `json:"highlighted"`
	// TurnInBackground records that the last turn ended with background tasks or crons
	// pending (#16), so a restart does not take the quiet session for a finished one.
	TurnInBackground bool   `json:"turn_in_background"`
	UpdatedAt        string `json:"updated_at"`
}

type Preferences struct {
	LaunchMode            string            `json:"launch_mode"`
	ProfileStrategy       string            `json:"profile_strategy"`
	DefaultProfile        string            `json:"default_profile"`
	InjectParentContext   bool              `json:"inject_parent_context"`
	ContextPromptTemplate string            `json:"context_prompt_template"`
	Theme                 string            `json:"theme"`
	TerminalTheme         string            `json:"terminal_theme"`
	// SelectedRowStyle controls how the currently open session row is highlighted in the
	// sidebar ("solid" high-contrast default | "card" elevated border + left accent bar).
	SelectedRowStyle      string            `json:"selected_row_style"`
	FontSize              int               `json:"font_size"`
	NotifyOnWaiting       bool              `json:"notify_on_waiting"`
	NotifyOnDone          bool              `json:"notify_on_done"`
	DetachOtherClients    bool              `json:"detach_other_clients"`
	AutoCheckUpdates      bool              `json:"auto_check_updates"`
	SkippedUpdateVersion  string            `json:"skipped_update_version"`
	Shortcuts             map[string]string `json:"shortcuts"`
	// AutoRestoreSessions restores every recoverable (lost) archived session when
	// AgentMux starts (R2-F-01). Off by default.
	AutoRestoreSessions bool `json:"auto_restore_sessions"`
	// TypeFilterWholeTree keeps an entire session tree visible under an agent type
	// filter whenever any node in that tree matches the selected type. On by default.
	TypeFilterWholeTree bool `json:"type_filter_whole_tree"`
	// UploadMaxMB caps one file uploaded into a terminal (drag & drop or paste), in MiB.
	UploadMaxMB int `json:"upload_max_mb"`
}

const (
	// DefaultUploadMaxMB is the default per-file terminal upload limit (MiB).
	DefaultUploadMaxMB = 100
	// MinUploadMaxMB and MaxUploadMaxMB bound the configurable upload limit (MiB).
	MinUploadMaxMB = 1
	MaxUploadMaxMB = 4096
)

var shortcutActionOrder = []string{
	"font_zoom_in",
	"font_zoom_out",
	"toggle_sidebar",
	"toggle_project_tags",
	"nav_back",
	"nav_forward",
	"nav_list_prev",
	"nav_list_next",
	"new_project_terminal",
	"jump_urgent",
	"quick_switch",
}

// DefaultShortcuts are the Web UI's default key bindings (kept in step with
// web/src/lib/utils/shortcuts.ts). R3-M-06: none of them takes a key the terminal needs
// (xterm.js never sends Ctrl+Shift+<letter> to the PTY; Ctrl+Shift+arrows are unbound in
// bash, zsh, tmux and Claude Code), and none is a key the browser keeps for itself.
func DefaultShortcuts() map[string]string {
	return map[string]string{
		"font_zoom_in":         "Ctrl++",
		"font_zoom_out":        "Ctrl+-",
		"toggle_sidebar":       "Ctrl+Shift+B",
		"toggle_project_tags":  "Ctrl+Shift+L",
		"nav_back":             "Ctrl+Shift+ArrowLeft",
		"nav_forward":          "Ctrl+Shift+ArrowRight",
		"nav_list_prev":        "Alt+Shift+ArrowLeft",
		"nav_list_next":        "Alt+Shift+ArrowRight",
		"new_project_terminal": "Ctrl+Shift+ArrowDown",
		"jump_urgent":          "Ctrl+Shift+G",
		// R3-M-13: the quick switcher (Ctrl+K is the shell's kill-line).
		"quick_switch": "Ctrl+Shift+K",
	}
}

// legacyDefaultShortcuts are the defaults before R3-M-06. They took tmux's prefix
// (Ctrl+B), readline's previous-history (Ctrl+P), word movement (Alt+arrows) and a Meta
// key (Alt+N) away from the terminal.
var legacyDefaultShortcuts = map[string]string{
	"toggle_sidebar":       "Ctrl+B",
	"toggle_project_tags":  "Ctrl+P",
	"nav_back":             "Alt+ArrowLeft",
	"nav_forward":          "Alt+ArrowRight",
	"new_project_terminal": "Alt+ArrowDown",
	"jump_urgent":          "Alt+N",
}

// migrateLegacyShortcutBindings moves every stored binding that still holds its old
// default to the new default, in place. A binding the user changed is kept, and so is an
// old default whose new key another action already uses (moving it would create a
// duplicate). Reports whether anything changed.
func migrateLegacyShortcutBindings(stored map[string]string) bool {
	effective := DefaultShortcuts()
	for action, binding := range stored {
		if isAllowedShortcutAction(action) {
			effective[action] = binding
		}
	}
	defaults := DefaultShortcuts()
	changed := false
	for _, action := range shortcutActionOrder {
		legacy, ok := legacyDefaultShortcuts[action]
		if !ok {
			continue
		}
		cur, ok := stored[action]
		if !ok {
			continue
		}
		if norm, err := normalizeShortcutBinding(cur); err != nil || norm != legacy {
			continue
		}
		target := defaults[action]
		taken := false
		for other, binding := range effective {
			if other != action && binding == target {
				taken = true
				break
			}
		}
		if taken {
			continue
		}
		stored[action] = target
		effective[action] = target
		changed = true
	}
	return changed
}

func isAllowedShortcutAction(action string) bool {
	for _, id := range shortcutActionOrder {
		if id == action {
			return true
		}
	}
	return false
}

func DefaultPreferences() Preferences {
	return Preferences{
		LaunchMode:            "direct",
		ProfileStrategy:       "inherit",
		DefaultProfile:        "agy",
		InjectParentContext:   true,
		ContextPromptTemplate: "前序会话 ID: {{parent_cid}}，请结合该会话上下文继续后续任务：",
		Theme:                 "dark",
		TerminalTheme:         "almond",
		SelectedRowStyle:      "solid",
		FontSize:              14,
		NotifyOnWaiting:       true,
		NotifyOnDone:          true,
		DetachOtherClients:    false,
		AutoCheckUpdates:      true,
		SkippedUpdateVersion:  "",
		Shortcuts:             DefaultShortcuts(),
		AutoRestoreSessions:   false,
		TypeFilterWholeTree:   true,
		UploadMaxMB:           DefaultUploadMaxMB,
	}
}

func Open(dbPath string) (*Store, error) {
	return OpenWithDriver(dbPath, "sqlite")
}

// OpenWithDriver is Open through the database/sql driver registered as driverName,
// which must speak modernc's "sqlite" DSN (tests wrap that driver to count the
// statements a poll runs, R3-L-23).
func OpenWithDriver(dbPath, driverName string) (*Store, error) {
	if dbPath == "" {
		return nil, errors.New("empty db path")
	}
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create db dir %s: %w", dir, err)
	}

	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		absPath = dbPath
	}

	u := url.URL{
		Scheme: "file",
		Path:   absPath,
	}
	// R3-M-22: synchronous(NORMAL) instead of the default FULL. In WAL mode a commit
	// then only appends to the WAL; fsync happens at checkpoints. Durability across a
	// power loss is reduced to "the last few transactions may roll back", never
	// corruption, which is fine for this state (the poller re-derives most of it).
	// journal_size_limit truncates the WAL back to 1 MiB after a checkpoint instead
	// of leaving it at its high-water mark.
	dsn := u.String() + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=journal_size_limit(1048576)" +
		"&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"

	restrictDBFiles(absPath)

	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite %s: %w", dbPath, err)
	}

	s := &Store{db: db, path: absPath}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// restrictDBFiles makes the database readable by its owner only: it holds note texts,
// launch commands and session titles (R4-server-08). A new database is created here, so
// it never exists with wider permissions, and SQLite gives -wal and -shm the mode of
// the database. The directory is left alone: data_dir may be shared. Failures are only
// logged.
func restrictDBFiles(dbPath string) {
	// O_EXCL: closing a descriptor of an existing database would drop the POSIX locks
	// another connection of this process holds on it.
	if f, err := os.OpenFile(dbPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		_ = f.Close()
	}
	if resolved, err := filepath.EvalSymlinks(dbPath); err == nil {
		dbPath = resolved // SQLite keeps -wal and -shm next to the real file
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(dbPath+suffix, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("store: restrict permissions of %s: %v", dbPath+suffix, err)
		}
	}
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) DB() *sql.DB {
	return s.db
}

func (s *Store) migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS pending_continuations (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    tmux_session_id       TEXT NOT NULL,
    tmux_session_name     TEXT NOT NULL,
    tmux_created_at       INTEGER NOT NULL,
    agent_type            TEXT NOT NULL,
    profile_id            TEXT NOT NULL DEFAULT '',
    child_cid             TEXT NOT NULL DEFAULT '',
    child_av_session_id   TEXT NOT NULL DEFAULT '',
    child_detected_at     TEXT NOT NULL DEFAULT '',
    parent_av_session_id  TEXT NOT NULL,
    status                TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','synced','failed')),
    error_message         TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    synced_at             TEXT,
    child_pane_id         TEXT NOT NULL DEFAULT '',
    UNIQUE (tmux_session_id, tmux_created_at)
);
CREATE INDEX IF NOT EXISTS idx_pending_status ON pending_continuations(status);

CREATE TABLE IF NOT EXISTS hidden_sessions (
    tmux_session_id   TEXT NOT NULL,
    tmux_created_at   INTEGER NOT NULL,
    tmux_session_name TEXT NOT NULL DEFAULT '',
    hidden_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (tmux_session_id, tmux_created_at)
);

CREATE TABLE IF NOT EXISTS runtime_states (
    session_key     TEXT PRIMARY KEY,
    av_session_id   TEXT NOT NULL DEFAULT '',
    tmux_session_id TEXT NOT NULL DEFAULT '',
    tmux_created_at INTEGER NOT NULL DEFAULT 0,
    agent_type      TEXT NOT NULL,
    profile_id      TEXT NOT NULL DEFAULT '',
    state           TEXT NOT NULL CHECK (state IN ('working','waiting_input','done','idle','shell','other')),
    detail          TEXT NOT NULL DEFAULT '',
    unread_done     INTEGER NOT NULL DEFAULT 0,
    has_hooks       INTEGER NOT NULL DEFAULT 0,
    highlighted     INTEGER NOT NULL DEFAULT 0,
    turn_in_background INTEGER NOT NULL DEFAULT 0,
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TABLE IF NOT EXISTS preferences (
    key        TEXT PRIMARY KEY,
    value_json TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TABLE IF NOT EXISTS workspaces (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    color           TEXT NOT NULL DEFAULT '',
    description     TEXT NOT NULL DEFAULT '',
    default_project TEXT NOT NULL DEFAULT '',
    default_cwd     TEXT NOT NULL DEFAULT '',
    sort_order      INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TABLE IF NOT EXISTS workspace_members (
    workspace_id    TEXT NOT NULL,
    member_key      TEXT NOT NULL,
    av_session_id   TEXT NOT NULL DEFAULT '',
    tmux_session_id TEXT NOT NULL DEFAULT '',
    tmux_created_at INTEGER NOT NULL DEFAULT 0,
    lifecycle_state TEXT NOT NULL DEFAULT 'active',
    added_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (workspace_id, member_key),
    FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_ws_members_ws ON workspace_members(workspace_id);
CREATE INDEX IF NOT EXISTS idx_ws_members_tmux ON workspace_members(tmux_session_id, tmux_created_at);
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	if err := s.migratePendingContinuationsChildDetectedAt(ctx); err != nil {
		return err
	}
	if err := s.migratePendingContinuationsGenerationKey(ctx); err != nil {
		return err
	}
	if err := s.migratePendingContinuationsChildPane(ctx); err != nil {
		return err
	}
	if err := s.migrateRuntimeStatesColumns(ctx); err != nil {
		return err
	}
	if err := s.migrateWorkspacesColumns(ctx); err != nil {
		return err
	}
	if err := s.migrateWorkspaceMembersColumns(ctx); err != nil {
		return err
	}
	if err := s.migrateSessionArchive(ctx); err != nil {
		return err
	}
	if err := s.migrateLegacyShortcutDefaults(ctx); err != nil {
		return err
	}
	if err := s.migrateNotes(ctx); err != nil {
		return err
	}
	if err := s.migrateSessionOrder(ctx); err != nil {
		return err
	}
	if err := s.migrateFolders(ctx); err != nil {
		return err
	}
	return nil
}

const legacyShortcutDefaultsMigration = "r3-m-06-shortcut-defaults"

// migrateLegacyShortcutDefaults (R3-M-06) moves stored bindings that still hold a pre-R3-M-06
// default to the new default, exactly once per database: a user who later binds an old key
// again keeps it. Bindings that were never stored already read as the new defaults.
func (s *Store) migrateLegacyShortcutDefaults(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS applied_migrations (
    name       TEXT PRIMARY KEY,
    applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);`); err != nil {
		return fmt.Errorf("create applied_migrations: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin shortcut defaults migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var applied int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM applied_migrations WHERE name = ?`, legacyShortcutDefaultsMigration,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check shortcut defaults migration: %w", err)
	}
	if applied > 0 {
		return nil
	}

	var raw string
	err = tx.QueryRowContext(ctx, `SELECT value_json FROM preferences WHERE key = 'shortcuts'`).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read stored shortcuts: %w", err)
	default:
		var stored map[string]string
		// A row that does not parse is left alone: GetPreferences ignores it as before.
		if json.Unmarshal([]byte(raw), &stored) == nil && stored != nil && migrateLegacyShortcutBindings(stored) {
			b, err := json.Marshal(stored)
			if err != nil {
				return fmt.Errorf("marshal migrated shortcuts: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE preferences SET value_json = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE key = 'shortcuts'`, string(b)); err != nil {
				return fmt.Errorf("save migrated shortcuts: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO applied_migrations (name) VALUES (?)`, legacyShortcutDefaultsMigration,
	); err != nil {
		return fmt.Errorf("record shortcut defaults migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit shortcut defaults migration: %w", err)
	}
	return nil
}

// tableColumns returns the column names of table (which must be a trusted identifier).
func (s *Store) tableColumns(ctx context.Context, table string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return nil, fmt.Errorf("inspect %s columns: %w", table, err)
	}
	defer rows.Close()
	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return nil, fmt.Errorf("scan %s table_info: %w", table, err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s table_info: %w", table, err)
	}
	return cols, nil
}

func (s *Store) migratePendingContinuationsChildDetectedAt(ctx context.Context) error {
	cols, err := s.tableColumns(ctx, "pending_continuations")
	if err != nil {
		return err
	}
	if !cols["child_detected_at"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE pending_continuations ADD COLUMN child_detected_at TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add pending_continuations.child_detected_at: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE pending_continuations SET child_detected_at = updated_at WHERE child_av_session_id <> '' AND child_detected_at = ''`); err != nil {
			return fmt.Errorf("backfill pending_continuations.child_detected_at: %w", err)
		}
	}
	return nil
}

// migratePendingContinuationsChildPane adds child_pane_id (R4F-09), "" (unknown) for the
// existing rows. Versions before it ignore the column. The table's key stays as it is on
// purpose: v1.1.1 and older rebuild a table without that UNIQUE clause when they open it,
// and would not start again after a rollback.
func (s *Store) migratePendingContinuationsChildPane(ctx context.Context) error {
	cols, err := s.tableColumns(ctx, "pending_continuations")
	if err != nil || cols["child_pane_id"] {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE pending_continuations ADD COLUMN child_pane_id TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("add pending_continuations.child_pane_id: %w", err)
	}
	return nil
}

// pendingContinuationColumns lists the pending_continuations columns the generation key
// migration copies, in table order.
const pendingContinuationColumns = `id, tmux_session_id, tmux_session_name, tmux_created_at, agent_type, profile_id,
    child_cid, child_av_session_id, child_detected_at, parent_av_session_id, status, error_message,
    created_at, updated_at, synced_at`

// migratePendingContinuationsGenerationKey rebuilds a pending_continuations table
// created with UNIQUE(tmux_session_id) to use UNIQUE(tmux_session_id,
// tmux_created_at) (R3-M-04). A new tmux server numbers sessions from $0 again, so a
// tmux ID alone does not identify a session: with the old key a new session that
// reused the ID of a lost one overwrote or deleted the lost one's continuation.
// SQLite cannot change a UNIQUE constraint in place, hence the copy.
func (s *Store) migratePendingContinuationsGenerationKey(ctx context.Context) error {
	var ddl string
	if err := s.db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'pending_continuations'`).Scan(&ddl); err != nil {
		return fmt.Errorf("inspect pending_continuations: %w", err)
	}
	if strings.Contains(ddl, "UNIQUE (tmux_session_id, tmux_created_at)") {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin pending_continuations key migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmts := []string{
		`CREATE TABLE pending_continuations_v2 (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    tmux_session_id       TEXT NOT NULL,
    tmux_session_name     TEXT NOT NULL,
    tmux_created_at       INTEGER NOT NULL,
    agent_type            TEXT NOT NULL,
    profile_id            TEXT NOT NULL DEFAULT '',
    child_cid             TEXT NOT NULL DEFAULT '',
    child_av_session_id   TEXT NOT NULL DEFAULT '',
    child_detected_at     TEXT NOT NULL DEFAULT '',
    parent_av_session_id  TEXT NOT NULL,
    status                TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','synced','failed')),
    error_message         TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    synced_at             TEXT,
    UNIQUE (tmux_session_id, tmux_created_at)
)`,
		`INSERT INTO pending_continuations_v2 (` + pendingContinuationColumns + `)
SELECT ` + pendingContinuationColumns + ` FROM pending_continuations`,
		`DROP TABLE pending_continuations`,
		`ALTER TABLE pending_continuations_v2 RENAME TO pending_continuations`,
		`CREATE INDEX IF NOT EXISTS idx_pending_status ON pending_continuations(status)`,
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate pending_continuations key: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit pending_continuations key migration: %w", err)
	}
	return nil
}

// migrateRuntimeStatesColumns adds runtime_states.tmux_created_at and has_hooks to
// databases created before those columns existed. Both default to 0 ("unknown" /
// "no hooks seen"); legacy rows keyed "tmux:$id:<created>" are resolved by the state
// machine when it loads them, and every later write fills the columns in.
func (s *Store) migrateRuntimeStatesColumns(ctx context.Context) error {
	cols, err := s.tableColumns(ctx, "runtime_states")
	if err != nil {
		return err
	}
	if !cols["tmux_created_at"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE runtime_states ADD COLUMN tmux_created_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add runtime_states.tmux_created_at: %w", err)
		}
	}
	if !cols["has_hooks"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE runtime_states ADD COLUMN has_hooks INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add runtime_states.has_hooks: %w", err)
		}
	}
	if !cols["highlighted"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE runtime_states ADD COLUMN highlighted INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add runtime_states.highlighted: %w", err)
		}
	}
	// R4F-05. Versions before this column list the columns they read and write, so they
	// keep working on the upgraded table; rows they insert get the default.
	if !cols["turn_in_background"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE runtime_states ADD COLUMN turn_in_background INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add runtime_states.turn_in_background: %w", err)
		}
	}
	return nil
}

func (s *Store) migrateWorkspacesColumns(ctx context.Context) error {
	cols, err := s.tableColumns(ctx, "workspaces")
	if err != nil {
		return err
	}
	if !cols["default_project"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE workspaces ADD COLUMN default_project TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add workspaces.default_project: %w", err)
		}
	}
	if !cols["default_cwd"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE workspaces ADD COLUMN default_cwd TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add workspaces.default_cwd: %w", err)
		}
	}
	return nil
}

func (s *Store) migrateWorkspaceMembersColumns(ctx context.Context) error {
	cols, err := s.tableColumns(ctx, "workspace_members")
	if err != nil {
		return err
	}
	if !cols["lifecycle_state"] {
		// Pre-existing workspace members from older databases start as 'legacy' so
		// already-exited historical trees don't suddenly pop up prompts after upgrade;
		// live trees are promoted to 'active' on the next build.
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE workspace_members ADD COLUMN lifecycle_state TEXT NOT NULL DEFAULT 'legacy'`); err != nil {
			return fmt.Errorf("add workspace_members.lifecycle_state: %w", err)
		}
	}
	var hasLegacy int
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workspace_members WHERE lifecycle_state = ?)`, WorkspaceMemberLifecycleLegacy).Scan(&hasLegacy); err != nil {
		return fmt.Errorf("check legacy workspace_members: %w", err)
	}
	s.hasLegacyWorkspaceMembers.Store(hasLegacy != 0)
	return nil
}

// --- pending_continuations CRUD ---

// UpsertPendingContinuation stores p as the relation of its tmux session generation,
// replacing the one it had. See EnqueueContinuation for a session that may still hold the
// relation of another child.
func (s *Store) UpsertPendingContinuation(ctx context.Context, p PendingContinuation) (int64, error) {
	return upsertPendingContinuation(ctx, s.db, p)
}

func upsertPendingContinuation(ctx context.Context, q wsQuerier, p PendingContinuation) (int64, error) {
	if p.Status == "" {
		p.Status = "pending"
	}
	childDetectedAt := strings.TrimSpace(p.ChildDetectedAt)
	if p.ChildAVSessionID == "" {
		childDetectedAt = ""
	}
	const query = `
INSERT INTO pending_continuations (
    tmux_session_id, tmux_session_name, tmux_created_at, agent_type, profile_id,
    child_cid, child_av_session_id, child_detected_at, parent_av_session_id, status, error_message,
    created_at, updated_at, synced_at, child_pane_id
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?,
    CASE
        WHEN ? <> '' THEN ?
        WHEN ? <> '' THEN strftime('%Y-%m-%dT%H:%M:%fZ','now')
        ELSE ''
    END,
    ?, ?, ?,
    strftime('%Y-%m-%dT%H:%M:%fZ','now'), strftime('%Y-%m-%dT%H:%M:%fZ','now'), NULL, ?
)
ON CONFLICT(tmux_session_id, tmux_created_at) DO UPDATE SET
    tmux_session_name = excluded.tmux_session_name,
    agent_type = excluded.agent_type,
    profile_id = excluded.profile_id,
    child_cid = excluded.child_cid,
    child_av_session_id = excluded.child_av_session_id,
    child_detected_at = excluded.child_detected_at,
    parent_av_session_id = excluded.parent_av_session_id,
    status = excluded.status,
    error_message = excluded.error_message,
    created_at = strftime('%Y-%m-%dT%H:%M:%fZ','now'),
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now'),
    synced_at = NULL,
    child_pane_id = excluded.child_pane_id
RETURNING id;`
	var id int64
	if err := q.QueryRowContext(ctx, query,
		p.TmuxSessionID, p.TmuxSessionName, p.TmuxCreatedAt, p.AgentType, p.ProfileID,
		p.ChildCID, p.ChildAVSessionID,
		childDetectedAt, childDetectedAt, p.ChildAVSessionID,
		p.ParentAVSessionID, p.Status, p.ErrorMessage, p.ChildPaneID,
	).Scan(&id); err != nil {
		return 0, fmt.Errorf("upsert pending_continuation: %w", err)
	}
	return id, nil
}

// detachedTmuxID stands in the tmux_session_id column of a relation stored under its child
// instead of a tmux session (with tmux_created_at 0), which the table's key then keeps
// unique per child. It is no tmux ID, so the row reads as one whose session has ended:
// pushed until AgentsView has it, and no longer moving on to another conversation. Older
// versions treat it the same way.
func detachedTmuxID(childAVSessionID string) string { return "child:" + childAVSessionID }

// EnqueueContinuation stores p, the relation the user gave the conversation its tmux
// session shows now. If the session holds the unsynced relation of another child
// (replaces reports false for it), that one is detached, not overwritten (R4F-08); one
// still waiting for its child stays, and p itself is stored detached. Unsynced relations p
// supersedes, those of the same child elsewhere, are deleted: a later retry would push
// the old parent over the new one. replaces must not use the store.
func (s *Store) EnqueueContinuation(ctx context.Context, p PendingContinuation, replaces func(PendingContinuation) bool) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin enqueue continuation tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := listPendingContinuations(ctx, tx, "pending", "failed")
	if err != nil {
		return 0, err
	}
	drop := func(id int64) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM pending_continuations WHERE id = ?`, id); err != nil {
			return fmt.Errorf("drop superseded pending_continuation: %w", err)
		}
		return nil
	}
	target := p
	for _, row := range rows {
		sameChild := p.ChildAVSessionID != "" && row.ChildAVSessionID == p.ChildAVSessionID
		if row.TmuxSessionID != p.TmuxSessionID || row.TmuxCreatedAt != p.TmuxCreatedAt {
			if sameChild {
				if err := drop(row.ID); err != nil {
					return 0, err
				}
			}
			continue
		}
		switch {
		case sameChild || replaces(row):
			// Overwritten below.
		case row.ChildAVSessionID != "":
			if err := detachContinuation(ctx, tx, row); err != nil {
				return 0, err
			}
		case p.ChildAVSessionID != "":
			target.TmuxSessionID, target.TmuxCreatedAt = detachedTmuxID(p.ChildAVSessionID), 0
		}
	}
	id, err := upsertPendingContinuation(ctx, tx, target)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit enqueue continuation: %w", err)
	}
	return id, nil
}

// detachContinuation stores row under its child, replacing an older relation kept there.
func detachContinuation(ctx context.Context, tx *sql.Tx, row PendingContinuation) error {
	id := detachedTmuxID(row.ChildAVSessionID)
	if _, err := tx.ExecContext(ctx, `DELETE FROM pending_continuations WHERE tmux_session_id = ? AND id <> ?`, id, row.ID); err != nil {
		return fmt.Errorf("replace detached pending_continuation: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE pending_continuations SET tmux_session_id = ?, tmux_created_at = 0 WHERE id = ?`, id, row.ID); err != nil {
		return fmt.Errorf("detach pending_continuation: %w", err)
	}
	return nil
}

func (s *Store) ListPendingContinuations(ctx context.Context, statuses ...string) ([]PendingContinuation, error) {
	return listPendingContinuations(ctx, s.db, statuses...)
}

func listPendingContinuations(ctx context.Context, q wsQuerier, statuses ...string) ([]PendingContinuation, error) {
	var args []any
	var sb strings.Builder
	sb.WriteString(`SELECT id, tmux_session_id, tmux_session_name, tmux_created_at, agent_type, profile_id,
       child_cid, child_av_session_id, child_detected_at, parent_av_session_id, status, error_message,
       created_at, updated_at, COALESCE(synced_at, ''), child_pane_id
FROM pending_continuations`)
	if len(statuses) > 0 {
		sb.WriteString(" WHERE status IN (")
		for i, st := range statuses {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("?")
			args = append(args, st)
		}
		sb.WriteString(")")
	}
	sb.WriteString(" ORDER BY id ASC")

	rows, err := q.QueryContext(ctx, sb.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("list pending_continuations: %w", err)
	}
	defer rows.Close()

	var out []PendingContinuation
	for rows.Next() {
		var item PendingContinuation
		if err := rows.Scan(
			&item.ID, &item.TmuxSessionID, &item.TmuxSessionName, &item.TmuxCreatedAt,
			&item.AgentType, &item.ProfileID, &item.ChildCID, &item.ChildAVSessionID,
			&item.ChildDetectedAt, &item.ParentAVSessionID, &item.Status, &item.ErrorMessage,
			&item.CreatedAt, &item.UpdatedAt, &item.SyncedAt, &item.ChildPaneID,
		); err != nil {
			return nil, fmt.Errorf("scan pending_continuation: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) UpdatePendingContinuationChild(ctx context.Context, id int64, childCID, childAVSessionID string) error {
	return s.UpdatePendingContinuationChildAt(ctx, id, childCID, childAVSessionID, time.Time{})
}

func (s *Store) UpdatePendingContinuationChildAt(ctx context.Context, id int64, childCID, childAVSessionID string, detectedAt time.Time) error {
	var ts string
	if childAVSessionID != "" {
		if detectedAt.IsZero() {
			ts = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		} else {
			ts = detectedAt.UTC().Format(time.RFC3339Nano)
		}
	}
	const q = `
UPDATE pending_continuations
SET child_detected_at = CASE
        WHEN ? = '' THEN ''
        WHEN child_av_session_id <> ? OR child_detected_at = '' THEN ?
        ELSE child_detected_at
    END,
    child_cid = ?,
    child_av_session_id = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND tmux_session_id NOT LIKE 'child:%';` // a detached relation keeps its child
	_, err := s.db.ExecContext(ctx, q, childAVSessionID, childAVSessionID, ts, childCID, childAVSessionID, id)
	if err != nil {
		return fmt.Errorf("update pending_continuation child: %w", err)
	}
	return nil
}

// SetPendingContinuationPane records the pane a relation follows. It is bookkeeping, not
// progress of the relation: updated_at stays.
func (s *Store) SetPendingContinuationPane(ctx context.Context, id int64, paneID string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE pending_continuations SET child_pane_id = ? WHERE id = ?`, paneID, id); err != nil {
		return fmt.Errorf("set pending_continuation pane: %w", err)
	}
	return nil
}

// RevivePendingContinuationChild gives a row that failed before any child was
// detected (the no-child timeout) the child the pane now shows and makes it pending
// again, so the relation is still pushed when the agent's conversation starts late
// (AGY creates it only on the first prompt). Compare-and-set: rows that failed with a
// child (AgentsView rejected or never ingested it) are left alone. It reports
// whether the row was revived.
func (s *Store) RevivePendingContinuationChild(ctx context.Context, id int64, childCID, childAVSessionID string, detectedAt time.Time) (bool, error) {
	if childAVSessionID == "" {
		return false, nil
	}
	if detectedAt.IsZero() {
		detectedAt = time.Now()
	}
	const q = `
UPDATE pending_continuations
SET status = 'pending',
    error_message = '',
    child_cid = ?,
    child_av_session_id = ?,
    child_detected_at = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND status = 'failed' AND child_av_session_id = '';`
	res, err := s.db.ExecContext(ctx, q, childCID, childAVSessionID, detectedAt.UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return false, fmt.Errorf("revive pending_continuation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("revive pending_continuation: %w", err)
	}
	return n > 0, nil
}

// MarkPendingContinuationSynced marks row id as synced only if it is still pending
// with exactly the child/parent pair that was pushed to AgentsView (compare-and-set).
// It reports false, leaving the row untouched, when the row was deleted, re-parented,
// re-detected with another child, or otherwise changed while the push was in flight,
// so the next sync cycle pushes the current values instead of losing them.
func (s *Store) MarkPendingContinuationSynced(ctx context.Context, id int64, childAVSessionID, parentAVSessionID string) (bool, error) {
	const q = `
UPDATE pending_continuations
SET status = 'synced',
    error_message = '',
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now'),
    synced_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND status = 'pending' AND child_av_session_id = ? AND parent_av_session_id = ?;`
	res, err := s.db.ExecContext(ctx, q, id, childAVSessionID, parentAVSessionID)
	if err != nil {
		return false, fmt.Errorf("mark pending_continuation synced: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mark pending_continuation synced: %w", err)
	}
	return n > 0, nil
}

// MarkPendingContinuationFailedIf marks row id as failed only if it is still pending
// with exactly the child/parent pair whose push failed (compare-and-set), so a push
// rejected for stale values cannot fail a row the user has since corrected.
func (s *Store) MarkPendingContinuationFailedIf(ctx context.Context, id int64, childAVSessionID, parentAVSessionID, errMsg string) (bool, error) {
	const q = `
UPDATE pending_continuations
SET status = 'failed',
    error_message = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND status = 'pending' AND child_av_session_id = ? AND parent_av_session_id = ?;`
	res, err := s.db.ExecContext(ctx, q, errMsg, id, childAVSessionID, parentAVSessionID)
	if err != nil {
		return false, fmt.Errorf("mark pending_continuation failed: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mark pending_continuation failed: %w", err)
	}
	return n > 0, nil
}

// MarkFailedContinuationSyncedIf marks a failed row as synced once a later push of
// exactly its child/parent pair succeeded (compare-and-set): AgentsView ingested the
// child after the row had timed out.
func (s *Store) MarkFailedContinuationSyncedIf(ctx context.Context, id int64, childAVSessionID, parentAVSessionID string) (bool, error) {
	const q = `
UPDATE pending_continuations
SET status = 'synced',
    error_message = '',
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now'),
    synced_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND status = 'failed' AND child_av_session_id = ? AND parent_av_session_id = ?;`
	res, err := s.db.ExecContext(ctx, q, id, childAVSessionID, parentAVSessionID)
	if err != nil {
		return false, fmt.Errorf("mark failed pending_continuation synced: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mark failed pending_continuation synced: %w", err)
	}
	return n > 0, nil
}

// SetFailedContinuationErrorIf replaces the error of a failed row whose child/parent
// pair is unchanged (compare-and-set), e.g. when a retry is rejected for good.
func (s *Store) SetFailedContinuationErrorIf(ctx context.Context, id int64, childAVSessionID, parentAVSessionID, errMsg string) (bool, error) {
	const q = `
UPDATE pending_continuations
SET error_message = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND status = 'failed' AND child_av_session_id = ? AND parent_av_session_id = ?;`
	res, err := s.db.ExecContext(ctx, q, errMsg, id, childAVSessionID, parentAVSessionID)
	if err != nil {
		return false, fmt.Errorf("set failed pending_continuation error: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("set failed pending_continuation error: %w", err)
	}
	return n > 0, nil
}

// RequeueFailedContinuation makes a failed row that already has its child pending
// again, with the ingestion timeout counted from detectedAt (a manual "sync now").
// Rows without a child are left alone: the syncer revives those when the child shows.
func (s *Store) RequeueFailedContinuation(ctx context.Context, id int64, detectedAt time.Time) (bool, error) {
	if detectedAt.IsZero() {
		detectedAt = time.Now()
	}
	const q = `
UPDATE pending_continuations
SET status = 'pending',
    error_message = '',
    child_detected_at = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND status = 'failed' AND child_av_session_id <> '';`
	res, err := s.db.ExecContext(ctx, q, detectedAt.UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return false, fmt.Errorf("requeue pending_continuation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("requeue pending_continuation: %w", err)
	}
	return n > 0, nil
}

func (s *Store) MarkPendingContinuationFailed(ctx context.Context, id int64, errMsg string) error {
	const q = `
UPDATE pending_continuations
SET status = 'failed',
    error_message = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?;`
	_, err := s.db.ExecContext(ctx, q, errMsg, id)
	if err != nil {
		return fmt.Errorf("mark pending_continuation failed: %w", err)
	}
	return nil
}

// PruneSettledPendingContinuations deletes the settled rows nothing reads any more
// (R3-L-26): synced rows last updated before syncedBefore and failed rows last
// updated before failedBefore. Pending rows are never touched.
func (s *Store) PruneSettledPendingContinuations(ctx context.Context, syncedBefore, failedBefore time.Time) (int64, error) {
	const layout = "2006-01-02T15:04:05.000Z" // what strftime('%Y-%m-%dT%H:%M:%fZ') stores
	res, err := s.db.ExecContext(ctx, `
DELETE FROM pending_continuations
WHERE (status = 'synced' AND updated_at < ?) OR (status = 'failed' AND updated_at < ?)`,
		syncedBefore.UTC().Format(layout), failedBefore.UTC().Format(layout))
	if err != nil {
		return 0, fmt.Errorf("prune pending_continuations: %w", err)
	}
	return res.RowsAffected()
}

func (s *Store) DeletePendingContinuationByID(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pending_continuations WHERE id = ?`, id)
	return err
}

// DeletePendingContinuationByTmux deletes the continuations of every generation of
// tmuxSessionID; prefer DeletePendingContinuationByTmuxIdentity when the session's
// creation time is known (R3-M-04).
func (s *Store) DeletePendingContinuationByTmux(ctx context.Context, tmuxSessionID string) error {
	return s.DeletePendingContinuationByTmuxIdentity(ctx, tmuxSessionID, 0)
}

// DeletePendingContinuationByTmuxIdentity deletes the continuation of one tmux
// session generation. tmuxCreatedAt <= 0 (unknown) matches every generation of the
// ID, like DeletePendingContinuationByTmux.
func (s *Store) DeletePendingContinuationByTmuxIdentity(ctx context.Context, tmuxSessionID string, tmuxCreatedAt int64) error {
	if tmuxCreatedAt > 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM pending_continuations WHERE tmux_session_id = ? AND tmux_created_at = ?`, tmuxSessionID, tmuxCreatedAt)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM pending_continuations WHERE tmux_session_id = ?`, tmuxSessionID)
	return err
}

// DeleteChildlessContinuationByTmuxIdentity is DeletePendingContinuationByTmuxIdentity for
// a destroyed session: only a relation whose child never got a conversation ID ends with
// it. The others are still to be pushed to AgentsView, like those of a session that ended
// by itself (R4-tree-03).
func (s *Store) DeleteChildlessContinuationByTmuxIdentity(ctx context.Context, tmuxSessionID string, tmuxCreatedAt int64) error {
	_, err := s.db.ExecContext(ctx, `
DELETE FROM pending_continuations
WHERE tmux_session_id = ? AND (tmux_created_at = ? OR ? <= 0) AND child_av_session_id = ''`,
		tmuxSessionID, tmuxCreatedAt, tmuxCreatedAt)
	return err
}

func (s *Store) DeletePendingContinuationByAVID(ctx context.Context, avSessionID string) error {
	if avSessionID == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM pending_continuations WHERE child_av_session_id = ?`, avSessionID)
	return err
}

// --- hidden_sessions CRUD ---

func (s *Store) HideSession(ctx context.Context, h HiddenSession) error {
	const q = `
INSERT INTO hidden_sessions (tmux_session_id, tmux_created_at, tmux_session_name, hidden_at)
VALUES (?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
ON CONFLICT(tmux_session_id, tmux_created_at) DO UPDATE SET
    tmux_session_name = excluded.tmux_session_name,
    hidden_at = strftime('%Y-%m-%dT%H:%M:%fZ','now');`
	_, err := s.db.ExecContext(ctx, q, h.TmuxSessionID, h.TmuxCreatedAt, h.TmuxSessionName)
	if err != nil {
		return fmt.Errorf("hide session: %w", err)
	}
	return nil
}

func (s *Store) UnhideSession(ctx context.Context, tmuxSessionID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM hidden_sessions WHERE tmux_session_id = ?`, tmuxSessionID)
	if err != nil {
		return fmt.Errorf("unhide session %s: %w", tmuxSessionID, err)
	}
	return nil
}

func (s *Store) ListHiddenSessions(ctx context.Context) ([]HiddenSession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tmux_session_id, tmux_created_at, tmux_session_name, hidden_at FROM hidden_sessions ORDER BY hidden_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("list hidden_sessions: %w", err)
	}
	defer rows.Close()

	var out []HiddenSession
	for rows.Next() {
		var item HiddenSession
		if err := rows.Scan(&item.TmuxSessionID, &item.TmuxCreatedAt, &item.TmuxSessionName, &item.HiddenAt); err != nil {
			return nil, fmt.Errorf("scan hidden_session: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// GCStaleHiddenSessions removes hidden_sessions rows whose (tmux_session_id, tmux_created_at)
// are no longer in live.
func (s *Store) GCStaleHiddenSessions(ctx context.Context, live []TmuxIdentity) (int64, error) {
	existing, err := s.ListHiddenSessions(ctx)
	if err != nil {
		return 0, err
	}
	if len(existing) == 0 {
		return 0, nil
	}

	liveSet := make(map[TmuxIdentity]struct{}, len(live))
	for _, l := range live {
		liveSet[l] = struct{}{}
	}

	var deleted int64
	for _, row := range existing {
		key := TmuxIdentity{TmuxSessionID: row.TmuxSessionID, TmuxCreatedAt: row.TmuxCreatedAt}
		if _, ok := liveSet[key]; !ok {
			res, err := s.db.ExecContext(ctx, `DELETE FROM hidden_sessions WHERE tmux_session_id = ? AND tmux_created_at = ?`, row.TmuxSessionID, row.TmuxCreatedAt)
			if err != nil {
				return deleted, fmt.Errorf("gc hidden_session (%s,%d): %w", row.TmuxSessionID, row.TmuxCreatedAt, err)
			}
			n, _ := res.RowsAffected()
			deleted += n
		}
	}
	return deleted, nil
}

// --- runtime_states CRUD ---

func (s *Store) UpsertRuntimeState(ctx context.Context, st RuntimeState) error {
	unreadInt := 0
	if st.UnreadDone {
		unreadInt = 1
	}
	hooksInt := 0
	if st.HasHooks {
		hooksInt = 1
	}
	highlightedInt := 0
	if st.Highlighted {
		highlightedInt = 1
	}
	backgroundInt := 0
	if st.TurnInBackground {
		backgroundInt = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin runtime_state tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if strings.TrimSpace(st.TmuxSessionID) != "" {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM runtime_states WHERE tmux_session_id = ? AND session_key != ?`,
			st.TmuxSessionID, st.SessionKey,
		); err != nil {
			return fmt.Errorf("dedupe runtime_state by tmux: %w", err)
		}
	}

	const q = `
INSERT INTO runtime_states (
    session_key, av_session_id, tmux_session_id, tmux_created_at, agent_type, profile_id,
    state, detail, unread_done, has_hooks, highlighted, turn_in_background, updated_at
) VALUES (
    ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now')
)
ON CONFLICT(session_key) DO UPDATE SET
    av_session_id = excluded.av_session_id,
    tmux_session_id = excluded.tmux_session_id,
    tmux_created_at = excluded.tmux_created_at,
    agent_type = excluded.agent_type,
    profile_id = excluded.profile_id,
    state = excluded.state,
    detail = excluded.detail,
    unread_done = excluded.unread_done,
    has_hooks = excluded.has_hooks,
    highlighted = excluded.highlighted,
    turn_in_background = excluded.turn_in_background,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now');`
	if _, err := tx.ExecContext(ctx, q,
		st.SessionKey, st.AVSessionID, st.TmuxSessionID, st.TmuxCreatedAt, st.AgentType, st.ProfileID,
		st.State, st.Detail, unreadInt, hooksInt, highlightedInt, backgroundInt,
	); err != nil {
		return fmt.Errorf("upsert runtime_state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit runtime_state: %w", err)
	}
	return nil
}

func (s *Store) ListRuntimeStates(ctx context.Context) ([]RuntimeState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT session_key, av_session_id, tmux_session_id, tmux_created_at, agent_type, profile_id, state, detail, unread_done, has_hooks, highlighted, turn_in_background, updated_at FROM runtime_states ORDER BY updated_at ASC, session_key ASC`)
	if err != nil {
		return nil, fmt.Errorf("list runtime_states: %w", err)
	}
	defer rows.Close()

	var out []RuntimeState
	for rows.Next() {
		var item RuntimeState
		var unreadInt, hooksInt, highlightedInt, backgroundInt int
		if err := rows.Scan(
			&item.SessionKey, &item.AVSessionID, &item.TmuxSessionID, &item.TmuxCreatedAt,
			&item.AgentType, &item.ProfileID, &item.State, &item.Detail,
			&unreadInt, &hooksInt, &highlightedInt, &backgroundInt, &item.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan runtime_state: %w", err)
		}
		item.UnreadDone = unreadInt != 0
		item.HasHooks = hooksInt != 0
		item.Highlighted = highlightedInt != 0
		item.TurnInBackground = backgroundInt != 0
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) DeleteRuntimeState(ctx context.Context, sessionKey string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM runtime_states WHERE session_key = ?`, sessionKey)
	return err
}

func (s *Store) DeleteRuntimeStateByTmux(ctx context.Context, tmuxSessionID string) error {
	if strings.TrimSpace(tmuxSessionID) == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM runtime_states WHERE tmux_session_id = ?`, tmuxSessionID)
	return err
}

// --- preferences CRUD ---

func (s *Store) GetPreferences(ctx context.Context) (Preferences, error) {
	prefs := DefaultPreferences()
	rows, err := s.db.QueryContext(ctx, `SELECT key, value_json FROM preferences`)
	if err != nil {
		return prefs, fmt.Errorf("query preferences: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var key, rawVal string
		if err := rows.Scan(&key, &rawVal); err != nil {
			return prefs, fmt.Errorf("scan preference: %w", err)
		}
		_ = applyPreferenceKV(&prefs, key, []byte(rawVal), false)
	}
	return prefs, rows.Err()
}

func (s *Store) UpdatePreferences(ctx context.Context, patch map[string]any) (Preferences, error) {
	if len(patch) == 0 {
		return s.GetPreferences(ctx)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Preferences{}, fmt.Errorf("begin preferences tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	current, err := s.getPreferencesWithQuerier(ctx, tx)
	if err != nil {
		return Preferences{}, err
	}

	for key, val := range patch {
		if !isAllowedPreferenceKey(key) {
			return Preferences{}, fmt.Errorf("unknown preference key %q", key)
		}
		b, err := json.Marshal(val)
		if err != nil {
			return Preferences{}, fmt.Errorf("marshal preference %q: %w", key, err)
		}
		if err := applyPreferenceKV(&current, key, b, true); err != nil {
			return Preferences{}, err
		}
		normBytes, err := marshalNormalizedPreference(&current, key)
		if err != nil {
			return Preferences{}, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO preferences (key, value_json, updated_at)
VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
ON CONFLICT(key) DO UPDATE SET
    value_json = excluded.value_json,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now');`, key, string(normBytes)); err != nil {
			return Preferences{}, fmt.Errorf("save preference %q: %w", key, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return Preferences{}, fmt.Errorf("commit preferences: %w", err)
	}
	return current, nil
}

type rowQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (s *Store) getPreferencesWithQuerier(ctx context.Context, q rowQuerier) (Preferences, error) {
	prefs := DefaultPreferences()
	rows, err := q.QueryContext(ctx, `SELECT key, value_json FROM preferences`)
	if err != nil {
		return prefs, err
	}
	defer rows.Close()

	for rows.Next() {
		var key, rawVal string
		if err := rows.Scan(&key, &rawVal); err != nil {
			return prefs, err
		}
		_ = applyPreferenceKV(&prefs, key, []byte(rawVal), false)
	}
	return prefs, rows.Err()
}

func isAllowedPreferenceKey(k string) bool {
	switch k {
	case "launch_mode", "profile_strategy", "default_profile",
		"inject_parent_context", "context_prompt_template",
		"theme", "terminal_theme", "selected_row_style", "font_size", "notify_on_waiting", "notify_on_done",
		"detach_other_clients", "auto_check_updates", "skipped_update_version",
		"shortcuts", "auto_restore_sessions", "type_filter_whole_tree",
		"upload_max_mb":
		return true
	default:
		return false
	}
}

func normalizeShortcutKey(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if len(trimmed) == 1 {
		ch := trimmed[0]
		switch {
		case ch >= 'a' && ch <= 'z':
			return strings.ToUpper(trimmed), true
		case ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
			return trimmed, true
		case ch == '=' || ch == '+':
			return "+", true
		case ch == '-', ch == '[', ch == ']', ch == '\\', ch == ';', ch == '\'', ch == ',', ch == '.', ch == '/', ch == '`':
			return trimmed, true
		default:
			return "", false
		}
	}

	switch strings.ToLower(trimmed) {
	case "arrowleft", "left":
		return "ArrowLeft", true
	case "arrowright", "right":
		return "ArrowRight", true
	case "arrowup", "up":
		return "ArrowUp", true
	case "arrowdown", "down":
		return "ArrowDown", true
	case "tab":
		return "Tab", true
	case "enter", "return":
		return "Enter", true
	case "space", "spacebar":
		return "Space", true
	case "backspace":
		return "Backspace", true
	case "delete", "del":
		return "Delete", true
	case "home":
		return "Home", true
	case "end":
		return "End", true
	case "pageup", "pgup":
		return "PageUp", true
	case "pagedown", "pgdn":
		return "PageDown", true
	case "insert", "ins":
		return "Insert", true
	case "plus", "equal":
		return "+", true
	case "minus":
		return "-", true
	}

	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, "F") && len(upper) >= 2 && len(upper) <= 3 {
		switch upper {
		case "F1", "F2", "F3", "F4", "F5", "F6", "F7", "F8", "F9", "F10", "F11", "F12":
			return upper, true
		}
	}
	return "", false
}

func isFunctionKey(k string) bool {
	switch k {
	case "F1", "F2", "F3", "F4", "F5", "F6", "F7", "F8", "F9", "F10", "F11", "F12":
		return true
	default:
		return false
	}
}

func normalizeShortcutBinding(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > 64 {
		return "", fmt.Errorf("shortcut binding too long: %q", raw)
	}

	var modParts []string
	var mainKeyRaw string
	if strings.HasSuffix(s, "++") {
		mainKeyRaw = "+"
		prefix := strings.TrimSuffix(s, "++")
		if prefix != "" {
			modParts = strings.Split(prefix, "+")
		}
	} else if s == "+" {
		mainKeyRaw = "+"
	} else {
		parts := strings.Split(s, "+")
		mainKeyRaw = parts[len(parts)-1]
		modParts = parts[:len(parts)-1]
	}

	var hasCtrl, hasAlt, hasShift, hasMeta bool
	for _, mp := range modParts {
		switch strings.ToLower(strings.TrimSpace(mp)) {
		case "ctrl", "control":
			hasCtrl = true
		case "alt", "option":
			hasAlt = true
		case "shift":
			hasShift = true
		case "meta", "cmd", "command", "super", "win":
			hasMeta = true
		default:
			return "", fmt.Errorf("invalid shortcut modifier %q in %q", mp, raw)
		}
	}

	key, ok := normalizeShortcutKey(mainKeyRaw)
	if !ok {
		return "", fmt.Errorf("invalid shortcut key %q in %q", mainKeyRaw, raw)
	}

	// '+' is shifted '=' on standard keyboards; canonicalize Ctrl+Shift++ to Ctrl++
	// so Ctrl+= and Ctrl+Shift+= always map to one canonical binding.
	if key == "+" && hasShift && (hasCtrl || hasAlt || hasMeta) {
		hasShift = false
	}

	if !hasCtrl && !hasAlt && !hasMeta && !isFunctionKey(key) {
		return "", fmt.Errorf("shortcut %q must include Ctrl, Alt, or Meta (or be F1-F12)", raw)
	}

	var out []string
	if hasCtrl {
		out = append(out, "Ctrl")
	}
	if hasAlt {
		out = append(out, "Alt")
	}
	if hasShift {
		out = append(out, "Shift")
	}
	if hasMeta {
		out = append(out, "Meta")
	}
	out = append(out, key)
	return strings.Join(out, "+"), nil
}

func applyPreferenceKV(p *Preferences, key string, raw []byte, strict bool) error {
	switch key {
	case "launch_mode":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid launch_mode: %w", err)
		}
		if v != "direct" && v != "shell" {
			return fmt.Errorf("invalid launch_mode %q", v)
		}
		p.LaunchMode = v
	case "profile_strategy":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid profile_strategy: %w", err)
		}
		if v != "inherit" && v != "fixed" {
			return fmt.Errorf("invalid profile_strategy %q", v)
		}
		p.ProfileStrategy = v
	case "default_profile":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid default_profile: %w", err)
		}
		if v == "" {
			return errors.New("default_profile cannot be empty")
		}
		p.DefaultProfile = v
	case "inject_parent_context":
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid inject_parent_context: %w", err)
		}
		p.InjectParentContext = v
	case "context_prompt_template":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid context_prompt_template: %w", err)
		}
		p.ContextPromptTemplate = v
	case "theme":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid theme: %w", err)
		}
		if v != "light" && v != "dark" {
			return fmt.Errorf("invalid theme %q", v)
		}
		p.Theme = v
	case "terminal_theme":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid terminal_theme: %w", err)
		}
		switch v {
		case "almond", "follow", "light", "dark":
			p.TerminalTheme = v
		default:
			return fmt.Errorf("invalid terminal_theme %q", v)
		}
	case "selected_row_style":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid selected_row_style: %w", err)
		}
		switch v {
		case "solid", "card":
			p.SelectedRowStyle = v
		default:
			return fmt.Errorf("invalid selected_row_style %q", v)
		}
	case "font_size":
		var v int
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid font_size: %w", err)
		}
		if v < 10 {
			v = 10
		} else if v > 24 {
			v = 24
		}
		p.FontSize = v
	case "notify_on_waiting":
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid notify_on_waiting: %w", err)
		}
		p.NotifyOnWaiting = v
	case "notify_on_done":
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid notify_on_done: %w", err)
		}
		p.NotifyOnDone = v
	case "detach_other_clients":
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid detach_other_clients: %w", err)
		}
		p.DetachOtherClients = v
	case "auto_check_updates":
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid auto_check_updates: %w", err)
		}
		p.AutoCheckUpdates = v
	case "skipped_update_version":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid skipped_update_version: %w", err)
		}
		p.SkippedUpdateVersion = strings.TrimSpace(v)
	case "auto_restore_sessions":
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid auto_restore_sessions: %w", err)
		}
		p.AutoRestoreSessions = v
	case "type_filter_whole_tree":
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("invalid type_filter_whole_tree: %w", err)
		}
		p.TypeFilterWholeTree = v
	case "upload_max_mb":
		var pv *int
		if err := json.Unmarshal(raw, &pv); err != nil {
			return fmt.Errorf("invalid upload_max_mb: %w", err)
		}
		if pv == nil {
			return errors.New("upload_max_mb cannot be null")
		}
		v := *pv
		if v < MinUploadMaxMB {
			v = MinUploadMaxMB
		} else if v > MaxUploadMaxMB {
			v = MaxUploadMaxMB
		}
		p.UploadMaxMB = v
	case "shortcuts":
		var incoming map[string]string
		if err := json.Unmarshal(raw, &incoming); err != nil {
			return fmt.Errorf("invalid shortcuts: %w", err)
		}
		merged := DefaultShortcuts()
		for k, v := range p.Shortcuts {
			if isAllowedShortcutAction(k) {
				merged[k] = v
			}
		}
		for action, binding := range incoming {
			if !isAllowedShortcutAction(action) {
				if strict {
					return fmt.Errorf("unknown shortcut action %q", action)
				}
				continue
			}
			norm, err := normalizeShortcutBinding(binding)
			if err != nil {
				if strict {
					return fmt.Errorf("invalid shortcut for %q: %w", action, err)
				}
				continue
			}
			merged[action] = norm
		}
		if !strict {
			// R3-M-13: an action added after the map was stored (quick_switch) gives way to a key
			// the user already chose for something else: it starts unbound instead of a duplicate
			// that would make the next save fail.
			taken := make(map[string]bool, len(incoming))
			for action := range incoming {
				if isAllowedShortcutAction(action) && merged[action] != "" {
					taken[merged[action]] = true
				}
			}
			for _, action := range shortcutActionOrder {
				if _, stored := incoming[action]; !stored && taken[merged[action]] {
					merged[action] = ""
				}
			}
		}
		if strict {
			seen := make(map[string]string, len(merged))
			for _, action := range shortcutActionOrder {
				b := merged[action]
				if b == "" {
					continue
				}
				if other, dup := seen[b]; dup {
					return fmt.Errorf("duplicate shortcut %q assigned to %q and %q", b, other, action)
				}
				seen[b] = action
			}
		}
		p.Shortcuts = merged
	}
	return nil
}

func marshalNormalizedPreference(p *Preferences, key string) ([]byte, error) {
	switch key {
	case "launch_mode":
		return json.Marshal(p.LaunchMode)
	case "profile_strategy":
		return json.Marshal(p.ProfileStrategy)
	case "default_profile":
		return json.Marshal(p.DefaultProfile)
	case "inject_parent_context":
		return json.Marshal(p.InjectParentContext)
	case "context_prompt_template":
		return json.Marshal(p.ContextPromptTemplate)
	case "theme":
		return json.Marshal(p.Theme)
	case "terminal_theme":
		return json.Marshal(p.TerminalTheme)
	case "selected_row_style":
		return json.Marshal(p.SelectedRowStyle)
	case "font_size":
		return json.Marshal(p.FontSize)
	case "notify_on_waiting":
		return json.Marshal(p.NotifyOnWaiting)
	case "notify_on_done":
		return json.Marshal(p.NotifyOnDone)
	case "detach_other_clients":
		return json.Marshal(p.DetachOtherClients)
	case "auto_check_updates":
		return json.Marshal(p.AutoCheckUpdates)
	case "skipped_update_version":
		return json.Marshal(p.SkippedUpdateVersion)
	case "auto_restore_sessions":
		return json.Marshal(p.AutoRestoreSessions)
	case "type_filter_whole_tree":
		return json.Marshal(p.TypeFilterWholeTree)
	case "upload_max_mb":
		return json.Marshal(p.UploadMaxMB)
	case "shortcuts":
		return json.Marshal(p.Shortcuts)
	default:
		return nil, fmt.Errorf("unknown preference key %q", key)
	}
}
