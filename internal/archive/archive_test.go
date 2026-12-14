package archive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

type fakeProber struct {
	mu    sync.Mutex
	probe tmux.ServerProbe
	err   error
	calls int
}

func (f *fakeProber) set(p tmux.ServerProbe, err error) {
	f.mu.Lock()
	f.probe, f.err = p, err
	f.mu.Unlock()
}

func (f *fakeProber) ProbeServer(context.Context) (tmux.ServerProbe, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.probe, f.err
}

func openStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, path
}

func obs(id string, created int64, agent string) Observation {
	return Observation{Session: store.SessionArchive{
		TmuxSessionID: id, TmuxCreatedAt: created, SessionName: "s" + strings.TrimPrefix(id, "$"),
		AgentType: agent, CWD: "/work",
	}}
}

func statusOf(t *testing.T, st *store.Store, id string, created int64) string {
	t.Helper()
	row, err := st.GetSessionArchiveByIdentity(context.Background(), id, created)
	if err != nil {
		t.Fatalf("GetSessionArchiveByIdentity(%s): %v", id, err)
	}
	return row.Status
}

func newTestArchiver(st *store.Store, prober tmux.ServerProber, onChange func(string)) *Archiver {
	a := New(Options{Store: st, Prober: prober, OnChange: onChange})
	a.SetCmdlineReader(func(int) string { return "" })
	return a
}

func TestObserveRecordsSessionsAndReferenceCommand(t *testing.T) {
	st, _ := openStore(t)
	a := newTestArchiver(st, &fakeProber{}, nil)
	var reads atomic.Int32
	a.SetCmdlineReader(func(pid int) string {
		reads.Add(1)
		return fmt.Sprintf("bash -c 'job %d'", pid)
	})
	o := obs("$1", 100, "shell")
	o.PanePID = 4242
	a.Observe(context.Background(), []Observation{o})
	a.Observe(context.Background(), []Observation{o})

	row, err := st.GetSessionArchiveByIdentity(context.Background(), "$1", 100)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != store.ArchiveActive || row.LaunchCommand != "bash -c 'job 4242'" || row.LaunchSource != store.LaunchSourceExternal {
		t.Fatalf("archived row = %+v", row)
	}
	if reads.Load() != 1 {
		t.Fatalf("cmdline read %d times, want once per session", reads.Load())
	}
}

func TestObserveClassifiesSingleSessionExitAsExited(t *testing.T) {
	st, _ := openStore(t)
	prober := &fakeProber{}
	a := newTestArchiver(st, prober, nil)
	ctx := context.Background()
	a.Observe(ctx, []Observation{obs("$1", 100, "agy"), obs("$2", 200, "shell")})

	prober.set(tmux.ServerProbe{Running: true, Sessions: []tmux.SessionIdentity{{ID: "$2", CreatedAt: 200}}}, nil)
	if lost := a.Observe(ctx, []Observation{obs("$2", 200, "shell")}); lost {
		t.Fatal("single session exit reported as lost")
	}
	if got := statusOf(t, st, "$1", 100); got != store.ArchiveExited {
		t.Fatalf("$1 status = %q, want exited", got)
	}
	if got := statusOf(t, st, "$2", 200); got != store.ArchiveActive {
		t.Fatalf("$2 status = %q, want active", got)
	}
}

func TestObserveMarksLostOnlyWhenNoServerRunning(t *testing.T) {
	st, _ := openStore(t)
	prober := &fakeProber{}
	var changes []string
	a := newTestArchiver(st, prober, func(reason string) { changes = append(changes, reason) })
	ctx := context.Background()
	a.Observe(ctx, []Observation{obs("$1", 100, "agy"), obs("$2", 200, "shell")})

	prober.set(tmux.ServerProbe{Running: false}, nil)
	if lost := a.Observe(ctx, nil); !lost {
		t.Fatal("whole server gone not reported as lost")
	}
	for _, id := range []struct {
		id string
		c  int64
	}{{"$1", 100}, {"$2", 200}} {
		if got := statusOf(t, st, id.id, id.c); got != store.ArchiveLost {
			t.Fatalf("%s status = %q, want lost", id.id, got)
		}
	}
	if len(changes) != 1 {
		t.Fatalf("OnChange calls = %v, want 1", changes)
	}
	rec := a.Recoverable(ctx)
	if len(rec) != 2 || rec[0].TmuxSessionID != "$1" || rec[0].LostAt == "" {
		t.Fatalf("Recoverable() = %+v", rec)
	}
}

func TestObserveNeverMarksLostOnTimeoutsOrErrors(t *testing.T) {
	st, _ := openStore(t)
	prober := &fakeProber{}
	a := newTestArchiver(st, prober, nil)
	ctx := context.Background()
	a.Observe(ctx, []Observation{obs("$1", 100, "agy")})

	for _, err := range []error{
		fmt.Errorf("tmux list-sessions: %w after 5s", tmux.ErrCommandTimeout),
		fmt.Errorf("tmux list-sessions: %w", context.DeadlineExceeded),
		errors.New("tmux list-sessions: exit status 1 (server exited unexpectedly)"),
		errors.New("tmux list-sessions: exit status 1 (error connecting to /tmp/tmux-1000/default (Permission denied))"),
	} {
		prober.set(tmux.ServerProbe{}, err)
		if lost := a.Observe(ctx, nil); lost {
			t.Fatalf("probe error %v produced lost", err)
		}
		if got := statusOf(t, st, "$1", 100); got != store.ArchiveActive {
			t.Fatalf("probe error %v changed status to %q", err, got)
		}
	}
	if rec := a.Recoverable(ctx); len(rec) != 0 {
		t.Fatalf("Recoverable() after errors = %+v", rec)
	}
}

func TestObserveKeepsSessionsTheProbeStillSees(t *testing.T) {
	// A poll that read tmux before a session was created (or a stale one) must not
	// mark it ended: the fresh probe still lists it.
	st, _ := openStore(t)
	prober := &fakeProber{}
	a := newTestArchiver(st, prober, nil)
	ctx := context.Background()
	if err := st.RecordSessionLaunch(ctx, store.SessionArchive{TmuxSessionID: "$9", TmuxCreatedAt: 900, AgentType: "agy", LaunchSource: store.LaunchSourceDerive}, time.Now()); err != nil {
		t.Fatal(err)
	}
	prober.set(tmux.ServerProbe{Running: true, Sessions: []tmux.SessionIdentity{{ID: "$9", CreatedAt: 900}}}, nil)
	a.Observe(ctx, nil)
	if got := statusOf(t, st, "$9", 900); got != store.ArchiveActive {
		t.Fatalf("$9 status = %q, want active", got)
	}
	// Same tmux ID but another generation is a different session: still exited.
	prober.set(tmux.ServerProbe{Running: true, Sessions: []tmux.SessionIdentity{{ID: "$9", CreatedAt: 901}}}, nil)
	a.Observe(ctx, nil)
	if got := statusOf(t, st, "$9", 900); got != store.ArchiveExited {
		t.Fatalf("$9 status = %q, want exited", got)
	}
}

func TestKilledSessionIsNeverRecoverable(t *testing.T) {
	st, _ := openStore(t)
	prober := &fakeProber{}
	a := newTestArchiver(st, prober, nil)
	ctx := context.Background()
	a.Observe(ctx, []Observation{obs("$1", 100, "agy"), obs("$2", 200, "agy")})

	// The UI kills $1 (the last-but-one session) and the server then disappears.
	if ok, err := st.MarkSessionArchiveKilled(ctx, "$1", 100, time.Now()); err != nil || !ok {
		t.Fatalf("MarkSessionArchiveKilled = %v, %v", ok, err)
	}
	prober.set(tmux.ServerProbe{Running: false}, nil)
	a.Observe(ctx, nil)
	if got := statusOf(t, st, "$1", 100); got != store.ArchiveKilled {
		t.Fatalf("$1 status = %q, want killed", got)
	}
	rec := a.Recoverable(ctx)
	if len(rec) != 1 || rec[0].TmuxSessionID != "$2" {
		t.Fatalf("Recoverable() = %+v, want only $2", rec)
	}
}

func TestAgentMuxRestartKeepsArchiveWithoutFalseLost(t *testing.T) {
	st, path := openStore(t)
	ctx := context.Background()
	prober := &fakeProber{}
	a1 := newTestArchiver(st, prober, nil)
	live := []Observation{obs("$1", 100, "agy"), obs("$2", 200, "shell")}
	a1.Observe(ctx, live)
	_ = st.Close()

	// New process: same database, tmux server still running (KillMode=process).
	st2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	var startups atomic.Int32
	a2 := newTestArchiver(st2, prober, nil)
	a2.SetOnStartupReconciled(func() { startups.Add(1) })

	// The first polls after the restart time out: nothing may change and the
	// startup hook must wait.
	prober.set(tmux.ServerProbe{}, fmt.Errorf("probe: %w", tmux.ErrCommandTimeout))
	a2.Observe(ctx, nil)
	time.Sleep(20 * time.Millisecond)
	if startups.Load() != 0 {
		t.Fatal("startup hook ran before a complete reconciliation")
	}
	prober.set(tmux.ServerProbe{Running: true, Sessions: []tmux.SessionIdentity{{ID: "$1", CreatedAt: 100}, {ID: "$2", CreatedAt: 200}}}, nil)
	a2.Observe(ctx, live)
	a2.Observe(ctx, live)
	deadline := time.Now().Add(time.Second)
	for startups.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if startups.Load() != 1 {
		t.Fatalf("startup hook ran %d times, want 1", startups.Load())
	}
	rows, err := st2.ListSessionArchive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("archive rows after restart = %+v", rows)
	}
	for _, row := range rows {
		if row.Status != store.ArchiveActive {
			t.Fatalf("row %s status = %q after restart, want active", row.TmuxSessionID, row.Status)
		}
	}
}

func TestHostRebootMarksPreviousSessionsLostAtStartup(t *testing.T) {
	st, path := openStore(t)
	ctx := context.Background()
	a1 := newTestArchiver(st, &fakeProber{}, nil)
	a1.Observe(ctx, []Observation{obs("$1", 100, "claude")})
	_ = st.Close()

	st2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	prober := &fakeProber{}
	prober.set(tmux.ServerProbe{Running: false}, nil)
	a2 := newTestArchiver(st2, prober, nil)
	if lost := a2.Observe(ctx, nil); !lost {
		t.Fatal("sessions of the previous boot not marked lost")
	}
	if got := statusOf(t, st2, "$1", 100); got != store.ArchiveLost {
		t.Fatalf("status = %q, want lost", got)
	}
}

func TestObserveSkipsUnchangedWrites(t *testing.T) {
	st, _ := openStore(t)
	a := newTestArchiver(st, &fakeProber{}, nil)
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	a.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()
	o := obs("$1", 100, "agy")
	a.Observe(ctx, []Observation{o})
	first, _ := st.GetSessionArchiveByIdentity(ctx, "$1", 100)

	now = now.Add(time.Minute)
	a.Observe(ctx, []Observation{o})
	if row, _ := st.GetSessionArchiveByIdentity(ctx, "$1", 100); row.LastSeenAt != first.LastSeenAt {
		t.Fatalf("unchanged session re-written: %q -> %q", first.LastSeenAt, row.LastSeenAt)
	}
	o.Session.SessionName = "renamed"
	a.Observe(ctx, []Observation{o})
	if row, _ := st.GetSessionArchiveByIdentity(ctx, "$1", 100); row.SessionName != "renamed" || row.LastSeenAt == first.LastSeenAt {
		t.Fatalf("rename not recorded: %+v", row)
	}
}

func TestObservePrunesOldEndedRecords(t *testing.T) {
	st, _ := openStore(t)
	ctx := context.Background()
	old := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	if err := st.ObserveArchiveSession(ctx, store.SessionArchive{TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentType: "shell"}, old); err != nil {
		t.Fatal(err)
	}
	row, _ := st.GetSessionArchiveByIdentity(ctx, "$1", 1)
	if _, err := st.MarkSessionArchiveEnded(ctx, row.ID, store.ArchiveExited, "", old); err != nil {
		t.Fatal(err)
	}
	a := newTestArchiver(st, &fakeProber{}, nil)
	a.SetNowFunc(func() time.Time { return old.Add(DefaultRetention + time.Hour) })
	a.Observe(ctx, nil)
	if _, err := st.GetSessionArchiveByIdentity(ctx, "$1", 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old exited row not pruned (err=%v)", err)
	}
}

// --- restore planning ---

func testRegistry(t *testing.T) (*provider.Registry, string) {
	t.Helper()
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	profilesDir := filepath.Join(root, "profiles")
	mainDir := filepath.Join(root, "main")
	for _, d := range []string{binDir, filepath.Join(profilesDir, "acc2", "conversations"), mainDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range []string{"agy", "agy2"} {
		if err := os.WriteFile(filepath.Join(binDir, b), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	reg := provider.NewRegistry(
		provider.NewAGYProvider(provider.AGYOptions{MainDir: mainDir, ProfilesDir: profilesDir, BinDir: binDir, ProcRoot: root}),
		provider.NewClaudeProvider(root),
	)
	return reg, root
}

func TestPlanRestoreResumesAgyWithRecordedProfileWithoutReplayingPrompt(t *testing.T) {
	reg, root := testRegistry(t)
	row := store.SessionArchive{
		TmuxSessionID: "$4", TmuxCreatedAt: 400, AgentType: "agy", ProfileID: "agy2",
		AVSessionID: "antigravity-cli:5f0c9a7e-0000-4000-8000-000000000001", RawCID: "5f0c9a7e-0000-4000-8000-000000000001",
		LaunchCommand: `sh -lc '/bin/agy2 -i "rm -rf build && deploy the release"'`, LaunchMode: "direct",
	}
	plan, err := PlanRestore(row, reg, PlanOptions{ResolveProfileOnDisk: true})
	if err != nil {
		t.Fatalf("PlanRestore() error = %v", err)
	}
	if plan.Kind != RestoreResume || plan.ProfileID != "agy2" || !plan.ProfileDetected {
		t.Fatalf("plan = %+v", plan)
	}
	wantBin := filepath.Join(root, "bin", "agy2")
	if !strings.Contains(plan.ShellCommand, wantBin) || !strings.Contains(plan.ShellCommand, "--resume") || !strings.Contains(plan.ShellCommand, row.RawCID) {
		t.Fatalf("ShellCommand = %q, want %s --resume %s", plan.ShellCommand, wantBin, row.RawCID)
	}
	for _, bad := range []string{"deploy the release", " -i "} {
		if strings.Contains(plan.ShellCommand, bad) || strings.Contains(plan.Display, bad) {
			t.Fatalf("restore replays the initial prompt (%q): %q / %q", bad, plan.ShellCommand, plan.Display)
		}
	}
	if plan.Display != "agy2 --resume '"+row.RawCID+"'" {
		t.Fatalf("Display = %q", plan.Display)
	}
}

func TestPlanRestoreProfileResolution(t *testing.T) {
	reg, root := testRegistry(t)
	cid := "7d1f0000-0000-4000-8000-0000000000aa"
	// The conversation lives in acc2 (agy2) on disk although no profile was recorded.
	if err := os.WriteFile(filepath.Join(root, "profiles", "acc2", "conversations", cid+".db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	row := store.SessionArchive{AgentType: "agy", RawCID: cid}

	preview, _ := PlanRestore(row, reg, PlanOptions{})
	if preview.ProfileID != "agy" || preview.ProfileDetected {
		t.Fatalf("preview without disk lookup = %+v, want default agy (undetected)", preview)
	}
	plan, err := PlanRestore(row, reg, PlanOptions{ResolveProfileOnDisk: true})
	if err != nil || plan.ProfileID != "agy2" || !plan.ProfileDetected {
		t.Fatalf("disk-resolved plan = %+v (err %v), want agy2", plan, err)
	}
	// A user choice wins; an unknown or wrong-agent profile is ignored.
	if plan, _ := PlanRestore(row, reg, PlanOptions{ProfileOverride: "agy", ResolveProfileOnDisk: true}); plan.ProfileID != "agy" {
		t.Fatalf("override ignored: %+v", plan)
	}
	if plan, _ := PlanRestore(row, reg, PlanOptions{ProfileOverride: "claude", ResolveProfileOnDisk: true}); plan.ProfileID != "agy2" {
		t.Fatalf("wrong-agent override applied: %+v", plan)
	}
}

func TestPlanRestoreClaudeResume(t *testing.T) {
	reg, _ := testRegistry(t)
	row := store.SessionArchive{
		AgentType: "claude", ProfileID: "claude", AVSessionID: "claude-code:0b6e4a7c-0000-4000-8000-000000000002",
		LaunchCommand: `claude "write the migration"`,
	}
	plan, err := PlanRestore(row, reg, PlanOptions{ResolveProfileOnDisk: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Kind != RestoreResume || plan.ResumeCID != "0b6e4a7c-0000-4000-8000-000000000002" || plan.ProfileID != "claude" {
		t.Fatalf("plan = %+v", plan)
	}
	if !strings.Contains(plan.ShellCommand, "claude --resume ") || !strings.Contains(plan.ShellCommand, "0b6e4a7c-0000-4000-8000-000000000002") ||
		strings.Contains(plan.ShellCommand, "claude-code:") || strings.Contains(plan.ShellCommand, "write the migration") {
		t.Fatalf("ShellCommand = %q", plan.ShellCommand)
	}

	// Shell launch mode types the resume command instead of running it directly.
	row.LaunchMode = "shell"
	plan, _ = PlanRestore(row, reg, PlanOptions{})
	if plan.ShellCommand != "" || !strings.Contains(plan.PrefillText, "--resume") || plan.LaunchMode != "shell" {
		t.Fatalf("shell-mode plan = %+v", plan)
	}
}

func TestPlanRestoreAgentWithoutConversationStartsBareAgent(t *testing.T) {
	reg, root := testRegistry(t)
	row := store.SessionArchive{AgentType: "agy", ProfileID: "agy2", LaunchCommand: `agy2 -i "initial task"`, LaunchMode: "shell"}
	plan, err := PlanRestore(row, reg, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Kind != RestoreFreshAgent || plan.LaunchMode != "direct" {
		t.Fatalf("plan = %+v", plan)
	}
	if !strings.Contains(plan.ShellCommand, filepath.Join(root, "bin", "agy2")) || strings.Contains(plan.ShellCommand, "initial task") || strings.Contains(plan.ShellCommand, "--resume") {
		t.Fatalf("ShellCommand = %q", plan.ShellCommand)
	}
}

func TestPlanRestoreShellNeverRunsOriginalCommand(t *testing.T) {
	reg, _ := testRegistry(t)
	for _, agent := range []string{"shell", "other", ""} {
		row := store.SessionArchive{AgentType: agent, LaunchCommand: "make deploy && rm -rf /tmp/x", CWD: "/work"}
		plan, err := PlanRestore(row, reg, PlanOptions{ResolveProfileOnDisk: true})
		if err != nil {
			t.Fatal(err)
		}
		if plan.Kind != RestoreShell || plan.ShellCommand != "" || plan.PrefillText != "" || plan.Display != "" {
			t.Fatalf("agent %q plan = %+v, want a plain shell", agent, plan)
		}
	}
	rec := ToRecoverable(store.SessionArchive{ID: 3, AgentType: "shell", LaunchCommand: "make deploy"}, reg)
	if rec.RestoreKind != RestoreShell || rec.RestoreCommand != "" || rec.LaunchCommand != "make deploy" {
		t.Fatalf("ToRecoverable(shell) = %+v", rec)
	}
}

func TestNameIsManual(t *testing.T) {
	cases := []struct {
		row  store.SessionArchive
		want bool
	}{
		{store.SessionArchive{SessionName: "fix-bug", NameOrigin: "manual:fix-bug"}, true},
		{store.SessionArchive{SessionName: "proj-3", NameOrigin: "auto:proj-3"}, false},
		{store.SessionArchive{SessionName: "custom", NameOrigin: "auto:proj-3"}, true},
		{store.SessionArchive{SessionName: "7"}, false},
		{store.SessionArchive{SessionName: "proj-2", Project: "proj"}, false},
		{store.SessionArchive{SessionName: "work-2", CWD: "/home/u/work"}, false},
		{store.SessionArchive{SessionName: "release-2", Project: "proj"}, true},
		{store.SessionArchive{SessionName: ""}, false},
	}
	for _, c := range cases {
		if got := NameIsManual(c.row); got != c.want {
			t.Errorf("NameIsManual(%q, origin %q) = %v, want %v", c.row.SessionName, c.row.NameOrigin, got, c.want)
		}
	}
}

func TestFormatArgv(t *testing.T) {
	got := FormatArgv([]string{"sh", "-lc", "agy -i 'hi'", "--flag=x"})
	want := `sh -lc 'agy -i '"'"'hi'"'"'' --flag=x`
	if got != want {
		t.Fatalf("FormatArgv() = %q, want %q", got, want)
	}
}
