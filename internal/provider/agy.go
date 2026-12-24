package provider

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/whr-pc/agentmux/internal/tmux"
	_ "modernc.org/sqlite"
)

var AGYColors = []string{
	"#1565C0", // agy (acc1)
	"#E65100", // agy2 (acc2)
	"#8E24AA", // agy3 (acc3)
	"#00838F", // agy4 (acc4)
	"#C62828", // acc5
	"#2E7D32", // acc6
	"#4E342E", // acc7
}

var (
	agyCmdRe           = regexp.MustCompile(`^agy(\d*)$`)
	accDirRe           = regexp.MustCompile(`^acc(\d+)$`)
	accPathRe          = regexp.MustCompile(`(^|.*/)agy-profiles/(acc(\d+))(?:/|$)`)
	presenceLockRe     = regexp.MustCompile(`/presence/([0-9a-zA-Z_-]+)\.lock$`)
	titleConvRe        = regexp.MustCompile(`--conversation=([0-9a-fA-F-]{8,})`)
	pbtxtTitleRe       = regexp.MustCompile(`title:"((?:[^"\\]|\\.)*)"`)
	procMaxDepth       = 4
	procMaxVisitedPIDs = 64
)

type AGYOptions struct {
	MainDir     string
	ProfilesDir string
	BinDir      string
	ProcRoot    string // defaults to "/proc"
}

type AGYProvider struct {
	mainDir     string
	profilesDir string
	binDir      string
	procRoot    string
	profiles    []Profile

	titleMu    sync.Mutex
	titleCache map[string]agyTitleCacheEntry
	// titleResolver and titlePartsResolver override title resolution (tests only).
	titleResolver      func(profileDir, cid string) string
	titlePartsResolver func(profileDir, cid string) (string, string)

	forkMu    sync.Mutex
	forkCache map[string]agyForkCacheEntry
	// forkResolver overrides ResolveAGYForkParent (tests only).
	forkResolver func(profileDir, cid string) string
}

func NewAGYProvider(opts AGYOptions) *AGYProvider {
	home, _ := os.UserHomeDir()
	if opts.MainDir == "" && home != "" {
		opts.MainDir = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	if opts.ProfilesDir == "" && home != "" {
		opts.ProfilesDir = filepath.Join(home, ".local", "share", "agy-profiles")
	}
	if opts.BinDir == "" && home != "" {
		opts.BinDir = filepath.Join(home, ".local", "bin")
	}
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}

	p := &AGYProvider{
		mainDir:     cleanOrEmpty(opts.MainDir),
		profilesDir: cleanOrEmpty(opts.ProfilesDir),
		binDir:      cleanOrEmpty(opts.BinDir),
		procRoot:    cleanOrEmpty(opts.ProcRoot),
	}
	p.profiles = p.discoverProfiles()
	return p
}

func cleanOrEmpty(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return filepath.Clean(s)
}

func accNumToProfileID(n int) string {
	if n < 1 {
		return ""
	}
	if n == 1 {
		return "agy"
	}
	return fmt.Sprintf("agy%d", n)
}

func pathRelWithin(baseDir, targetPath string) (string, bool) {
	if baseDir == "" || targetPath == "" {
		return "", false
	}
	rel, err := filepath.Rel(baseDir, targetPath)
	if err != nil {
		return "", false
	}
	if rel == "." {
		return ".", true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func relWithinDir(baseDir, targetPath string) (string, bool) {
	if baseDir == "" || targetPath == "" {
		return "", false
	}
	cleanBase := filepath.Clean(baseDir)
	cleanTarget := filepath.Clean(targetPath)
	if rel, ok := pathRelWithin(cleanBase, cleanTarget); ok {
		return rel, true
	}
	evalBase, errBase := filepath.EvalSymlinks(cleanBase)
	if errBase == nil && evalBase != "" && evalBase != cleanBase {
		if rel, ok := pathRelWithin(evalBase, cleanTarget); ok {
			return rel, true
		}
	}
	if evalTarget, errTarget := filepath.EvalSymlinks(cleanTarget); errTarget == nil && evalTarget != "" && evalTarget != cleanTarget {
		if rel, ok := pathRelWithin(cleanBase, evalTarget); ok {
			return rel, true
		}
		if errBase == nil && evalBase != "" && evalBase != cleanBase {
			if rel, ok := pathRelWithin(evalBase, evalTarget); ok {
				return rel, true
			}
		}
	}
	return "", false
}

func (p *AGYProvider) Type() string { return "agy" }

func (p *AGYProvider) Profiles() []Profile {
	return append([]Profile(nil), p.profiles...)
}

func (p *AGYProvider) discoverProfiles() []Profile {
	profiles := []Profile{
		{
			ID:        "agy",
			Label:     "agy",
			AgentType: "agy",
			Color:     AGYColors[0],
			DataDir:   p.mainDir,
			Binary:    filepath.Join(p.binDir, "agy"),
		},
	}

	if p.profilesDir == "" {
		return profiles
	}
	entries, err := os.ReadDir(p.profilesDir)
	if err != nil {
		return profiles
	}

	type accEntry struct {
		num int
		dir string
	}
	var found []accEntry
	for _, entry := range entries {
		entryPath := filepath.Join(p.profilesDir, entry.Name())
		isDir := entry.IsDir()
		if !isDir && entry.Type()&os.ModeSymlink != 0 {
			if st, err := os.Stat(entryPath); err == nil && st.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		m := accDirRe.FindStringSubmatch(entry.Name())
		if len(m) != 2 {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n < 2 {
			continue
		}
		binPath := filepath.Join(p.binDir, fmt.Sprintf("agy%d", n))
		if st, err := os.Stat(binPath); err != nil || st.IsDir() {
			continue
		}
		found = append(found, accEntry{
			num: n,
			dir: entryPath,
		})
	}

	sort.Slice(found, func(i, j int) bool { return found[i].num < found[j].num })
	for _, item := range found {
		id := accNumToProfileID(item.num)
		color := AGYColors[(item.num-1)%len(AGYColors)]
		profiles = append(profiles, Profile{
			ID:        id,
			Label:     id,
			AgentType: "agy",
			Color:     color,
			DataDir:   filepath.Clean(item.dir),
			Binary:    filepath.Join(p.binDir, id),
		})
	}
	return profiles
}

func (p *AGYProvider) procRootDir() string { return p.procRoot }

func (p *AGYProvider) MatchCommand(paneCmd string, panePID int) bool {
	return p.matchCommandIn(newProcView(p.procRoot), paneCmd, panePID)
}

func (p *AGYProvider) matchCommandIn(v *procView, paneCmd string, panePID int) bool {
	if agyCmdRe.MatchString(strings.TrimSpace(paneCmd)) {
		return true
	}
	if panePID <= 0 {
		return false
	}
	for _, pid := range v.Descendants(panePID) {
		if agent, _ := p.classifyProcIn(v, pid); agent {
			return true
		}
	}
	return false
}

func (p *AGYProvider) classifyProcIn(v *procView, pid int) (agent, helper bool) {
	if agyCmdRe.MatchString(v.Comm(pid)) {
		return true, false
	}
	args := v.Cmdline(pid)
	return len(args) > 0 && agyCmdRe.MatchString(filepath.Base(args[0])), false
}

func (p *AGYProvider) InspectPane(paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	return p.inspectPaneIn(newProcView(p.procRoot), paneCmd, panePID, paneTitle)
}

func (p *AGYProvider) inspectPaneIn(v *procView, paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	det := &DetectedSession{
		AgentType: "agy",
	}

	var matchedProfile *Profile
	var rawCID string

	if m := agyCmdRe.FindStringSubmatch(strings.TrimSpace(paneCmd)); len(m) == 2 {
		if m[1] == "" || m[1] == "1" {
			matchedProfile = p.profileByID("agy")
		} else {
			matchedProfile = p.profileByID("agy" + m[1])
		}
	}

	if panePID > 0 {
		pids := v.Descendants(panePID)
		for _, pid := range pids {
			args := v.Cmdline(pid)
			if len(args) > 0 {
				if appDir := extractAppDataDir(args); appDir != "" {
					resolvedDir := p.resolveAppDataDir(appDir)
					if prof := p.profileByDataDir(resolvedDir); prof != nil {
						matchedProfile = prof
					}
				}
				if matchedProfile == nil {
					base := filepath.Base(args[0])
					if m := agyCmdRe.FindStringSubmatch(base); len(m) == 2 {
						id := "agy"
						if m[1] != "" && m[1] != "1" {
							id = "agy" + m[1]
						}
						if prof := p.profileByID(id); prof != nil {
							matchedProfile = prof
						}
					}
				}
			}

			if rawCID == "" {
				cid, lockProfileDir, lock := p.inspectProcPresenceFD(pid)
				if cid != "" {
					rawCID = cid
					// R3-M-23: the descriptor still pointing at this lock validates a
					// cached detection (one readlink instead of the whole fd table).
					det.fp = &detectionFingerprint{procRoot: p.procRoot, pid: pid, links: []linkStamp{lock}, followsConversation: true}
				}
				if lockProfileDir != "" {
					if prof := p.profileByDataDir(lockProfileDir); prof != nil {
						matchedProfile = prof
					}
				}
			}
		}
	}

	if rawCID == "" && paneTitle != "" {
		if m := titleConvRe.FindStringSubmatch(paneTitle); len(m) == 2 {
			rawCID = m[1]
		}
	}

	if matchedProfile == nil {
		matchedProfile = p.profileByID("agy")
	}
	det.Profile = matchedProfile

	if rawCID != "" {
		det.RawCID = rawCID
		det.AVSessionID = "antigravity-cli:" + rawCID
		if matchedProfile != nil {
			profileDir := matchedProfile.DataDir
			det.SourceDir = cleanOrEmpty(profileDir)
			det.retitle = func() (string, string) { return p.resolveTitlePartsCached(profileDir, rawCID) }
			det.Title, det.FallbackTitle = det.retitle()
			det.resolveParent = func() string { return p.resolveForkParentCached(profileDir, rawCID) }
			det.ParentAVSessionID = det.resolveParent()
		}
	}

	return det, nil
}

func (p *AGYProvider) profileByID(id string) *Profile {
	for i := range p.profiles {
		if p.profiles[i].ID == id {
			cp := p.profiles[i]
			return &cp
		}
	}
	return nil
}

func (p *AGYProvider) profileByDataDir(dir string) *Profile {
	return p.matchProfileByPath(dir)
}

func (p *AGYProvider) matchProfileByPath(rawPath string) *Profile {
	clean := cleanOrEmpty(rawPath)
	if clean == "" {
		return nil
	}

	var bestProf *Profile
	bestLen := -1
	for i := range p.profiles {
		dir := cleanOrEmpty(p.profiles[i].DataDir)
		if dir == "" {
			continue
		}
		if _, ok := relWithinDir(dir, clean); ok {
			if len(dir) > bestLen {
				cp := p.profiles[i]
				bestProf = &cp
				bestLen = len(dir)
			}
		}
	}
	if bestProf != nil {
		return bestProf
	}

	if p.profilesDir != "" {
		if rel, ok := relWithinDir(p.profilesDir, clean); ok && rel != "." {
			firstSeg := strings.Split(filepath.ToSlash(rel), "/")[0]
			if m := accDirRe.FindStringSubmatch(firstSeg); len(m) == 2 {
				if n, err := strconv.Atoi(m[1]); err == nil && n >= 1 {
					accDir := filepath.Clean(filepath.Join(p.profilesDir, firstSeg))
					return p.profileForAccNumber(n, accDir)
				}
			}
		}
	}

	if m := accPathRe.FindStringSubmatch(filepath.ToSlash(clean)); len(m) == 4 {
		if n, err := strconv.Atoi(m[3]); err == nil && n >= 1 {
			accDir := filepath.Clean(filepath.FromSlash(m[1] + "agy-profiles/" + m[2]))
			return p.profileForAccNumber(n, accDir)
		}
	}
	return nil
}

func isSafeCIDComponent(rawCID string) bool {
	if rawCID == "" || rawCID == "." || rawCID == ".." {
		return false
	}
	if strings.ContainsAny(rawCID, "/\\\x00") || strings.Contains(rawCID, "..") {
		return false
	}
	return filepath.Base(rawCID) == rawCID
}

func (p *AGYProvider) candidateProfilesForCIDScan() []Profile {
	candidates := make([]Profile, 0, len(p.profiles)+4)
	seenDirs := make(map[string]struct{}, len(p.profiles)+4)
	seenIDs := make(map[string]struct{}, len(p.profiles)+4)

	for _, prof := range p.profiles {
		dir := cleanOrEmpty(prof.DataDir)
		if dir == "" {
			continue
		}
		cp := prof
		cp.DataDir = dir
		candidates = append(candidates, cp)
		seenDirs[dir] = struct{}{}
		seenIDs[cp.ID] = struct{}{}
	}

	if p.profilesDir == "" {
		return candidates
	}
	entries, err := os.ReadDir(p.profilesDir)
	if err != nil {
		return candidates
	}
	type extraAcc struct {
		num int
		dir string
	}
	var extras []extraAcc
	for _, entry := range entries {
		entryPath := filepath.Join(p.profilesDir, entry.Name())
		isDir := entry.IsDir()
		if !isDir && entry.Type()&os.ModeSymlink != 0 {
			if st, err := os.Stat(entryPath); err == nil && st.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		m := accDirRe.FindStringSubmatch(entry.Name())
		if len(m) != 2 {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n < 1 {
			continue
		}
		cleanDir := filepath.Clean(entryPath)
		if _, exists := seenDirs[cleanDir]; exists {
			continue
		}
		extras = append(extras, extraAcc{num: n, dir: cleanDir})
	}
	sort.Slice(extras, func(i, j int) bool { return extras[i].num < extras[j].num })
	for _, item := range extras {
		id := accNumToProfileID(item.num)
		if id == "" {
			continue
		}
		if _, exists := seenIDs[id]; exists && item.num > 1 {
			continue
		}
		prof := p.profileForAccNumber(item.num, item.dir)
		if prof == nil {
			continue
		}
		seenDirs[item.dir] = struct{}{}
		seenIDs[prof.ID] = struct{}{}
		candidates = append(candidates, *prof)
	}
	return candidates
}

// ResolveProfileByCID locates the AGY profile that owns rawCID on local disk.
// Tier 1 checks <profileDir>/conversations/<rawCID>.db (authoritative SQLite store).
// Tier 2 falls back to <profileDir>/annotations/<rawCID>.pbtxt or <profileDir>/brain/<rawCID>.
// When multiple profiles match in the same tier, the most recently modified file wins.
func (p *AGYProvider) ResolveProfileByCID(rawCID string) *Profile {
	cid := strings.TrimSpace(rawCID)
	if !isSafeCIDComponent(cid) {
		return nil
	}

	candidates := p.candidateProfilesForCIDScan()
	if len(candidates) == 0 {
		return nil
	}

	// Tier 1: authoritative conversations/<cid>.db
	var bestDB *Profile
	var bestDBMod time.Time
	for i := range candidates {
		dbPath := filepath.Join(candidates[i].DataDir, "conversations", cid+".db")
		st, err := os.Stat(dbPath)
		if err != nil || st.IsDir() {
			continue
		}
		if bestDB == nil || st.ModTime().After(bestDBMod) {
			cp := candidates[i]
			bestDB = &cp
			bestDBMod = st.ModTime()
		}
	}
	if bestDB != nil {
		return bestDB
	}

	// Tier 2 fallback: annotations/<cid>.pbtxt or brain/<cid>
	var bestFallback *Profile
	var bestFallbackMod time.Time
	for i := range candidates {
		var matched bool
		var mod time.Time

		pbtxtPath := filepath.Join(candidates[i].DataDir, "annotations", cid+".pbtxt")
		if st, err := os.Stat(pbtxtPath); err == nil && !st.IsDir() {
			matched = true
			mod = st.ModTime()
		}
		brainPath := filepath.Join(candidates[i].DataDir, "brain", cid)
		if st, err := os.Stat(brainPath); err == nil && st.IsDir() {
			if !matched || st.ModTime().After(mod) {
				matched = true
				mod = st.ModTime()
			}
		}
		if matched && (bestFallback == nil || mod.After(bestFallbackMod)) {
			cp := candidates[i]
			bestFallback = &cp
			bestFallbackMod = mod
		}
	}
	return bestFallback
}

func (p *AGYProvider) profileForAccNumber(n int, accDir string) *Profile {
	id := accNumToProfileID(n)
	if id == "" {
		return nil
	}
	if prof := p.profileByID(id); prof != nil {
		if n == 1 && accDir != "" && filepath.Clean(accDir) != filepath.Clean(prof.DataDir) {
			prof.DataDir = filepath.Clean(accDir)
		}
		return prof
	}
	return &Profile{
		ID:        id,
		Label:     id,
		AgentType: "agy",
		Color:     AGYColors[(n-1)%len(AGYColors)],
		DataDir:   filepath.Clean(accDir),
		Binary:    filepath.Join(p.binDir, id),
	}
}

func (p *AGYProvider) resolveAppDataDir(val string) string {
	if val == "" {
		return ""
	}
	if strings.HasPrefix(val, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Clean(filepath.Join(home, val[2:]))
		}
	}
	if filepath.IsAbs(val) {
		return filepath.Clean(val)
	}
	// Relative --app_data_dir in agy is relative to ~/.gemini/ (parent of mainDir)
	base := filepath.Dir(p.mainDir)
	return filepath.Clean(filepath.Join(base, val))
}

func (p *AGYProvider) inspectProcPresenceFD(pid int) (cid string, profileDir string, lock linkStamp) {
	fdDir := filepath.Join(p.procRoot, strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return "", "", linkStamp{}
	}
	for _, entry := range entries {
		fdPath := filepath.Join(fdDir, entry.Name())
		target, err := os.Readlink(fdPath)
		if err != nil {
			continue
		}
		slash := filepath.ToSlash(target)
		if m := presenceLockRe.FindStringSubmatch(slash); len(m) == 2 {
			cid = m[1]
			// <profileDir>/presence/<cid>.lock -> Go up 2 dirs
			profileDir = filepath.Clean(filepath.Dir(filepath.Dir(target)))
			return cid, profileDir, linkStamp{path: fdPath, target: target}
		}
	}
	return "", "", linkStamp{}
}

func extractAppDataDir(args []string) string {
	flags := []string{
		"--app_data_dir", "-app_data_dir",
		"--app-data-dir", "-app-data-dir",
		"--gemini_dir", "-gemini_dir",
		"--gemini-dir", "-gemini-dir",
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		for _, fl := range flags {
			if arg == fl && i+1 < len(args) {
				return args[i+1]
			}
			if strings.HasPrefix(arg, fl+"=") {
				return strings.TrimPrefix(arg, fl+"=")
			}
		}
	}
	return ""
}

func collectDescendantPIDs(childrenOf func(pid int) []int, rootPID int, maxDepth, maxVisited int) []int {
	if rootPID <= 0 {
		return nil
	}
	type item struct {
		pid   int
		depth int
	}
	visited := make(map[int]struct{}, maxVisited)
	visited[rootPID] = struct{}{}
	queue := []item{{pid: rootPID, depth: 0}}
	var result []int

	for len(queue) > 0 && len(result) < maxVisited {
		cur := queue[0]
		queue = queue[1:]
		result = append(result, cur.pid)

		if cur.depth >= maxDepth {
			continue
		}
		children := childrenOf(cur.pid)
		for _, child := range children {
			if _, seen := visited[child]; seen {
				continue
			}
			if len(visited) >= maxVisited {
				break
			}
			visited[child] = struct{}{}
			queue = append(queue, item{pid: child, depth: cur.depth + 1})
		}
	}
	return result
}

func readProcChildren(procRoot string, pid int) []int {
	taskDir := filepath.Join(procRoot, strconv.Itoa(pid), "task")
	tids, err := os.ReadDir(taskDir)
	if err != nil {
		return nil
	}
	var out []int
	for _, tid := range tids {
		data, err := readSmallProcFile(filepath.Join(taskDir, tid.Name(), "children"))
		if err != nil {
			continue
		}
		for _, tok := range strings.Fields(string(data)) {
			if cpid, err := strconv.Atoi(tok); err == nil && cpid > 0 {
				out = append(out, cpid)
			}
		}
	}
	return out
}

func readProcComm(procRoot string, pid int) string {
	data, err := readSmallProcFile(filepath.Join(procRoot, strconv.Itoa(pid), "comm"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func readProcCmdline(procRoot string, pid int) []string {
	data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil || len(data) == 0 {
		return nil
	}
	parts := bytes.Split(bytes.TrimRight(data, "\x00"), []byte{0})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if len(p) > 0 {
			out = append(out, string(p))
		}
	}
	return out
}

// resolveAGYTitleParts separates an AGY conversation's explicit title from its
// low-priority preview fallback:
// 1. <profileDir>/annotations/<cid>.pbtxt -> (title, "")
// 2. <profileDir>/conversation_summaries.db (opened read-only WITHOUT immutable=1)
//    -> (title, preview)
func resolveAGYTitleParts(profileDir, cid string) (title, preview string) {
	if profileDir == "" || cid == "" || !isSafeCIDComponent(cid) {
		return "", ""
	}
	pbtxtPath := filepath.Join(profileDir, "annotations", cid+".pbtxt")
	if data, err := os.ReadFile(pbtxtPath); err == nil {
		if m := pbtxtTitleRe.FindSubmatch(data); len(m) == 2 {
			if t := unescapePbtxtString(string(m[1])); t != "" {
				return t, ""
			}
		}
	}

	dbPath := filepath.Join(profileDir, "conversation_summaries.db")
	if _, err := os.Stat(dbPath); err == nil {
		absPath, absErr := filepath.Abs(dbPath)
		if absErr == nil {
			dbPath = absPath
		}
		u := url.URL{Scheme: "file", Path: dbPath}
		dsn := u.String() + "?mode=ro&_pragma=busy_timeout(2000)"
		db, err := sql.Open("sqlite", dsn)
		if err == nil {
			defer db.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			var dbTitle, dbPreview sql.NullString
			err := db.QueryRowContext(ctx,
				`SELECT title, preview FROM conversation_summaries WHERE conversation_id = ? LIMIT 1`,
				cid,
			).Scan(&dbTitle, &dbPreview)
			if err == nil {
				return strings.TrimSpace(dbTitle.String), strings.TrimSpace(dbPreview.String)
			}
		}
	}

	return "", ""
}

// ResolveAGYTitle resolves a conversation title from:
// 1. <profileDir>/annotations/<cid>.pbtxt
// 2. <profileDir>/conversation_summaries.db (opened read-only WITHOUT immutable=1)
// When explicit title is empty, it falls back to conversation_summaries.preview.
func ResolveAGYTitle(profileDir, cid string) string {
	title, preview := resolveAGYTitleParts(profileDir, cid)
	if title != "" {
		return title
	}
	return preview
}

func unescapePbtxtString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return strings.TrimSpace(b.String())
}

func (p *AGYProvider) BuildLaunchPlan(req LaunchRequest) (LaunchPlan, error) {
	reqProfileID := strings.TrimSpace(req.ProfileID)
	prof := p.profileByID(reqProfileID)
	if prof == nil && reqProfileID != "" {
		if m := agyCmdRe.FindStringSubmatch(reqProfileID); len(m) == 2 && m[1] != "" && m[1] != "1" {
			binPath := filepath.Join(p.binDir, reqProfileID)
			if st, err := os.Stat(binPath); err == nil && !st.IsDir() {
				prof = &Profile{ID: reqProfileID, Label: reqProfileID, AgentType: "agy", Binary: binPath}
			}
		}
	}
	if prof == nil {
		prof = p.profileByID("agy")
	}
	bin := "agy"
	if prof != nil && prof.Binary != "" {
		bin = prof.Binary
	}

	if req.ResumeCID != "" {
		inner := tmux.ShellQuote(bin) + " --resume " + tmux.ShellQuote(req.ResumeCID)
		if req.Mode == "shell" {
			return LaunchPlan{
				ShellCommand: "",
				PrefillText:  inner,
			}, nil
		}
		return LaunchPlan{
			ShellCommand: WrapResilientShell(inner),
		}, nil
	}

	if req.Mode == "shell" {
		plan := LaunchPlan{ShellCommand: ""}
		text := req.PrefillText
		if text == "" {
			text = req.InitialPrompt
		}
		if text != "" {
			plan.PrefillText = tmux.ShellQuote(bin) + " -i " + tmux.ShellQuote(text)
		}
		return plan, nil
	}

	// Direct mode (default)
	inner := tmux.ShellQuote(bin)
	if req.InitialPrompt != "" {
		inner = tmux.ShellQuote(bin) + " -i " + tmux.ShellQuote(req.InitialPrompt)
	}
	plan := LaunchPlan{
		ShellCommand: WrapResilientShell(inner),
	}
	if req.InitialPrompt == "" && req.PrefillText != "" {
		plan.PrefillText = req.PrefillText
	}
	return plan, nil
}

func (p *AGYProvider) ParseHook(payload []byte) (*HookSignal, error) {
	if len(bytes.TrimSpace(payload)) == 0 {
		return nil, errors.New("empty agy hook payload")
	}
	var raw struct {
		HookEventName         string   `json:"hookEventName"`
		HookEventNameSnake    string   `json:"hook_event_name"`
		ConversationID        string   `json:"conversationId"`
		SessionID             string   `json:"session_id"`
		CWD                   string   `json:"cwd"`
		WorkspacePaths        []string `json:"workspacePaths"`
		TranscriptPath        string   `json:"transcriptPath"`
		ArtifactDirectoryPath string   `json:"artifactDirectoryPath"`
		TerminationReason     string   `json:"terminationReason"`
		Error                 any      `json:"error"`
		LastUserInput         string   `json:"lastUserInput"`
		FullyIdle             *bool    `json:"fullyIdle"`
		FullyIdleSnake        *bool    `json:"fully_idle"`
		ToolCall              *struct {
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("parse agy hook payload: %w", err)
	}

	rawEvent := firstNonEmpty(raw.HookEventName, raw.HookEventNameSnake)
	normEvent := normalizeAGYHookEvent(rawEvent)
	if normEvent == "" {
		return nil, fmt.Errorf("unknown agy hook event %q", rawEvent)
	}

	cid := firstNonEmpty(raw.ConversationID, raw.SessionID)
	avID := ""
	if cid != "" {
		avID = "antigravity-cli:" + cid
	}

	cwd := raw.CWD
	if cwd == "" && len(raw.WorkspacePaths) > 0 {
		cwd = raw.WorkspacePaths[0]
	}

	profileID := ""
	for _, pathHint := range []string{raw.TranscriptPath, raw.ArtifactDirectoryPath} {
		if prof := p.matchProfileByPath(pathHint); prof != nil {
			profileID = prof.ID
			break
		}
	}

	sig := &HookSignal{
		AgentType:   "agy",
		RawCID:      cid,
		AVSessionID: avID,
		ProfileID:   profileID,
		EventName:   normEvent,
		CWD:         cwd,
	}

	if raw.ToolCall != nil {
		sig.ToolName = raw.ToolCall.Name
		if normEvent == "pre_tool" && isAGYWaitingTool(raw.ToolCall.Name) {
			sig.WaitingHint = true
			sig.Detail = extractToolDetail(raw.ToolCall.Name, raw.ToolCall.Args)
		}
	}

	if normEvent == "stop" {
		if strings.EqualFold(raw.TerminationReason, "USER_CANCELED") {
			sig.Canceled = true
		}
		errStr := extractErrorText(raw.Error)
		if strings.EqualFold(raw.TerminationReason, "ERROR") || errStr != "" {
			if errStr == "" {
				errStr = "Stopped with error"
			}
			sig.ErrorText = errStr
			sig.WaitingHint = true
			sig.Detail = errStr
		}
		if (raw.FullyIdle != nil && !*raw.FullyIdle) || (raw.FullyIdleSnake != nil && !*raw.FullyIdleSnake) {
			sig.NotFullyIdle = true
		}
	}

	return sig, nil
}

func normalizeAGYHookEvent(ev string) string {
	switch ev {
	case "SessionStart", "session_start":
		return "session_start"
	case "PreInvocation", "pre_invocation":
		return "pre_invocation"
	case "PreToolUse", "pre_tool":
		return "pre_tool"
	case "PostToolUse", "post_tool":
		return "post_tool"
	case "PostInvocation", "post_invocation":
		return "post_invocation"
	case "Stop", "stop":
		return "stop"
	default:
		return ""
	}
}

func isAGYWaitingTool(name string) bool {
	switch name {
	case "ask_question", "AskUserQuestion", "ExitPlanMode":
		return true
	default:
		return false
	}
}

func extractToolDetail(toolName string, args map[string]any) string {
	for _, key := range []string{"question", "prompt", "message", "title", "plan"} {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	if qs, ok := args["questions"].([]any); ok && len(qs) > 0 {
		if first, ok := qs[0].(map[string]any); ok {
			if q, ok := first["question"].(string); ok && strings.TrimSpace(q) != "" {
				return strings.TrimSpace(q)
			}
		}
	}
	return toolName
}

func extractErrorText(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case map[string]any:
		for _, k := range []string{"message", "error", "detail"} {
			if s, ok := t[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		b, err := json.Marshal(t)
		if err == nil {
			return string(b)
		}
	}
	return fmt.Sprintf("%v", v)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
