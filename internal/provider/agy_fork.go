package provider

import (
	"context"
	"database/sql"
	"encoding/binary"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// AGY native /fork parent detection from <profileDir>/conversations/<cid>.db.
//
// Antigravity CLI records /fork lineage in the conversation's SQLite table
// `parent_references` as `exa.cortex_pb.CortexTrajectoryReference` protobuf wire
// bytes (same schema as AgentsView's antigravity_cli_fork.go):
//   - field 5 (varint): reference_type; only value 2 (FORK) names a conversation fork
//   - field 6 (length-delimited string): conversation_id
//
// Rewinds inside a conversation also append reference_type == 2 rows whose
// conversation_id equals the conversation itself, so self-references must be
// skipped and the last external FORK row ordered by idx wins.
const (
	agyTrajectoryReferenceReferenceTypeField  = 5
	agyTrajectoryReferenceConversationIDField = 6
	agyTrajectoryReferenceTypeFork            = 2

	agyForkDBMinRefresh  = 15 * time.Second
	agyForkCacheIdleTTL  = 10 * time.Minute
	agyForkCachePruneLen = 256
)

type agyForkFingerprint struct {
	db  agyFileStamp
	wal agyFileStamp
}

type agyForkCacheEntry struct {
	fp         agyForkFingerprint
	parentAVID string
	resolvedAt time.Time
	usedAt     time.Time
}

func agyForkSourcesFingerprint(profileDir, cid string) agyForkFingerprint {
	dbPath := filepath.Join(profileDir, "conversations", cid+".db")
	db := statAGYFile(dbPath)
	if !db.exists {
		return agyForkFingerprint{}
	}
	return agyForkFingerprint{
		db:  db,
		wal: statAGYFile(dbPath + "-wal"),
	}
}

func isValidAGYForkCID(cid string) bool {
	if len(cid) == 0 || len(cid) > 128 || !isSafeCIDComponent(cid) {
		return false
	}
	for i := 0; i < len(cid); i++ {
		c := cid[i]
		isAlphaNum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// decodeAGYForkReference decodes one CortexTrajectoryReference wire payload and
// returns the canonical (lowercase) parent conversation ID when reference_type
// is FORK (2) and conversation_id is valid.
func decodeAGYForkReference(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	var (
		hasRefType bool
		refType    uint64
		convID     string
	)
	b := data
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return "", false
		}
		b = b[n:]
		fieldNum := tag >> 3
		wireType := tag & 0x7
		if fieldNum == 0 {
			return "", false
		}
		switch wireType {
		case 0: // varint
			val, vn := binary.Uvarint(b)
			if vn <= 0 {
				return "", false
			}
			b = b[vn:]
			if fieldNum == agyTrajectoryReferenceReferenceTypeField {
				refType = val
				hasRefType = true
			}
		case 1: // 64-bit
			if len(b) < 8 {
				return "", false
			}
			b = b[8:]
		case 2: // length-delimited
			l, ln := binary.Uvarint(b)
			if ln <= 0 || l > uint64(len(b)-ln) {
				return "", false
			}
			payload := b[ln : ln+int(l)]
			b = b[ln+int(l):]
			if fieldNum == agyTrajectoryReferenceConversationIDField {
				if !utf8.Valid(payload) {
					return "", false
				}
				convID = string(payload)
			}
		case 5: // 32-bit
			if len(b) < 4 {
				return "", false
			}
			b = b[4:]
		default:
			return "", false
		}
		if fieldNum == agyTrajectoryReferenceReferenceTypeField && wireType != 0 {
			return "", false
		}
		if fieldNum == agyTrajectoryReferenceConversationIDField && wireType != 2 {
			return "", false
		}
	}

	if !hasRefType || refType != agyTrajectoryReferenceTypeFork {
		return "", false
	}
	if !isValidAGYForkCID(convID) {
		return "", false
	}
	return strings.ToLower(convID), true
}

// ResolveAGYForkParent reads <profileDir>/conversations/<cid>.db read-only
// (without immutable=1, because an active AGY process writes to its WAL) and
// returns the canonical parent AV session ID ("antigravity-cli:<parent_cid>")
// for a native /fork conversation, or "" when none is recorded.
func ResolveAGYForkParent(profileDir, cid string) string {
	cid = strings.TrimSpace(cid)
	if profileDir == "" || !isSafeCIDComponent(cid) {
		return ""
	}
	dbPath := filepath.Join(profileDir, "conversations", cid+".db")
	st, err := os.Stat(dbPath)
	if err != nil || st.IsDir() {
		return ""
	}
	absPath, absErr := filepath.Abs(dbPath)
	if absErr == nil {
		dbPath = absPath
	}
	u := url.URL{Scheme: "file", Path: dbPath}
	dsn := u.String() + "?mode=ro&_pragma=busy_timeout(2000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return ""
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var tables int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'parent_references'`,
	).Scan(&tables); err != nil || tables == 0 {
		return ""
	}

	rows, err := db.QueryContext(ctx, `SELECT data FROM parent_references ORDER BY idx`)
	if err != nil {
		return ""
	}
	defer rows.Close()

	var parentCID string
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			continue
		}
		convID, ok := decodeAGYForkReference(data)
		if !ok || strings.EqualFold(convID, cid) {
			continue
		}
		parentCID = convID
	}
	if err := rows.Err(); err != nil || parentCID == "" {
		return ""
	}
	return "antigravity-cli:" + parentCID
}

func (p *AGYProvider) resolveForkParentCached(profileDir, cid string) string {
	return p.resolveForkParentCachedAt(profileDir, cid, time.Now())
}

// resolveForkParentCachedAt avoids reopening active WAL conversation DBs on
// every 2s poller tick:
//   - Once a non-empty parent AV session ID is found for a conversation ID, it
//     is immutable and served straight from memory without touching disk.
//   - Empty results are cached by (db, -wal) stat fingerprint and throttled to
//     agyForkDBMinRefresh, while a newly created db file (exists false -> true)
//     bypasses the throttle so brand-new /fork DBs are picked up immediately.
func (p *AGYProvider) resolveForkParentCachedAt(profileDir, cid string, now time.Time) string {
	cid = strings.TrimSpace(cid)
	if profileDir == "" || !isSafeCIDComponent(cid) {
		return ""
	}
	key := profileDir + "\x00" + cid

	p.forkMu.Lock()
	if e, ok := p.forkCache[key]; ok && e.parentAVID != "" {
		e.usedAt = now
		p.forkCache[key] = e
		p.forkMu.Unlock()
		return e.parentAVID
	}
	p.forkMu.Unlock()

	fp := agyForkSourcesFingerprint(profileDir, cid)

	p.forkMu.Lock()
	if e, ok := p.forkCache[key]; ok {
		if e.parentAVID != "" {
			e.usedAt = now
			p.forkCache[key] = e
			p.forkMu.Unlock()
			return e.parentAVID
		}
		unchanged := e.fp == fp
		dbChangeThrottled := e.fp.db.exists == fp.db.exists && now.Sub(e.resolvedAt) < agyForkDBMinRefresh
		if unchanged || dbChangeThrottled {
			e.usedAt = now
			p.forkCache[key] = e
			p.forkMu.Unlock()
			return e.parentAVID
		}
	}
	p.forkMu.Unlock()

	var parentAVID string
	if p.forkResolver != nil {
		parentAVID = p.forkResolver(profileDir, cid)
	} else if fp.db.exists {
		parentAVID = ResolveAGYForkParent(profileDir, cid)
	}

	p.forkMu.Lock()
	defer p.forkMu.Unlock()
	if p.forkCache == nil {
		p.forkCache = make(map[string]agyForkCacheEntry)
	}
	p.forkCache[key] = agyForkCacheEntry{
		fp:         fp,
		parentAVID: parentAVID,
		resolvedAt: now,
		usedAt:     now,
	}
	if len(p.forkCache) > agyForkCachePruneLen {
		for k, e := range p.forkCache {
			if now.Sub(e.usedAt) > agyForkCacheIdleTTL {
				delete(p.forkCache, k)
			}
		}
	}
	return parentAVID
}
