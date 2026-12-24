package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Markdown notes attached to session tree nodes.
//
// A note hangs under one session ("anchor"). Session node keys are not stable
// (tmux:<sid>:<created> becomes av:<id> once AgentsView knows the session), so
// the anchor stores both the AgentsView session ID and the tmux identity, and
// the poller backfills the AgentsView ID of tmux-only anchors (like workspace
// members). The tree itself never contains notes: the web UI merges them in.

// MaxNoteBytes bounds the Markdown content of one note.
const MaxNoteBytes = 1 << 20

// MaxNoteTitleRunes bounds a note title.
const MaxNoteTitleRunes = 200

var (
	// ErrNoteConflict means the note changed since the revision the caller edited.
	ErrNoteConflict = errors.New("note revision conflict")
	// ErrNoteTooLarge means the content exceeds MaxNoteBytes.
	ErrNoteTooLarge = errors.New("note content too large")
	// ErrNoteAnchorRequired means the anchor names no session at all.
	ErrNoteAnchorRequired = errors.New("note anchor needs an av_session_id or tmux_session_id")
)

// NoteAnchor identifies the session a note hangs under.
type NoteAnchor struct {
	AVSessionID   string `json:"av_session_id,omitempty"`
	TmuxSessionID string `json:"tmux_session_id,omitempty"`
	TmuxCreatedAt int64  `json:"tmux_created_at,omitempty"`
	// Title is the session title when the note was attached, shown for notes whose
	// session is no longer in the tree.
	Title string `json:"title,omitempty"`
}

// NoteMeta is a note without its content (what the tree needs).
type NoteMeta struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Anchor    NoteAnchor `json:"anchor"`
	Revision  int64      `json:"revision"`
	Size      int        `json:"size"`
	CreatedAt string     `json:"created_at"`
	UpdatedAt string     `json:"updated_at"`
}

// Note is a full note.
type Note struct {
	NoteMeta
	Content string `json:"content"`
}

// NotePatch lists the fields an update changes (nil = unchanged).
type NotePatch struct {
	Title   *string
	Content *string
	Anchor  *NoteAnchor
}

func generateNoteID() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return "nt_" + hex.EncodeToString(buf)
}

func nowNoteTimestamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

// NormalizeNoteTitle trims a title and cuts it to MaxNoteTitleRunes runes.
func NormalizeNoteTitle(title string) string {
	title = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(title, "\r", " "), "\n", " "))
	if utf8.RuneCountInString(title) <= MaxNoteTitleRunes {
		return title
	}
	r := []rune(title)
	return strings.TrimSpace(string(r[:MaxNoteTitleRunes]))
}

func normalizeNoteAnchor(a NoteAnchor) (NoteAnchor, error) {
	a.AVSessionID = strings.TrimSpace(a.AVSessionID)
	a.TmuxSessionID = strings.TrimSpace(a.TmuxSessionID)
	a.Title = NormalizeNoteTitle(a.Title)
	if a.TmuxSessionID == "" {
		a.TmuxCreatedAt = 0
	}
	if a.AVSessionID == "" && a.TmuxSessionID == "" {
		return a, ErrNoteAnchorRequired
	}
	return a, nil
}

func (s *Store) migrateNotes(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS notes (
    id                     TEXT PRIMARY KEY,
    title                  TEXT NOT NULL DEFAULT '',
    content                TEXT NOT NULL DEFAULT '',
    anchor_av_session_id   TEXT NOT NULL DEFAULT '',
    anchor_tmux_session_id TEXT NOT NULL DEFAULT '',
    anchor_tmux_created_at INTEGER NOT NULL DEFAULT 0,
    anchor_title           TEXT NOT NULL DEFAULT '',
    revision               INTEGER NOT NULL DEFAULT 1,
    created_at             TEXT NOT NULL,
    updated_at             TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_notes_anchor_av ON notes(anchor_av_session_id);
CREATE INDEX IF NOT EXISTS idx_notes_anchor_tmux ON notes(anchor_tmux_session_id, anchor_tmux_created_at);
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate notes: %w", err)
	}
	var awaiting int
	if err := s.db.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM notes WHERE anchor_av_session_id = '' AND anchor_tmux_session_id <> '')`,
	).Scan(&awaiting); err != nil {
		return fmt.Errorf("check notes awaiting av id: %w", err)
	}
	if awaiting != 0 {
		s.noteAnchorGen.Add(1)
	}
	return nil
}

const noteMetaColumns = `id, title, anchor_av_session_id, anchor_tmux_session_id, anchor_tmux_created_at,
anchor_title, revision, length(CAST(content AS BLOB)), created_at, updated_at`

type noteScanner interface {
	Scan(dest ...any) error
}

func scanNoteMeta(row noteScanner, extra ...any) (NoteMeta, error) {
	var m NoteMeta
	dest := []any{
		&m.ID, &m.Title, &m.Anchor.AVSessionID, &m.Anchor.TmuxSessionID, &m.Anchor.TmuxCreatedAt,
		&m.Anchor.Title, &m.Revision, &m.Size, &m.CreatedAt, &m.UpdatedAt,
	}
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	return m, err
}

// ListNotes returns every note without content, oldest first.
func (s *Store) ListNotes(ctx context.Context) ([]NoteMeta, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+noteMetaColumns+` FROM notes ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list notes: %w", err)
	}
	defer rows.Close()
	out := []NoteMeta{}
	for rows.Next() {
		m, err := scanNoteMeta(rows)
		if err != nil {
			return nil, fmt.Errorf("scan note: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetNote returns one note, or ErrNotFound.
func (s *Store) GetNote(ctx context.Context, id string) (*Note, error) {
	return getNoteWith(ctx, s.db, id)
}

func getNoteWith(ctx context.Context, q wsQuerier, id string) (*Note, error) {
	var n Note
	meta, err := scanNoteMeta(
		q.QueryRowContext(ctx, `SELECT `+noteMetaColumns+`, content FROM notes WHERE id = ?`, id),
		&n.Content,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get note %s: %w", id, err)
	}
	n.NoteMeta = meta
	return &n, nil
}

// CreateNote stores a new note under anchor.
func (s *Store) CreateNote(ctx context.Context, anchor NoteAnchor, title, content string) (*Note, error) {
	anchor, err := normalizeNoteAnchor(anchor)
	if err != nil {
		return nil, err
	}
	if len(content) > MaxNoteBytes {
		return nil, ErrNoteTooLarge
	}
	id := generateNoteID()
	now := nowNoteTimestamp()
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO notes (id, title, content, anchor_av_session_id, anchor_tmux_session_id,
                   anchor_tmux_created_at, anchor_title, revision, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`,
		id, NormalizeNoteTitle(title), content, anchor.AVSessionID, anchor.TmuxSessionID,
		anchor.TmuxCreatedAt, anchor.Title, now, now,
	); err != nil {
		return nil, fmt.Errorf("create note: %w", err)
	}
	if anchor.AVSessionID == "" {
		s.noteAnchorGen.Add(1)
	}
	return s.GetNote(ctx, id)
}

// UpdateNote applies patch when the note is still at baseRevision and bumps the
// revision. It returns ErrNotFound for an unknown note and ErrNoteConflict (with the
// current note) when the revision moved on.
func (s *Store) UpdateNote(ctx context.Context, id string, baseRevision int64, patch NotePatch) (*Note, error) {
	sets := []string{}
	args := []any{}
	if patch.Title != nil {
		sets = append(sets, "title = ?")
		args = append(args, NormalizeNoteTitle(*patch.Title))
	}
	if patch.Content != nil {
		if len(*patch.Content) > MaxNoteBytes {
			return nil, ErrNoteTooLarge
		}
		sets = append(sets, "content = ?")
		args = append(args, *patch.Content)
	}
	anchorWithoutAV := false
	if patch.Anchor != nil {
		a, err := normalizeNoteAnchor(*patch.Anchor)
		if err != nil {
			return nil, err
		}
		sets = append(sets,
			"anchor_av_session_id = ?", "anchor_tmux_session_id = ?",
			"anchor_tmux_created_at = ?", "anchor_title = ?")
		args = append(args, a.AVSessionID, a.TmuxSessionID, a.TmuxCreatedAt, a.Title)
		anchorWithoutAV = a.AVSessionID == ""
	}
	if len(sets) == 0 {
		cur, err := s.GetNote(ctx, id)
		if err != nil {
			return nil, err
		}
		if cur.Revision != baseRevision {
			return cur, ErrNoteConflict
		}
		return cur, nil
	}
	sets = append(sets, "revision = revision + 1", "updated_at = ?")
	args = append(args, nowNoteTimestamp(), id, baseRevision)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin note update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`UPDATE notes SET `+strings.Join(sets, ", ")+` WHERE id = ? AND revision = ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("update note %s: %w", id, err)
	}
	n, _ := res.RowsAffected()
	cur, err := getNoteWith(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit note update: %w", err)
	}
	if n == 0 {
		return cur, ErrNoteConflict
	}
	if anchorWithoutAV {
		s.noteAnchorGen.Add(1)
	}
	return cur, nil
}

// DeleteNote removes a note; ErrNotFound when it does not exist.
func (s *Store) DeleteNote(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notes WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete note %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// NoteAnchorGen returns the current generation of tmux-only note anchors. A scan reads
// it before it lists the tmux sessions and hands it to SettleNotesAVBackfill. Writers
// count a generation only once their note is stored, so a scan never settles a note it
// could not see (R4F-10).
func (s *Store) NoteAnchorGen() uint64 {
	if s == nil {
		return 0
	}
	return s.noteAnchorGen.Load()
}

func (s *Store) notesAwaitAVID() bool {
	return s.noteAnchorGen.Load() != s.noteSettledGen.Load()
}

// NotesAwaitingAVID returns the tmux identities of notes anchored without an
// AgentsView session ID. It runs no query while no such note can exist (see
// noteAnchorGen), so a steady-state poll costs nothing (R3-L-23).
func (s *Store) NotesAwaitingAVID(ctx context.Context) ([]TmuxIdentity, error) {
	if s == nil || !s.notesAwaitAVID() {
		return nil, nil
	}
	gen := s.NoteAnchorGen()
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT anchor_tmux_session_id, anchor_tmux_created_at FROM notes
WHERE anchor_av_session_id = '' AND anchor_tmux_session_id <> ''`)
	if err != nil {
		return nil, fmt.Errorf("list notes awaiting av id: %w", err)
	}
	defer rows.Close()
	var out []TmuxIdentity
	for rows.Next() {
		var id TmuxIdentity
		if err := rows.Scan(&id.TmuxSessionID, &id.TmuxCreatedAt); err != nil {
			return nil, fmt.Errorf("scan note awaiting av id: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		s.SettleNotesAVBackfill(gen)
	}
	return out, nil
}

// SettleNotesAVBackfill tells the store that none of the notes anchored up to gen (from
// NoteAnchorGen) can still gain an AgentsView ID: they were backfilled or their tmux
// session is gone. Later polls skip the query until a note is anchored by tmux identity
// again; one anchored after gen keeps the next poll looking.
func (s *Store) SettleNotesAVBackfill(gen uint64) {
	if s == nil {
		return
	}
	for { // never backwards: scans overlap and may finish in any order
		cur := s.noteSettledGen.Load()
		if gen <= cur || s.noteSettledGen.CompareAndSwap(cur, gen) {
			return
		}
	}
}

// RebindNotes moves the notes anchored to tmux session generation from onto generation
// to (after a restore), and reports how many moved. Like BackfillNoteAVID it follows
// the session without touching the note itself, so the revision stays: an open editor
// can still save.
func (s *Store) RebindNotes(ctx context.Context, from, to TmuxIdentity) (int64, error) {
	if s == nil || from.TmuxSessionID == "" || to.TmuxSessionID == "" || from == to {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE notes SET anchor_tmux_session_id = ?, anchor_tmux_created_at = ?
WHERE anchor_tmux_session_id = ? AND anchor_tmux_created_at = ?`,
		to.TmuxSessionID, to.TmuxCreatedAt, from.TmuxSessionID, from.TmuxCreatedAt,
	)
	if err != nil {
		return 0, fmt.Errorf("rebind notes: %w", err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		// The old session's disappearance settled the backfill, but the new one can still
		// gain an AgentsView ID. If every moved note has one, the next poll settles it again.
		s.noteAnchorGen.Add(1)
	}
	return n, nil
}

// BackfillNoteAVID writes the discovered AgentsView session ID into notes anchored
// by this tmux identity only. It reports how many notes changed.
func (s *Store) BackfillNoteAVID(ctx context.Context, tmuxSessionID string, tmuxCreatedAt int64, avSessionID string) (int64, error) {
	if s == nil || tmuxSessionID == "" || avSessionID == "" {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE notes SET anchor_av_session_id = ?
WHERE anchor_tmux_session_id = ? AND (anchor_tmux_created_at = ? OR anchor_tmux_created_at = 0)
  AND anchor_av_session_id = ''`,
		avSessionID, tmuxSessionID, tmuxCreatedAt,
	)
	if err != nil {
		return 0, fmt.Errorf("backfill note av id: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
