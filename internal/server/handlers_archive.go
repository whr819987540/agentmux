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

// bookkeepingTimeout bounds the store / tmux bookkeeping that follows a tmux
// session being created or killed.
const bookkeepingTimeout = 10 * time.Second

// detachedContext returns a context for the bookkeeping after tmux acted (R3-M-01):
// it keeps ctx's values but not its cancellation, so a client that goes away (or
// AgentMux shutting down) cannot leave the archive, continuations or workspaces
// half-updated for a session that exists. Shutdown waits for in-flight handlers
// and background tasks before it closes the store.
func detachedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
}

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
	// AlreadyRunning: the conversation already ran in TmuxSessionID, so nothing was
	// started and the lost row now points at that session (R3-M-01).
	AlreadyRunning bool `json:"already_running,omitempty"`
	// Warnings lists bookkeeping that failed after the tmux session was created
	// (R3-M-01): the session runs, but e.g. its workspace membership did not move.
	Warnings []string `json:"warnings,omitempty"`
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
//
// R3-M-01: one conversation is resumed at most once. Rows whose conversation
// already runs in a live session resolve to that session instead of starting a
// second agent on the same transcript; when several lost rows (generations) share a
// conversation, the newest is restored and the older ones resolve to it.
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
	var selected []store.SessionArchive
	found := make(map[int64]bool, len(rows))
	for _, row := range rows {
		if !all && !want[row.ID] {
			continue
		}
		found[row.ID] = true
		selected = append(selected, row)
	}

	running := s.runningConversations(ctx)
	results := make([]restoreArchiveResult, 0, len(selected))
	for _, row := range newestGenerationFirst(selected) {
		results = append(results, s.restoreArchivedSession(ctx, row, profiles[row.ID], running))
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

// runningSession is a live tmux session running an agent conversation.
type runningSession struct {
	id   store.TmuxIdentity
	name string
}

// runningConversations maps the conversation ID (archive.ResumeCID) of every live
// agent session the archive knows to its session.
func (s *Server) runningConversations(ctx context.Context) map[string]runningSession {
	out := make(map[string]runningSession)
	active, err := s.deps.Store.ListSessionArchive(ctx, store.ArchiveActive)
	if err != nil {
		return out
	}
	for _, row := range active {
		if !archive.IsAgentType(row.AgentType) {
			continue
		}
		if cid := archive.ResumeCID(row); cid != "" {
			out[cid] = runningSession{id: row.Identity(), name: row.SessionName}
		}
	}
	return out
}

// newestGenerationFirst keeps rows in order, except that every row of a
// conversation follows that conversation's newest row (R3-M-01).
func newestGenerationFirst(rows []store.SessionArchive) []store.SessionArchive {
	newest := make(map[string]store.SessionArchive)
	for _, row := range rows {
		if !archive.IsAgentType(row.AgentType) {
			continue
		}
		cid := archive.ResumeCID(row)
		if cid == "" {
			continue
		}
		if cur, ok := newest[cid]; !ok || row.TmuxCreatedAt > cur.TmuxCreatedAt ||
			(row.TmuxCreatedAt == cur.TmuxCreatedAt && row.ID > cur.ID) {
			newest[cid] = row
		}
	}
	out := make([]store.SessionArchive, 0, len(rows))
	var older []store.SessionArchive
	for _, row := range rows {
		cid := ""
		if archive.IsAgentType(row.AgentType) {
			cid = archive.ResumeCID(row)
		}
		if cid != "" && newest[cid].ID != row.ID {
			older = append(older, row)
			continue
		}
		out = append(out, row)
	}
	return append(out, older...)
}

// restoreArchivedSession brings one lost session back in a new tmux session: AGY /
// Claude resume their conversation under the recorded account (never replaying the
// original command), shells get a fresh shell in the recorded directory. Name,
// project, name origin and collapsed state are restored and workspace membership
// and unsynced continuations are moved to the new tmux identity. Only the agent
// pane comes back: other windows / panes and scrollback are not saved.
//
// R3-M-01: the row is claimed (lost -> restoring) before tmux is asked for the
// session, and everything after the session exists runs on a detached context, so
// a cancelled request can neither leave a restored session's row lost (offered
// again, resumed twice) nor skip moving its workspaces and continuation. Failed
// bookkeeping is reported in Warnings. running is updated with the conversation
// this restore resumes.
func (s *Server) restoreArchivedSession(ctx context.Context, row store.SessionArchive, profileOverride string, running map[string]runningSession) restoreArchiveResult {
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
	if plan.Kind == archive.RestoreResume {
		if cur, ok := running[plan.ResumeCID]; ok {
			return s.resolveToRunningSession(ctx, row, cur, res)
		}
	}

	cwd := s.resolveRestoreCWD(row)
	name, origin, err := s.resolveRestoreName(ctx, row)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	claimed, err := s.deps.Store.ClaimSessionArchiveRestore(ctx, row.ID, time.Now())
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if !claimed {
		res.Error = "session is not recoverable (already restored or dismissed)"
		return res
	}
	sess, err := s.deps.Tmux.NewSession(ctx, tmux.NewSessionOpts{
		Name:       name,
		CWD:        cwd,
		CCProject:  row.CCProject,
		NameOrigin: origin,
		Command:    plan.ShellCommand,
	})
	bctx, cancel := detachedContext(ctx)
	defer cancel()
	if err != nil {
		if _, relErr := s.deps.Store.ReleaseSessionArchiveRestore(bctx, row.ID, time.Now()); relErr != nil {
			log.Printf("session archive: release archived session %d after a failed restore: %v", row.ID, relErr)
		}
		res.Error = fmt.Sprintf("create tmux session: %v", err)
		return res
	}
	res.OK = true
	res.TmuxSessionID = sess.ID
	res.TmuxSessionName = sess.Name
	res.NodeKey = fmt.Sprintf("tmux:%s:%d", sess.ID, sess.CreatedAt)
	warn := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		res.Warnings = append(res.Warnings, msg)
		log.Printf("session archive: restore of archived session %d: %s", row.ID, msg)
	}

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
			running[plan.ResumeCID] = runningSession{id: newID, name: sess.Name}
		}
	}
	if err := s.deps.Store.RecordSessionLaunch(bctx, launched, now); err != nil {
		warn("record restored session %s: %v", sess.ID, err)
	}
	if ok, err := s.deps.Store.MarkSessionArchiveRestored(bctx, row.ID, sess.ID, sess.CreatedAt, now); err != nil || !ok {
		warn("mark archived session restored: ok=%v err=%v", ok, err)
	}

	if row.Hidden {
		if err := s.deps.Store.HideSession(bctx, store.HiddenSession{
			TmuxSessionID:   sess.ID,
			TmuxCreatedAt:   sess.CreatedAt,
			TmuxSessionName: sess.Name,
		}); err != nil {
			warn("re-collapse restored session %s: %v", sess.ID, err)
		} else if s.deps.StateMachine != nil {
			s.deps.StateMachine.SetSessionHidden(sess.ID, true)
		}
	}
	if _, err := s.deps.Store.RebindWorkspaceMembers(bctx, row.Identity(), newID); err != nil {
		warn("move workspace membership to %s: %v", sess.ID, err)
	}
	if err := s.deps.Store.RebindSessionOrder(bctx, row.Identity(), newID); err != nil {
		warn("move manual order to %s: %v", sess.ID, err)
	}
	if err := s.rebindNotes(bctx, row.Identity(), newID); err != nil {
		warn("move notes to %s: %v", sess.ID, err)
	}
	if err := s.rebindFolders(bctx, row.Identity(), newID); err != nil {
		warn("move folders to %s: %v", sess.ID, err)
	}

	moved, err := s.deps.Store.MovePendingContinuation(bctx, row.Identity(), newID, sess.Name, row.AVSessionID)
	if err != nil {
		warn("move pending continuation to %s: %v", sess.ID, err)
	}
	if !moved && plan.Kind == archive.RestoreFreshAgent && row.ParentAVSessionID != "" {
		// The child never got a conversation ID, so its pending relation was pruned
		// with the tmux session: re-create it as derive would.
		if _, err := s.deps.Store.UpsertPendingContinuation(bctx, store.PendingContinuation{
			TmuxSessionID:     sess.ID,
			TmuxSessionName:   sess.Name,
			TmuxCreatedAt:     sess.CreatedAt,
			AgentType:         plan.AgentType,
			ProfileID:         plan.ProfileID,
			ChildPaneID:       s.findSessionPaneID(bctx, sess.ID),
			ParentAVSessionID: row.ParentAVSessionID,
			Status:            "pending",
		}); err == nil {
			moved = true
		} else {
			warn("re-create pending continuation for %s: %v", sess.ID, err)
		}
	}
	if moved && s.deps.Syncer != nil {
		s.deps.Syncer.Trigger()
	}

	if plan.PrefillText != "" {
		paneID := s.findSessionPaneID(bctx, sess.ID)
		go s.prefillWhenReady(sess.ID, paneID, plan.AgentType, plan.LaunchMode, plan.PrefillText)
	}
	return res
}

// resolveToRunningSession settles a lost row whose conversation already runs in
// cur: nothing is started, the row is marked restored into cur and its workspace
// membership follows (R3-M-01).
func (s *Server) resolveToRunningSession(ctx context.Context, row store.SessionArchive, cur runningSession, res restoreArchiveResult) restoreArchiveResult {
	ok, err := s.deps.Store.MarkSessionArchiveRestoredAs(ctx, row.ID, cur.id,
		fmt.Sprintf("conversation already running as %s", cur.id.TmuxSessionID), time.Now())
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if !ok {
		res.Error = "session is not recoverable (already restored or dismissed)"
		return res
	}
	res.OK = true
	res.AlreadyRunning = true
	res.TmuxSessionID = cur.id.TmuxSessionID
	res.TmuxSessionName = cur.name
	res.NodeKey = fmt.Sprintf("tmux:%s:%d", cur.id.TmuxSessionID, cur.id.TmuxCreatedAt)
	if row.AVSessionID != "" {
		res.NodeKey = "av:" + row.AVSessionID
	}
	if _, err := s.deps.Store.RebindWorkspaceMembers(ctx, row.Identity(), cur.id); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("move workspace membership to %s: %v", cur.id.TmuxSessionID, err))
	}
	if err := s.deps.Store.RebindSessionOrder(ctx, row.Identity(), cur.id); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("move manual order to %s: %v", cur.id.TmuxSessionID, err))
	}
	if err := s.rebindNotes(ctx, row.Identity(), cur.id); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("move notes to %s: %v", cur.id.TmuxSessionID, err))
	}
	if err := s.rebindFolders(ctx, row.Identity(), cur.id); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("move folders to %s: %v", cur.id.TmuxSessionID, err))
	}
	return res
}

// rebindNotes moves a lost session's notes to the session that replaces it and tells
// clients to reload the note list (R4-server-03).
func (s *Server) rebindNotes(ctx context.Context, from, to store.TmuxIdentity) error {
	moved, err := s.deps.Store.RebindNotes(ctx, from, to)
	if err != nil {
		return err
	}
	if moved > 0 {
		s.broadcastNotesUpdated("reanchored", "", 0, "")
	}
	return nil
}

func (s *Server) rebindFolders(ctx context.Context, from, to store.TmuxIdentity) error {
	moved, err := s.deps.Store.RebindFolders(ctx, from, to)
	if err != nil {
		return err
	}
	if moved > 0 {
		s.broadcastFoldersUpdated("rebound", "", "")
	}
	return nil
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
