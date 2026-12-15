package tree

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
	_ "modernc.org/sqlite"
)

func encodeForkRefProto(refType uint64, convID string) []byte {
	var b []byte
	b = binary.AppendUvarint(b, (5<<3)|0)
	b = binary.AppendUvarint(b, refType)
	b = binary.AppendUvarint(b, (6<<3)|2)
	b = binary.AppendUvarint(b, uint64(len(convID)))
	b = append(b, convID...)
	return b
}

func drainTreeUpdatedEvents(ch <-chan state.SSEEvent) []state.TreeUpdatedPayload {
	var out []state.TreeUpdatedPayload
	for {
		select {
		case evt := <-ch:
			if evt.Event == "tree_updated" {
				if p, ok := evt.Data.(state.TreeUpdatedPayload); ok {
					out = append(out, p)
				}
			}
		default:
			return out
		}
	}
}

func TestPollLiveSessionsDetectsParentSessionIDAndContinuationsAndGhostAncestors(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const (
		childCID = "cid-fork-child"
		childAV  = "antigravity-cli:" + childCID
		parentAV = "antigravity-cli:parent-1"
		gp1AV    = "antigravity-cli:gp-1"
		gp2AV    = "antigravity-cli:gp-2"
	)

	reg := makeTestAGYRegistry(t, map[int]string{101: childCID})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "agentmux-1", CreatedAt: 1001, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-1")},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101, CWD: "/work/agentmux"},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			childAV: {ID: childAV, Agent: "antigravity-cli"},
		},
	}
	sm := state.NewMachine(st)
	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, sm)

	_, subCh, cancel := sm.Subscribe()
	defer cancel()

	// 1. Initial baseline poll (no parent).
	live, err := b.PollLiveSessions(ctx)
	if err != nil || len(live) != 1 || live[0].AVParentChain != "" {
		t.Fatalf("initial poll = %+v, %v", live, err)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 0 {
		t.Fatalf("unexpected initial tree_updated: %+v", evts)
	}

	// 2. AgentsView ingests native ParentSessionID -> PollTick broadcasts tree_updated.
	av.sessions[childAV] = agentsview.Session{ID: childAV, Agent: "antigravity-cli", ParentSessionID: parentAV}
	live, err = b.PollLiveSessions(ctx)
	if err != nil || live[0].AVParentChain != parentAV {
		t.Fatalf("after native parent = %+v, %v", live, err)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 1 || evts[0].Reason != "sessions_changed" {
		t.Fatalf("expected tree_updated on ParentSessionID change, got %+v", evts)
	}

	// 3. AgentsView adds continuation on GHOST ancestor (parentAV -> gp1AV) -> broadcasts tree_updated.
	av.continuations = []agentsview.Continuation{
		{SessionID: parentAV, PreviousSessionID: gp1AV},
	}
	live, err = b.PollLiveSessions(ctx)
	if err != nil || live[0].AVParentChain != parentAV+">"+gp1AV {
		t.Fatalf("after ghost ancestor continuation = %+v, %v", live, err)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 1 || evts[0].Reason != "sessions_changed" {
		t.Fatalf("expected tree_updated on ghost ancestor continuation add, got %+v", evts)
	}

	// 4. Reparenting ghost ancestor (parentAV -> gp2AV) -> broadcasts tree_updated.
	av.continuations = []agentsview.Continuation{
		{SessionID: parentAV, PreviousSessionID: gp2AV},
	}
	live, err = b.PollLiveSessions(ctx)
	if err != nil || live[0].AVParentChain != parentAV+">"+gp2AV {
		t.Fatalf("after ghost ancestor reparent = %+v, %v", live, err)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 1 || evts[0].Reason != "sessions_changed" {
		t.Fatalf("expected tree_updated on ghost ancestor reparent, got %+v", evts)
	}

	// 5. Unrelated finished session's continuation change MUST NOT trigger tree_updated.
	av.continuations = []agentsview.Continuation{
		{SessionID: parentAV, PreviousSessionID: gp2AV},
		{SessionID: "antigravity-cli:unrelated-dead-child", PreviousSessionID: "antigravity-cli:unrelated-dead-parent"},
	}
	live, err = b.PollLiveSessions(ctx)
	if err != nil || live[0].AVParentChain != parentAV+">"+gp2AV {
		t.Fatalf("unrelated continuation mutated chain = %+v, %v", live, err)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 0 {
		t.Fatalf("unrelated continuation unexpectedly emitted tree_updated: %+v", evts)
	}

	// 6. Deleting ghost ancestor continuation -> broadcasts tree_updated.
	av.continuations = nil
	live, err = b.PollLiveSessions(ctx)
	if err != nil || live[0].AVParentChain != parentAV {
		t.Fatalf("after ghost ancestor continuation delete = %+v, %v", live, err)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 1 || evts[0].Reason != "sessions_changed" {
		t.Fatalf("expected tree_updated on ghost ancestor continuation delete, got %+v", evts)
	}

	// 7. Direct continuation when native ParentSessionID is empty -> add, modify, delete all broadcast.
	av.sessions[childAV] = agentsview.Session{ID: childAV, Agent: "antigravity-cli"}
	live, _ = b.PollLiveSessions(ctx)
	sm.PollTick(ctx, tm, live)
	_ = drainTreeUpdatedEvents(subCh)

	av.continuations = []agentsview.Continuation{{SessionID: childAV, PreviousSessionID: parentAV}}
	live, _ = b.PollLiveSessions(ctx)
	if live[0].AVParentChain != parentAV {
		t.Fatalf("direct continuation chain = %q, want %q", live[0].AVParentChain, parentAV)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 1 {
		t.Fatalf("expected tree_updated on direct continuation add, got %+v", evts)
	}

	av.continuations = []agentsview.Continuation{{SessionID: childAV, PreviousSessionID: gp1AV}}
	live, _ = b.PollLiveSessions(ctx)
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 1 {
		t.Fatalf("expected tree_updated on direct continuation change, got %+v", evts)
	}

	av.continuations = nil
	live, _ = b.PollLiveSessions(ctx)
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 1 {
		t.Fatalf("expected tree_updated on direct continuation delete, got %+v", evts)
	}
}

func TestPollLiveSessionsTransientOutagePreservesRelationsAndScanMakesNoNetworkCalls(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const (
		childCID = "cid-outage-child"
		childAV  = "antigravity-cli:" + childCID
		parentAV = "antigravity-cli:parent"
		gpAV     = "antigravity-cli:gp"
	)

	reg := makeTestAGYRegistry(t, map[int]string{101: childCID})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "agentmux-1", CreatedAt: 1001, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-1")},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101, CWD: "/work/agentmux"},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			childAV: {
				ID:              childAV,
				Agent:           "antigravity-cli",
				DisplayName:     "Stable Name",
				ParentSessionID: parentAV,
			},
		},
		continuations: []agentsview.Continuation{
			{SessionID: parentAV, PreviousSessionID: gpAV},
		},
	}
	sm := state.NewMachine(st)
	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, sm)

	_, subCh, cancel := sm.Subscribe()
	defer cancel()

	// Baseline healthy poll.
	live, err := b.PollLiveSessions(ctx)
	if err != nil || len(live) != 1 {
		t.Fatalf("baseline poll = %+v, %v", live, err)
	}
	wantChain := parentAV + ">" + gpAV
	if live[0].AVParentChain != wantChain || live[0].AVDisplayName != "Stable Name" {
		t.Fatalf("baseline live = %+v, want chain=%q display='Stable Name'", live[0], wantChain)
	}
	if b.AgentsViewHealth().Status().State != "ok" {
		t.Fatalf("health after ok poll = %+v", b.AgentsViewHealth().Status())
	}
	sm.PollTick(ctx, tm, live)
	_ = drainTreeUpdatedEvents(subCh)

	// 1. ScanLiveSessions must make ZERO network calls yet preserve cached parent chain & display name.
	sessCalls := av.getByIDsCalls
	contCalls := av.getContsCalls
	scanned, err := b.ScanLiveSessions(ctx)
	if err != nil || len(scanned) != 1 {
		t.Fatalf("ScanLiveSessions = %+v, %v", scanned, err)
	}
	if av.getByIDsCalls != sessCalls || av.getContsCalls != contCalls {
		t.Fatalf("ScanLiveSessions hit AV network: sessions %d->%d, conts %d->%d",
			sessCalls, av.getByIDsCalls, contCalls, av.getContsCalls)
	}
	if scanned[0].AVParentChain != wantChain || scanned[0].AVDisplayName != "Stable Name" {
		t.Fatalf("ScanLiveSessions lost cached metadata: %+v", scanned[0])
	}

	// 2. GetContinuations transient failure -> preserves cached chain, no tree_updated, health failing.
	av.getContsErr = errors.New("continuations timeout")
	live, err = b.PollLiveSessions(ctx)
	if err != nil || live[0].AVParentChain != wantChain {
		t.Fatalf("continuations outage flapped chain: %+v, %v", live, err)
	}
	if st := b.AgentsViewHealth().Status(); st.State != "failing" || st.LastError != "continuations timeout" {
		t.Fatalf("health after conts error = %+v", st)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 0 {
		t.Fatalf("continuations outage emitted tree_updated: %+v", evts)
	}

	// 3. GetSessionsByIDs transient failure -> preserves cached session & chain, no tree_updated, health failing.
	av.getContsErr = nil
	av.getByIDsErr = errors.New("sessions timeout")
	live, err = b.PollLiveSessions(ctx)
	if err != nil || live[0].AVParentChain != wantChain || live[0].AVDisplayName != "Stable Name" {
		t.Fatalf("sessions outage flapped state: %+v, %v", live, err)
	}
	if st := b.AgentsViewHealth().Status(); st.State != "failing" || st.LastError != "sessions timeout" {
		t.Fatalf("health after sessions error = %+v", st)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 0 {
		t.Fatalf("sessions outage emitted tree_updated: %+v", evts)
	}

	// 4. Recovery -> health returns to ok without flapping tree_updated.
	av.getByIDsErr = nil
	live, err = b.PollLiveSessions(ctx)
	if err != nil || live[0].AVParentChain != wantChain {
		t.Fatalf("recovery poll = %+v, %v", live, err)
	}
	if st := b.AgentsViewHealth().Status(); st.State != "ok" {
		t.Fatalf("health after recovery = %+v", st)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 0 {
		t.Fatalf("recovery without changes emitted tree_updated: %+v", evts)
	}
}

func TestPollLiveSessionsBroadcastsOnAVFirstMessageUpgrade(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Claude provider returning deterministic AV IDs without title so FirstMessage upgrades the title.
	reg := provider.NewRegistry(avIDProvider{cmdProvider{typ: "claude"}})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "agentmux-1", CreatedAt: 1001, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-1")},
			{ID: "$2", Name: "manual-claude", CreatedAt: 1002, CCProject: "agentmux", NameOrigin: tmux.ManualNameOrigin("manual-claude")},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "claude", PID: 5001, CWD: "/work/agentmux"},
			{SessionID: "$2", WindowID: "@2", WindowActive: true, PaneID: "%2", PaneActive: true, Command: "claude", PID: 5002, CWD: "/work/agentmux"},
		},
	}
	av := &mockAV{sessions: map[string]agentsview.Session{}}
	sm := state.NewMachine(st)
	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, sm)

	_, subCh, cancel := sm.Subscribe()
	defer cancel()

	// 1. Initial poll before AV ingestion.
	live, err := b.PollLiveSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sm.PollTick(ctx, tm, live)
	_ = drainTreeUpdatedEvents(subCh)

	// 2. AV ingests manual session's FirstMessage -> ignored for manual tmux name, no tree_updated.
	av.sessions["claude:cid-5002"] = agentsview.Session{
		ID:           "claude:cid-5002",
		Agent:        "claude",
		FirstMessage: "Manual session prompt",
	}
	live, err = b.PollLiveSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 0 {
		t.Fatalf("manual session FirstMessage should not trigger tree_updated, got %+v", evts)
	}

	// 3. AV ingests auto-named session's FirstMessage -> triggers tree_updated.
	av.sessions["claude:cid-5001"] = agentsview.Session{
		ID:           "claude:cid-5001",
		Agent:        "claude",
		FirstMessage: "Investigate scheduler latency",
	}
	live, err = b.PollLiveSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 1 || evts[0].Reason != "sessions_changed" {
		t.Fatalf("expected tree_updated on auto session FirstMessage upgrade, got %+v", evts)
	}
}

func TestResolveLiveTitlePreviewFallbackVsAVFirstMessage(t *testing.T) {
	// Direct unit check of resolveLiveTitle precedence.
	avWithFirst := &agentsview.Session{FirstMessage: "Child fork prompt"}
	if got := resolveLiveTitle("agentmux-1", false, "Explicit AGY Title", "Parent preview", avWithFirst); got != "Explicit AGY Title" {
		t.Fatalf("explicit title should beat FirstMessage, got %q", got)
	}
	if got := resolveLiveTitle("agentmux-1", false, "", "Parent preview", avWithFirst); got != "Child fork prompt" {
		t.Fatalf("AV FirstMessage should beat preview fallback, got %q", got)
	}
	if got := resolveLiveTitle("agentmux-1", false, "", "Parent preview", nil); got != "Parent preview" {
		t.Fatalf("preview fallback should be used when AV unavailable, got %q", got)
	}
	if got := resolveLiveTitle("agentmux-1", false, "", "Parent preview", &agentsview.Session{}); got != "Parent preview" {
		t.Fatalf("preview fallback should be used when AV FirstMessage empty, got %q", got)
	}

	// End-to-end Builder.Build check with real AGY conversation_summaries.db + annotations .pbtxt.
	ctx := context.Background()
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, ".gemini", "antigravity-cli")
	procRoot := filepath.Join(tmp, "proc")
	for _, d := range []string{
		filepath.Join(mainDir, "presence"),
		filepath.Join(mainDir, "annotations"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const (
		cidFork1    = "760b661f-7363-463e-ab5a-1ae16056d8e8"
		cidFork2    = "edc8ae45-d2e6-4759-ab01-57de144484f9"
		cidOffline  = "99999999-1111-2222-3333-444444444444"
		cidExplicit = "88888888-1111-2222-3333-444444444444"
	)

	db, err := sql.Open("sqlite", filepath.Join(mainDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		PRAGMA journal_mode=WAL;
		CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', preview TEXT NOT NULL DEFAULT '');
		INSERT INTO conversation_summaries VALUES ('` + cidFork1 + `', '', 'research_landscape_2025_2026.md parent prompt');
		INSERT INTO conversation_summaries VALUES ('` + cidFork2 + `', '', 'research_landscape_2025_2026.md parent prompt');
		INSERT INTO conversation_summaries VALUES ('` + cidOffline + `', '', 'Preview before AV ingestion');
		INSERT INTO conversation_summaries VALUES ('` + cidExplicit + `', 'Explicit Summary Title', 'Some preview');
	`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	for pid, cid := range map[int]string{
		201: cidFork1,
		202: cidFork2,
		203: cidOffline,
		204: cidExplicit,
	} {
		pidDir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
		_ = os.MkdirAll(filepath.Join(pidDir, "task", fmt.Sprintf("%d", pid)), 0o755)
		_ = os.MkdirAll(filepath.Join(pidDir, "fd"), 0o755)
		_ = os.WriteFile(filepath.Join(pidDir, "comm"), []byte("agy\n"), 0o644)
		_ = os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("agy\x00"), 0o644)
		_ = os.Symlink(filepath.Join(mainDir, "presence", cid+".lock"), filepath.Join(pidDir, "fd", "10"))
	}

	reg := provider.NewRegistry(provider.NewAGYProvider(provider.AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: filepath.Join(tmp, "profiles"),
		BinDir:      filepath.Join(tmp, "bin"),
		ProcRoot:    procRoot,
	}))
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "agentmux-1", CreatedAt: 1001, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-1")},
			{ID: "$2", Name: "agentmux-2", CreatedAt: 1002, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-2")},
			{ID: "$3", Name: "agentmux-3", CreatedAt: 1003, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-3")},
			{ID: "$4", Name: "agentmux-4", CreatedAt: 1004, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-4")},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 201, CWD: "/work/agentmux"},
			{SessionID: "$2", WindowID: "@2", WindowActive: true, PaneID: "%2", PaneActive: true, Command: "agy", PID: 202, CWD: "/work/agentmux"},
			{SessionID: "$3", WindowID: "@3", WindowActive: true, PaneID: "%3", PaneActive: true, Command: "agy", PID: 203, CWD: "/work/agentmux"},
			{SessionID: "$4", WindowID: "@4", WindowActive: true, PaneID: "%4", PaneActive: true, Command: "agy", PID: 204, CWD: "/work/agentmux"},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			"antigravity-cli:" + cidFork1: {
				ID:           "antigravity-cli:" + cidFork1,
				Agent:        "antigravity-cli",
				FirstMessage: "Fork 1 distinct question",
			},
			"antigravity-cli:" + cidFork2: {
				ID:           "antigravity-cli:" + cidFork2,
				Agent:        "antigravity-cli",
				FirstMessage: "Fork 2 distinct question",
			},
			// cidOffline intentionally omitted from AV.
			"antigravity-cli:" + cidExplicit: {
				ID:           "antigravity-cli:" + cidExplicit,
				Agent:        "antigravity-cli",
				FirstMessage: "Should lose to explicit summary title",
			},
		},
	}

	b := NewBuilder(tm, av, nil, reg, &config.ProjectRegistry{}, state.NewMachine(nil))
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatalf("Build error: %v", err)
	}
	byTmux := make(map[string]*TreeNode)
	for _, r := range res.Tree.Roots {
		byTmux[r.TmuxSessionID] = r
	}
	want := map[string]string{
		"$1": "Fork 1 distinct question",
		"$2": "Fork 2 distinct question",
		"$3": "Preview before AV ingestion",
		"$4": "Explicit Summary Title",
	}
	for sid, w := range want {
		if got := byTmux[sid].Title; got != w {
			t.Errorf("tmux %s Title = %q, want %q", sid, got, w)
		}
	}
}

func TestAGYLocalForkParentInstantMountDegradeAndBridge(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, ".gemini", "antigravity-cli")
	procRoot := filepath.Join(tmp, "proc")
	for _, d := range []string{
		filepath.Join(mainDir, "presence"),
		filepath.Join(mainDir, "conversations"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const (
		parentCID        = "46a16529-004c-43f6-950b-be2bcb39c345"
		childCID         = "edc8ae45-d2e6-4759-ab01-57de144484f9"
		orphanParentCID  = "aaaaaaaa-0000-0000-0000-000000000000"
		orphanChildCID   = "bbbbbbbb-1111-1111-1111-111111111111"
		parentAV         = "antigravity-cli:" + parentCID
		childAV          = "antigravity-cli:" + childCID
		orphanChildAV    = "antigravity-cli:" + orphanChildCID
	)

	writeConvDB := func(cid string, rows [][]byte) {
		db, err := sql.Open("sqlite", filepath.Join(mainDir, "conversations", cid+".db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE parent_references (idx INTEGER PRIMARY KEY, data BLOB NOT NULL);`); err != nil {
			t.Fatal(err)
		}
		for i, data := range rows {
			if _, err := db.Exec(`INSERT INTO parent_references (idx, data) VALUES (?, ?)`, i, data); err != nil {
				t.Fatal(err)
			}
		}
	}

	// childCID forked from parentCID, then rewound inside itself.
	writeConvDB(childCID, [][]byte{
		encodeForkRefProto(2, parentCID),
		encodeForkRefProto(2, childCID),
	})
	// orphanChildCID forked from orphanParentCID, which does NOT exist in AV or tmux.
	writeConvDB(orphanChildCID, [][]byte{
		encodeForkRefProto(2, orphanParentCID),
	})

	for pid, cid := range map[int]string{301: childCID, 302: orphanChildCID} {
		pidDir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
		_ = os.MkdirAll(filepath.Join(pidDir, "task", fmt.Sprintf("%d", pid)), 0o755)
		_ = os.MkdirAll(filepath.Join(pidDir, "fd"), 0o755)
		_ = os.WriteFile(filepath.Join(pidDir, "comm"), []byte("agy\n"), 0o644)
		_ = os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("agy\x00"), 0o644)
		_ = os.Symlink(filepath.Join(mainDir, "presence", cid+".lock"), filepath.Join(pidDir, "fd", "10"))
	}

	reg := provider.NewRegistry(provider.NewAGYProvider(provider.AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: filepath.Join(tmp, "profiles"),
		BinDir:      filepath.Join(tmp, "bin"),
		ProcRoot:    procRoot,
	}))
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "agentmux-1", CreatedAt: 1001, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-1")},
			{ID: "$2", Name: "agentmux-2", CreatedAt: 1002, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-2")},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 301, CWD: "/work/agentmux"},
			{SessionID: "$2", WindowID: "@2", WindowActive: true, PaneID: "%2", PaneActive: true, Command: "agy", PID: 302, CWD: "/work/agentmux"},
		},
	}
	// Neither childCID nor orphanChildCID is ingested by AgentsView yet (T=0ms).
	// parentAV IS in AgentsView; orphanParentCID is NOT.
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			parentAV: {
				ID:          parentAV,
				Agent:       "antigravity-cli",
				DisplayName: "LoRA模型安全研究现状解析",
				Project:     "agentmux",
			},
		},
	}

	sm := state.NewMachine(nil)
	_, subCh, cancel := sm.Subscribe()
	defer cancel()
	b := NewBuilder(tm, av, nil, reg, &config.ProjectRegistry{}, sm)

	// 1. Build mounts childCID under ghost parentAV at T=0ms, and safely degrades orphanChildCID to a root.
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatalf("Build error: %v", err)
	}
	if len(res.Tree.Roots) != 2 {
		t.Fatalf("expected 2 roots (ghost parent + degraded orphan child), got %d: %+v", len(res.Tree.Roots), res.Tree.Roots)
	}
	rootsByAV := make(map[string]*TreeNode)
	for _, r := range res.Tree.Roots {
		rootsByAV[r.AVSessionID] = r
	}
	ghostParent := rootsByAV[parentAV]
	if ghostParent == nil || ghostParent.Kind != "ghost" {
		t.Fatalf("expected ghost parent root %s, got %+v", parentAV, rootsByAV)
	}
	if len(ghostParent.Children) != 1 || ghostParent.Children[0].AVSessionID != childAV || ghostParent.Children[0].Kind != "live" {
		t.Fatalf("expected live fork child %s mounted under ghost parent, got %+v", childAV, ghostParent.Children)
	}
	if orphanNode := rootsByAV[orphanChildAV]; orphanNode == nil || orphanNode.Kind != "live" {
		t.Fatalf("expected orphan fork child %s degraded safely to root, got %+v", orphanChildAV, rootsByAV)
	}

	// 2. Subsequent PollLiveSessions + PollTick agrees with Build's seeded AVParentChain (no spurious tree_updated).
	live, err := b.PollLiveSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdatedEvents(subCh); len(evts) != 0 {
		t.Fatalf("Build -> PollTick unexpectedly emitted tree_updated: %+v", evts)
	}

	// 3. bridgeTransientAVMiss preserves ParentAVSessionID and FallbackTitle during a brief lock flicker.
	id := store.TmuxIdentity{TmuxSessionID: "$1", TmuxCreatedAt: 1001}
	now := time.Unix(1_700_000_000, 0)
	fullDet := &provider.DetectedSession{
		AgentType:         "agy",
		RawCID:            childCID,
		AVSessionID:       childAV,
		FallbackTitle:     "Temp Preview",
		ParentAVSessionID: parentAV,
	}
	_ = b.bridgeTransientAVMiss(id, "%1", fullDet, now)
	bridged := b.bridgeTransientAVMiss(id, "%1", &provider.DetectedSession{AgentType: "agy"}, now.Add(time.Second))
	if bridged.AVSessionID != childAV || bridged.ParentAVSessionID != parentAV || bridged.FallbackTitle != "Temp Preview" {
		t.Fatalf("bridgeTransientAVMiss lost fields: %+v", bridged)
	}
}
