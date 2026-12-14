package server

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/whr-pc/agentmux/internal/store"
)

// sessionRegistry is the server-side half of the stateless session cookies
// (R3-L-03): which cookies were revoked, and which requests (SSE streams,
// WebSocket terminals, anything in flight) each cookie session has open, so a
// logout can close them instead of leaving another tab's terminal usable.
//
// Revocation state is persisted in the store (when there is one) and cached
// here; validating a cookie never touches SQLite.
type sessionRegistry struct {
	store *store.Store

	mu sync.Mutex
	// loaded is false until the persisted state was read. While it cannot be read
	// cookies are refused (fail closed); Bearer clients are unaffected.
	loaded          bool
	lastLoadAttempt time.Time
	epoch           int64
	legacyRevoked   bool
	revoked         map[string]int64 // session ID -> Unix time the entry may be dropped

	conns    map[uint64]*sessionConn
	nextConn uint64
}

type sessionConn struct {
	claims sessionClaims
	cancel context.CancelFunc
}

const (
	// sessionStateRetryInterval spaces out retries of a failed state load.
	sessionStateRetryInterval = 5 * time.Second
	// maxRevokedSessions bounds the revocation list. Past it a logout signs out
	// every session instead (an epoch bump empties the list).
	maxRevokedSessions  = 4096
	sessionStoreTimeout = 5 * time.Second
)

var errSessionStateUnavailable = errors.New("session state unavailable")

func newSessionRegistry(st *store.Store, now time.Time) *sessionRegistry {
	r := &sessionRegistry{
		store:   st,
		revoked: map[string]int64{},
		conns:   map[uint64]*sessionConn{},
	}
	r.mu.Lock()
	r.ensureLoadedLocked(now)
	r.mu.Unlock()
	return r
}

func (r *sessionRegistry) ensureLoadedLocked(now time.Time) bool {
	if r.loaded {
		return true
	}
	if r.store == nil {
		r.loaded = true
		return true
	}
	if !r.lastLoadAttempt.IsZero() {
		if d := now.Sub(r.lastLoadAttempt); d >= 0 && d < sessionStateRetryInterval {
			return false
		}
	}
	r.lastLoadAttempt = now
	ctx, cancel := context.WithTimeout(context.Background(), sessionStoreTimeout)
	defer cancel()
	st, err := r.store.LoadAuthSessionState(ctx, now.Unix())
	if err != nil {
		log.Printf("auth: cannot load session revocation state, refusing session cookies until it loads: %v", err)
		return false
	}
	r.epoch = st.Epoch
	r.legacyRevoked = st.LegacyCookiesRevoked
	r.revoked = st.Revoked
	if r.revoked == nil {
		r.revoked = map[string]int64{}
	}
	r.loaded = true
	return true
}

// validLocked reports whether a correctly signed, unexpired cookie is still
// valid: from the current epoch and not revoked.
func (r *sessionRegistry) validLocked(c sessionClaims, now time.Time) bool {
	if !r.ensureLoadedLocked(now) {
		return false
	}
	if c.legacy {
		return r.epoch == 0 && !r.legacyRevoked
	}
	if c.epoch != r.epoch {
		return false
	}
	_, revoked := r.revoked[c.id]
	return !revoked
}

func (r *sessionRegistry) valid(c sessionClaims, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.validLocked(c, now)
}

// currentEpoch is the epoch new cookies are issued with.
func (r *sessionRegistry) currentEpoch(now time.Time) (int64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ensureLoadedLocked(now) {
		return 0, false
	}
	return r.epoch, true
}

// track registers a request authenticated by c. It re-checks c under the lock,
// so a request cannot slip in between a revocation and its sweep of open
// connections. ok is false when c is no longer valid.
func (r *sessionRegistry) track(c sessionClaims, cancel context.CancelFunc, now time.Time) (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.validLocked(c, now) {
		return 0, false
	}
	r.nextConn++
	id := r.nextConn
	r.conns[id] = &sessionConn{claims: c, cancel: cancel}
	return id, true
}

func (r *sessionRegistry) untrack(id uint64) {
	r.mu.Lock()
	delete(r.conns, id)
	r.mu.Unlock()
}

// openConns counts the tracked requests (tests, diagnostics).
func (r *sessionRegistry) openConns() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.conns)
}

// closeLocked cancels and forgets every tracked request matching match.
func (r *sessionRegistry) closeLocked(match func(sessionClaims) bool) int {
	n := 0
	for id, c := range r.conns {
		if match(c.claims) {
			c.cancel()
			delete(r.conns, id)
			n++
		}
	}
	return n
}

// revoke signs out the given cookie sessions (one browser's logout): their IDs
// are revoked until no cookie carrying them can still be valid, legacy cookies
// are revoked, and their open requests are closed. It returns how many requests
// were closed. The revocation applies even when it could not be persisted
// (err != nil): it then only lasts until the next restart.
func (r *sessionRegistry) revoke(sessions []sessionClaims, now time.Time) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ensureLoadedLocked(now) {
		return 0, errSessionStateUnavailable
	}
	var ids []string
	legacy := false
	for _, c := range sessions {
		if !r.validLocked(c, now) {
			continue
		}
		if c.legacy {
			legacy = true
			continue
		}
		ids = append(ids, c.id)
	}
	if len(ids) == 0 && !legacy {
		return 0, nil
	}
	r.pruneLocked(now)
	if len(r.revoked)+len(ids) > maxRevokedSessions {
		return r.revokeAllLocked(now)
	}

	// A cookie of a session can be renewed up to now, so it expires by now+TTL.
	until := now.Add(sessionTTL).Unix()
	var firstErr error
	for _, id := range ids {
		r.revoked[id] = until
		if r.store != nil {
			if err := r.persist(func(ctx context.Context) error {
				return r.store.RevokeAuthSession(ctx, id, until, now.Unix())
			}); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	// Every logout also retires cookies from before session IDs existed: copies
	// of this browser's old cookie must not keep working.
	r.legacyRevoked = true
	if len(ids) == 0 && r.store != nil {
		if err := r.persist(func(ctx context.Context) error {
			return r.store.RevokeAuthSession(ctx, "", 0, now.Unix())
		}); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	revokedIDs := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		revokedIDs[id] = struct{}{}
	}
	closed := r.closeLocked(func(c sessionClaims) bool {
		if c.legacy {
			return true
		}
		_, hit := revokedIDs[c.id]
		return hit
	})
	return closed, firstErr
}

// revokeAll signs out every cookie session ("sign out everywhere"): the epoch is
// incremented and every tracked cookie request is closed. Bearer clients keep
// working: the auth token itself is not changed.
func (r *sessionRegistry) revokeAll(now time.Time) (closed int, epoch int64, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ensureLoadedLocked(now) {
		return 0, 0, errSessionStateUnavailable
	}
	closed, err = r.revokeAllLocked(now)
	return closed, r.epoch, err
}

func (r *sessionRegistry) revokeAllLocked(now time.Time) (int, error) {
	r.epoch++
	r.revoked = map[string]int64{}
	r.legacyRevoked = true
	var err error
	if r.store != nil {
		epoch := r.epoch
		err = r.persist(func(ctx context.Context) error {
			return r.store.BumpAuthSessionEpoch(ctx, epoch)
		})
	}
	closed := r.closeLocked(func(sessionClaims) bool { return true })
	return closed, err
}

func (r *sessionRegistry) pruneLocked(now time.Time) {
	for id, until := range r.revoked {
		if until <= now.Unix() {
			delete(r.revoked, id)
		}
	}
}

func (r *sessionRegistry) persist(fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), sessionStoreTimeout)
	defer cancel()
	if err := fn(ctx); err != nil {
		log.Printf("auth: session revocation applies until restart only, saving it failed: %v", err)
		return err
	}
	return nil
}
