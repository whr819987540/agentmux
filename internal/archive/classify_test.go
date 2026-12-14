package archive

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// Session creation times used below sit after this fake boot time, i.e. they were
// created during the current boot.
const testBootTime = 1_000

func newBootArchiver(st *store.Store, prober tmux.ServerProber) *Archiver {
	a := newTestArchiver(st, prober, nil)
	a.SetBootTimeFunc(func() int64 { return testBootTime })
	return a
}

// R3-H-01: tmux exits (exit-empty on, the default) when its last session ends, so
// "no server running" right after the only session vanished is a normal exit, not
// a lost server: it must not be offered for (auto-)restore.
func TestObserveLastSessionNormalExitIsExited(t *testing.T) {
	st, _ := openStore(t)
	prober := &fakeProber{}
	var changes []string
	a := newBootArchiver(st, prober)
	a.onChange = func(reason string) { changes = append(changes, reason) }
	ctx := context.Background()
	a.Observe(ctx, []Observation{obs("$1", 5_000, "claude")})

	prober.set(tmux.ServerProbe{Running: false}, nil)
	if lost := a.Observe(ctx, nil); lost {
		t.Fatal("last session's normal exit reported as lost")
	}
	if got := statusOf(t, st, "$1", 5_000); got != store.ArchiveExited {
		t.Fatalf("status = %q, want exited", got)
	}
	if rec := a.Recoverable(ctx); len(rec) != 0 {
		t.Fatalf("Recoverable() = %+v, want none", rec)
	}
	if len(changes) != 0 {
		t.Fatalf("OnChange calls = %v, want none", changes)
	}
}

// R3-H-01: the same inference holds at startup (AgentMux was restarted while the
// only session ended), but a session created before the current boot died with
// the host and stays restorable.
func TestObserveLastSessionAcrossRestartAndReboot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		created int64
		want    string
	}{
		{name: "ended during restart", created: 5_000, want: store.ArchiveExited},
		{name: "host rebooted", created: testBootTime - 1, want: store.ArchiveLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, path := openStore(t)
			ctx := context.Background()
			newBootArchiver(st, &fakeProber{}).Observe(ctx, []Observation{obs("$1", tc.created, "claude")})
			_ = st.Close()

			st2, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer st2.Close()
			prober := &fakeProber{}
			prober.set(tmux.ServerProbe{Running: false}, nil)
			newBootArchiver(st2, prober).Observe(ctx, nil)
			if got := statusOf(t, st2, "$1", tc.created); got != tc.want {
				t.Fatalf("status = %q, want %q", got, tc.want)
			}
		})
	}
}

// R3-L-07: sessions created before the running tmux server started belonged to an
// earlier server that went away (crash + restart before the next poll, or while
// AgentMux was down). Several of them are lost, not exited; a lone one follows the
// last-session rule above.
func TestObserveServerReplacedBeforePoll(t *testing.T) {
	st, _ := openStore(t)
	prober := &fakeProber{}
	a := newBootArchiver(st, prober)
	ctx := context.Background()
	a.Observe(ctx, []Observation{obs("$1", 5_000, "claude"), obs("$2", 5_001, "agy")})

	// A new server started at 6_000 and already has its own $0.
	fresh := obs("$0", 6_000, "shell")
	prober.set(tmux.ServerProbe{Running: true, ServerStarted: 6_000, Sessions: []tmux.SessionIdentity{{ID: "$0", CreatedAt: 6_000}}}, nil)
	if lost := a.Observe(ctx, []Observation{fresh}); !lost {
		t.Fatal("sessions of the replaced server not reported as lost")
	}
	for _, id := range []struct {
		id string
		c  int64
	}{{"$1", 5_000}, {"$2", 5_001}} {
		if got := statusOf(t, st, id.id, id.c); got != store.ArchiveLost {
			t.Fatalf("%s status = %q, want lost", id.id, got)
		}
	}

	// The new server's lone session ends and yet another server replaces it.
	prober.set(tmux.ServerProbe{Running: true, ServerStarted: 7_000, Sessions: []tmux.SessionIdentity{{ID: "$0", CreatedAt: 7_000}}}, nil)
	if lost := a.Observe(ctx, []Observation{obs("$0", 7_000, "shell")}); lost {
		t.Fatal("lone session of a replaced server reported as lost")
	}
	if got := statusOf(t, st, "$0", 6_000); got != store.ArchiveExited {
		t.Fatalf("$0@6000 status = %q, want exited", got)
	}
	// A session that ends while its own server keeps running is still exited.
	prober.set(tmux.ServerProbe{Running: true, ServerStarted: 7_000}, nil)
	a.Observe(ctx, nil)
	if got := statusOf(t, st, "$0", 7_000); got != store.ArchiveExited {
		t.Fatalf("$0@7000 status = %q, want exited", got)
	}
}

// R3-H-01 against a real tmux server on a private socket (never the user's): the
// only session's command exits, tmux stops the server, and the archive must say
// exited.
func TestObserveLastSessionNormalExitRealTmux(t *testing.T) {
	bin := tmux.ResolveTmuxBinary()
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("tmux binary %q unavailable: %v", bin, err)
	}
	t.Setenv("TMUX", "")
	sock := fmt.Sprintf("agentmux-archive-last-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() {
		_ = exec.Command(bin, "-L", sock, "kill-server").Run()
		dir := os.Getenv("TMUX_TMPDIR")
		if dir == "" {
			dir = "/tmp"
		}
		_ = os.Remove(filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), sock))
	})
	out, err := exec.Command(bin, "-L", sock, "-f", "/dev/null", "new-session", "-d", "-P", "-F",
		"#{session_id}\t#{session_created}", "sleep 1").CombinedOutput()
	if err != nil {
		t.Fatalf("new-session: %v (%s)", err, out)
	}
	id, createdRaw, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	created, _ := strconv.ParseInt(createdRaw, 10, 64)

	st, _ := openStore(t)
	a := newTestArchiver(st, tmux.NewClient(sock), nil) // real boot time
	ctx := context.Background()
	a.Observe(ctx, []Observation{obs(id, created, "claude")})

	deadline := time.Now().Add(10 * time.Second)
	for {
		probe, err := tmux.NewClient(sock).ProbeServer(ctx)
		if err == nil && !probe.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tmux server still up after its only session ended: %+v, %v", probe, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if lost := a.Observe(ctx, nil); lost {
		t.Fatal("normal exit of the only session reported as lost")
	}
	if got := statusOf(t, st, id, created); got != store.ArchiveExited {
		t.Fatalf("status = %q, want exited", got)
	}
}

// archiveWriteStats reads what changed in session_archive: the AUTOINCREMENT
// counter (bumped by every upsert) and each row's updated_at / last_seen_at.
type archiveWriteStats struct {
	seq      int64
	updated  map[string]string
	lastSeen map[string]string
}

func readArchiveWriteStats(t *testing.T, st *store.Store) archiveWriteStats {
	t.Helper()
	ctx := context.Background()
	var s archiveWriteStats
	var seq sql.NullInt64
	if err := st.DB().QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = 'session_archive'`).Scan(&seq); err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	s.seq = seq.Int64
	rows, err := st.ListSessionArchive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.updated, s.lastSeen = map[string]string{}, map[string]string{}
	for _, r := range rows {
		s.updated[r.TmuxSessionID] = r.UpdatedAt
		s.lastSeen[r.TmuxSessionID] = r.LastSeenAt
	}
	return s
}

// R3-H-05: unchanged live sessions are not re-written on a timer. Only
// last_seen_at is refreshed, rarely, without touching status / updated_at or the
// AUTOINCREMENT counter; a session that ends gets the last time a poll saw it.
func TestObserveSteadyStateDoesNotRewriteRows(t *testing.T) {
	st, _ := openStore(t)
	prober := &fakeProber{}
	a := newBootArchiver(st, prober)
	t0 := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	now := t0
	a.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()
	live := []Observation{obs("$1", 5_000, "claude"), obs("$2", 5_001, "agy"), obs("$3", 5_002, "shell")}
	a.Observe(ctx, live)
	base := readArchiveWriteStats(t, st)

	// 20 minutes of 2 s polls: nothing is written.
	for i := 0; i < 600; i++ {
		now = now.Add(2 * time.Second)
		a.Observe(ctx, live)
	}
	if got := readArchiveWriteStats(t, st); got.seq != base.seq || fmt.Sprint(got.updated) != fmt.Sprint(base.updated) || fmt.Sprint(got.lastSeen) != fmt.Sprint(base.lastSeen) {
		t.Fatalf("steady polls wrote rows:\nbefore %+v\nafter  %+v", base, got)
	}

	// Past the flush interval last_seen_at moves; nothing else does.
	now = t0.Add(lastSeenFlushInterval + time.Second)
	a.Observe(ctx, live)
	got := readArchiveWriteStats(t, st)
	if got.seq != base.seq || fmt.Sprint(got.updated) != fmt.Sprint(base.updated) {
		t.Fatalf("last_seen flush rewrote rows:\nbefore %+v\nafter  %+v", base, got)
	}
	for id, ts := range got.lastSeen {
		if ts != store.FormatArchiveTime(now) {
			t.Fatalf("%s last_seen_at = %q, want %q", id, ts, store.FormatArchiveTime(now))
		}
	}

	// $3 ends a few polls later: its row records the last poll that saw it.
	lastSeen := now.Add(10 * time.Second)
	for now.Before(lastSeen) {
		now = now.Add(2 * time.Second)
		a.Observe(ctx, live)
	}
	now = now.Add(2 * time.Second)
	prober.set(tmux.ServerProbe{Running: true, Sessions: []tmux.SessionIdentity{{ID: "$1", CreatedAt: 5_000}, {ID: "$2", CreatedAt: 5_001}}}, nil)
	a.Observe(ctx, live[:2])
	row, err := st.GetSessionArchiveByIdentity(ctx, "$3", 5_002)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != store.ArchiveExited || row.LastSeenAt != store.FormatArchiveTime(lastSeen) {
		t.Fatalf("ended row = status %q last_seen_at %q, want exited / %q", row.Status, row.LastSeenAt, store.FormatArchiveTime(lastSeen))
	}
	if seq := readArchiveWriteStats(t, st).seq; seq != base.seq {
		t.Fatalf("AUTOINCREMENT counter moved %d -> %d without new sessions", base.seq, seq)
	}
}

// R3-H-05: after an AgentMux restart the sessions already in the archive are not
// re-upserted (no status / AUTOINCREMENT churn).
func TestObserveAfterRestartDoesNotUpsertKnownSessions(t *testing.T) {
	st, path := openStore(t)
	ctx := context.Background()
	live := []Observation{obs("$1", 5_000, "claude"), obs("$2", 5_001, "agy")}
	newBootArchiver(st, &fakeProber{}).Observe(ctx, live)
	_ = st.Close()

	st2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	base := readArchiveWriteStats(t, st2)
	a := newBootArchiver(st2, &fakeProber{})
	a.Observe(ctx, live)
	a.Observe(ctx, live)
	if got := readArchiveWriteStats(t, st2); got.seq != base.seq || fmt.Sprint(got.updated) != fmt.Sprint(base.updated) {
		t.Fatalf("restart re-upserted known sessions:\nbefore %+v\nafter  %+v", base, got)
	}
}

// R3-L-08: the archiver measures its flush / prune intervals with the monotonic
// clock; only stored timestamps are converted to UTC.
func TestArchiverClockKeepsMonotonicReading(t *testing.T) {
	a := New(Options{})
	if s := a.now().String(); !strings.Contains(s, " m=") {
		t.Fatalf("Archiver.now() = %s, lost the monotonic clock reading", s)
	}
	if got := store.FormatArchiveTime(time.Date(2026, 12, 14, 17, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))); got != "2026-12-14T09:00:00.000Z" {
		t.Fatalf("FormatArchiveTime = %q, want UTC", got)
	}
}

// R3-M-01: the startup callback (auto-restore) is started through the spawner, so
// AgentMux can track it and wait for it before closing the store.
func TestStartupCallbackUsesSpawner(t *testing.T) {
	st, _ := openStore(t)
	a := newBootArchiver(st, &fakeProber{})
	var spawned, ran int
	a.SetOnStartupReconciled(func() { ran++ })
	a.SetSpawner(func(fn func()) {
		spawned++
		fn() // synchronously, for the test
	})
	a.Observe(context.Background(), []Observation{obs("$1", 5_000, "shell")})
	a.Observe(context.Background(), []Observation{obs("$1", 5_000, "shell")})
	if spawned != 1 || ran != 1 {
		t.Fatalf("spawner calls = %d, startup runs = %d; want 1 and 1", spawned, ran)
	}
}
