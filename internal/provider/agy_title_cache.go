package provider

import (
	"os"
	"path/filepath"
	"time"
)

// AGY title cache.
//
// The poller inspects every pane every 2 seconds. Without a cache, every live agy
// session whose title is not in its annotations .pbtxt opened, queried and closed
// <profile>/conversation_summaries.db on every tick. Opening a WAL database that
// no other process currently holds makes SQLite truncate and rebuild its 32 KiB
// -shm wal-index, which showed up as ~1 GB/10h of write_bytes (and half of that as
// cancelled_write_bytes) on a host with ~20 agy sessions.
//
// resolveTitleCached re-resolves only when one of the title sources changed
// (stat-only fingerprint of the .pbtxt, the db and its -wal). A .pbtxt change is
// picked up immediately (it is a cheap file read); a db/-wal change is re-queried
// at most once per agyTitleDBMinRefresh per conversation, because an active agy
// process appends to the -wal constantly.
const (
	agyTitleDBMinRefresh  = 10 * time.Second
	agyTitleCacheIdleTTL  = 10 * time.Minute
	agyTitleCachePruneLen = 256
)

type agyFileStamp struct {
	exists    bool
	size      int64
	mtimeNano int64
}

type agyTitleFingerprint struct {
	pbtxt agyFileStamp
	db    agyFileStamp
	wal   agyFileStamp
}

type agyTitleCacheEntry struct {
	fp            agyTitleFingerprint
	title         string
	fallbackTitle string
	resolvedAt    time.Time
	usedAt        time.Time
}

func statAGYFile(path string) agyFileStamp {
	fi, err := os.Stat(path)
	if err != nil {
		return agyFileStamp{}
	}
	return agyFileStamp{exists: true, size: fi.Size(), mtimeNano: fi.ModTime().UnixNano()}
}

func agyTitleSourcesFingerprint(profileDir, cid string) agyTitleFingerprint {
	dbPath := filepath.Join(profileDir, "conversation_summaries.db")
	return agyTitleFingerprint{
		pbtxt: statAGYFile(filepath.Join(profileDir, "annotations", cid+".pbtxt")),
		db:    statAGYFile(dbPath),
		wal:   statAGYFile(dbPath + "-wal"),
	}
}

func (p *AGYProvider) resolveTitleCached(profileDir, cid string) string {
	return p.resolveTitleCachedAt(profileDir, cid, time.Now())
}

func (p *AGYProvider) resolveTitleCachedAt(profileDir, cid string, now time.Time) string {
	title, fallback := p.resolveTitlePartsCachedAt(profileDir, cid, now)
	if title != "" {
		return title
	}
	return fallback
}

func (p *AGYProvider) resolveTitlePartsCached(profileDir, cid string) (title, fallbackTitle string) {
	return p.resolveTitlePartsCachedAt(profileDir, cid, time.Now())
}

func (p *AGYProvider) resolveTitlePartsCachedAt(profileDir, cid string, now time.Time) (title, fallbackTitle string) {
	if profileDir == "" || cid == "" {
		return "", ""
	}
	key := profileDir + "\x00" + cid
	fp := agyTitleSourcesFingerprint(profileDir, cid)

	p.titleMu.Lock()
	if e, ok := p.titleCache[key]; ok {
		unchanged := e.fp == fp
		dbOnlyChangeThrottled := e.fp.pbtxt == fp.pbtxt && now.Sub(e.resolvedAt) < agyTitleDBMinRefresh
		if unchanged || dbOnlyChangeThrottled {
			e.usedAt = now
			p.titleCache[key] = e
			p.titleMu.Unlock()
			return e.title, e.fallbackTitle
		}
	}
	p.titleMu.Unlock()

	switch {
	case p.titlePartsResolver != nil:
		title, fallbackTitle = p.titlePartsResolver(profileDir, cid)
	case p.titleResolver != nil:
		title = p.titleResolver(profileDir, cid)
	default:
		title, fallbackTitle = resolveAGYTitleParts(profileDir, cid)
	}

	p.titleMu.Lock()
	defer p.titleMu.Unlock()
	if p.titleCache == nil {
		p.titleCache = make(map[string]agyTitleCacheEntry)
	}
	p.titleCache[key] = agyTitleCacheEntry{
		fp:            fp,
		title:         title,
		fallbackTitle: fallbackTitle,
		resolvedAt:    now,
		usedAt:        now,
	}
	if len(p.titleCache) > agyTitleCachePruneLen {
		for k, e := range p.titleCache {
			if now.Sub(e.usedAt) > agyTitleCacheIdleTTL {
				delete(p.titleCache, k)
			}
		}
	}
	return title, fallbackTitle
}
