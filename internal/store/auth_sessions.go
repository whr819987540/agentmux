package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Browser session revocation state (R3-L-03).
//
// Session cookies are stateless HMACs; logging out has to be remembered on the
// server or a copied cookie keeps working until it expires. Three values do that:
//   - session_epoch: part of every cookie's MAC. "Sign out everywhere" increments
//     it, so every cookie issued before stops verifying.
//   - revoked session IDs: one browser's logout revokes that cookie's random
//     session ID until the latest moment a cookie carrying it could still expire.
//   - legacy_cookies_revoked: cookies from before session IDs existed ("v1") are
//     accepted until the first logout of any kind.
//
// The tables live apart from preferences on purpose: GET /api/preferences returns
// every preference and PUT accepts patches, neither of which may touch these.
// They are created on first use so the schema migration in sqlite.go stays as is.

// AuthSessionState is the persisted revocation state.
type AuthSessionState struct {
	Epoch                int64
	LegacyCookiesRevoked bool
	// Revoked maps a revoked session ID to the Unix time after which no cookie
	// carrying it can be valid any more (the entry may then be dropped).
	Revoked map[string]int64
}

const (
	authStateEpochKey  = "session_epoch"
	authStateLegacyKey = "legacy_cookies_revoked"
)

func (s *Store) ensureAuthSessionTables(ctx context.Context, q execer) error {
	if _, err := q.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS auth_session_state (
    key        TEXT PRIMARY KEY,
    value      INTEGER NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE TABLE IF NOT EXISTS auth_revoked_sessions (
    session_id TEXT PRIMARY KEY,
    expires_at INTEGER NOT NULL
);`); err != nil {
		return fmt.Errorf("create auth session tables: %w", err)
	}
	return nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// LoadAuthSessionState reads the revocation state, dropping revocations that
// expired before now (Unix seconds).
func (s *Store) LoadAuthSessionState(ctx context.Context, now int64) (AuthSessionState, error) {
	st := AuthSessionState{Revoked: map[string]int64{}}
	if s == nil || s.db == nil {
		return st, errors.New("store not open")
	}
	if err := s.ensureAuthSessionTables(ctx, s.db); err != nil {
		return st, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM auth_revoked_sessions WHERE expires_at <= ?`, now); err != nil {
		return st, fmt.Errorf("prune revoked sessions: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM auth_session_state`)
	if err != nil {
		return st, fmt.Errorf("query auth session state: %w", err)
	}
	for rows.Next() {
		var key string
		var val int64
		if err := rows.Scan(&key, &val); err != nil {
			rows.Close()
			return st, fmt.Errorf("scan auth session state: %w", err)
		}
		switch key {
		case authStateEpochKey:
			st.Epoch = val
		case authStateLegacyKey:
			st.LegacyCookiesRevoked = val != 0
		}
	}
	if err := rows.Close(); err != nil {
		return st, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT session_id, expires_at FROM auth_revoked_sessions`)
	if err != nil {
		return st, fmt.Errorf("query revoked sessions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var exp int64
		if err := rows.Scan(&id, &exp); err != nil {
			return st, fmt.Errorf("scan revoked session: %w", err)
		}
		st.Revoked[id] = exp
	}
	return st, rows.Err()
}

// RevokeAuthSession records that sessionID is revoked until expiresAt (Unix
// seconds) and that legacy cookies are revoked too. Expired entries are pruned.
func (s *Store) RevokeAuthSession(ctx context.Context, sessionID string, expiresAt, now int64) error {
	if s == nil || s.db == nil {
		return errors.New("store not open")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin revoke session: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ensureAuthSessionTables(ctx, tx); err != nil {
		return err
	}
	if sessionID != "" {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO auth_revoked_sessions (session_id, expires_at) VALUES (?, ?)
ON CONFLICT(session_id) DO UPDATE SET expires_at = MAX(expires_at, excluded.expires_at)`, sessionID, expiresAt); err != nil {
			return fmt.Errorf("save revoked session: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_revoked_sessions WHERE expires_at <= ?`, now); err != nil {
		return fmt.Errorf("prune revoked sessions: %w", err)
	}
	if err := setAuthStateValue(ctx, tx, authStateLegacyKey, 1); err != nil {
		return err
	}
	return tx.Commit()
}

// BumpAuthSessionEpoch stores epoch as the new session epoch (every cookie of an
// older epoch is invalid, so individual revocations are dropped) and revokes
// legacy cookies.
func (s *Store) BumpAuthSessionEpoch(ctx context.Context, epoch int64) error {
	if s == nil || s.db == nil {
		return errors.New("store not open")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin session epoch bump: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ensureAuthSessionTables(ctx, tx); err != nil {
		return err
	}
	if err := setAuthStateValue(ctx, tx, authStateEpochKey, epoch); err != nil {
		return err
	}
	if err := setAuthStateValue(ctx, tx, authStateLegacyKey, 1); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_revoked_sessions`); err != nil {
		return fmt.Errorf("clear revoked sessions: %w", err)
	}
	return tx.Commit()
}

func setAuthStateValue(ctx context.Context, q execer, key string, val int64) error {
	if _, err := q.ExecContext(ctx, `
INSERT INTO auth_session_state (key, value, updated_at)
VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
ON CONFLICT(key) DO UPDATE SET
    value = excluded.value,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')`, key, val); err != nil {
		return fmt.Errorf("save auth session state %s: %w", key, err)
	}
	return nil
}
