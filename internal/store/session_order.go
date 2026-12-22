package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Manual order of sibling sessions, and the last title each conversation showed while
// it was live.
//
// Both decide where a node sits among its siblings, so both must outlive the terminal:
// a destroyed session keeps its place. They are read on every tree build and poll, so
// the store keeps them in memory (loaded once by migrate) and only touches SQLite when
// something changes: a steady poll costs no statement (R3-L-23).

// SessionOrderEntry identifies one session in a manually arranged sibling group. Node
// keys are not stable (tmux:<sid>:<created> becomes av:<id> once AgentsView knows the
// session, and a destroyed session only has the latter), so an entry holds both.
type SessionOrderEntry struct {
	AVSessionID   string
	TmuxSessionID string
	TmuxCreatedAt int64
}

func (e SessionOrderEntry) tmux() TmuxIdentity {
	return TmuxIdentity{TmuxSessionID: e.TmuxSessionID, TmuxCreatedAt: e.TmuxCreatedAt}
}

// SessionOrder maps a parent's AgentsView session ID ("" for the root level) to its
// children in their manual order. Groups that were never arranged by hand are absent.
type SessionOrder map[string][]SessionOrderEntry

// SessionTitle is the title a conversation last showed while it was live, with the
// AgentsView display name at that time (a different one now means a later rename).
type SessionTitle struct {
	Title         string
	AVDisplayName string
}

func (s *Store) migrateSessionOrder(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS session_order (
    parent_av_session_id TEXT NOT NULL,
    position             INTEGER NOT NULL,
    av_session_id        TEXT NOT NULL DEFAULT '',
    tmux_session_id      TEXT NOT NULL DEFAULT '',
    tmux_created_at      INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (parent_av_session_id, position)
);
CREATE TABLE IF NOT EXISTS session_titles (
    av_session_id   TEXT PRIMARY KEY,
    title           TEXT NOT NULL,
    av_display_name TEXT NOT NULL DEFAULT ''
);
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate session order: %w", err)
	}

	order := SessionOrder{}
	rows, err := s.db.QueryContext(ctx, `
SELECT parent_av_session_id, av_session_id, tmux_session_id, tmux_created_at
FROM session_order ORDER BY parent_av_session_id, position`)
	if err != nil {
		return fmt.Errorf("load session order: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var parent string
		var e SessionOrderEntry
		if err := rows.Scan(&parent, &e.AVSessionID, &e.TmuxSessionID, &e.TmuxCreatedAt); err != nil {
			return fmt.Errorf("scan session order: %w", err)
		}
		order[parent] = append(order[parent], e)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load session order: %w", err)
	}
	rows.Close()

	titles := map[string]SessionTitle{}
	titleRows, err := s.db.QueryContext(ctx, `SELECT av_session_id, title, av_display_name FROM session_titles`)
	if err != nil {
		return fmt.Errorf("load session titles: %w", err)
	}
	defer titleRows.Close()
	for titleRows.Next() {
		var id string
		var t SessionTitle
		if err := titleRows.Scan(&id, &t.Title, &t.AVDisplayName); err != nil {
			return fmt.Errorf("scan session title: %w", err)
		}
		titles[id] = t
	}
	if err := titleRows.Err(); err != nil {
		return fmt.Errorf("load session titles: %w", err)
	}

	s.orderMu.Lock()
	s.order, s.titles = order, titles
	s.orderMu.Unlock()
	return nil
}

// SessionOrder returns every manually arranged sibling group. The result is a snapshot
// shared with other callers: it must not be modified.
func (s *Store) SessionOrder() SessionOrder {
	if s == nil {
		return nil
	}
	s.orderMu.RLock()
	defer s.orderMu.RUnlock()
	return s.order
}

// SetSessionOrder replaces the manual order of the children of parentAVID ("" for the
// root level). No entries put the group back to the default order.
func (s *Store) SetSessionOrder(ctx context.Context, parentAVID string, entries []SessionOrderEntry) error {
	if s == nil {
		return nil
	}
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	return s.writeOrderLocked(ctx, SessionOrder{parentAVID: entries})
}

// writeOrderLocked replaces the given groups in one transaction, then in memory. The
// in-memory map is copied, never changed in place: snapshots handed out stay valid.
func (s *Store) writeOrderLocked(ctx context.Context, groups SessionOrder) error {
	if len(groups) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin session order tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for parent, entries := range groups {
		if _, err := tx.ExecContext(ctx, `DELETE FROM session_order WHERE parent_av_session_id = ?`, parent); err != nil {
			return fmt.Errorf("clear session order: %w", err)
		}
		for i, e := range entries {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO session_order (parent_av_session_id, position, av_session_id, tmux_session_id, tmux_created_at)
VALUES (?, ?, ?, ?, ?)`, parent, i, e.AVSessionID, e.TmuxSessionID, e.TmuxCreatedAt); err != nil {
				return fmt.Errorf("write session order: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit session order: %w", err)
	}

	next := make(SessionOrder, len(s.order)+len(groups))
	for parent, entries := range s.order {
		next[parent] = entries
	}
	for parent, entries := range groups {
		if len(entries) == 0 {
			delete(next, parent)
			continue
		}
		next[parent] = slices.Clone(entries)
	}
	s.order = next
	return nil
}

// SyncSessionOrder follows the live sessions: an entry arranged before its session had
// a conversation gets the conversation ID, one whose conversation was revived in another
// terminal gets that terminal, and a terminal that switched conversations (/clear) keeps
// its place for the new one. It writes only when an entry changes.
func (s *Store) SyncSessionOrder(ctx context.Context, live []SessionOrderEntry) error {
	if s == nil {
		return nil
	}
	s.orderMu.RLock()
	empty := len(s.order) == 0
	s.orderMu.RUnlock()
	if empty || len(live) == 0 {
		return nil
	}

	liveTmux := make(map[TmuxIdentity]bool, len(live))
	for _, l := range live {
		liveTmux[l.tmux()] = true
	}
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	changed := SessionOrder{}
	for parent, entries := range s.order {
		if next, ok := syncOrderGroup(entries, live, liveTmux); ok {
			changed[parent] = next
		}
	}
	return s.writeOrderLocked(ctx, changed)
}

func syncOrderGroup(entries []SessionOrderEntry, live []SessionOrderEntry, liveTmux map[TmuxIdentity]bool) ([]SessionOrderEntry, bool) {
	out := entries
	changed := false
	edit := func() {
		if !changed {
			out = slices.Clone(entries)
			changed = true
		}
	}
	for _, l := range live {
		if l.AVSessionID == "" || l.TmuxSessionID == "" || slices.Contains(out, l) {
			continue
		}
		byTmux := slices.IndexFunc(out, func(e SessionOrderEntry) bool { return e.tmux() == l.tmux() })
		// Another live terminal may run the same conversation: its entry is not ours.
		byAV := slices.IndexFunc(out, func(e SessionOrderEntry) bool {
			return e.AVSessionID == l.AVSessionID && !liveTmux[e.tmux()]
		})
		switch {
		case byTmux >= 0 && out[byTmux].AVSessionID == "":
			edit()
			out[byTmux].AVSessionID = l.AVSessionID
			if byAV >= 0 {
				out = slices.Delete(out, byAV, byAV+1)
			}
		case byAV >= 0:
			edit()
			if byTmux >= 0 {
				out[byTmux].TmuxSessionID, out[byTmux].TmuxCreatedAt = "", 0
			}
			out[byAV].TmuxSessionID, out[byAV].TmuxCreatedAt = l.TmuxSessionID, l.TmuxCreatedAt
		case byTmux >= 0:
			edit()
			out[byTmux].TmuxSessionID, out[byTmux].TmuxCreatedAt = "", 0
			out = slices.Insert(out, byTmux+1, l)
		}
	}
	return out, changed
}

// RebindSessionOrder moves the manual position of tmux session generation from onto
// generation to (after a restore), for sessions without a conversation ID.
func (s *Store) RebindSessionOrder(ctx context.Context, from, to TmuxIdentity) error {
	if s == nil || from.TmuxSessionID == "" || to.TmuxSessionID == "" || from == to {
		return nil
	}
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	changed := SessionOrder{}
	for parent, entries := range s.order {
		i := slices.IndexFunc(entries, func(e SessionOrderEntry) bool { return e.tmux() == from })
		if i < 0 {
			continue
		}
		next := slices.Clone(entries)
		next[i].TmuxSessionID, next[i].TmuxCreatedAt = to.TmuxSessionID, to.TmuxCreatedAt
		changed[parent] = next
	}
	return s.writeOrderLocked(ctx, changed)
}

// PruneSessionOrder drops entries that can never match a session again: they have no
// conversation ID and their tmux session is no longer in the session archive (which
// holds every live session, and ended ones while they can be restored).
func (s *Store) PruneSessionOrder(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	changed := SessionOrder{}
	for parent, entries := range s.order {
		kept := make([]SessionOrderEntry, 0, len(entries))
		for _, e := range entries {
			if e.AVSessionID == "" {
				var known bool
				if err := s.db.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM session_archive WHERE tmux_session_id = ? AND tmux_created_at = ?)`,
					e.TmuxSessionID, e.TmuxCreatedAt).Scan(&known); err != nil {
					return fmt.Errorf("check ordered session: %w", err)
				}
				if !known {
					continue
				}
			}
			kept = append(kept, e)
		}
		if len(kept) != len(entries) {
			changed[parent] = kept
		}
	}
	return s.writeOrderLocked(ctx, changed)
}

// SessionTitle returns the title a conversation last showed while it was live.
func (s *Store) SessionTitle(avSessionID string) (SessionTitle, bool) {
	if s == nil || avSessionID == "" {
		return SessionTitle{}, false
	}
	s.orderMu.RLock()
	defer s.orderMu.RUnlock()
	t, ok := s.titles[avSessionID]
	return t, ok
}

// RecordSessionTitles remembers the current titles of live conversations, keyed by
// AgentsView session ID. Unchanged titles cost no statement.
func (s *Store) RecordSessionTitles(ctx context.Context, titles map[string]SessionTitle) error {
	if s == nil || len(titles) == 0 {
		return nil
	}
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	for id, t := range titles {
		if id == "" || strings.TrimSpace(t.Title) == "" || s.titles[id] == t {
			continue
		}
		if _, err := s.db.ExecContext(ctx, `
INSERT INTO session_titles (av_session_id, title, av_display_name) VALUES (?, ?, ?)
ON CONFLICT(av_session_id) DO UPDATE SET title = excluded.title, av_display_name = excluded.av_display_name`,
			id, t.Title, t.AVDisplayName); err != nil {
			return fmt.Errorf("record session title: %w", err)
		}
		s.titles[id] = t
	}
	return nil
}
