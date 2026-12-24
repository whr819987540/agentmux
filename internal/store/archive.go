package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Session archive statuses (R2-F-01). A row is "active" while its tmux session is
// live; when the session disappears the row is kept and only its status changes.
const (
	// ArchiveActive: the tmux session is (as far as AgentMux knows) still running.
	ArchiveActive = "active"
	// ArchiveLost: the whole tmux server went away (explicit "no server running").
	// Lost sessions are offered for restore.
	ArchiveLost = "lost"
	// ArchiveExited: the session ended while the tmux server kept running (the agent
	// exited or the user closed it). Not offered for restore.
	ArchiveExited = "exited"
	// ArchiveKilled: the session was destroyed from the AgentMux UI. Never restored.
	ArchiveKilled = "killed"
	// ArchiveRestoring: a restore claimed the lost row and is creating its tmux
	// session (R3-M-01). It is not offered for restore. If AgentMux dies in that
	// window the row stays restoring until it is pruned: offering it again could
	// resume a conversation that already runs.
	ArchiveRestoring = "restoring"
	// ArchiveRestored: a lost session that was restored into a new tmux session (or
	// whose conversation already ran in one).
	ArchiveRestored = "restored"
	// ArchiveDismissed: a lost session the user chose not to restore.
	ArchiveDismissed = "dismissed"
)

// Launch sources recorded in session_archive.launch_source.
const (
	LaunchSourceDerive   = "derive"
	LaunchSourceNew      = "new"
	LaunchSourceRevive   = "revive"
	LaunchSourceRestore  = "restore"
	LaunchSourceExternal = "external"
)

// archiveTimeLayout matches strftime('%Y-%m-%dT%H:%M:%fZ') used by the other tables,
// so timestamps sort and compare as strings.
const archiveTimeLayout = "2006-01-02T15:04:05.000Z"

// maxArchiveCommandLen bounds the stored launch command (reference only).
const maxArchiveCommandLen = 8 << 10

// FormatArchiveTime formats t like every other session_archive timestamp.
func FormatArchiveTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(archiveTimeLayout)
}

// SessionArchive is one tmux session generation, identified by
// (TmuxSessionID, TmuxCreatedAt), with everything needed to restore it after the
// tmux server itself went away.
type SessionArchive struct {
	ID            int64  `json:"id"`
	TmuxSessionID string `json:"tmux_session_id"`
	TmuxCreatedAt int64  `json:"tmux_created_at"`
	SessionName   string `json:"session_name"`
	// NameOrigin is the raw @agentmux_name_origin value ("manual:<n>" / "auto:<n>" / "").
	NameOrigin string `json:"name_origin"`
	// CCProject is the explicit @cc_project override ("" = inferred); Project is the
	// effective project shown in the UI.
	CCProject   string `json:"cc_project"`
	Project     string `json:"project"`
	CWD         string `json:"cwd"`
	AgentType   string `json:"agent_type"`
	ProfileID   string `json:"profile_id"`
	AVSessionID string `json:"av_session_id"`
	RawCID      string `json:"raw_cid"`
	// LaunchCommand is the command the session was started with (the launch plan for
	// sessions AgentMux created, /proc/<pane_pid>/cmdline for external ones). It is
	// shown for reference only and never re-executed by a restore.
	LaunchCommand     string `json:"launch_command"`
	LaunchMode        string `json:"launch_mode"`
	LaunchSource      string `json:"launch_source"`
	Hidden            bool   `json:"hidden"`
	ParentAVSessionID string `json:"parent_av_session_id"`
	FirstSeenAt       string `json:"first_seen_at"`
	LastSeenAt        string `json:"last_seen_at"`
	Status            string `json:"status"`
	EndedAt           string `json:"ended_at,omitempty"`
	EndReason         string `json:"end_reason,omitempty"`
	// RestoredTmuxSessionID / RestoredTmuxCreatedAt identify the session a restored
	// row was restored into.
	RestoredTmuxSessionID string `json:"restored_tmux_session_id,omitempty"`
	RestoredTmuxCreatedAt int64  `json:"restored_tmux_created_at,omitempty"`
	UpdatedAt             string `json:"updated_at"`
}

// Identity returns the (tmux session id, created) pair identifying the row.
func (a SessionArchive) Identity() TmuxIdentity {
	return TmuxIdentity{TmuxSessionID: a.TmuxSessionID, TmuxCreatedAt: a.TmuxCreatedAt}
}

func (s *Store) migrateSessionArchive(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS session_archive (
    id                       INTEGER PRIMARY KEY AUTOINCREMENT,
    tmux_session_id          TEXT NOT NULL,
    tmux_created_at          INTEGER NOT NULL,
    session_name             TEXT NOT NULL DEFAULT '',
    name_origin              TEXT NOT NULL DEFAULT '',
    cc_project               TEXT NOT NULL DEFAULT '',
    project                  TEXT NOT NULL DEFAULT '',
    cwd                      TEXT NOT NULL DEFAULT '',
    agent_type               TEXT NOT NULL DEFAULT 'other',
    profile_id               TEXT NOT NULL DEFAULT '',
    av_session_id            TEXT NOT NULL DEFAULT '',
    raw_cid                  TEXT NOT NULL DEFAULT '',
    launch_command           TEXT NOT NULL DEFAULT '',
    launch_mode              TEXT NOT NULL DEFAULT '',
    launch_source            TEXT NOT NULL DEFAULT '',
    hidden                   INTEGER NOT NULL DEFAULT 0,
    parent_av_session_id     TEXT NOT NULL DEFAULT '',
    first_seen_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    last_seen_at             TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    status                   TEXT NOT NULL DEFAULT 'active',
    ended_at                 TEXT NOT NULL DEFAULT '',
    end_reason               TEXT NOT NULL DEFAULT '',
    restored_tmux_session_id TEXT NOT NULL DEFAULT '',
    restored_tmux_created_at INTEGER NOT NULL DEFAULT 0,
    updated_at               TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    UNIQUE (tmux_session_id, tmux_created_at)
);
CREATE INDEX IF NOT EXISTS idx_session_archive_status ON session_archive(status);
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate session_archive: %w", err)
	}
	return nil
}

func truncateArchiveCommand(cmd string) string {
	cmd = strings.ToValidUTF8(cmd, "")
	if len(cmd) <= maxArchiveCommandLen {
		return cmd
	}
	cut := maxArchiveCommandLen
	for cut > 0 && (cmd[cut]&0xC0) == 0x80 {
		cut--
	}
	return cmd[:cut]
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func archiveNow(now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	return FormatArchiveTime(now)
}

// RecordSessionLaunch archives a session AgentMux just created (derive / new /
// revive / restore), including its launch command. If the poller already archived
// the session, the launch details and the fields known at launch time are merged
// into that row; its status is left alone (a lost row becomes active again).
func (s *Store) RecordSessionLaunch(ctx context.Context, a SessionArchive, now time.Time) error {
	if strings.TrimSpace(a.TmuxSessionID) == "" {
		return errors.New("record session launch: empty tmux session id")
	}
	if a.AgentType == "" {
		a.AgentType = "other"
	}
	ts := archiveNow(now)
	const q = `
INSERT INTO session_archive (
    tmux_session_id, tmux_created_at, session_name, name_origin, cc_project, project, cwd,
    agent_type, profile_id, av_session_id, raw_cid,
    launch_command, launch_mode, launch_source, hidden, parent_av_session_id,
    first_seen_at, last_seen_at, status, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'active', ?)
ON CONFLICT(tmux_session_id, tmux_created_at) DO UPDATE SET
    session_name = CASE WHEN excluded.session_name <> '' THEN excluded.session_name ELSE session_archive.session_name END,
    name_origin = CASE WHEN excluded.name_origin <> '' THEN excluded.name_origin ELSE session_archive.name_origin END,
    cc_project = CASE WHEN excluded.cc_project <> '' THEN excluded.cc_project ELSE session_archive.cc_project END,
    project = CASE WHEN excluded.project <> '' THEN excluded.project ELSE session_archive.project END,
    cwd = CASE WHEN excluded.cwd <> '' THEN excluded.cwd ELSE session_archive.cwd END,
    agent_type = CASE WHEN session_archive.agent_type IN ('agy','claude','codex') THEN session_archive.agent_type ELSE excluded.agent_type END,
    profile_id = CASE WHEN session_archive.profile_id <> '' THEN session_archive.profile_id ELSE excluded.profile_id END,
    av_session_id = CASE WHEN session_archive.av_session_id <> '' THEN session_archive.av_session_id ELSE excluded.av_session_id END,
    raw_cid = CASE WHEN session_archive.raw_cid <> '' THEN session_archive.raw_cid ELSE excluded.raw_cid END,
    launch_command = excluded.launch_command,
    launch_mode = excluded.launch_mode,
    launch_source = excluded.launch_source,
    hidden = CASE WHEN excluded.hidden <> 0 THEN 1 ELSE session_archive.hidden END,
    parent_av_session_id = CASE WHEN excluded.parent_av_session_id <> '' THEN excluded.parent_av_session_id ELSE session_archive.parent_av_session_id END,
    last_seen_at = excluded.last_seen_at,
    status = CASE WHEN session_archive.status = 'lost' THEN 'active' ELSE session_archive.status END,
    ended_at = CASE WHEN session_archive.status = 'lost' THEN '' ELSE session_archive.ended_at END,
    end_reason = CASE WHEN session_archive.status = 'lost' THEN '' ELSE session_archive.end_reason END,
    updated_at = excluded.updated_at;`
	if _, err := s.db.ExecContext(ctx, q,
		a.TmuxSessionID, a.TmuxCreatedAt, a.SessionName, a.NameOrigin, a.CCProject, a.Project, a.CWD,
		a.AgentType, a.ProfileID, a.AVSessionID, a.RawCID,
		truncateArchiveCommand(a.LaunchCommand), a.LaunchMode, a.LaunchSource, boolInt(a.Hidden), a.ParentAVSessionID,
		ts, ts, ts,
	); err != nil {
		return fmt.Errorf("record session launch: %w", err)
	}
	return nil
}

// ObserveArchiveSession records what the poller sees for one live session. New
// sessions are inserted (launch_source "external" unless a.LaunchSource says
// otherwise); for known ones the mutable fields (name, name origin, project, cwd,
// agent / profile / conversation ID, hidden flag) are refreshed. The launch command
// is only filled in when none is recorded yet. Rows that already ended as exited,
// killed, restored or dismissed are never touched; a lost row seen alive again
// (e.g. its tmux socket was re-created) becomes active.
//
// An empty agent conversation ID never clears a recorded one: detection misses are
// transient, and an agent that is still starting up (or the shell wrapper around
// it) keeps the ID recorded at launch. Only a switch to another agent kind
// (agy / claude / codex) drops the old profile and conversation ID.
func (s *Store) ObserveArchiveSession(ctx context.Context, a SessionArchive, now time.Time) error {
	return s.RecordArchiveObservations(ctx, []SessionArchive{a}, nil, now)
}

// archiveObserveSet merges an observation (the "excluded" row) into a known row. It
// is shared by the plain UPDATE of an active row and by the INSERT … ON CONFLICT
// path, so both apply the same rules (see ObserveArchiveSession).
const archiveObserveSet = `
    session_name = CASE WHEN excluded.session_name <> '' THEN excluded.session_name ELSE session_archive.session_name END,
    name_origin = excluded.name_origin,
    cc_project = excluded.cc_project,
    project = CASE WHEN excluded.project <> '' THEN excluded.project ELSE session_archive.project END,
    cwd = CASE WHEN excluded.cwd <> '' THEN excluded.cwd ELSE session_archive.cwd END,
    profile_id = CASE
        WHEN excluded.profile_id <> '' THEN excluded.profile_id
        WHEN excluded.agent_type IN ('agy','claude','codex') AND session_archive.agent_type IN ('agy','claude','codex') AND excluded.agent_type <> session_archive.agent_type THEN ''
        ELSE session_archive.profile_id END,
    av_session_id = CASE
        WHEN excluded.av_session_id <> '' THEN excluded.av_session_id
        WHEN excluded.agent_type IN ('agy','claude','codex') AND session_archive.agent_type IN ('agy','claude','codex') AND excluded.agent_type <> session_archive.agent_type THEN ''
        ELSE session_archive.av_session_id END,
    raw_cid = CASE
        WHEN excluded.av_session_id <> '' THEN excluded.raw_cid
        WHEN excluded.agent_type IN ('agy','claude','codex') AND session_archive.agent_type IN ('agy','claude','codex') AND excluded.agent_type <> session_archive.agent_type THEN ''
        ELSE session_archive.raw_cid END,
    agent_type = excluded.agent_type,
    launch_command = CASE WHEN session_archive.launch_command = '' THEN excluded.launch_command ELSE session_archive.launch_command END,
    hidden = excluded.hidden,
    last_seen_at = excluded.last_seen_at,
    updated_at = excluded.updated_at`

// archiveObserveUpdate refreshes an active row in place. Unlike the upsert it
// neither consumes an AUTOINCREMENT value nor rewrites status (and with it the
// status index) (R3-H-05).
const archiveObserveUpdate = `
UPDATE session_archive SET` + archiveObserveSet + `
FROM (SELECT ? AS session_name, ? AS name_origin, ? AS cc_project, ? AS project, ? AS cwd,
             ? AS agent_type, ? AS profile_id, ? AS av_session_id, ? AS raw_cid,
             ? AS launch_command, ? AS hidden, ? AS last_seen_at, ? AS updated_at) AS excluded
WHERE session_archive.tmux_session_id = ? AND session_archive.tmux_created_at = ? AND session_archive.status = 'active';`

// archiveObserveUpsert inserts a new row or re-activates a lost one.
const archiveObserveUpsert = `
INSERT INTO session_archive (
    tmux_session_id, tmux_created_at, session_name, name_origin, cc_project, project, cwd,
    agent_type, profile_id, av_session_id, raw_cid,
    launch_command, launch_mode, launch_source, hidden,
    first_seen_at, last_seen_at, status, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, 'active', ?)
ON CONFLICT(tmux_session_id, tmux_created_at) DO UPDATE SET` + archiveObserveSet + `,
    status = 'active',
    ended_at = '',
    end_reason = ''
WHERE session_archive.status IN ('active','lost');`

// RecordArchiveObservations writes one poll's worth of archive changes in a single
// transaction (R3-H-05): observed are new or changed live sessions (merged as
// ObserveArchiveSession describes), seen are unchanged live sessions whose
// last_seen_at is moved to now. Nothing is written when both are empty.
func (s *Store) RecordArchiveObservations(ctx context.Context, observed []SessionArchive, seen []TmuxIdentity, now time.Time) error {
	if len(observed) == 0 && len(seen) == 0 {
		return nil
	}
	for _, a := range observed {
		if strings.TrimSpace(a.TmuxSessionID) == "" {
			return errors.New("observe archive session: empty tmux session id")
		}
	}
	ts := archiveNow(now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin archive observations tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, a := range observed {
		if a.AgentType == "" {
			a.AgentType = "other"
		}
		if a.LaunchSource == "" {
			a.LaunchSource = LaunchSourceExternal
		}
		cmd := truncateArchiveCommand(a.LaunchCommand)
		res, err := tx.ExecContext(ctx, archiveObserveUpdate,
			a.SessionName, a.NameOrigin, a.CCProject, a.Project, a.CWD,
			a.AgentType, a.ProfileID, a.AVSessionID, a.RawCID,
			cmd, boolInt(a.Hidden), ts, ts,
			a.TmuxSessionID, a.TmuxCreatedAt,
		)
		if err != nil {
			return fmt.Errorf("observe archive session %s: %w", a.TmuxSessionID, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, archiveObserveUpsert,
			a.TmuxSessionID, a.TmuxCreatedAt, a.SessionName, a.NameOrigin, a.CCProject, a.Project, a.CWD,
			a.AgentType, a.ProfileID, a.AVSessionID, a.RawCID,
			cmd, a.LaunchSource, boolInt(a.Hidden),
			ts, ts, ts,
		); err != nil {
			return fmt.Errorf("observe archive session %s: %w", a.TmuxSessionID, err)
		}
	}
	for _, id := range seen {
		if _, err := tx.ExecContext(ctx, `
UPDATE session_archive SET last_seen_at = ?
WHERE tmux_session_id = ? AND tmux_created_at = ? AND status = 'active' AND last_seen_at < ?`,
			ts, id.TmuxSessionID, id.TmuxCreatedAt, ts); err != nil {
			return fmt.Errorf("touch archive session %s: %w", id.TmuxSessionID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit archive observations: %w", err)
	}
	return nil
}

const archiveSelectColumns = `id, tmux_session_id, tmux_created_at, session_name, name_origin, cc_project, project, cwd,
       agent_type, profile_id, av_session_id, raw_cid, launch_command, launch_mode, launch_source,
       hidden, parent_av_session_id, first_seen_at, last_seen_at, status, ended_at, end_reason,
       restored_tmux_session_id, restored_tmux_created_at, updated_at`

type archiveScanner interface {
	Scan(dest ...any) error
}

func scanSessionArchive(sc archiveScanner) (SessionArchive, error) {
	var a SessionArchive
	var hidden int
	err := sc.Scan(
		&a.ID, &a.TmuxSessionID, &a.TmuxCreatedAt, &a.SessionName, &a.NameOrigin, &a.CCProject, &a.Project, &a.CWD,
		&a.AgentType, &a.ProfileID, &a.AVSessionID, &a.RawCID, &a.LaunchCommand, &a.LaunchMode, &a.LaunchSource,
		&hidden, &a.ParentAVSessionID, &a.FirstSeenAt, &a.LastSeenAt, &a.Status, &a.EndedAt, &a.EndReason,
		&a.RestoredTmuxSessionID, &a.RestoredTmuxCreatedAt, &a.UpdatedAt,
	)
	a.Hidden = hidden != 0
	return a, err
}

// ListSessionArchive lists archive rows, optionally limited to the given statuses,
// oldest tmux session first.
func (s *Store) ListSessionArchive(ctx context.Context, statuses ...string) ([]SessionArchive, error) {
	rows, err := s.queryArchiveByStatus(ctx, archiveSelectColumns, statuses)
	if err != nil {
		return nil, fmt.Errorf("list session_archive: %w", err)
	}
	defer rows.Close()
	var out []SessionArchive
	for rows.Next() {
		a, err := scanSessionArchive(rows)
		if err != nil {
			return nil, fmt.Errorf("scan session_archive: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListSessionArchiveIdentities is ListSessionArchive with only each row's ID and tmux
// identity filled in (R3-L-23: the poller reconciles the active rows against every
// poll, and needs the other 22 columns only for sessions it has not cached yet).
func (s *Store) ListSessionArchiveIdentities(ctx context.Context, statuses ...string) ([]SessionArchive, error) {
	rows, err := s.queryArchiveByStatus(ctx, `id, tmux_session_id, tmux_created_at`, statuses)
	if err != nil {
		return nil, fmt.Errorf("list session_archive identities: %w", err)
	}
	defer rows.Close()
	var out []SessionArchive
	for rows.Next() {
		var a SessionArchive
		if err := rows.Scan(&a.ID, &a.TmuxSessionID, &a.TmuxCreatedAt); err != nil {
			return nil, fmt.Errorf("scan session_archive identity: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) queryArchiveByStatus(ctx context.Context, columns string, statuses []string) (*sql.Rows, error) {
	var sb strings.Builder
	var args []any
	sb.WriteString(`SELECT ` + columns + ` FROM session_archive`)
	if len(statuses) > 0 {
		sb.WriteString(` WHERE status IN (`)
		for i, st := range statuses {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("?")
			args = append(args, st)
		}
		sb.WriteString(")")
	}
	sb.WriteString(` ORDER BY tmux_created_at ASC, id ASC`)
	return s.db.QueryContext(ctx, sb.String(), args...)
}

// GetSessionArchive returns the row with id, or ErrNotFound.
func (s *Store) GetSessionArchive(ctx context.Context, id int64) (SessionArchive, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+archiveSelectColumns+` FROM session_archive WHERE id = ?`, id)
	a, err := scanSessionArchive(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionArchive{}, ErrNotFound
	}
	if err != nil {
		return SessionArchive{}, fmt.Errorf("get session_archive %d: %w", id, err)
	}
	return a, nil
}

// GetSessionArchiveByIdentity returns the row for one tmux session generation, or ErrNotFound.
func (s *Store) GetSessionArchiveByIdentity(ctx context.Context, tmuxSessionID string, tmuxCreatedAt int64) (SessionArchive, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+archiveSelectColumns+` FROM session_archive WHERE tmux_session_id = ? AND tmux_created_at = ?`, tmuxSessionID, tmuxCreatedAt)
	a, err := scanSessionArchive(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionArchive{}, ErrNotFound
	}
	if err != nil {
		return SessionArchive{}, fmt.Errorf("get session_archive (%s,%d): %w", tmuxSessionID, tmuxCreatedAt, err)
	}
	return a, nil
}

// MarkSessionArchiveEnded moves an active row to an end status (lost / exited).
// It is a compare-and-set on status = 'active': a row a concurrent request already
// marked killed (or the poller already ended) is left alone. It reports whether the
// row changed.
func (s *Store) MarkSessionArchiveEnded(ctx context.Context, id int64, status, reason string, now time.Time) (bool, error) {
	changed, err := s.MarkSessionArchivesEnded(ctx, []ArchiveEnd{{ID: id, Status: status, Reason: reason}}, now)
	return len(changed) > 0, err
}

// ArchiveEnd is one active row MarkSessionArchivesEnded ends.
type ArchiveEnd struct {
	ID     int64
	Status string // ArchiveLost or ArchiveExited
	Reason string
	// LastSeen, when set, is the last poll that saw the session alive. The archiver
	// keeps it in memory and only writes it here, since last_seen_at is no longer
	// re-written on every poll (R3-H-05). It never moves last_seen_at backwards.
	LastSeen time.Time
}

// MarkSessionArchivesEnded applies MarkSessionArchiveEnded to every entry in a
// single transaction and returns the IDs of the rows that changed.
func (s *Store) MarkSessionArchivesEnded(ctx context.Context, ends []ArchiveEnd, now time.Time) ([]int64, error) {
	for _, e := range ends {
		switch e.Status {
		case ArchiveLost, ArchiveExited:
		default:
			return nil, fmt.Errorf("invalid end status %q", e.Status)
		}
	}
	if len(ends) == 0 {
		return nil, nil
	}
	ts := archiveNow(now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin mark session_archive ended tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var changed []int64
	for _, e := range ends {
		lastSeen := FormatArchiveTime(e.LastSeen)
		res, err := tx.ExecContext(ctx, `
UPDATE session_archive
SET status = ?, ended_at = ?, end_reason = ?, updated_at = ?,
    last_seen_at = CASE WHEN ? > last_seen_at THEN ? ELSE last_seen_at END
WHERE id = ? AND status = 'active'`, e.Status, ts, e.Reason, ts, lastSeen, lastSeen, e.ID)
		if err != nil {
			return nil, fmt.Errorf("mark session_archive %d %s: %w", e.ID, e.Status, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			changed = append(changed, e.ID)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit mark session_archive ended: %w", err)
	}
	return changed, nil
}

// MarkSessionArchiveKilled records that the user destroyed a session from the UI.
// With tmuxCreatedAt > 0 it overrides active / lost / exited (the poller may have
// noticed the disappearance first; killing the last session also stops the tmux
// server). Without a creation time only an active row with that tmux ID is marked,
// so a lost row of an earlier server generation that reused the ID is never hit.
func (s *Store) MarkSessionArchiveKilled(ctx context.Context, tmuxSessionID string, tmuxCreatedAt int64, now time.Time) (bool, error) {
	if strings.TrimSpace(tmuxSessionID) == "" {
		return false, nil
	}
	ts := archiveNow(now)
	var (
		res sql.Result
		err error
	)
	if tmuxCreatedAt > 0 {
		res, err = s.db.ExecContext(ctx, `
UPDATE session_archive
SET status = 'killed', ended_at = ?, end_reason = 'killed from AgentMux', updated_at = ?
WHERE tmux_session_id = ? AND tmux_created_at = ? AND status IN ('active','lost','exited')`,
			ts, ts, tmuxSessionID, tmuxCreatedAt)
	} else {
		res, err = s.db.ExecContext(ctx, `
UPDATE session_archive
SET status = 'killed', ended_at = ?, end_reason = 'killed from AgentMux', updated_at = ?
WHERE tmux_session_id = ? AND status = 'active'`,
			ts, ts, tmuxSessionID)
	}
	if err != nil {
		return false, fmt.Errorf("mark session_archive killed %s: %w", tmuxSessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ClaimSessionArchiveRestore moves a lost row to restoring before its tmux session
// is created (compare-and-set on status = 'lost'), so no second restore can start
// for it, even if the first one's bookkeeping never completes (R3-M-01).
func (s *Store) ClaimSessionArchiveRestore(ctx context.Context, id int64, now time.Time) (bool, error) {
	ts := archiveNow(now)
	res, err := s.db.ExecContext(ctx, `
UPDATE session_archive SET status = 'restoring', updated_at = ?
WHERE id = ? AND status = 'lost'`, ts, id)
	if err != nil {
		return false, fmt.Errorf("claim session_archive %d for restore: %w", id, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReleaseSessionArchiveRestore hands a claimed row back (restoring -> lost) when its
// restore failed before a tmux session was created.
func (s *Store) ReleaseSessionArchiveRestore(ctx context.Context, id int64, now time.Time) (bool, error) {
	ts := archiveNow(now)
	res, err := s.db.ExecContext(ctx, `
UPDATE session_archive SET status = 'lost', updated_at = ?
WHERE id = ? AND status = 'restoring'`, ts, id)
	if err != nil {
		return false, fmt.Errorf("release session_archive %d: %w", id, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MarkSessionArchiveRestored marks a lost (or claimed) row as restored into the
// given tmux session (compare-and-set on status lost / restoring).
func (s *Store) MarkSessionArchiveRestored(ctx context.Context, id int64, newTmuxSessionID string, newTmuxCreatedAt int64, now time.Time) (bool, error) {
	return s.MarkSessionArchiveRestoredAs(ctx, id, TmuxIdentity{TmuxSessionID: newTmuxSessionID, TmuxCreatedAt: newTmuxCreatedAt},
		fmt.Sprintf("restored as %s", newTmuxSessionID), now)
}

// MarkSessionArchiveRestoredAs is MarkSessionArchiveRestored with an explicit end
// reason (e.g. the conversation already ran in that session).
func (s *Store) MarkSessionArchiveRestoredAs(ctx context.Context, id int64, to TmuxIdentity, reason string, now time.Time) (bool, error) {
	ts := archiveNow(now)
	res, err := s.db.ExecContext(ctx, `
UPDATE session_archive
SET status = 'restored', end_reason = ?, restored_tmux_session_id = ?, restored_tmux_created_at = ?, updated_at = ?
WHERE id = ? AND status IN ('lost','restoring')`,
		reason, to.TmuxSessionID, to.TmuxCreatedAt, ts, id)
	if err != nil {
		return false, fmt.Errorf("mark session_archive %d restored: %w", id, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DismissSessionArchive removes lost rows from the recoverable list without
// restoring them. It returns how many rows changed.
func (s *Store) DismissSessionArchive(ctx context.Context, ids []int64, now time.Time) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	ts := archiveNow(now)
	var total int64
	for _, id := range ids {
		res, err := s.db.ExecContext(ctx, `
UPDATE session_archive
SET status = 'dismissed', end_reason = 'dismissed by user', updated_at = ?
WHERE id = ? AND status = 'lost'`, ts, id)
		if err != nil {
			return total, fmt.Errorf("dismiss session_archive %d: %w", id, err)
		}
		n, _ := res.RowsAffected()
		total += n
	}
	return total, nil
}

// SetSessionArchiveHidden mirrors a collapse / un-collapse into the archive right
// away (the poller would otherwise pick it up on its next tick). tmuxCreatedAt <= 0
// targets the active row with that tmux ID.
func (s *Store) SetSessionArchiveHidden(ctx context.Context, tmuxSessionID string, tmuxCreatedAt int64, hidden bool, now time.Time) error {
	ts := archiveNow(now)
	var err error
	if tmuxCreatedAt > 0 {
		_, err = s.db.ExecContext(ctx, `
UPDATE session_archive SET hidden = ?, updated_at = ?
WHERE tmux_session_id = ? AND tmux_created_at = ? AND status = 'active'`, boolInt(hidden), ts, tmuxSessionID, tmuxCreatedAt)
	} else {
		_, err = s.db.ExecContext(ctx, `
UPDATE session_archive SET hidden = ?, updated_at = ?
WHERE tmux_session_id = ? AND status = 'active'`, boolInt(hidden), ts, tmuxSessionID)
	}
	if err != nil {
		return fmt.Errorf("set session_archive hidden %s: %w", tmuxSessionID, err)
	}
	return nil
}

// PruneSessionArchive deletes rows that ended (any status but active) before cutoff.
func (s *Store) PruneSessionArchive(ctx context.Context, cutoff time.Time) (int64, error) {
	ts := FormatArchiveTime(cutoff)
	res, err := s.db.ExecContext(ctx, `
DELETE FROM session_archive
WHERE status <> 'active' AND (
    (ended_at <> '' AND ended_at < ?) OR
    (ended_at = '' AND updated_at < ?)
)`, ts, ts)
	if err != nil {
		return 0, fmt.Errorf("prune session_archive: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// RebindWorkspaceMembers moves every workspace membership of tmux session generation
// from onto generation to (after a restore). Memberships keyed by the old
// "tmux:<id>:<created>" node key get the new key; "av:<id>" keys are kept. It
// returns how many memberships moved.
func (s *Store) RebindWorkspaceMembers(ctx context.Context, from, to TmuxIdentity) (int64, error) {
	if from.TmuxSessionID == "" || to.TmuxSessionID == "" {
		return 0, nil
	}
	oldKey := fmt.Sprintf("tmux:%s:%d", from.TmuxSessionID, from.TmuxCreatedAt)
	newKey := fmt.Sprintf("tmux:%s:%d", to.TmuxSessionID, to.TmuxCreatedAt)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin rebind workspace members tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
SELECT workspace_id, member_key, av_session_id
FROM workspace_members
WHERE (tmux_session_id = ? AND tmux_created_at = ?) OR member_key = ?`,
		from.TmuxSessionID, from.TmuxCreatedAt, oldKey)
	if err != nil {
		return 0, fmt.Errorf("list workspace members to rebind: %w", err)
	}
	type member struct{ wsID, key, avID string }
	var found []member
	for rows.Next() {
		var m member
		if err := rows.Scan(&m.wsID, &m.key, &m.avID); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan workspace member to rebind: %w", err)
		}
		found = append(found, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var moved int64
	for _, m := range found {
		key := m.key
		if strings.HasPrefix(key, "tmux:") {
			key = newKey
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_members WHERE workspace_id = ? AND member_key = ?`, m.wsID, m.key); err != nil {
			return 0, fmt.Errorf("drop old workspace member %s/%s: %w", m.wsID, m.key, err)
		}
		if err := upsertWorkspaceMemberTx(ctx, tx, m.wsID, WorkspaceMember{
			MemberKey:     key,
			AVSessionID:   m.avID,
			TmuxSessionID: to.TmuxSessionID,
			TmuxCreatedAt: to.TmuxCreatedAt,
		}); err != nil {
			return 0, err
		}
		moved++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit rebind workspace members: %w", err)
	}
	return moved, nil
}

// MovePendingContinuation re-targets an unsynced pending / failed continuation of
// tmux session generation from onto the restored session to, so the relation to the
// parent is still pushed once the child's conversation is known. Rows are keyed by
// generation (R3-M-04): rows of other generations that share the new tmux ID (a
// lost session of the old server waiting for its own restore) are left alone; only
// a row already recorded for exactly the new generation is replaced. It reports
// whether a row moved.
//
// avSessionID is the conversation the lost session ran last ("" if none), the one the
// restored session resumes. A relation of another child stays behind, to be synced by
// itself: in the restored session it would pass to that conversation (R4F-08).
func (s *Store) MovePendingContinuation(ctx context.Context, from, to TmuxIdentity, newName, avSessionID string) (bool, error) {
	if from.TmuxSessionID == "" || to.TmuxSessionID == "" {
		return false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin move pending continuation tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var id int64
	err = tx.QueryRowContext(ctx, `
SELECT id FROM pending_continuations
WHERE tmux_session_id = ? AND tmux_created_at = ? AND status IN ('pending','failed')
  AND (child_av_session_id IN ('', ?) OR (? = '' AND status = 'pending'))`,
		from.TmuxSessionID, from.TmuxCreatedAt, avSessionID, avSessionID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("find pending continuation to move: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM pending_continuations WHERE tmux_session_id = ? AND tmux_created_at = ? AND id <> ?`,
		to.TmuxSessionID, to.TmuxCreatedAt, id); err != nil {
		return false, fmt.Errorf("drop stale pending continuation for %s: %w", to.TmuxSessionID, err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE pending_continuations
SET tmux_session_id = ?, tmux_created_at = ?, tmux_session_name = ?, status = 'pending', error_message = '', child_pane_id = '',
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?`, to.TmuxSessionID, to.TmuxCreatedAt, newName, id); err != nil {
		return false, fmt.Errorf("move pending continuation %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit move pending continuation: %w", err)
	}
	return true, nil
}
