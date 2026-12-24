package provider

import (
	"math/rand/v2"
	"os"
	"strings"
	"time"
	"unicode"
)

// R3-M-23: the poller inspected every tmux pane from scratch on every 2 s tick: the
// whole process tree under the pane (task/*/children of every thread, comm, cmdline,
// exe of every descendant), AGY's fd table, Claude's environ / cwd / stat /
// sessions/<pid>.json. On a host with ~55 panes that was ~2,300 file operations per
// tick (~920 read syscalls/s) although a pane's agent rarely changes.
//
// Registry.InspectPaneCached keeps each pane's detection for paneDetectionTTL plus a
// random jitter (so the panes' refreshes spread over the ticks instead of all landing
// on one), keyed by everything tmux reports about the pane: pane id, pid, current
// command and title (minus a leading spinner glyph). Within that time a detection is
// re-checked only through its fingerprint, the few files whose change means the
// agent switched conversation: Claude's /proc/<pid>/stat start time and
// sessions/<pid>.json, AGY's presence-lock fd. Titles are re-resolved on every hit
// from the agent's own (cached) title sources, so renames show up as before.
//
// Re-inspecting every pane each 10-15 s was still more than half of the poller's read
// syscalls. A detection whose fingerprint follows the conversation is therefore kept
// for paneDetectionLongTTL; the TTL then only bounds how long a change outside the
// fingerprint (e.g. another agent started inside the pane's agent) can go unnoticed.
const (
	paneDetectionTTL           = 10 * time.Second
	paneDetectionTTLJitter     = 5 * time.Second
	paneDetectionLongTTL       = 60 * time.Second
	paneDetectionLongTTLJitter = 15 * time.Second
	// paneDetectionIdleTTL drops entries of panes nobody asked about for this long.
	paneDetectionIdleTTL = 2 * time.Minute
)

// detectionFingerprint lists cheap checks that must still hold for a cached
// detection to be reused.
type detectionFingerprint struct {
	procRoot string
	pid      int
	// startTime is field 22 of /proc/<pid>/stat at inspection time ("" = not checked).
	startTime string
	files     []fileStamp
	links     []linkStamp
	// followsConversation: the conversation ID was read from what the fingerprint checks,
	// so switching conversation invalidates it at once. Unset when the ID was inferred
	// from anything else (command line, working directory, title, newest transcript):
	// only a new inspection notices a switch then.
	followsConversation bool
}

// ttl is how long a detection with this fingerprint may be reused.
func (fp *detectionFingerprint) ttl() time.Duration {
	if fp != nil && fp.followsConversation {
		return paneDetectionLongTTL + rand.N(paneDetectionLongTTLJitter)
	}
	return paneDetectionTTL + rand.N(paneDetectionTTLJitter)
}

type fileStamp struct {
	path      string
	exists    bool
	size      int64
	mtimeNano int64
}

type linkStamp struct {
	path   string
	target string
}

func stampFile(path string) fileStamp {
	st, err := os.Stat(path)
	if err != nil {
		return fileStamp{path: path}
	}
	return fileStamp{path: path, exists: true, size: st.Size(), mtimeNano: st.ModTime().UnixNano()}
}

func (fp *detectionFingerprint) valid() bool {
	if fp == nil {
		return true
	}
	if fp.startTime != "" {
		if st, ok := readProcStatStartTime(fp.procRoot, fp.pid); !ok || st != fp.startTime {
			return false
		}
	}
	for _, f := range fp.files {
		if stampFile(f.path) != f {
			return false
		}
	}
	for _, l := range fp.links {
		if target, err := os.Readlink(l.path); err != nil || target != l.target {
			return false
		}
	}
	return true
}

type paneCacheEntry struct {
	cmd     string
	pid     int
	title   string
	det     *DetectedSession
	expires time.Time
	usedAt  time.Time
}

// paneTitleKey is the part of a pane title that can change what a provider detects:
// agent TUIs animate a spinner glyph in front of the title while they work.
func paneTitleKey(title string) string {
	return strings.TrimLeftFunc(title, func(r rune) bool { return isClaudeSpinnerGlyph(r) || unicode.IsSpace(r) })
}

// cacheableDetection reports whether det may be reused: only agent detections that
// found their conversation and carry a fingerprint to re-check it. Shells and other
// commands are inspected on every call (cheap for an idle shell), so an agent started
// under a wrapper whose name tmux keeps reporting is still picked up on the next
// tick. An agent pane detected without its conversation ID is usually an agent
// starting up or a session file being rewritten, and tree's transient-miss bridge
// needs the fresh answer (R2-M-05).
func cacheableDetection(det *DetectedSession) bool {
	return det != nil && det.AVSessionID != "" && det.fp != nil
}

// detectionCopy returns a copy of d for a caller, with the title (and missing
// local parent ID) re-resolved when retitle is set (a cached detection being reused).
func (d *DetectedSession) detectionCopy(retitle bool) *DetectedSession {
	cp := *d
	if d.Profile != nil {
		prof := *d.Profile
		cp.Profile = &prof
	}
	if retitle {
		if d.retitle != nil {
			cp.Title, cp.FallbackTitle = d.retitle()
		}
		if cp.ParentAVSessionID == "" && d.resolveParent != nil {
			cp.ParentAVSessionID = d.resolveParent()
		}
	}
	return &cp
}

func (r *Registry) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

// InspectPaneCached is InspectPane for the tmux pane paneID, reusing the pane's recent
// detection while its pid, command, title and fingerprint are unchanged (R3-M-23). Use
// it on paths that inspect every pane periodically (poller, tree builds); one-off
// lookups keep calling InspectPane.
func (r *Registry) InspectPaneCached(paneID, paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	if paneID == "" {
		return r.InspectPane(paneCmd, panePID, paneTitle)
	}
	now := r.now()
	titleKey := paneTitleKey(paneTitle)

	r.paneMu.Lock()
	e, ok := r.paneCache[paneID]
	r.paneMu.Unlock()
	if ok && e.cmd == paneCmd && e.pid == panePID && e.title == titleKey && now.Before(e.expires) && e.det.fp.valid() {
		r.paneMu.Lock()
		if cur, still := r.paneCache[paneID]; still && cur.det == e.det {
			cur.usedAt = now
			r.paneCache[paneID] = cur
		}
		r.paneMu.Unlock()
		return e.det.detectionCopy(true), nil
	}

	det, err := r.InspectPane(paneCmd, panePID, paneTitle)

	r.paneMu.Lock()
	defer r.paneMu.Unlock()
	if r.paneCache == nil {
		r.paneCache = make(map[string]paneCacheEntry)
	}
	if err == nil && cacheableDetection(det) {
		r.paneCache[paneID] = paneCacheEntry{
			cmd:     paneCmd,
			pid:     panePID,
			title:   titleKey,
			det:     det,
			expires: now.Add(det.fp.ttl()),
			usedAt:  now,
		}
	} else {
		delete(r.paneCache, paneID)
	}
	if now.Sub(r.paneSweptAt) >= paneDetectionIdleTTL {
		r.paneSweptAt = now
		for id, ent := range r.paneCache {
			if now.Sub(ent.usedAt) >= paneDetectionIdleTTL {
				delete(r.paneCache, id)
			}
		}
	}
	if det == nil {
		return det, err
	}
	return det.detectionCopy(false), err
}

// invalidatePaneCache forgets every cached pane detection.
func (r *Registry) invalidatePaneCache() {
	r.paneMu.Lock()
	r.paneCache = nil
	r.paneMu.Unlock()
}
