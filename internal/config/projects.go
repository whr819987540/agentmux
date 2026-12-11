package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

type ProjectInfo struct {
	Name         string `json:"name"`
	Host         string `json:"host,omitempty"`
	Path         string `json:"path"`
	ExpandedPath string `json:"expanded_path"`
	Worktrees    string `json:"worktrees,omitempty"`
	Color        string `json:"color,omitempty"`
}

type ProjectRegistry struct {
	Projects []ProjectInfo
	ByName   map[string]ProjectInfo
}

var sessionNumSuffixRe = regexp.MustCompile(`^(.+)-(\d+)$`)

// LoadProjects parses ~/.cc/projects.toml. Missing file returns an empty registry.
func LoadProjects(path string) (*ProjectRegistry, error) {
	reg := &ProjectRegistry{
		ByName: make(map[string]ProjectInfo),
	}
	if path == "" {
		return reg, nil
	}
	path = ExpandPath(path)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return reg, nil
		}
		return nil, fmt.Errorf("read projects.toml %s: %w", path, err)
	}

	raw := make(map[string]struct {
		Host      string `toml:"host"`
		Path      string `toml:"path"`
		Worktrees string `toml:"worktrees"`
		Color     string `toml:"color"`
	})
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return nil, fmt.Errorf("parse projects.toml %s: %w", path, err)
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
		}
		reg.Projects = append(reg.Projects, info)
		reg.ByName[name] = info
	}

	return reg, nil
}

// ColorFor returns the registered hex color for projectName, or "" if unknown.
func (r *ProjectRegistry) ColorFor(projectName string) string {
	if r == nil || projectName == "" {
		return ""
	}
	if p, ok := r.ByName[projectName]; ok {
		return p.Color
	}
	return ""
}

// InferProject resolves a session's project name and color in priority order:
// 1. Explicit @cc_project option
// 2. Longest prefix path match against ~/.cc/projects.toml
// 3. <proj>-<num> session name pattern
// 4. Empty string
func (r *ProjectRegistry) InferProject(ccProject, cwd, sessionName string) (string, string) {
	if ccProject = strings.TrimSpace(ccProject); ccProject != "" {
		return ccProject, r.ColorFor(ccProject)
	}

	if r != nil && cwd != "" {
		cleanCWD := filepath.Clean(ExpandPath(cwd))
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
