package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

func TestWorkspacesCRUD_And_Backfill(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// Create workspace with mixed AV + transient tmux members
	ws, err := st.CreateWorkspace(ctx, Workspace{
		Name:           "Cross-Project Sprint",
		Color:          "#34d399",
		Description:    "Backend + Frontend",
		DefaultProject: "  fedlora_sec  ",
		DefaultCWD:     "  ~/projects/fedlora_sec  ",
		Members: []WorkspaceMember{
			{MemberKey: "av:antigravity-cli:root-a", AVSessionID: "antigravity-cli:root-a"},
			{MemberKey: "tmux:$25:1700000025", TmuxSessionID: "$25", TmuxCreatedAt: 1700000025},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if ws.ID == "" || ws.Name != "Cross-Project Sprint" || len(ws.Members) != 2 {
		t.Fatalf("unexpected created workspace: %+v", ws)
	}
	if ws.DefaultProject != "fedlora_sec" || ws.DefaultCWD != "~/projects/fedlora_sec" {
		t.Fatalf("expected trimmed defaults, got project=%q cwd=%q", ws.DefaultProject, ws.DefaultCWD)
	}

	// Backfill discovered AV ID for transient tmux member
	if _, err := st.SyncWorkspaceMembers(ctx, []LiveTerminal{liveTerminal("$25", 1700000025, "antigravity-cli:child-25")}); err != nil {
		t.Fatalf("SyncWorkspaceMembers: %v", err)
	}
	loaded, err := st.GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}
	foundBackfilled := false
	for _, m := range loaded.Members {
		if m.TmuxSessionID == "$25" && m.AVSessionID == "antigravity-cli:child-25" {
			foundBackfilled = true
		}
	}
	if !foundBackfilled {
		t.Fatalf("expected backfilled av_session_id on $25 member, got %+v", loaded.Members)
	}

	// Add member idempotently
	updated, err := st.AddWorkspaceMembers(ctx, ws.ID, []WorkspaceMember{
		{MemberKey: "av:antigravity-cli:root-b", AVSessionID: "antigravity-cli:root-b"},
		{MemberKey: "av:antigravity-cli:root-a", AVSessionID: "antigravity-cli:root-a"},
	})
	if err != nil {
		t.Fatalf("AddWorkspaceMembers: %v", err)
	}
	if len(updated.Members) != 3 {
		t.Fatalf("expected 3 members after idempotent add, got %d", len(updated.Members))
	}

	// Remove by AV session ID clears matching row even if member_key was tmux:...
	afterRemove, err := st.RemoveWorkspaceMembers(ctx, ws.ID, nil, []string{"antigravity-cli:child-25"}, nil)
	if err != nil {
		t.Fatalf("RemoveWorkspaceMembers: %v", err)
	}
	if len(afterRemove.Members) != 2 {
		t.Fatalf("expected 2 members after remove, got %+v", afterRemove.Members)
	}

	// Rename & replace members without touching default_project / default_cwd
	newName := "Unified Workspace"
	newMembers := []WorkspaceMember{{MemberKey: "av:antigravity-cli:only-one", AVSessionID: "antigravity-cli:only-one"}}
	patched, err := st.UpdateWorkspace(ctx, ws.ID, WorkspacePatch{
		Name:    &newName,
		Members: &newMembers,
	})
	if err != nil {
		t.Fatalf("UpdateWorkspace: %v", err)
	}
	if patched.Name != "Unified Workspace" || len(patched.Members) != 1 {
		t.Fatalf("unexpected patched workspace: %+v", patched)
	}
	if patched.DefaultProject != "fedlora_sec" || patched.DefaultCWD != "~/projects/fedlora_sec" {
		t.Fatalf("omitted defaults should be preserved, got project=%q cwd=%q", patched.DefaultProject, patched.DefaultCWD)
	}

	// Update default_project & default_cwd, then clear them explicitly
	nextProj := "agentmux"
	nextCWD := "~/projects/agentmux"
	patched, err = st.UpdateWorkspace(ctx, ws.ID, WorkspacePatch{
		DefaultProject: &nextProj,
		DefaultCWD:     &nextCWD,
	})
	if err != nil {
		t.Fatalf("UpdateWorkspace defaults: %v", err)
	}
	if patched.DefaultProject != "agentmux" || patched.DefaultCWD != "~/projects/agentmux" {
		t.Fatalf("expected updated defaults, got project=%q cwd=%q", patched.DefaultProject, patched.DefaultCWD)
	}
	empty := ""
	patched, err = st.UpdateWorkspace(ctx, ws.ID, WorkspacePatch{
		DefaultProject: &empty,
		DefaultCWD:     &empty,
	})
	if err != nil {
		t.Fatalf("UpdateWorkspace clear defaults: %v", err)
	}
	if patched.DefaultProject != "" || patched.DefaultCWD != "" {
		t.Fatalf("expected cleared defaults, got project=%q cwd=%q", patched.DefaultProject, patched.DefaultCWD)
	}

	// ListWorkspaces returns 1 workspace
	list, err := st.ListWorkspaces(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListWorkspaces = (%d, %v), want 1", len(list), err)
	}

	// Delete cascades members and returns ErrNotFound on second delete
	if err := st.DeleteWorkspace(ctx, ws.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	if err := st.DeleteWorkspace(ctx, ws.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteWorkspace err = %v, want ErrNotFound", err)
	}

	// Verify detach_other_clients preference default false and roundtrip true
	prefs, err := st.GetPreferences(ctx)
	if err != nil || prefs.DetachOtherClients {
		t.Fatalf("default DetachOtherClients = %v (err=%v), want false", prefs.DetachOtherClients, err)
	}
	prefs, err = st.UpdatePreferences(ctx, map[string]any{"detach_other_clients": true})
	if err != nil || !prefs.DetachOtherClients {
		t.Fatalf("updated DetachOtherClients = %v (err=%v), want true", prefs.DetachOtherClients, err)
	}
}

func TestRemoveWorkspaceMembers_PreservesDifferentTmuxCreatedAt(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// Seed workspace with:
	// - earlier recycled session $1 (created_at=100)
	// - current session $1 (created_at=200)
	// - legacy row $1 (created_at=0)
	// - another recycled session $2 (created_at=300) and $2 (created_at=400)
	ws, err := st.CreateWorkspace(ctx, Workspace{
		Name: "Recycle Safety",
		Members: []WorkspaceMember{
			{MemberKey: "tmux:$1:100", TmuxSessionID: "$1", TmuxCreatedAt: 100},
			{MemberKey: "tmux:$1:200", TmuxSessionID: "$1", TmuxCreatedAt: 200},
			{MemberKey: "tmux:$1:0", TmuxSessionID: "$1", TmuxCreatedAt: 0},
			{MemberKey: "av:cid-old", AVSessionID: "cid-old", TmuxSessionID: "$2", TmuxCreatedAt: 300},
			{MemberKey: "av:cid-new", AVSessionID: "cid-new", TmuxSessionID: "$2", TmuxCreatedAt: 400},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// 1. Web client style payload: member_keys carries "tmux:$1:200", tmux_session_ids carries bare "$1".
	// Must remove $1:200 and legacy $1:0, while strictly preserving $1:100.
	updated, err := st.RemoveWorkspaceMembers(ctx, ws.ID, []string{"tmux:$1:200"}, nil, []string{"$1"})
	if err != nil {
		t.Fatalf("RemoveWorkspaceMembers (memberKey hint): %v", err)
	}
	gotKeys := make(map[string]bool)
	for _, m := range updated.Members {
		gotKeys[m.MemberKey] = true
	}
	if !gotKeys["tmux:$1:100"] {
		t.Fatalf("expected recycled tmux:$1:100 to be preserved, got %+v", updated.Members)
	}
	if gotKeys["tmux:$1:200"] || gotKeys["tmux:$1:0"] {
		t.Fatalf("expected tmux:$1:200 and legacy tmux:$1:0 to be removed, got %+v", updated.Members)
	}

	// 2. Bare tmux_session_id "$1" with NO created_at hint must NOT delete tmux:$1:100.
	updated, err = st.RemoveWorkspaceMembers(ctx, ws.ID, nil, nil, []string{"$1"})
	if err != nil {
		t.Fatalf("RemoveWorkspaceMembers (bare): %v", err)
	}
	found100 := false
	for _, m := range updated.Members {
		if m.MemberKey == "tmux:$1:100" {
			found100 = true
		}
	}
	if !found100 {
		t.Fatalf("bare tmux_session_id unexpectedly wiped tmux:$1:100: %+v", updated.Members)
	}

	// 3. Qualified "$2:400" removes only $2@400 while preserving $2@300.
	updated, err = st.RemoveWorkspaceMembers(ctx, ws.ID, nil, nil, []string{"$2:400"})
	if err != nil {
		t.Fatalf("RemoveWorkspaceMembers (qualified $2:400): %v", err)
	}
	gotKeys = make(map[string]bool)
	for _, m := range updated.Members {
		gotKeys[m.MemberKey] = true
	}
	if gotKeys["av:cid-new"] {
		t.Fatalf("expected av:cid-new ($2:400) to be removed, got %+v", updated.Members)
	}
	if !gotKeys["av:cid-old"] || !gotKeys["tmux:$1:100"] {
		t.Fatalf("expected av:cid-old ($2:300) and tmux:$1:100 to be preserved, got %+v", updated.Members)
	}

	// 4. Qualified "tmux:$1:100" removes $1@100 cleanly.
	updated, err = st.RemoveWorkspaceMembers(ctx, ws.ID, nil, nil, []string{"tmux:$1:100"})
	if err != nil {
		t.Fatalf("RemoveWorkspaceMembers (qualified tmux:$1:100): %v", err)
	}
	if len(updated.Members) != 1 || updated.Members[0].MemberKey != "av:cid-old" {
		t.Fatalf("expected only av:cid-old remaining, got %+v", updated.Members)
	}
}

func TestWorkspacesMigration_AddsDefaultProjectAndCWDColumns(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Seed a legacy workspaces table without default_project / default_cwd.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := rawDB.Exec(`
CREATE TABLE workspaces (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    color       TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
INSERT INTO workspaces (id, name, color, description, sort_order)
VALUES ('ws_legacy', 'fedlora', '#f472b6', 'Legacy row', 1);`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed legacy schema: %v", err)
	}
	_ = rawDB.Close()

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open migrated store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	ws, err := st.GetWorkspace(ctx, "ws_legacy")
	if err != nil {
		t.Fatalf("GetWorkspace(ws_legacy): %v", err)
	}
	if ws.Name != "fedlora" || ws.DefaultProject != "" || ws.DefaultCWD != "" {
		t.Fatalf("unexpected migrated workspace: %+v", ws)
	}

	proj := "fedlora_sec"
	cwd := "~/projects/fedlora_sec"
	updated, err := st.UpdateWorkspace(ctx, "ws_legacy", WorkspacePatch{
		DefaultProject: &proj,
		DefaultCWD:     &cwd,
	})
	if err != nil {
		t.Fatalf("UpdateWorkspace after migration: %v", err)
	}
	if updated.DefaultProject != "fedlora_sec" || updated.DefaultCWD != "~/projects/fedlora_sec" {
		t.Fatalf("expected updated defaults after migration, got %+v", updated)
	}
}

func TestWorkspaceMembersMigration_LegacyLifecycleAndSync(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-members.db")

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := rawDB.Exec(`
CREATE TABLE workspaces (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    color           TEXT NOT NULL DEFAULT '',
    description     TEXT NOT NULL DEFAULT '',
    default_project TEXT NOT NULL DEFAULT '',
    default_cwd     TEXT NOT NULL DEFAULT '',
    sort_order      INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE TABLE workspace_members (
    workspace_id    TEXT NOT NULL,
    member_key      TEXT NOT NULL,
    av_session_id   TEXT NOT NULL DEFAULT '',
    tmux_session_id TEXT NOT NULL DEFAULT '',
    tmux_created_at INTEGER NOT NULL DEFAULT 0,
    added_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (workspace_id, member_key)
);
INSERT INTO workspaces (id, name, color, description, sort_order)
VALUES ('ws_old', 'Legacy WS', '#6e8efb', '', 1);
INSERT INTO workspace_members (workspace_id, member_key, av_session_id)
VALUES ('ws_old', 'av:agy:old-1', 'agy:old-1');`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed legacy schema: %v", err)
	}
	_ = rawDB.Close()

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open migrated store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// Migrated pre-existing member defaults to 'legacy'
	ws, err := st.GetWorkspace(ctx, "ws_old")
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}
	if len(ws.Members) != 1 || ws.Members[0].LifecycleState != WorkspaceMemberLifecycleLegacy {
		t.Fatalf("expected migrated member lifecycle=legacy, got %+v", ws.Members)
	}

	// Newly added member defaults to 'active'
	ws, err = st.AddWorkspaceMembers(ctx, "ws_old", []WorkspaceMember{
		{MemberKey: "av:agy:new-1", AVSessionID: "agy:new-1"},
	})
	if err != nil {
		t.Fatalf("AddWorkspaceMembers: %v", err)
	}
	states := map[string]string{}
	for _, m := range ws.Members {
		states[m.MemberKey] = m.LifecycleState
	}
	if states["av:agy:old-1"] != WorkspaceMemberLifecycleLegacy || states["av:agy:new-1"] != WorkspaceMemberLifecycleActive {
		t.Fatalf("unexpected lifecycle states: %+v", states)
	}

	// Guarded SyncWorkspaceMemberLifecycles respects FromStates
	changed, err := st.SyncWorkspaceMemberLifecycles(ctx, []WorkspaceLifecycleUpdate{
		{
			WorkspaceID:  "ws_old",
			AVSessionIDs: []string{"agy:new-1"},
			FromStates:   []string{WorkspaceMemberLifecycleActive},
			ToState:      WorkspaceMemberLifecyclePending,
		},
		{
			WorkspaceID:  "ws_old",
			AVSessionIDs: []string{"agy:old-1"},
			FromStates:   []string{WorkspaceMemberLifecycleActive}, // old-1 is legacy -> must not match
			ToState:      WorkspaceMemberLifecyclePending,
		},
	})
	if err != nil {
		t.Fatalf("SyncWorkspaceMemberLifecycles: %v", err)
	}
	if len(changed) != 1 || changed[0] != "ws_old" {
		t.Fatalf("changed = %v, want [ws_old]", changed)
	}
	ws, _ = st.GetWorkspace(ctx, "ws_old")
	for _, m := range ws.Members {
		states[m.MemberKey] = m.LifecycleState
	}
	if states["av:agy:old-1"] != WorkspaceMemberLifecycleLegacy || states["av:agy:new-1"] != WorkspaceMemberLifecyclePending {
		t.Fatalf("after sync states = %+v", states)
	}

	// SetWorkspaceMembersLifecycle transitions pending -> retained
	ws, err = st.SetWorkspaceMembersLifecycle(ctx, "ws_old", nil, []string{"agy:new-1"}, WorkspaceMemberLifecycleRetained)
	if err != nil {
		t.Fatalf("SetWorkspaceMembersLifecycle: %v", err)
	}
	for _, m := range ws.Members {
		if m.MemberKey == "av:agy:new-1" && m.LifecycleState != WorkspaceMemberLifecycleRetained {
			t.Fatalf("expected retained, got %q", m.LifecycleState)
		}
	}
}

func liveTerminal(tmuxID string, created int64, avID string, otherAVs ...string) LiveTerminal {
	return LiveTerminal{
		TmuxIdentity:      TmuxIdentity{TmuxSessionID: tmuxID, TmuxCreatedAt: created},
		AVSessionID:       avID,
		OtherAVSessionIDs: otherAVs,
	}
}

func TestSyncWorkspaceMembers_MovesConversationKeyedMembers(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	member := func(id, tmuxID string, created int64) WorkspaceMember {
		return WorkspaceMember{MemberKey: "av:" + id, AVSessionID: id, TmuxSessionID: tmuxID, TmuxCreatedAt: created}
	}
	a, err := st.CreateWorkspace(ctx, Workspace{Name: "A", Members: []WorkspaceMember{
		member("x", "$5", 105),
		member("y", "", 0),       // a member of its own: it outlasts the terminal's visit (R4-tree-01)
		member("older", "$5", 1), // an earlier session that had the same tmux ID
		member("unknown", "$5", 0),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := st.SyncWorkspaceMembers(ctx, []LiveTerminal{liveTerminal("$5", 105, "y")}); err != nil || n != 1 {
		t.Fatalf("SyncWorkspaceMembers = %d, %v, want 1 row", n, err)
	}
	got, _ := st.GetWorkspace(ctx, a.ID)
	if keys := memberKeys(got); len(keys) != 4 || keys[0] != "av:older" || keys[1] != "av:unknown" || keys[2] != "av:y" || keys[3] != "tmux:$5:105" {
		t.Fatalf("members = %v", keys)
	}
	for _, m := range got.Members {
		if m.MemberKey == "tmux:$5:105" && (m.AVSessionID != "y" || m.TmuxSessionID != "$5" || m.TmuxCreatedAt != 105) {
			t.Fatalf("moved member lost its terminal: %+v", m)
		}
	}
	if n, err := st.SyncWorkspaceMembers(ctx, []LiveTerminal{liveTerminal("$5", 105, "y")}); err != nil || n != 0 {
		t.Fatalf("second sync = %d, %v, want nothing to do", n, err)
	}
	if n, err := st.SyncWorkspaceMembers(ctx, []LiveTerminal{liveTerminal("$5", 105, "z")}); err != nil || n != 1 {
		t.Fatalf("sync after leaving y = %d, %v, want 1 row", n, err)
	}
	got, _ = st.GetWorkspace(ctx, a.ID)
	if keys := memberKeys(got); len(keys) != 4 || keys[2] != "av:y" {
		t.Fatalf("members after leaving y = %v, want y still there", keys)
	}
}

// R4-tree-01: which terminal a membership ends up with. Members and terminals are written
// "key=conversation@terminal"; "$1" is alive, "$1old" an earlier session with that ID.
func TestSyncMemberRows_Rebind(t *testing.T) {
	tmuxOf := func(s string) (string, int64) {
		if s == "" {
			return "", 0
		}
		if id, old := strings.CutSuffix(s, "old"); old {
			return id, 1
		}
		return s, 100
	}
	for _, tc := range []struct {
		name    string
		members []string
		live    []LiveTerminal
		want    []string
	}{
		{"revived in another terminal", []string{"av:x=x@$1old"},
			[]LiveTerminal{liveTerminal("$2", 100, "x")}, []string{"av:x=x@$2"}},
		{"revived, never had a terminal", []string{"av:x=x@"},
			[]LiveTerminal{liveTerminal("$2", 100, "x")}, []string{"av:x=x@$2"}},
		{"revived in the workspace: both rows become one", []string{"av:x=x@$1old", "tmux:$2:100=x@$2"},
			[]LiveTerminal{liveTerminal("$2", 100, "x")}, []string{"tmux:$2:100=x@$2"}},
		{"the same, keyed by the old terminal", []string{"tmux:$1:1=x@$1old", "tmux:$2:100=x@$2"},
			[]LiveTerminal{liveTerminal("$2", 100, "x")}, []string{"tmux:$2:100=x@$2"}},
		{"still runs in its own terminal too", []string{"av:x=x@$1"},
			[]LiveTerminal{liveTerminal("$2", 100, "x"), liveTerminal("$1", 100, "x")}, []string{"av:x=x@$1"}},
		{"runs in an inactive pane of its own terminal", []string{"av:x=x@$1"},
			[]LiveTerminal{liveTerminal("$1", 100, "z", "x"), liveTerminal("$2", 100, "x")}, []string{"av:x=x@$1"}},
		{"resumed elsewhere, the shell stays", []string{"av:x=x@$1"},
			[]LiveTerminal{liveTerminal("$1", 100, ""), liveTerminal("$2", 100, "x")}, []string{"av:x=x@$2", "tmux:$1:100=@$1"}},
		{"resumed elsewhere, its terminal runs z", []string{"av:x=x@$1"},
			[]LiveTerminal{liveTerminal("$1", 100, "z"), liveTerminal("$2", 100, "x")}, []string{"av:x=x@$2", "tmux:$1:100=z@$1"}},
		{"two members swap conversations", []string{"av:x=x@$1", "av:y=y@$2"},
			[]LiveTerminal{liveTerminal("$1", 100, "y"), liveTerminal("$2", 100, "x")}, []string{"av:x=x@$2", "av:y=y@$1"}},
		{"a member comes to an exited member", []string{"av:x=x@$1", "av:z=z@$3old"},
			[]LiveTerminal{liveTerminal("$1", 100, "z")}, []string{"av:z=z@", "tmux:$1:100=z@$1"}},
		{"the same, keyed by its terminal", []string{"av:x=x@$1", "tmux:$3:1=z@$3old"},
			[]LiveTerminal{liveTerminal("$1", 100, "z")}, []string{"av:z=z@", "tmux:$1:100=z@$1"}},
		{"nothing of it is live", []string{"av:x=x@$1old", "tmux:$3:1=@$3old"},
			[]LiveTerminal{liveTerminal("$1", 100, "z")}, []string{"av:x=x@$1old", "tmux:$3:1=@$3old"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rows []*memberRow
			for _, m := range tc.members {
				key, rest, _ := strings.Cut(m, "=")
				av, term, _ := strings.Cut(rest, "@")
				id, created := tmuxOf(term)
				rows = append(rows, &memberRow{workspaceID: "w", storedKey: key, WorkspaceMember: WorkspaceMember{
					MemberKey: key, AVSessionID: av, TmuxSessionID: id, TmuxCreatedAt: created, LifecycleState: WorkspaceMemberLifecycleActive,
				}})
			}
			after := applyMemberSync(rows, tc.live)
			var got []string
			for _, r := range after {
				term := r.TmuxSessionID
				if r.TmuxCreatedAt == 1 {
					term += "old"
				}
				got = append(got, r.MemberKey+"="+r.AVSessionID+"@"+term)
			}
			sort.Strings(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("members = %v, want %v", got, tc.want)
			}
			if again := syncMemberRows(after, indexLiveTerminals(tc.live)); len(again) != 0 {
				t.Fatalf("a second sync changed %d rows", len(again))
			}
		})
	}
}

// applyMemberSync returns the rows as SyncWorkspaceMembers would store them.
func applyMemberSync(rows []*memberRow, live []LiveTerminal) []*memberRow {
	changed := syncMemberRows(rows, indexLiveTerminals(live))
	var out []*memberRow
	for _, r := range rows {
		if !r.changed {
			out = append(out, r)
		}
	}
	for _, r := range changed {
		if !r.dropped {
			out = append(out, &memberRow{WorkspaceMember: r.WorkspaceMember, workspaceID: r.workspaceID, storedKey: r.MemberKey})
		}
	}
	return out
}

// Whatever the rows and terminals, a sync settles at once (steady polls write nothing),
// never produces a duplicate key, keeps every member terminal a member, and loses a
// conversation only when the terminal it was bound to moved on to another one.
func TestSyncMemberRows_Invariants(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 1))
	convs := []string{"a", "b", "c", "d"}
	for i := 0; i < 20000; i++ {
		var live []LiveTerminal
		for n := 1; n <= 4; n++ {
			if rng.IntN(3) == 0 {
				continue
			}
			lt := liveTerminal(fmt.Sprintf("$%d", n), 100, "")
			if rng.IntN(4) > 0 {
				lt.AVSessionID = convs[rng.IntN(len(convs))]
				if rng.IntN(6) == 0 {
					lt.OtherAVSessionIDs = []string{convs[rng.IntN(len(convs))]}
				}
			}
			live = append(live, lt)
		}
		var rows []*memberRow
		seen := map[string]bool{}
		for n := rng.IntN(6); n > 0; n-- {
			m := WorkspaceMember{TmuxSessionID: fmt.Sprintf("$%d", 1+rng.IntN(4)), TmuxCreatedAt: 1 + 99*int64(rng.IntN(2)), LifecycleState: WorkspaceMemberLifecycleActive}
			if rng.IntN(4) > 0 {
				m.AVSessionID = convs[rng.IntN(len(convs))]
			}
			if m.AVSessionID != "" && rng.IntN(2) == 0 {
				m.MemberKey = "av:" + m.AVSessionID
				if rng.IntN(3) == 0 {
					m.TmuxSessionID, m.TmuxCreatedAt = "", 0
				}
			} else {
				m.MemberKey = fmt.Sprintf("tmux:%s:%d", m.TmuxSessionID, m.TmuxCreatedAt)
			}
			if !seen[m.MemberKey] {
				seen[m.MemberKey] = true
				rows = append(rows, &memberRow{WorkspaceMember: m, workspaceID: "w", storedKey: m.MemberKey})
			}
		}
		describe := func(rows []*memberRow) string {
			var sb strings.Builder
			for _, r := range rows {
				fmt.Fprintf(&sb, "%s=%s@%s:%d ", r.MemberKey, r.AVSessionID, r.TmuxSessionID, r.TmuxCreatedAt)
			}
			return sb.String()
		}
		before := describe(rows)
		idx := indexLiveTerminals(live)
		w := memberSync{live: idx}
		mustStay := map[string]bool{}         // conversations no live terminal left
		terminals := map[*LiveTerminal]bool{} // member terminals
		for _, r := range rows {
			from := w.terminal(r)
			if from != nil {
				terminals[from] = true
			}
			if r.AVSessionID != "" && (from == nil || from.AVSessionID == "" || from.runs(r.AVSessionID)) {
				mustStay[r.AVSessionID] = true
			}
		}

		after := applyMemberSync(rows, live)
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("case %d: %s\nlive   %+v\nbefore %s\nafter  %s", i, fmt.Sprintf(format, args...), live, before, describe(after))
		}
		w.rows = after
		keys, held := map[string]bool{}, map[string]bool{}
		for _, r := range after {
			if keys[r.MemberKey] {
				fail("duplicate key %s", r.MemberKey)
			}
			keys[r.MemberKey], held[r.AVSessionID] = true, true
		}
		for term := range terminals {
			if !w.hasTerminal(term) {
				fail("terminal %s is no longer a member", term.TmuxSessionID)
			}
		}
		for id := range mustStay {
			if !held[id] {
				fail("conversation %s is no longer a member", id)
			}
		}
		for id, term := range idx.byAV {
			if held[id] && len(term.OtherAVSessionIDs) == 0 && !w.runningMember(id) {
				fail("no member follows the terminal running %s", id)
			}
		}
		if again := syncMemberRows(after, idx); len(again) != 0 {
			fail("a second sync changed %s", describe(again))
		}
	}
}
