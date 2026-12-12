package server

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/tree"
)

const maxDirBrowseEntries = 500

type fsDirEntry struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	DisplayPath  string `json:"display_path"`
	IsGit        bool   `json:"is_git"`
	ProjectName  string `json:"project_name,omitempty"`
	ProjectColor string `json:"project_color,omitempty"`
	Registered   bool   `json:"registered,omitempty"`
}

type fsDirShortcut struct {
	Label       string `json:"label"`
	Path        string `json:"path"`
	DisplayPath string `json:"display_path"`
}

type fsDirsResponse struct {
	Path        string          `json:"path"`
	DisplayPath string          `json:"display_path"`
	Parent      string          `json:"parent"`
	Home        string          `json:"home"`
	Exists      bool            `json:"exists"`
	Truncated   bool            `json:"truncated,omitempty"`
	Entries     []fsDirEntry    `json:"entries"`
	Shortcuts   []fsDirShortcut `json:"shortcuts"`
}

func (s *Server) handleListDirs(w http.ResponseWriter, r *http.Request) {
	home, _ := os.UserHomeDir()
	cleanHome := ""
	if home != "" {
		cleanHome = filepath.Clean(home)
	}

	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	showHiddenRaw := strings.TrimSpace(r.URL.Query().Get("show_hidden"))
	showHidden := showHiddenRaw == "1" || strings.EqualFold(showHiddenRaw, "true")

	// Collect shortcuts (discovered project roots + home + root)
	shortcuts := s.buildDirShortcuts(cleanHome)

	target := ""
	if rawPath == "" {
		if len(shortcuts) > 0 {
			target = shortcuts[0].Path
		} else if cleanHome != "" {
			target = cleanHome
		} else {
			target = "/"
		}
	} else {
		expanded := config.ExpandPath(rawPath)
		if !filepath.IsAbs(expanded) {
			if cleanHome != "" {
				expanded = filepath.Join(cleanHome, expanded)
			} else {
				expanded = filepath.Join("/", expanded)
			}
		}
		target = filepath.Clean(expanded)
	}

	// Build project lookup maps by expanded path for rich entry annotations.
	projByPath := make(map[string]config.ProjectInfo)
	if s.deps.Projects != nil {
		s.deps.Projects.Refresh()
		for _, p := range s.deps.Projects.List() {
			if p.ExpandedPath != "" {
				projByPath[filepath.Clean(p.ExpandedPath)] = p
			}
		}
	}

	exists := false
	listDir := target
	if st, err := os.Stat(target); err == nil && st.IsDir() {
		exists = true
	} else {
		// Fall back to nearest existing ancestor so caller can still navigate.
		cur := target
		for {
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
			if st, err := os.Stat(cur); err == nil && st.IsDir() {
				listDir = cur
				break
			}
		}
	}

	dirEntries, readErr := os.ReadDir(listDir)
	if readErr != nil && !exists {
		writeJSON(w, http.StatusOK, fsDirsResponse{
			Path:        target,
			DisplayPath: config.ContractPath(target, cleanHome),
			Parent:      parentDir(target),
			Home:        cleanHome,
			Exists:      false,
			Entries:     []fsDirEntry{},
			Shortcuts:   shortcuts,
		})
		return
	}
	if readErr != nil {
		writeJSONError(w, http.StatusForbidden, "cannot read directory: "+readErr.Error())
		return
	}

	entries := make([]fsDirEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if name == "" {
			continue
		}
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Clean(filepath.Join(listDir, name))
		isDir := de.IsDir()
		if !isDir && de.Type()&os.ModeSymlink != 0 {
			if st, err := os.Stat(full); err == nil && st.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}

		_, gitErr := os.Stat(filepath.Join(full, ".git"))
		entry := fsDirEntry{
			Name:        name,
			Path:        full,
			DisplayPath: config.ContractPath(full, cleanHome),
			IsGit:       gitErr == nil,
		}
		if proj, ok := projByPath[full]; ok {
			entry.ProjectName = proj.Name
			entry.ProjectColor = proj.Color
			entry.Registered = proj.Source == "registered"
		}
		entries = append(entries, entry)
	}

	sort.Slice(entries, func(i, j int) bool {
		return tree.NaturalLess(entries[i].Name, entries[j].Name)
	})

	truncated := false
	if len(entries) > maxDirBrowseEntries {
		entries = entries[:maxDirBrowseEntries]
		truncated = true
	}

	resolvedPath := target
	if !exists {
		resolvedPath = listDir
	}

	writeJSON(w, http.StatusOK, fsDirsResponse{
		Path:        resolvedPath,
		DisplayPath: config.ContractPath(resolvedPath, cleanHome),
		Parent:      parentDir(resolvedPath),
		Home:        cleanHome,
		Exists:      exists,
		Truncated:   truncated,
		Entries:     entries,
		Shortcuts:   shortcuts,
	})
}

func (s *Server) buildDirShortcuts(cleanHome string) []fsDirShortcut {
	var out []fsDirShortcut
	seen := make(map[string]struct{})
	add := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			return
		}
		if st, err := os.Stat(clean); err != nil || !st.IsDir() {
			return
		}
		seen[clean] = struct{}{}
		disp := config.ContractPath(clean, cleanHome)
		out = append(out, fsDirShortcut{
			Label:       disp,
			Path:        clean,
			DisplayPath: disp,
		})
	}

	if s.deps.Projects != nil {
		for _, root := range s.deps.Projects.ScanRoots() {
			add(root)
		}
	}
	if cleanHome != "" {
		add(filepath.Join(cleanHome, "projects"))
		add(cleanHome)
	}
	add("/")
	return out
}

func parentDir(p string) string {
	clean := filepath.Clean(p)
	par := filepath.Dir(clean)
	if par == clean {
		return ""
	}
	return par
}
