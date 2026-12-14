package provider

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAGYTitleCache_ReusesUntilSourcesChange(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conversation_summaries.db")
	if err := os.WriteFile(dbPath, []byte("db-v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	calls := 0
	title := "Title A"
	p := &AGYProvider{titleResolver: func(profileDir, cid string) string {
		calls++
		return title
	}}
	t0 := time.Unix(1_700_000_000, 0)

	// First lookup resolves; repeated lookups with unchanged sources hit the cache.
	for i := 0; i < 3; i++ {
		if got := p.resolveTitleCachedAt(dir, "cid-1", t0.Add(time.Duration(i)*time.Minute)); got != "Title A" {
			t.Fatalf("lookup %d = %q, want Title A", i, got)
		}
	}
	if calls != 1 {
		t.Fatalf("resolver calls = %d, want 1 (unchanged sources must not re-open the db)", calls)
	}

	// Another conversation in the same profile has its own entry.
	_ = p.resolveTitleCachedAt(dir, "cid-2", t0)
	if calls != 2 {
		t.Fatalf("resolver calls = %d, want 2 after a new cid", calls)
	}

	// A db/-wal change is throttled to agyTitleDBMinRefresh per conversation.
	title = "Title B"
	tWrite := t0.Add(5 * time.Minute)
	if err := os.WriteFile(dbPath+"-wal", []byte("wal-frame"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := p.resolveTitleCachedAt(dir, "cid-1", tWrite); got != "Title B" {
		t.Fatalf("after wal change (last resolve long ago) = %q, want Title B", got)
	}
	if calls != 3 {
		t.Fatalf("resolver calls = %d, want 3", calls)
	}
	title = "Title C"
	if err := os.WriteFile(dbPath+"-wal", []byte("wal-frame-2-longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := p.resolveTitleCachedAt(dir, "cid-1", tWrite.Add(agyTitleDBMinRefresh/2)); got != "Title B" {
		t.Fatalf("wal change within throttle window = %q, want cached Title B", got)
	}
	if got := p.resolveTitleCachedAt(dir, "cid-1", tWrite.Add(agyTitleDBMinRefresh)); got != "Title C" {
		t.Fatalf("wal change after throttle window = %q, want Title C", got)
	}
	if calls != 4 {
		t.Fatalf("resolver calls = %d, want 4", calls)
	}

	// A .pbtxt change bypasses the throttle (cheap read, user-visible rename).
	title = "Renamed"
	annDir := filepath.Join(dir, "annotations")
	if err := os.MkdirAll(annDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(annDir, "cid-1.pbtxt"), []byte(`title:"Renamed"`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := p.resolveTitleCachedAt(dir, "cid-1", tWrite.Add(agyTitleDBMinRefresh+time.Second)); got != "Renamed" {
		t.Fatalf("after pbtxt change = %q, want Renamed", got)
	}
	if calls != 5 {
		t.Fatalf("resolver calls = %d, want 5", calls)
	}
}

func TestAGYTitleCache_EmptyInputsAndPrune(t *testing.T) {
	calls := 0
	p := &AGYProvider{titleResolver: func(profileDir, cid string) string {
		calls++
		return ""
	}}
	if got := p.resolveTitleCachedAt("", "cid", time.Now()); got != "" || calls != 0 {
		t.Fatalf("empty profileDir: got %q, calls %d", got, calls)
	}
	if got := p.resolveTitleCachedAt(t.TempDir(), "", time.Now()); got != "" || calls != 0 {
		t.Fatalf("empty cid: got %q, calls %d", got, calls)
	}

	dir := t.TempDir()
	t0 := time.Unix(1_700_000_000, 0)
	for i := 0; i <= agyTitleCachePruneLen; i++ {
		p.resolveTitleCachedAt(dir, "old-"+string(rune('a'+i%26))+time.Duration(i).String(), t0)
	}
	later := t0.Add(agyTitleCacheIdleTTL + time.Minute)
	p.resolveTitleCachedAt(dir, "fresh", later)
	p.titleMu.Lock()
	n := len(p.titleCache)
	p.titleMu.Unlock()
	if n != 1 {
		t.Fatalf("cache size after prune = %d, want 1 (only the fresh entry)", n)
	}
}

func TestProcViewMemoizesWithinOneInspection(t *testing.T) {
	procRoot := t.TempDir()
	setupFakeProcPID(t, procRoot, 100, "bash", []string{"bash"}, []int{200}, nil)
	setupFakeProcPID(t, procRoot, 200, "agy2", []string{"agy2", "--app_data_dir", "x"}, nil, nil)

	v := newProcView(procRoot)
	first := v.Descendants(100)
	if len(first) != 2 || first[0] != 100 || first[1] != 200 {
		t.Fatalf("Descendants(100) = %v, want [100 200]", first)
	}
	if got := v.Comm(200); got != "agy2" {
		t.Fatalf("Comm(200) = %q", got)
	}
	if got := v.Cmdline(200); len(got) != 3 {
		t.Fatalf("Cmdline(200) = %v", got)
	}

	// Remove the process: the same view keeps its snapshot, a new view sees the change.
	if err := os.RemoveAll(filepath.Join(procRoot, "200")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procRoot, "100", "task", "100", "children"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := v.Descendants(100); len(got) != 2 {
		t.Fatalf("memoized Descendants = %v, want 2 entries", got)
	}
	if got := v.Comm(200); got != "agy2" {
		t.Fatalf("memoized Comm = %q", got)
	}
	fresh := newProcView(procRoot)
	if got := fresh.Descendants(100); len(got) != 1 {
		t.Fatalf("fresh Descendants = %v, want [100]", got)
	}
	if got := fresh.Comm(200); got != "" {
		t.Fatalf("fresh Comm(200) = %q, want empty", got)
	}
}

func TestRegistryInspectPaneSharesProcViewAcrossProviders(t *testing.T) {
	procRoot := t.TempDir()
	// A shell pane running claude: AGY MatchCommand misses, Claude matches + inspects.
	setupFakeProcPID(t, procRoot, 300, "bash", []string{"bash"}, []int{301}, nil)
	setupFakeProcPID(t, procRoot, 301, "claude", []string{"claude"}, nil, nil)

	agy := NewAGYProvider(AGYOptions{MainDir: t.TempDir(), ProfilesDir: t.TempDir(), BinDir: t.TempDir(), ProcRoot: procRoot})
	claude := NewClaudeProviderWithOptions(ClaudeOptions{ProcRoot: procRoot, ConfigDir: t.TempDir()})
	reg := NewRegistry(agy, claude)

	det, err := reg.InspectPane("bash", 300, "")
	if err != nil {
		t.Fatal(err)
	}
	if det.AgentType != "claude" {
		t.Fatalf("AgentType = %q, want claude", det.AgentType)
	}

	det, err = reg.InspectPane("bash", 999, "")
	if err != nil {
		t.Fatal(err)
	}
	if det.AgentType != "shell" {
		t.Fatalf("missing pid: AgentType = %q, want shell", det.AgentType)
	}
}

func TestReadSmallProcFile(t *testing.T) {
	dir := t.TempDir()
	for _, size := range []int{0, 7, 511, 512, 513, 5000} {
		want := make([]byte, size)
		for i := range want {
			want[i] = byte('0' + i%10)
		}
		path := filepath.Join(dir, "f")
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := readSmallProcFile(path)
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if string(got) != string(want) {
			t.Fatalf("size %d: got %d bytes, want %d", size, len(got), size)
		}
	}
	if _, err := readSmallProcFile(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing file: want error")
	}
}
