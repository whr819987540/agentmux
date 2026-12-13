package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

type ProjectInfo struct {
	Name         string `json:"name"`
	Host         string `json:"host,omitempty"`
	Path         string `json:"path"`
	ExpandedPath string `json:"expanded_path"`
	Worktrees    string `json:"worktrees,omitempty"`
	Color        string `json:"color,omitempty"`
	Source       string `json:"source,omitempty"` // "registered" | "discovered"
}

type fileFingerprint struct {
	exists  bool
	modTime time.Time
	size    int64
	mode    os.FileMode
}

func statFingerprint(path string) fileFingerprint {
	if path == "" {
		return fileFingerprint{}
	}
	st, err := os.Stat(path)
	if err != nil {
		return fileFingerprint{exists: false}
	}
	return fileFingerprint{
		exists:  true,
		modTime: st.ModTime(),
		size:    st.Size(),
		mode:    st.Mode(),
	}
}

type ProjectRegistry struct {
	Projects []ProjectInfo
	ByName   map[string]ProjectInfo

	mu          sync.RWMutex
	sourcePath  string
	dynamic     bool
	scanRoots   []string
	lastRefresh time.Time
	lastFailed  bool
	failedAt    time.Time
	failedFP    fileFingerprint
	nowFn       func() time.Time
}

const projectRefreshTTL = 2 * time.Second

var (
	sessionNumSuffixRe = regexp.MustCompile(`^(.+)-(\d+)$`)
	commonProjectRoots = map[string]bool{
		"projects":   true,
		"work":       true,
		"repos":      true,
		"code":       true,
		"workspace":  true,
		"workspaces": true,
		"src":        true,
	}
)

// LoadProjects parses ~/.cc/projects.toml and also auto-discovers sibling project
// directories under common project roots (such as ~/projects). Missing projects.toml
// still returns a registry with discovered projects.
func LoadProjects(path string) (*ProjectRegistry, error) {
	reg := NewFallbackProjectRegistry(path)
	if err := reg.refreshLocked(); err != nil {
		return nil, err
	}
	return reg, nil
}

// NewFallbackProjectRegistry creates an empty dynamic ProjectRegistry bound to path
// so hot reload via Refresh/ForceRefresh recovers automatically once projects.toml
// is fixed and becomes readable.
func NewFallbackProjectRegistry(path string) *ProjectRegistry {
	return &ProjectRegistry{
		ByName:     make(map[string]ProjectInfo),
		sourcePath: ExpandPath(path),
		dynamic:    true,
	}
}

func (r *ProjectRegistry) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func (r *ProjectRegistry) shouldSkipRefreshLocked(now time.Time) bool {
	if r.lastFailed {
		if now.Sub(r.failedAt) >= projectRefreshTTL {
			return false
		}
		return statFingerprint(r.sourcePath) == r.failedFP
	}
	return !r.lastRefresh.IsZero() && now.Sub(r.lastRefresh) < projectRefreshTTL
}

// Refresh reloads projects.toml and re-scans project roots if the cache TTL has expired,
// or immediately if a prior load failed and projects.toml changed on disk.
func (r *ProjectRegistry) Refresh() {
	if r == nil || !r.dynamic {
		return
	}
	now := r.now()
	r.mu.RLock()
	skip := r.shouldSkipRefreshLocked(now)
	r.mu.RUnlock()
	if skip {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	now = r.now()
	if r.shouldSkipRefreshLocked(now) {
		return
	}
	_ = r.refreshLocked()
}

// ForceRefresh unconditionally reloads projects.toml and re-scans project roots.
func (r *ProjectRegistry) ForceRefresh() {
	if r == nil || !r.dynamic {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.refreshLocked()
}

func (r *ProjectRegistry) refreshLocked() error {
	now := r.now()
	projects, byName, scanRoots, err := loadAndDiscoverProjects(r.sourcePath)
	if err != nil {
		r.lastFailed = true
		r.failedAt = now
		r.failedFP = statFingerprint(r.sourcePath)
		return err
	}
	r.Projects = projects
	r.ByName = byName
	r.scanRoots = scanRoots
	r.lastRefresh = now
	r.lastFailed = false
	r.failedAt = time.Time{}
	r.failedFP = fileFingerprint{}
	return nil
}

func loadAndDiscoverProjects(tomlPath string) ([]ProjectInfo, map[string]ProjectInfo, []string, error) {
	byName := make(map[string]ProjectInfo)
	byExpanded := make(map[string]string)
	var registered []ProjectInfo

	if tomlPath != "" {
		data, err := os.ReadFile(tomlPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil, fmt.Errorf("read projects.toml %s: %w", tomlPath, err)
		}
		if err == nil {
			raw := make(map[string]struct {
				Host      string `toml:"host"`
				Path      string `toml:"path"`
				Worktrees string `toml:"worktrees"`
				Color     string `toml:"color"`
			})
			if _, err := toml.Decode(string(data), &raw); err != nil {
				return nil, nil, nil, fmt.Errorf("parse projects.toml %s: %w", tomlPath, err)
			}

			names := make([]string, 0, len(raw))
			for name := range raw {
				names = append(names, name)
			}
			sort.Strings(names)

			for _, name := range names {
				entry := raw[name]
				expanded := ""
				if entry.Path != "" {
					expanded = filepath.Clean(ExpandPath(entry.Path))
				}
				info := ProjectInfo{
					Name:         name,
					Host:         entry.Host,
					Path:         entry.Path,
					ExpandedPath: expanded,
					Worktrees:    entry.Worktrees,
					Color:        entry.Color,
					Source:       "registered",
				}
				registered = append(registered, info)
				byName[name] = info
				if expanded != "" {
					byExpanded[expanded] = name
				}
			}
		}
	}

	home, _ := os.UserHomeDir()
	cleanHome := ""
	if home != "" {
		cleanHome = filepath.Clean(home)
	}

	scanRoots := determineScanRoots(registered, cleanHome)

	// Discover sibling directories under scanRoots that are not already registered.
	for _, root := range scanRoots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if name == "" || strings.HasPrefix(name, ".") {
				continue
			}
			fullPath := filepath.Clean(filepath.Join(root, name))
			if _, pathTaken := byExpanded[fullPath]; pathTaken {
				continue
			}
			if _, nameTaken := byName[name]; nameTaken {
				continue
			}
			// Use os.Stat so symlinked project directories are discovered too.
			st, err := os.Stat(fullPath)
			if err != nil || !st.IsDir() {
				continue
			}
			displayPath := ContractPath(fullPath, cleanHome)
			info := ProjectInfo{
				Name:         name,
				Host:         "local",
				Path:         displayPath,
				ExpandedPath: fullPath,
				Source:       "discovered",
			}
			byName[name] = info
			byExpanded[fullPath] = name
		}
	}

	allNames := make([]string, 0, len(byName))
	for name := range byName {
		allNames = append(allNames, name)
	}
	sort.Slice(allNames, func(i, j int) bool {
		return strings.ToLower(allNames[i]) < strings.ToLower(allNames[j])
	})

	projects := make([]ProjectInfo, 0, len(allNames))
	for _, name := range allNames {
		projects = append(projects, byName[name])
	}
	return projects, byName, scanRoots, nil
}

func determineScanRoots(registered []ProjectInfo, cleanHome string) []string {
	parentCount := make(map[string]int)
	for _, p := range registered {
		if p.ExpandedPath == "" {
			continue
		}
		parent := filepath.Clean(filepath.Dir(p.ExpandedPath))
		if isUnsafeScanRoot(parent, cleanHome) {
			continue
		}
		parentCount[parent]++
	}

	rootSet := make(map[string]struct{})
	if cleanHome != "" {
		for _, sub := range []string{"projects", "work"} {
			cand := filepath.Clean(filepath.Join(cleanHome, sub))
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				rootSet[cand] = struct{}{}
			}
		}
	}

	for parent, count := range parentCount {
		base := strings.ToLower(filepath.Base(parent))
		if count >= 2 || commonProjectRoots[base] {
			if st, err := os.Stat(parent); err == nil && st.IsDir() {
				rootSet[parent] = struct{}{}
			}
		}
	}

	roots := make([]string, 0, len(rootSet))
	for root := range rootSet {
		roots = append(roots, root)
	}
	sort.Strings(roots)
	return roots
}

func isUnsafeScanRoot(dir, cleanHome string) bool {
	if dir == "" || dir == "/" || dir == "." || dir == "/tmp" {
		return true
	}
	if cleanHome != "" && dir == cleanHome {
		return true
	}
	return false
}

// ContractPath replaces a leading home directory with "~" for concise display.
func ContractPath(p, home string) string {
	clean := filepath.Clean(p)
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = filepath.Clean(h)
		}
	}
	if home == "" {
		return clean
	}
	if clean == home {
		return "~"
	}
	prefix := home + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		return "~" + string(filepath.Separator) + strings.TrimPrefix(clean, prefix)
	}
	return clean
}

// List returns a copy of all known (registered + discovered) projects.
func (r *ProjectRegistry) List() []ProjectInfo {
	if r == nil {
		return nil
	}
	r.Refresh()
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]ProjectInfo(nil), r.Projects...)
}

// ScanRoots returns the auto-discovered project root directories (e.g. ~/projects).
func (r *ProjectRegistry) ScanRoots() []string {
	if r == nil {
		return nil
	}
	r.Refresh()
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.scanRoots...)
}

// Lookup finds a project by exact name (or case-insensitive fallback).
func (r *ProjectRegistry) Lookup(projectName string) (ProjectInfo, bool) {
	if r == nil || projectName == "" {
		return ProjectInfo{}, false
	}
	r.Refresh()
	r.mu.RLock()
	defer r.mu.RUnlock()
	if p, ok := r.ByName[projectName]; ok {
		return p, true
	}
	for _, p := range r.Projects {
		if strings.EqualFold(p.Name, projectName) {
			return p, true
		}
	}
	return ProjectInfo{}, false
}

// ColorFor returns the registered hex color for projectName, or "" if unknown.
func (r *ProjectRegistry) ColorFor(projectName string) string {
	if r == nil || projectName == "" {
		return ""
	}
	r.Refresh()
	r.mu.RLock()
	defer r.mu.RUnlock()
	if p, ok := r.ByName[projectName]; ok {
		return p.Color
	}
	return ""
}

// InferProject resolves a session's project name and color in priority order:
// 1. Explicit @cc_project option
// 2. Longest prefix path match against registered & discovered projects
// 3. <proj>-<num> session name pattern
// 4. Empty string
func (r *ProjectRegistry) InferProject(ccProject, cwd, sessionName string) (string, string) {
	if ccProject = strings.TrimSpace(ccProject); ccProject != "" {
		return ccProject, r.ColorFor(ccProject)
	}

	if r != nil && cwd != "" {
		r.Refresh()
		cleanCWD := filepath.Clean(ExpandPath(cwd))
		r.mu.RLock()
		bestName := ""
		bestColor := ""
		bestLen := -1
		for _, p := range r.Projects {
			if p.ExpandedPath == "" {
				continue
			}
			if cleanCWD == p.ExpandedPath || strings.HasPrefix(cleanCWD, p.ExpandedPath+string(filepath.Separator)) {
				if len(p.ExpandedPath) > bestLen {
					bestLen = len(p.ExpandedPath)
					bestName = p.Name
					bestColor = p.Color
				}
			}
		}
		r.mu.RUnlock()
		if bestName != "" {
			return bestName, bestColor
		}
	}

	if sessionName != "" {
		if m := sessionNumSuffixRe.FindStringSubmatch(sessionName); len(m) == 3 {
			candidate := strings.TrimSpace(m[1])
			if candidate != "" {
				return candidate, r.ColorFor(candidate)
			}
		}
	}

	return "", ""
}
