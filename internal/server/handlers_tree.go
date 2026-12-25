package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
)

func (s *Server) handleGetTree(w http.ResponseWriter, r *http.Request) {
	if s.deps.Builder == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tree builder unavailable")
		return
	}
	qRefresh := r.URL.Query().Get("refresh")
	refresh := qRefresh == "1" || strings.EqualFold(qRefresh, "true")
	qExited := r.URL.Query().Get("include_exited_children")
	includeExited := qExited == "1" || strings.EqualFold(qExited, "true")

	res, err := s.deps.Builder.BuildWithOptions(r.Context(), tree.BuildOptions{
		Refresh:               refresh,
		IncludeExitedChildren: includeExited,
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res.Tree) // shared with other callers: read-only (R3-M-28)
}

type deriveRequest struct {
	ParentNodeKey     string `json:"parent_node_key"`
	ParentAVSessionID string `json:"parent_av_session_id"`
	Project           string `json:"project"`
	CWD               string `json:"cwd"`
	AgentType         string `json:"agent_type"`
	ProfileID         string `json:"profile_id"`
	LaunchMode        string `json:"launch_mode"`
	Name              string `json:"name"`
	InjectContext     bool   `json:"inject_context"`
	ContextPrompt     string `json:"context_prompt"`
	InitialTask       string `json:"initial_task"`
	WorkspaceID       string `json:"workspace_id,omitempty"`
}

type deriveResponse struct {
	NodeKey               string `json:"node_key"`
	TmuxSessionID         string `json:"tmux_session_id"`
	TmuxSessionName       string `json:"tmux_session_name"`
	PendingContinuationID int64  `json:"pending_continuation_id,omitempty"`
}

func (s *Server) handleDeriveSession(w http.ResponseWriter, r *http.Request) {
	var req deriveRequest
	if err := decodeJSONBody(r, &req, 1<<20); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if s.deps.Tmux == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tmux client unavailable")
		return
	}

	ctx := r.Context()
	agentType := strings.TrimSpace(req.AgentType)
	if agentType == "" {
		agentType = "agy"
	}

	launchMode := strings.TrimSpace(req.LaunchMode)
	if launchMode == "" && s.deps.Store != nil {
		if prefs, err := s.deps.Store.GetPreferences(ctx); err == nil {
			launchMode = prefs.LaunchMode
		}
	}
	if launchMode != "shell" {
		launchMode = "direct"
	}

	profileID := strings.TrimSpace(req.ProfileID)
	if profileID == "" && agentType == "agy" {
		profileID = "agy"
	} else if profileID == "" && agentType == "claude" {
		profileID = "claude"
	} else if profileID == "" && agentType == "codex" {
		profileID = "codex"
	}

	project := strings.TrimSpace(req.Project)
	cwd := s.resolveCWD(req.CWD, project)
	if project == "" && cwd != "" && s.deps.Projects != nil {
		project, _ = s.deps.Projects.InferProject("", cwd, "")
	}

	var initialPrompt, prefillText string
	task := strings.TrimSpace(req.InitialTask)
	ctxPrompt := strings.TrimSpace(req.ContextPrompt)
	if req.InjectContext && ctxPrompt == "" && req.ParentAVSessionID != "" && s.deps.Store != nil {
		if prefs, err := s.deps.Store.GetPreferences(ctx); err == nil {
			cid := extractRawCID(req.ParentAVSessionID)
			ctxPrompt = strings.ReplaceAll(prefs.ContextPromptTemplate, "{{parent_cid}}", cid)
		}
	}
	if task != "" {
		if req.InjectContext && ctxPrompt != "" {
			initialPrompt = ctxPrompt + "\n\n" + task
		} else {
			initialPrompt = task
		}
	} else if req.InjectContext && ctxPrompt != "" {
		prefillText = ctxPrompt
	}

	var plan provider.LaunchPlan
	if agentType != "shell" && agentType != "other" && s.deps.Registry != nil {
		if prov, ok := s.deps.Registry.Get(agentType); ok {
			var err error
			plan, err = prov.BuildLaunchPlan(provider.LaunchRequest{
				ProfileID:     profileID,
				Mode:          launchMode,
				InitialPrompt: initialPrompt,
				PrefillText:   prefillText,
			})
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
	}

	sessionName, isManualName, err := s.resolveNewSessionName(ctx, req.Name, project, agentType)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	nameOrigin := tmux.AutoNameOrigin(sessionName)
	if isManualName {
		nameOrigin = tmux.ManualNameOrigin(sessionName)
	}

	sess, err := s.deps.Tmux.NewSession(ctx, tmux.NewSessionOpts{
		Name:       sessionName,
		CWD:        cwd,
		CCProject:  project,
		NameOrigin: nameOrigin,
		Command:    plan.ShellCommand,
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("create tmux session: %v", err))
		return
	}
	// The session exists: finish its bookkeeping even if the client goes away (R3-M-01).
	ctx, cancel := detachedContext(ctx)
	defer cancel()

	nodeKey := fmt.Sprintf("tmux:%s:%d", sess.ID, sess.CreatedAt)
	var pendingID int64

	parentAV := normalizeLegacyClaudeAVID(normalizeAVID(req.ParentAVSessionID))
	if parentAV != "" && isContinuationAgentType(agentType) && s.deps.Store != nil {
		id, err := s.deps.Store.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     sess.ID,
			TmuxSessionName:   sess.Name,
			TmuxCreatedAt:     sess.CreatedAt,
			AgentType:         agentType,
			ProfileID:         profileID,
			ChildPaneID:       s.findSessionPaneID(ctx, sess.ID), // the relation follows this pane (R4F-09)
			ParentAVSessionID: parentAV,
			Status:            "pending",
		})
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("save pending continuation: %v", err))
			return
		}
		pendingID = id
		if s.deps.Syncer != nil {
			s.deps.Syncer.Trigger()
		}
	}

	launchSource := store.LaunchSourceNew
	if parentAV != "" {
		launchSource = store.LaunchSourceDerive
	}
	archived := store.SessionArchive{
		TmuxSessionID:     sess.ID,
		TmuxCreatedAt:     sess.CreatedAt,
		SessionName:       sess.Name,
		NameOrigin:        nameOrigin,
		CCProject:         project,
		Project:           project,
		CWD:               cwd,
		AgentType:         agentType,
		LaunchCommand:     launchCommandOf(plan.ShellCommand, plan.PrefillText),
		LaunchMode:        launchMode,
		LaunchSource:      launchSource,
		ParentAVSessionID: parentAV,
	}
	if isContinuationAgentType(agentType) {
		archived.ProfileID = profileID
	}
	s.recordSessionLaunch(ctx, archived)

	if wsID := strings.TrimSpace(req.WorkspaceID); wsID != "" && s.deps.Store != nil {
		_, _ = s.deps.Store.AddWorkspaceMembers(ctx, wsID, []store.WorkspaceMember{
			{
				MemberKey:     nodeKey,
				TmuxSessionID: sess.ID,
				TmuxCreatedAt: sess.CreatedAt,
			},
		})
	}

	if plan.PrefillText != "" {
		paneID := s.findSessionPaneID(ctx, sess.ID)
		go s.prefillWhenReady(sess.ID, paneID, agentType, launchMode, plan.PrefillText)
	}

	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("session_derived")
	}

	writeJSON(w, http.StatusOK, deriveResponse{
		NodeKey:               nodeKey,
		TmuxSessionID:         sess.ID,
		TmuxSessionName:       sess.Name,
		PendingContinuationID: pendingID,
	})
}

type reviveRequest struct {
	AVSessionID string `json:"av_session_id"`
	RawCID      string `json:"raw_cid"`
	AgentType   string `json:"agent_type,omitempty"`
	ProfileID   string `json:"profile_id"`
	LaunchMode  string `json:"launch_mode,omitempty"` // "direct" (default) | "shell"
	Command     string `json:"command,omitempty"`     // optional custom launch command override
	CWD         string `json:"cwd"`
	Project     string `json:"project"`
	Name        string `json:"name"`
	WorkspaceID string `json:"workspace_id,omitempty"`
}

type reviveResponse struct {
	TmuxSessionID   string `json:"tmux_session_id"`
	TmuxSessionName string `json:"tmux_session_name"`
	NodeKey         string `json:"node_key"`
}

func (s *Server) handleReviveSession(w http.ResponseWriter, r *http.Request) {
	var req reviveRequest
	if err := decodeJSONBody(r, &req, 1<<20); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if s.deps.Tmux == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tmux client unavailable")
		return
	}

	ctx := r.Context()
	avID := normalizeAVID(req.AVSessionID)
	rawCID := strings.TrimSpace(req.RawCID)
	if rawCID == "" && avID != "" {
		rawCID = extractRawCID(avID)
	}
	if rawCID == "" {
		writeJSONError(w, http.StatusBadRequest, "raw_cid or av_session_id is required")
		return
	}

	customCmd := strings.TrimSpace(req.Command)
	if strings.ContainsRune(customCmd, '\x00') {
		writeJSONError(w, http.StatusBadRequest, "invalid command")
		return
	}

	launchMode := strings.ToLower(strings.TrimSpace(req.LaunchMode))
	if launchMode != "shell" {
		launchMode = "direct"
	}

	profileID := strings.TrimSpace(req.ProfileID)
	agentType := s.resolveReviveAgentType(ctx, req.AgentType, profileID, avID)
	if agentType == "claude" {
		rawCID = normalizeLegacyClaudeAVID(rawCID)
		if avID != "" {
			avID = normalizeLegacyClaudeAVID(avID)
		}
		if rawCID == "" {
			writeJSONError(w, http.StatusBadRequest, "raw_cid or av_session_id is required")
			return
		}
	} else if agentType == "codex" {
		rawCID = provider.NormalizeCodexCID(rawCID)
		if rawCID == "" {
			writeJSONError(w, http.StatusBadRequest, "raw_cid or av_session_id is required")
			return
		}
		if avID != "" && !strings.HasPrefix(avID, "codex:") {
			avID = "codex:" + provider.NormalizeCodexCID(avID)
		}
	}
	if profileID == "" {
		switch agentType {
		case "claude":
			profileID = "claude"
		case "codex":
			profileID = "codex"
		default:
			if s.deps.Registry != nil {
				if prof, ok := s.deps.Registry.ResolveProfileByCID("agy", rawCID); ok && prof != nil && prof.ID != "" {
					profileID = prof.ID
				}
			}
			if profileID == "" {
				profileID = "agy"
			}
		}
	}

	var plan provider.LaunchPlan
	if customCmd != "" {
		if launchMode == "shell" {
			plan = provider.LaunchPlan{
				ShellCommand: "",
				PrefillText:  customCmd,
			}
		} else {
			plan = provider.LaunchPlan{
				ShellCommand: provider.WrapResilientShell(customCmd),
			}
		}
	} else if s.deps.Registry != nil {
		if prov, ok := s.deps.Registry.Get(agentType); ok {
			var err error
			plan, err = prov.BuildLaunchPlan(provider.LaunchRequest{
				ProfileID: profileID,
				Mode:      launchMode,
				ResumeCID: rawCID,
			})
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
	}

	project := strings.TrimSpace(req.Project)
	cwd := s.resolveCWD(req.CWD, project)
	sessionName, isManualName, err := s.resolveNewSessionName(ctx, req.Name, project, agentType)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	nameOrigin := tmux.AutoNameOrigin(sessionName)
	if isManualName {
		nameOrigin = tmux.ManualNameOrigin(sessionName)
	}

	sess, err := s.deps.Tmux.NewSession(ctx, tmux.NewSessionOpts{
		Name:       sessionName,
		CWD:        cwd,
		CCProject:  project,
		NameOrigin: nameOrigin,
		Command:    plan.ShellCommand,
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("revive tmux session: %v", err))
		return
	}
	// The session exists: finish its bookkeeping even if the client goes away (R3-M-01).
	ctx, cancel := detachedContext(ctx)
	defer cancel()

	tmuxNodeKey := fmt.Sprintf("tmux:%s:%d", sess.ID, sess.CreatedAt)
	nodeKey := tmuxNodeKey
	if avID != "" && launchMode != "shell" {
		nodeKey = "av:" + avID
	}

	s.recordSessionLaunch(ctx, store.SessionArchive{
		TmuxSessionID: sess.ID,
		TmuxCreatedAt: sess.CreatedAt,
		SessionName:   sess.Name,
		NameOrigin:    nameOrigin,
		CCProject:     project,
		Project:       project,
		CWD:           cwd,
		AgentType:     agentType,
		ProfileID:     profileID,
		AVSessionID:   avID,
		RawCID:        rawCID,
		LaunchCommand: launchCommandOf(plan.ShellCommand, plan.PrefillText),
		LaunchMode:    launchMode,
		LaunchSource:  store.LaunchSourceRevive,
	})

	if wsID := strings.TrimSpace(req.WorkspaceID); wsID != "" && s.deps.Store != nil {
		_, _ = s.deps.Store.AddWorkspaceMembers(ctx, wsID, []store.WorkspaceMember{
			{
				MemberKey:     tmuxNodeKey,
				AVSessionID:   avID,
				TmuxSessionID: sess.ID,
				TmuxCreatedAt: sess.CreatedAt,
			},
		})
	}

	if plan.PrefillText != "" {
		paneID := s.findSessionPaneID(ctx, sess.ID)
		go s.prefillWhenReady(sess.ID, paneID, agentType, launchMode, plan.PrefillText)
	}

	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("session_revived")
	}

	writeJSON(w, http.StatusOK, reviveResponse{
		TmuxSessionID:   sess.ID,
		TmuxSessionName: sess.Name,
		NodeKey:         nodeKey,
	})
}

func (s *Server) handleRenameSession(w http.ResponseWriter, r *http.Request) {
	tmuxID := r.PathValue("tmuxID")
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.Tmux == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tmux client unavailable")
		return
	}

	var req struct {
		Name string `json:"name"`
		Full bool   `json:"full"`
	}
	if err := decodeJSONBody(r, &req, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	newName := sanitizeTmuxName(req.Name)
	if newName == "" {
		writeJSONError(w, http.StatusBadRequest, "name cannot be empty")
		return
	}

	ctx := r.Context()
	if !req.Full {
		sessions, err := s.deps.Tmux.ListSessions(ctx)
		if err == nil {
			for _, ts := range sessions {
				if ts.ID == tmuxID {
					proj := ts.CCProject
					if proj == "" && s.deps.Projects != nil {
						proj, _ = s.deps.Projects.InferProject(ts.CCProject, "", ts.Name)
					}
					sanitizedProj := sanitizeTmuxName(proj)
					if sanitizedProj != "" &&
						!strings.HasPrefix(newName, sanitizedProj+"-") &&
						newName != sanitizedProj &&
						!strings.HasPrefix(newName, proj+"-") &&
						newName != proj {
						newName = sanitizeTmuxName(sanitizedProj + "-" + newName)
					}
					break
				}
			}
		}
	}

	if err := s.deps.Tmux.RenameSession(ctx, tmuxID, newName); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.deps.Tmux.SetOption(ctx, tmuxID, tmux.OptionNameOrigin, tmux.ManualNameOrigin(newName)); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("session_renamed")
	}
	w.WriteHeader(http.StatusNoContent)
}

const maxProjectNameLen = 128

type setSessionProjectResponse struct {
	Project         string `json:"project"`
	TmuxSessionName string `json:"tmux_session_name"`
	Renamed         bool   `json:"renamed"`
}

// handleSetSessionProject lets the user manually reassign the project a live
// tmux session belongs to by rewriting its @cc_project option, which takes
// precedence over cwd-based inference. An empty project clears the override so
// the project is inferred from the pane's working directory again.
//
// With rename_auto_name=true, a session whose name is still the auto-generated
// "<oldProject>-N" default is renamed to the next free "<newProject>-N" so the
// tmux name keeps following the project naming convention. User-chosen names
// are never touched.
func (s *Server) handleSetSessionProject(w http.ResponseWriter, r *http.Request) {
	tmuxID := r.PathValue("tmuxID")
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.Tmux == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tmux client unavailable")
		return
	}

	var req struct {
		Project        string `json:"project"`
		RenameAutoName bool   `json:"rename_auto_name"`
	}
	if err := decodeJSONBody(r, &req, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	project := strings.TrimSpace(req.Project)
	if len(project) > maxProjectNameLen {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("project name too long (max %d bytes)", maxProjectNameLen))
		return
	}
	if strings.ContainsFunc(project, unicode.IsControl) {
		writeJSONError(w, http.StatusBadRequest, "project name contains control characters")
		return
	}

	ctx := r.Context()
	sessions, err := s.deps.Tmux.ListSessions(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var target *tmux.Session
	for i := range sessions {
		if sessions[i].ID == tmuxID {
			target = &sessions[i]
			break
		}
	}
	if target == nil {
		writeJSONError(w, http.StatusNotFound, "tmux session not found")
		return
	}

	// An empty value hides the option from #{@cc_project}, which makes
	// InferProject fall back to cwd / session-name inference.
	if err := s.deps.Tmux.SetOption(ctx, tmuxID, tmux.OptionCCProject, project); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	resp := setSessionProjectResponse{Project: project, TmuxSessionName: target.Name}
	if req.RenameAutoName && project != "" && s.isAutoGeneratedSessionName(*target) {
		newPrefix := sanitizeTmuxName(project)
		if newPrefix != "" && !hasAutoNamePrefix(target.Name, newPrefix) {
			newName, _, err := s.resolveNewSessionName(ctx, "", project, "")
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			if err := s.deps.Tmux.RenameSession(ctx, tmuxID, newName); err != nil {
				writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("project updated but rename failed: %v", err))
				return
			}
			if err := s.deps.Tmux.SetOption(ctx, tmuxID, tmux.OptionNameOrigin, tmux.AutoNameOrigin(newName)); err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			resp.TmuxSessionName = newName
			resp.Renamed = true
		}
	}

	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("session_project_changed")
	}
	writeJSON(w, http.StatusOK, resp)
}

// isAutoGeneratedSessionName reports whether a session still carries the
// default "<project>-N" name agentmux (or ccp) generated for it. Sessions with
// @agentmux_name_origin are judged by that record; legacy sessions without it
// count as auto-named only when the name is "<current project>-<digits>".
func (s *Server) isAutoGeneratedSessionName(sess tmux.Session) bool {
	name := strings.TrimSpace(sess.Name)
	if name == "" {
		return false
	}
	if origin := strings.TrimSpace(sess.NameOrigin); origin != "" {
		return origin == tmux.AutoNameOrigin(name)
	}
	proj := strings.TrimSpace(sess.CCProject)
	if proj == "" && s.deps.Projects != nil {
		proj, _ = s.deps.Projects.InferProject("", "", name)
	}
	prefix := sanitizeTmuxName(proj)
	return prefix != "" && hasAutoNamePrefix(name, prefix)
}

// hasAutoNamePrefix reports whether name is exactly "<prefix>-<digits>".
func hasAutoNamePrefix(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix+"-")
	if !ok || rest == "" {
		return false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (s *Server) handleCollapseSession(w http.ResponseWriter, r *http.Request) {
	tmuxID := r.PathValue("tmuxID")
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.Tmux == nil || s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "service unavailable")
		return
	}

	ctx := r.Context()
	sessions, err := s.deps.Tmux.ListSessions(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var target *tmux.Session
	for i := range sessions {
		if sessions[i].ID == tmuxID {
			target = &sessions[i]
			break
		}
	}
	if target == nil {
		writeJSONError(w, http.StatusNotFound, "tmux session not found")
		return
	}

	if err := s.deps.Store.HideSession(ctx, store.HiddenSession{
		TmuxSessionID:   target.ID,
		TmuxCreatedAt:   target.CreatedAt,
		TmuxSessionName: target.Name,
	}); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.deps.Store.SetSessionArchiveHidden(ctx, target.ID, target.CreatedAt, true, time.Now())

	if s.deps.StateMachine != nil {
		s.deps.StateMachine.SetSessionHidden(tmuxID, true)
		s.deps.StateMachine.BroadcastTreeUpdated("session_collapsed")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRestoreSession(w http.ResponseWriter, r *http.Request) {
	tmuxID := r.PathValue("tmuxID")
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	if err := s.deps.Store.UnhideSession(r.Context(), tmuxID); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.deps.Store.SetSessionArchiveHidden(r.Context(), tmuxID, 0, false, time.Now())
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.SetSessionHidden(tmuxID, false)
		s.deps.StateMachine.BroadcastTreeUpdated("session_restored")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleKillSession(w http.ResponseWriter, r *http.Request) {
	tmuxID := r.PathValue("tmuxID")
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.Tmux == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tmux client unavailable")
		return
	}

	ctx := r.Context()
	// Remember which generation of tmuxID is killed, so the session archive marks
	// exactly that one killed (never offered for restore).
	var createdAt int64
	if s.deps.Store != nil {
		if sessions, err := s.deps.Tmux.ListSessions(ctx); err == nil {
			for _, ts := range sessions {
				if ts.ID == tmuxID {
					createdAt = ts.CreatedAt
					break
				}
			}
		}
	}
	if err := s.deps.Tmux.KillSession(ctx, tmuxID); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The session is gone: record it even if the client goes away (R3-M-01), or the
	// poller would classify the disappearance itself.
	ctx, cancel := detachedContext(ctx)
	defer cancel()
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.RemoveTmuxSession(tmuxID)
	}
	if s.deps.Store != nil {
		_, _ = s.deps.Store.MarkSessionArchiveKilled(ctx, tmuxID, createdAt, time.Now())
		_ = s.deps.Store.UnhideSession(ctx, tmuxID)
		// Only this generation's continuation: a lost session of an earlier tmux
		// server may share the ID and still wait for its restore (R3-M-04). A relation
		// whose child is known stays for the syncer to push (R4-tree-03).
		_ = s.deps.Store.DeleteChildlessContinuationByTmuxIdentity(ctx, tmuxID, createdAt)
		_ = s.deps.Store.DeleteRuntimeStateByTmux(ctx, tmuxID)
	}
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("session_killed")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePutContinuation(w http.ResponseWriter, r *http.Request) {
	childKey := strings.TrimSpace(r.PathValue("childKey"))
	if childKey == "" {
		writeJSONError(w, http.StatusBadRequest, "child key is required")
		return
	}

	var req struct {
		PreviousSessionID string `json:"previous_session_id"`
	}
	if err := decodeJSONBody(r, &req, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	prevAV := normalizeLegacyClaudeAVID(normalizeAVID(req.PreviousSessionID))
	if prevAV == "" {
		writeJSONError(w, http.StatusBadRequest, "previous_session_id is required")
		return
	}

	ctx := r.Context()
	resolved := s.resolveChildTarget(ctx, childKey)

	if resolved.avID != "" && s.deps.AV != nil {
		err := s.deps.AV.PutContinuation(ctx, resolved.avID, prevAV)
		switch {
		case err == nil:
			if s.deps.Store != nil {
				_ = s.deps.Store.DeletePendingContinuationByAVID(ctx, resolved.avID)
				// Also what its terminal holds, unless that is another child's (R4F-08).
				if rows, err := s.unsyncedRelationsOf(ctx, resolved); err == nil {
					for _, row := range rows {
						_ = s.deps.Store.DeletePendingContinuationByID(ctx, row.ID)
					}
				}
			}
			s.clearSessionFolderOutsideScope(ctx, resolved, prevAV)
			if s.deps.StateMachine != nil {
				s.deps.StateMachine.BroadcastTreeUpdated("continuation_updated")
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "synced"})
			return

		case agentsview.IsBadRequest(err):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return

		case agentsview.IsNotFound(err):
			if resolved.hasLiveTmux && s.deps.Store != nil {
				s.enqueuePendingContinuation(ctx, w, resolved, prevAV)
				return
			}
			writeJSONError(w, http.StatusNotFound, err.Error())
			return

		default:
			if resolved.hasLiveTmux && s.deps.Store != nil {
				s.enqueuePendingContinuation(ctx, w, resolved, prevAV)
				return
			}
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
	}

	if resolved.hasLiveTmux {
		if !isContinuationAgentType(resolved.agentType) {
			writeJSONError(w, http.StatusBadRequest, "continuations are only supported for agent sessions (agy/claude/codex)")
			return
		}
		if s.deps.Store != nil {
			s.enqueuePendingContinuation(ctx, w, resolved, prevAV)
			return
		}
	}

	writeJSONError(w, http.StatusNotFound, "session not found")
}

func (s *Server) enqueuePendingContinuation(ctx context.Context, w http.ResponseWriter, resolved childTargetInfo, prevAV string) {
	id, err := s.deps.Store.EnqueueContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     resolved.tmuxID,
		TmuxSessionName:   resolved.tmuxName,
		TmuxCreatedAt:     resolved.tmuxCreatedAt,
		AgentType:         resolved.agentType,
		ProfileID:         resolved.profileID,
		ChildCID:          resolved.rawCID,
		ChildAVSessionID:  resolved.avID,
		ChildPaneID:       resolved.paneID(),
		ParentAVSessionID: prevAV,
		Status:            "pending",
	}, resolved.showsRelation)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.deps.Syncer != nil {
		s.deps.Syncer.Trigger()
	}
	s.clearSessionFolderOutsideScope(ctx, resolved, prevAV)
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("continuation_pending")
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":                  "pending",
		"pending_continuation_id": id,
	})
}

func (s *Server) handleDeleteContinuation(w http.ResponseWriter, r *http.Request) {
	targetKey := strings.TrimSpace(r.PathValue("avID"))
	if targetKey == "" {
		writeJSONError(w, http.StatusBadRequest, "id is required")
		return
	}

	ctx := r.Context()
	resolved := s.resolveChildTarget(ctx, targetKey)

	unsynced, err := s.unsyncedRelationsOf(ctx, resolved)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(unsynced) == 0 {
		// R4-tree-08: AgentsView removes only continuations and reports success when there
		// is none, so the session would stay where it is while the UI says it is detached.
		if parent := s.nativeParentAVID(ctx, resolved); parent != "" {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf(
				"the agent itself recorded %s as the parent of this session (e.g. a fork); a native relation cannot be removed", parent))
			return
		}
	}
	for _, row := range unsynced {
		if err := s.deps.Store.DeletePendingContinuationByID(ctx, row.ID); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if resolved.avID != "" && s.deps.AV != nil {
		if err := s.deps.AV.DeleteContinuation(ctx, resolved.avID); err != nil {
			if agentsview.IsBadRequest(err) {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if !agentsview.IsNotFound(err) {
				writeJSONError(w, http.StatusBadGateway, err.Error())
				return
			}
		}
	}

	s.clearSessionFolderOutsideScope(ctx, resolved, "")
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("continuation_deleted")
	}
	w.WriteHeader(http.StatusNoContent)
}

// unsyncedRelationsOf lists the stored relations AgentsView does not hold yet that make
// target a child: those of its conversation and the one its terminal shows. A relation of
// an earlier conversation of that terminal, or of another pane, is not target's (R4-tree-05,
// R4F-09).
func (s *Server) unsyncedRelationsOf(ctx context.Context, target childTargetInfo) ([]store.PendingContinuation, error) {
	if s.deps.Store == nil {
		return nil, nil
	}
	rows, err := s.deps.Store.ListPendingContinuations(ctx, "pending", "failed")
	if err != nil {
		return nil, err
	}
	var out []store.PendingContinuation
	for _, row := range rows {
		ownConversation := target.avID != "" && row.ChildAVSessionID == target.avID
		// Only this generation (R3-M-04).
		ownTerminal := target.tmuxID != "" && row.TmuxSessionID == target.tmuxID &&
			(target.tmuxCreatedAt == 0 || row.TmuxCreatedAt == target.tmuxCreatedAt) &&
			target.showsRelation(row)
		if ownConversation || ownTerminal {
			out = append(out, row)
		}
	}
	return out, nil
}

// nativeParentAVID returns the parent the agent itself recorded for target when that is the
// relation the tree shows, and "" when there is none or AgentsView does not answer. The
// parent AgentsView knows wins over a continuation, one only AgentMux has read does not.
func (s *Server) nativeParentAVID(ctx context.Context, target childTargetInfo) string {
	if target.avID == "" || s.deps.AV == nil {
		return ""
	}
	sessions, err := s.deps.AV.GetSessionsByIDs(ctx, []string{target.avID})
	if err != nil {
		return ""
	}
	for _, sess := range sessions {
		if sess.ID == target.avID && sess.ParentSessionID != "" && sess.ParentSessionID != target.avID {
			return sess.ParentSessionID
		}
	}
	if target.localParentAVID == "" || target.localParentAVID == target.avID {
		return ""
	}
	conts, err := s.deps.AV.GetContinuations(ctx)
	if err != nil {
		return ""
	}
	for _, c := range conts {
		if c.SessionID == target.avID {
			return ""
		}
	}
	return target.localParentAVID
}

func (s *Server) handleGetPreferences(w http.ResponseWriter, r *http.Request) {
	prefs := store.DefaultPreferences()
	if s.deps.Store != nil {
		loaded, err := s.deps.Store.GetPreferences(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		prefs = loaded
	}

	var profiles []provider.Profile
	if s.deps.Registry != nil {
		profiles = s.deps.Registry.AllProfiles()
	}
	if profiles == nil {
		profiles = []provider.Profile{}
	}

	var projects []config.ProjectInfo
	if s.deps.Projects != nil {
		s.deps.Projects.ForceRefresh()
		projects = s.deps.Projects.List()
	}
	if projects == nil {
		projects = []config.ProjectInfo{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"preferences":           prefs,
		"profiles":              profiles,
		"projects":              projects,
		"agentsview_public_url": s.deps.AgentsViewPublicURL,
	})
}

func (s *Server) handleUpdatePreferences(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var patch map[string]any
	if err := decodeJSONBody(r, &patch, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	updated, err := s.deps.Store.UpdatePreferences(r.Context(), patch)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// --- Helpers ---

type childTargetInfo struct {
	tmuxID        string
	tmuxName      string
	tmuxCreatedAt int64
	avID          string
	rawCID        string
	agentType     string
	profileID     string
	hasLiveTmux   bool
	// localParentAVID is the parent the agent recorded, as AgentMux reads it locally.
	localParentAVID string
	// panes are the panes of the live terminal, the one the target runs in first.
	panes []tree.PaneConversation
}

func (t childTargetInfo) paneID() string {
	if len(t.panes) == 0 {
		return ""
	}
	return t.panes[0].PaneID
}

// showsRelation reports whether row, a relation of t's terminal, is about t. Without a look
// at the panes, all of the terminal's are when it is not known to run a conversation.
func (t childTargetInfo) showsRelation(row store.PendingContinuation) bool {
	return len(t.panes) == 0 && t.avID == "" || tree.RelationShown(row, t.panes)
}

func isContinuationAgentType(agentType string) bool {
	return agentType == "agy" || agentType == "claude" || agentType == "codex"
}

func (s *Server) resolveChildTarget(ctx context.Context, key string) childTargetInfo {
	var info childTargetInfo

	switch {
	case strings.HasPrefix(key, "av:"):
		info.avID = normalizeLegacyClaudeAVID(strings.TrimPrefix(key, "av:"))
	case strings.HasPrefix(key, "tmux:"):
		rest := strings.TrimPrefix(key, "tmux:")
		parts := strings.SplitN(rest, ":", 2)
		if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
			createdAt, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
			if err != nil {
				return childTargetInfo{}
			}
			info.tmuxCreatedAt = createdAt
		}
		info.tmuxID = parts[0]
	case strings.HasPrefix(key, "$"):
		info.tmuxID = key
	default:
		info.avID = normalizeLegacyClaudeAVID(key)
	}

	if s.deps.Tmux == nil {
		return info
	}

	sessions, err := s.deps.Tmux.ListSessions(ctx)
	if err != nil {
		return info
	}
	panes, _ := s.deps.Tmux.ListPanes(ctx)

	if info.tmuxID != "" {
		for _, ts := range sessions {
			if ts.ID != info.tmuxID {
				continue
			}
			if info.tmuxCreatedAt != 0 && ts.CreatedAt != info.tmuxCreatedAt {
				continue
			}
			info.hasLiveTmux = true
			info.tmuxName = ts.Name
			info.tmuxCreatedAt = ts.CreatedAt
			s.inspectSessionIntoTarget(ts.ID, panes, &info)
			return info
		}
		return info
	}

	// If looked up by avID, inspect panes to see if it's currently live in tmux
	if info.avID != "" {
		for _, ts := range sessions {
			var probe childTargetInfo
			s.inspectSessionIntoTarget(ts.ID, panes, &probe)
			if probe.avID == info.avID {
				info.hasLiveTmux = true
				info.tmuxID = ts.ID
				info.tmuxName = ts.Name
				info.tmuxCreatedAt = ts.CreatedAt
				info.rawCID = probe.rawCID
				info.agentType = probe.agentType
				info.profileID = probe.profileID
				info.localParentAVID = probe.localParentAVID
				info.panes = probe.panes
				return info
			}
		}
	}

	return info
}

func (s *Server) inspectSessionIntoTarget(tmuxID string, panes []tmux.Pane, info *childTargetInfo) {
	info.agentType = "other"
	if s.deps.Registry == nil {
		return
	}

	type paneCandidate struct {
		pane     tmux.Pane
		detected *provider.DetectedSession
		tier     int
		pri      int
	}

	var cands []paneCandidate
	for _, p := range panes {
		if p.SessionID != tmuxID {
			continue
		}
		det, err := s.deps.Registry.InspectPane(p.Command, p.PID, p.Title)
		if err != nil || det == nil {
			det = &provider.DetectedSession{AgentType: "other"}
		}

		isAgent := isContinuationAgentType(det.AgentType)
		isActive := p.WindowActive && p.PaneActive

		tier := 1
		switch {
		case isActive && isAgent:
			tier = 4
		case isAgent:
			tier = 3
		case isActive:
			tier = 2
		}

		cands = append(cands, paneCandidate{
			pane:     p,
			detected: det,
			tier:     tier,
			pri:      provider.AgentPriority(det.AgentType),
		})
	}

	if len(cands) == 0 {
		return
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].tier != cands[j].tier {
			return cands[i].tier > cands[j].tier
		}
		if cands[i].pri != cands[j].pri {
			return cands[i].pri > cands[j].pri
		}
		if cands[i].pane.WindowActive != cands[j].pane.WindowActive {
			return cands[i].pane.WindowActive
		}
		if cands[i].pane.PaneActive != cands[j].pane.PaneActive {
			return cands[i].pane.PaneActive
		}
		return tree.NaturalLess(cands[i].pane.PaneID, cands[j].pane.PaneID)
	})

	info.panes = make([]tree.PaneConversation, len(cands))
	for i, c := range cands {
		info.panes[i] = tree.PaneConversation{PaneID: c.pane.PaneID, AVSessionID: c.detected.AVSessionID}
	}
	best := cands[0].detected
	info.agentType = best.AgentType
	if best.Profile != nil {
		info.profileID = best.Profile.ID
	}
	if best.AVSessionID != "" {
		info.avID = best.AVSessionID
		info.rawCID = best.RawCID
		info.localParentAVID = strings.TrimSpace(best.ParentAVSessionID)
	}
}

func (s *Server) resolveCWD(reqCWD, project string) string {
	cwd := strings.TrimSpace(reqCWD)
	if cwd != "" {
		return config.ExpandPath(cwd)
	}
	if project != "" && s.deps.Projects != nil {
		if p, ok := s.deps.Projects.Lookup(project); ok && p.ExpandedPath != "" {
			return p.ExpandedPath
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	return "/"
}

func (s *Server) resolveNewSessionName(ctx context.Context, rawName, project, agentType string) (string, bool, error) {
	if clean := sanitizeTmuxName(rawName); clean != "" {
		return clean, true, nil
	}

	prefix := project
	if prefix == "" {
		prefix = agentType
	}
	if prefix == "" {
		prefix = "agentmux"
	}
	prefix = sanitizeTmuxName(prefix)

	existing := make(map[string]struct{})
	if sessions, err := s.deps.Tmux.ListSessions(ctx); err == nil {
		for _, ts := range sessions {
			existing[ts.Name] = struct{}{}
		}
	}

	for i := 1; i < 10000; i++ {
		cand := fmt.Sprintf("%s-%d", prefix, i)
		if _, taken := existing[cand]; !taken {
			return cand, false, nil
		}
	}
	return fmt.Sprintf("%s-%d", prefix, time.Now().Unix()), false, nil
}

func (s *Server) findSessionPaneID(ctx context.Context, tmuxID string) string {
	panes, err := s.deps.Tmux.ListPanes(ctx)
	if err != nil {
		return ""
	}
	for _, p := range panes {
		if p.SessionID == tmuxID {
			return p.PaneID
		}
	}
	return ""
}

func formatPrefillForSend(launchMode, prefillText string) string {
	if launchMode == "direct" && strings.ContainsAny(prefillText, "\r\n") {
		cleaned := strings.ReplaceAll(prefillText, "\r\n", "\n")
		cleaned = strings.ReplaceAll(cleaned, "\r", "\n")
		cleaned = strings.ReplaceAll(cleaned, "\x1b[200~", "")
		cleaned = strings.ReplaceAll(cleaned, "\x1b[201~", "")
		return "\x1b[200~" + cleaned + "\x1b[201~"
	}
	return prefillText
}

func (s *Server) prefillWhenReady(tmuxID, paneID, agentType, launchMode, prefillText string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	started := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			panes, err := s.deps.Tmux.ListPanes(ctx)
			if err != nil {
				continue
			}
			var targetPane *tmux.Pane
			for i := range panes {
				if paneID != "" {
					if panes[i].PaneID == paneID {
						targetPane = &panes[i]
						break
					}
				} else if panes[i].SessionID == tmuxID {
					if targetPane == nil || (panes[i].WindowActive && panes[i].PaneActive) {
						targetPane = &panes[i]
					}
				}
			}
			if targetPane == nil {
				return
			}
			if paneID == "" {
				paneID = targetPane.PaneID
			}

			ready := false
			if launchMode == "direct" && agentType == "agy" && s.deps.Registry != nil {
				if det, err := s.deps.Registry.InspectPane(targetPane.Command, targetPane.PID, targetPane.Title); err == nil && det != nil && det.RawCID != "" {
					ready = true
				}
			}
			if !ready && (launchMode == "shell" || time.Since(started) >= 1500*time.Millisecond) {
				if captured, err := s.deps.Tmux.CapturePane(ctx, targetPane.PaneID, 8); err == nil {
					trimmed := strings.TrimSpace(captured)
					if trimmed != "" && !strings.Contains(trimmed, "[agentmux] exited") {
						ready = true
					}
				}
			}
			if ready {
				_ = s.deps.Tmux.SendKeysLiteral(ctx, targetPane.PaneID, formatPrefillForSend(launchMode, prefillText))
				return
			}
		}
	}
}

func sanitizeTmuxName(name string) string {
	return tmux.SanitizeSessionName(name)
}

func (s *Server) resolveReviveAgentType(ctx context.Context, explicitAgentType, profileID, avID string) string {
	switch strings.ToLower(strings.TrimSpace(explicitAgentType)) {
	case "claude", "claude-code":
		return "claude"
	case "agy", "antigravity-cli":
		return "agy"
	case "codex", "codex-cli":
		return "codex"
	}

	if profileID != "" {
		if strings.EqualFold(profileID, "claude") {
			return "claude"
		}
		if strings.EqualFold(profileID, "codex") {
			return "codex"
		}
		if s.deps.Registry != nil {
			if prof, ok := s.deps.Registry.FindProfile(profileID); ok && prof != nil {
				switch strings.ToLower(strings.TrimSpace(prof.AgentType)) {
				case "claude", "claude-code":
					return "claude"
				case "agy", "antigravity-cli":
					return "agy"
				case "codex", "codex-cli":
					return "codex"
				}
			}
		}
	}

	if strings.HasPrefix(avID, "claude-code:") {
		return "claude"
	}
	if strings.HasPrefix(avID, "antigravity-cli:") {
		return "agy"
	}
	if strings.HasPrefix(avID, "codex:") {
		return "codex"
	}

	if avID != "" && s.deps.AV != nil {
		if sess, err := s.deps.AV.GetSession(ctx, avID); err == nil && sess != nil {
			switch strings.ToLower(strings.TrimSpace(sess.Agent)) {
			case "claude", "claude-code":
				return "claude"
			case "agy", "antigravity-cli":
				return "agy"
			case "codex", "codex-cli":
				return "codex"
			}
		}
	}

	return "agy"
}

func normalizeAVID(id string) string {
	id = strings.TrimSpace(id)
	return strings.TrimPrefix(id, "av:")
}

func normalizeLegacyClaudeAVID(avID string) string {
	avID = strings.TrimSpace(avID)
	return strings.TrimPrefix(avID, "claude-code:")
}

func extractRawCID(avID string) string {
	avID = normalizeAVID(avID)
	if idx := strings.Index(avID, ":"); idx >= 0 && idx+1 < len(avID) {
		return avID[idx+1:]
	}
	return avID
}

// handleSyncSessionContinuation is the tree's "立即同步父子关系": it pushes the
// unsynced parent relation of live tmux session {tmuxID} to AgentsView now, also
// when it had failed (see tree.ContinuationSyncer.SyncSessionNow). The response's
// status is the row's status afterwards: "synced", "pending" (AgentsView has not
// ingested the child yet; the syncer keeps trying) or "failed" (with error), or
// "cleared" when no unsynced relation is left for the session.
func (s *Server) handleSyncSessionContinuation(w http.ResponseWriter, r *http.Request) {
	if s.deps.Syncer == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "continuation syncer unavailable")
		return
	}
	tmuxID := strings.TrimSpace(r.PathValue("tmuxID"))
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		TmuxCreatedAt int64 `json:"tmux_created_at"`
	}
	if r.Body != nil {
		if err := decodeJSONBody(r, &req, 64<<10); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}
	}
	ctx := r.Context()
	row, found, err := s.deps.Syncer.SyncSessionNow(ctx, tmuxID, req.TmuxCreatedAt)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found {
		// Nothing unsynced is left for the session (it may have synced meanwhile).
		writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
		return
	}
	resp := map[string]string{"status": row.Status}
	if row.Status == "failed" && row.ErrorMessage != "" {
		resp["error"] = row.ErrorMessage
	}
	writeJSON(w, http.StatusOK, resp)
}
