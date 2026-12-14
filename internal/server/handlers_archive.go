package server

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/whr-pc/agentmux/internal/archive"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// archiveRestoreMu serializes restores and dismissals, so a double click or two
// browser tabs cannot restore the same lost session twice.
var archiveRestoreMu sync.Mutex

// autoRestoreTimeout bounds the restores run at startup.
const autoRestoreTimeout = 2 * time.Minute

type sessionArchiveListResponse struct {
	Sessions []store.SessionArchive `json:"sessions"`
}

type recoverableSessionsResponse struct {
	Sessions []archive.RecoverableSession `json:"sessions"`
}

type restoreArchiveRequest struct {
	IDs []int64 `json:"ids"`
	All bool    `json:"all"`
	// Profiles optionally overrides the account per archive ID (as a string key).
	Profiles map[string]string `json:"profiles,omitempty"`
}

type restoreArchiveResult struct {
	ID              int64  `json:"id"`
	OK              bool   `json:"ok"`
	Error           string `json:"error,omitempty"`
	RestoreKind     string `json:"restore_kind,omitempty"`
	TmuxSessionID   string `json:"tmux_session_id,omitempty"`
	TmuxSessionName string `json:"tmux_session_name,omitempty"`
	NodeKey         string `json:"node_key,omitempty"`
}

type restoreArchiveResponse struct {
	Results  []restoreArchiveResult `json:"results"`
	Restored int                    `json:"restored"`
	Failed   int                    `json:"failed"`
}

type dismissArchiveRequest struct {
	IDs []int64 `json:"ids"`
	All bool    `json:"all"`
}

// handleListSessionArchive returns archived sessions, optionally filtered by
// ?status=lost,exited,...
func (s *Server) handleListSessionArchive(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var statuses []string
	for _, st := range strings.Split(r.URL.Query().Get("status"), ",") {
		if st = strings.TrimSpace(st); st != "" {
			statuses = append(statuses, st)
		}
	}
	rows, err := s.deps.Store.ListSessionArchive(r.Context(), statuses...)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if rows == nil {
		rows = []store.SessionArchive{}
	}
	writeJSON(w, http.StatusOK, sessionArchiveListResponse{Sessions: rows})
}

// handleListRecoverableSessions returns the lost sessions that can be restored.
func (s *Server) handleListRecoverableSessions(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	rows, err := s.deps.Store.ListSessionArchive(r.Context(), store.ArchiveLost)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]archive.RecoverableSession, 0, len(rows))
	for _, row := range rows {
		out = append(out, archive.ToRecoverable(row, s.deps.Registry))
	}
	writeJSON(w, http.StatusOK, recoverableSessionsResponse{Sessions: out})
}

func (s *Server) handleRestoreArchivedSessions(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil || s.deps.Tmux == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "service unavailable")
		return
	}
	var req restoreArchiveRequest
	if err := decodeJSONBody(r, &req, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if !req.All && len(req.IDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "ids or all is required")
		return
	}
	profiles := make(map[int64]string, len(req.Profiles))
	for k, v := range req.Profiles {
		id, err := strconv.ParseInt(strings.TrimSpace(k), 10, 64)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid profiles key %q", k))
			return
		}
		profiles[id] = strings.TrimSpace(v)
	}
	results, err := s.restoreArchivedSessions(r.Context(), req.IDs, req.All, profiles)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp := restoreArchiveResponse{Results: results}
	for _, res := range results {
		if res.OK {
			resp.Restored++
		} else {
			resp.Failed++
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDismissArchivedSessions(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req dismissArchiveRequest
	if err := decodeJSONBody(r, &req, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if !req.All && len(req.IDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "ids or all is required")
		return
	}
	ctx := r.Context()
	archiveRestoreMu.Lock()
	ids := req.IDs
	if req.All {
		rows, err := s.deps.Store.ListSessionArchive(ctx, store.ArchiveLost)
		if err != nil {
			archiveRestoreMu.Unlock()
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		ids = ids[:0]
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
	}
	n, err := s.deps.Store.DismissSessionArchive(ctx, ids, time.Now())
	archiveRestoreMu.Unlock()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n > 0 && s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("sessions_dismissed")
	}
	writeJSON(w, http.StatusOK, map[string]int64{"dismissed": n})
}

// AutoRestoreOnStartup restores every lost session when the auto_restore_sessions
// preference is on. It is called once, after the session archive's first complete
// poll since AgentMux started.
func (s *Server) AutoRestoreOnStartup(ctx context.Context) {
	if s.deps.Store == nil || s.deps.Tmux == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, autoRestoreTimeout)
	defer cancel()
	prefs, err := s.deps.Store.GetPreferences(ctx)
	if err != nil || !prefs.AutoRestoreSessions {
		return
	}
	results, err := s.restoreArchivedSessions(ctx, nil, true, nil)
	if err != nil {
		log.Printf("session archive: auto-restore failed: %v", err)
		return
	}
	if len(results) == 0 {
		return
	}
	restored := 0
	for _, res := range results {
		if res.OK {
			restored++
		} else {
			log.Printf("session archive: auto-restore of archived session %d failed: %s", res.ID, res.Error)
		}
	}
	log.Printf("session archive: auto-restored %d of %d lost session(s)", restored, len(results))
}

// restoreArchivedSessions restores the lost sessions with the given archive IDs
// (or all of them), oldest first.
func (s *Server) restoreArchivedSessions(ctx context.Context, ids []int64, all bool, profiles map[int64]string) ([]restoreArchiveResult, error) {
	archiveRestoreMu.Lock()
	defer archiveRestoreMu.Unlock()

	rows, err := s.deps.Store.ListSessionArchive(ctx, store.ArchiveLost)
	if err != nil {
		return nil, err
	}
	want := make(map[int64]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	results := make([]restoreArchiveResult, 0, len(rows))
	found := make(map[int64]bool, len(rows))
	for _, row := range rows {
		if !all && !want[row.ID] {
			continue
		}
		found[row.ID] = true
		results = append(results, s.restoreArchivedSession(ctx, row, profiles[row.ID]))
	}
	if !all {
		for _, id := range ids {
			if !found[id] {
				found[id] = true
				results = append(results, restoreArchiveResult{ID: id, Error: "session is not recoverable (unknown, already restored or dismissed)"})
			}
		}
	}

	anyRestored := false
	for _, res := range results {
		anyRestored = anyRestored || res.OK
	}
	if anyRestored && s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("sessions_restored")
	}
	return results, nil
}

// restoreArchivedSession brings one lost session back in a new tmux session: AGY /
// Claude resume their conversation under the recorded account (never replaying the
// original command), shells get a fresh shell in the recorded directory. Name,
// project, name origin and collapsed state are restored and workspace membership
// and unsynced continuations are moved to the new tmux identity. Only the agent
// pane comes back: other windows / panes and scrollback are not saved.
func (s *Server) restoreArchivedSession(ctx context.Context, row store.SessionArchive, profileOverride string) restoreArchiveResult {
	res := restoreArchiveResult{ID: row.ID}
	plan, err := archive.PlanRestore(row, s.deps.Registry, archive.PlanOptions{
		ProfileOverride:      profileOverride,
		ResolveProfileOnDisk: true,
	})
	res.RestoreKind = plan.Kind
	if err != nil {
		res.Error = err.Error()
		return res
	}

	cwd := s.resolveRestoreCWD(row)
	name, origin, err := s.resolveRestoreName(ctx, row)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	sess, err := s.deps.Tmux.NewSession(ctx, tmux.NewSessionOpts{
		Name:       name,
		CWD:        cwd,
		CCProject:  row.CCProject,
		NameOrigin: origin,
		Command:    plan.ShellCommand,
	})
	if err != nil {
		res.Error = fmt.Sprintf("create tmux session: %v", err)
		return res
	}
	res.OK = true
	res.TmuxSessionID = sess.ID
	res.TmuxSessionName = sess.Name
	res.NodeKey = fmt.Sprintf("tmux:%s:%d", sess.ID, sess.CreatedAt)

	now := time.Now()
	newID := store.TmuxIdentity{TmuxSessionID: sess.ID, TmuxCreatedAt: sess.CreatedAt}
	launched := store.SessionArchive{
		TmuxSessionID:     sess.ID,
		TmuxCreatedAt:     sess.CreatedAt,
		SessionName:       sess.Name,
		NameOrigin:        origin,
		CCProject:         row.CCProject,
		Project:           row.Project,
		CWD:               cwd,
		AgentType:         "shell",
		LaunchCommand:     plan.ShellCommand,
		LaunchMode:        plan.LaunchMode,
		LaunchSource:      store.LaunchSourceRestore,
		Hidden:            row.Hidden,
		ParentAVSessionID: row.ParentAVSessionID,
	}
	if launched.LaunchCommand == "" {
		launched.LaunchCommand = plan.PrefillText
	}
	if archive.IsAgentType(plan.AgentType) {
		launched.AgentType = plan.AgentType
		launched.ProfileID = plan.ProfileID
		if plan.Kind == archive.RestoreResume {
			launched.AVSessionID = row.AVSessionID
			launched.RawCID = plan.ResumeCID
			if row.AVSessionID != "" && plan.LaunchMode != "shell" {
				res.NodeKey = "av:" + row.AVSessionID
			}
		}
	}
	if err := s.deps.Store.RecordSessionLaunch(ctx, launched, now); err != nil {
		log.Printf("session archive: record restored session %s: %v", sess.ID, err)
	}
	if ok, err := s.deps.Store.MarkSessionArchiveRestored(ctx, row.ID, sess.ID, sess.CreatedAt, now); err != nil || !ok {
		log.Printf("session archive: mark archived session %d restored: ok=%v err=%v", row.ID, ok, err)
	}

	if row.Hidden {
		if err := s.deps.Store.HideSession(ctx, store.HiddenSession{
			TmuxSessionID:   sess.ID,
			TmuxCreatedAt:   sess.CreatedAt,
			TmuxSessionName: sess.Name,
		}); err != nil {
			log.Printf("session archive: re-collapse restored session %s: %v", sess.ID, err)
		} else if s.deps.StateMachine != nil {
			s.deps.StateMachine.SetSessionHidden(sess.ID, true)
		}
	}
	if _, err := s.deps.Store.RebindWorkspaceMembers(ctx, row.Identity(), newID); err != nil {
		log.Printf("session archive: move workspace membership to %s: %v", sess.ID, err)
	}

	moved, err := s.deps.Store.MovePendingContinuation(ctx, row.Identity(), newID, sess.Name)
	if err != nil {
		log.Printf("session archive: move pending continuation to %s: %v", sess.ID, err)
	}
	if !moved && plan.Kind == archive.RestoreFreshAgent && row.ParentAVSessionID != "" {
		// The child never got a conversation ID, so its pending relation was pruned
		// with the tmux session: re-create it as derive would.
		if _, err := s.deps.Store.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     sess.ID,
			TmuxSessionName:   sess.Name,
			TmuxCreatedAt:     sess.CreatedAt,
			AgentType:         plan.AgentType,
			ProfileID:         plan.ProfileID,
			ParentAVSessionID: row.ParentAVSessionID,
			Status:            "pending",
		}); err == nil {
			moved = true
		}
	}
	if moved && s.deps.Syncer != nil {
		s.deps.Syncer.Trigger()
	}

	if plan.PrefillText != "" {
		paneID := s.findSessionPaneID(ctx, sess.ID)
		go s.prefillWhenReady(sess.ID, paneID, plan.AgentType, plan.LaunchMode, plan.PrefillText)
	}
	return res
}

// resolveRestoreCWD returns the recorded working directory when it still exists,
// else the project's directory or the home directory.
func (s *Server) resolveRestoreCWD(row store.SessionArchive) string {
	if cwd := strings.TrimSpace(row.CWD); cwd != "" {
		if st, err := os.Stat(cwd); err == nil && st.IsDir() {
			return cwd
		}
	}
	return s.resolveCWD("", row.Project)
}

// resolveRestoreName picks the restored session's name and @agentmux_name_origin:
// the recorded name when it is free (keeping the recorded origin), otherwise
// "<name>-2", "<name>-3", ... for user-chosen names and the next free
// "<project>-N" for auto-generated ones.
func (s *Server) resolveRestoreName(ctx context.Context, row store.SessionArchive) (string, string, error) {
	recorded := strings.TrimSpace(row.SessionName)
	base := sanitizeTmuxName(recorded)
	manual := archive.NameIsManual(row)
	encode := func(name string) string {
		if name == recorded {
			return row.NameOrigin
		}
		if manual {
			return tmux.ManualNameOrigin(name)
		}
		return tmux.AutoNameOrigin(name)
	}

	existing := make(map[string]struct{})
	if sessions, err := s.deps.Tmux.ListSessions(ctx); err == nil {
		for _, ts := range sessions {
			existing[ts.Name] = struct{}{}
		}
	}
	if base != "" {
		if _, taken := existing[base]; !taken {
			return base, encode(base), nil
		}
		if manual {
			for i := 2; i < 1000; i++ {
				cand := fmt.Sprintf("%s-%d", base, i)
				if _, taken := existing[cand]; !taken {
					return cand, encode(cand), nil
				}
			}
		}
	}
	agentType := row.AgentType
	if !archive.IsAgentType(agentType) {
		agentType = "shell"
	}
	name, _, err := s.resolveNewSessionName(ctx, "", row.Project, agentType)
	if err != nil {
		return "", "", err
	}
	return name, tmux.AutoNameOrigin(name), nil
}

// recordSessionLaunch archives a session AgentMux just created (best effort).
func (s *Server) recordSessionLaunch(ctx context.Context, a store.SessionArchive) {
	if s.deps.Store == nil {
		return
	}
	if err := s.deps.Store.RecordSessionLaunch(ctx, a, time.Now()); err != nil {
		log.Printf("session archive: record %s: %v", a.TmuxSessionID, err)
	}
}

// launchCommandOf returns the command a launch plan runs (or types into a shell).
func launchCommandOf(shellCommand, prefillText string) string {
	if shellCommand != "" {
		return shellCommand
	}
	return prefillText
}
