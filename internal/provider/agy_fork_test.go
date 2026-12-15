package provider

import (
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func encodeTestProtoVarint(fieldNum uint64, val uint64) []byte {
	var out []byte
	out = binary.AppendUvarint(out, (fieldNum<<3)|0)
	out = binary.AppendUvarint(out, val)
	return out
}

func encodeTestProtoBytes(fieldNum uint64, payload []byte) []byte {
	var out []byte
	out = binary.AppendUvarint(out, (fieldNum<<3)|2)
	out = binary.AppendUvarint(out, uint64(len(payload)))
	out = append(out, payload...)
	return out
}

func encodeTestProtoFixed64(fieldNum uint64, val uint64) []byte {
	var out []byte
	out = binary.AppendUvarint(out, (fieldNum<<3)|1)
	out = binary.LittleEndian.AppendUint64(out, val)
	return out
}

func encodeTestProtoFixed32(fieldNum uint64, val uint32) []byte {
	var out []byte
	out = binary.AppendUvarint(out, (fieldNum<<3)|5)
	out = binary.LittleEndian.AppendUint32(out, val)
	return out
}

func buildForkRefProto(refType uint64, convID string, step uint64) []byte {
	var b []byte
	if step > 0 {
		b = append(b, encodeTestProtoVarint(2, step)...)
	}
	// Include extra unknown wire types (fixed64, fixed32, nested bytes) to verify skipping.
	b = append(b, encodeTestProtoFixed64(10, 0x0102030405060708)...)
	b = append(b, encodeTestProtoFixed32(11, 0x11223344)...)
	b = append(b, encodeTestProtoBytes(12, []byte("ignored-meta"))...)
	b = append(b, encodeTestProtoVarint(agyTrajectoryReferenceReferenceTypeField, refType)...)
	if convID != "" {
		b = append(b, encodeTestProtoBytes(agyTrajectoryReferenceConversationIDField, []byte(convID))...)
	}
	return b
}

func writeTestParentRefsDB(t *testing.T, profileDir, cid string, rows [][]byte) {
	t.Helper()
	convDir := filepath.Join(profileDir, "conversations")
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(convDir, cid+".db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		PRAGMA journal_mode=WAL;
		CREATE TABLE parent_references (idx INTEGER PRIMARY KEY, data BLOB NOT NULL);
	`); err != nil {
		t.Fatal(err)
	}
	for i, data := range rows {
		if _, err := db.Exec(`INSERT INTO parent_references (idx, data) VALUES (?, ?)`, i, data); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResolveAGYForkParent(t *testing.T) {
	dir := t.TempDir()
	const (
		parentA = "46a16529-004c-43f6-950b-be2bcb39c345"
		parentB = "760b661f-7363-463e-ab5a-1ae16056d8e8"
		child1  = "edc8ae45-d2e6-4759-ab01-57de144484f9"
		child2  = "11111111-2222-3333-4444-555555555555"
		child3  = "22222222-3333-4444-5555-666666666666"
		selfOnly = "33333333-4444-5555-6666-777777777777"
		nonFork = "44444444-5555-6666-7777-888888888888"
		noTable = "55555555-6666-7777-8888-999999999999"
	)

	// 1. Standard FORK reference with uppercase UUID -> normalized lowercase with prefix.
	writeTestParentRefsDB(t, dir, child1, [][]byte{
		buildForkRefProto(agyTrajectoryReferenceTypeFork, "46A16529-004C-43F6-950B-BE2BCB39C345", 12),
	})
	if got := ResolveAGYForkParent(dir, child1); got != "antigravity-cli:"+parentA {
		t.Fatalf("standard fork = %q, want %q", got, "antigravity-cli:"+parentA)
	}

	// 2. Self-reference rewind BEFORE external FORK -> picks external FORK.
	writeTestParentRefsDB(t, dir, child2, [][]byte{
		buildForkRefProto(agyTrajectoryReferenceTypeFork, child2, 5),
		buildForkRefProto(agyTrajectoryReferenceTypeFork, parentA, 10),
		buildForkRefProto(agyTrajectoryReferenceTypeFork, parentB, 14),
	})
	if got := ResolveAGYForkParent(dir, child2); got != "antigravity-cli:"+parentB {
		t.Fatalf("rewind then multiple forks = %q, want latest %q", got, "antigravity-cli:"+parentB)
	}

	// 3. External FORK followed by self-reference rewind -> ignores trailing self rewind.
	writeTestParentRefsDB(t, dir, child3, [][]byte{
		buildForkRefProto(agyTrajectoryReferenceTypeFork, parentA, 10),
		buildForkRefProto(agyTrajectoryReferenceTypeFork, child3, 4),
	})
	if got := ResolveAGYForkParent(dir, child3); got != "antigravity-cli:"+parentA {
		t.Fatalf("fork then self rewind = %q, want %q", got, "antigravity-cli:"+parentA)
	}

	// 4. Only self-reference rewind (e.g. parent session rewound inside itself) -> "".
	writeTestParentRefsDB(t, dir, selfOnly, [][]byte{
		buildForkRefProto(agyTrajectoryReferenceTypeFork, selfOnly, 3),
	})
	if got := ResolveAGYForkParent(dir, selfOnly); got != "" {
		t.Fatalf("self-only rewind = %q, want empty", got)
	}

	// 5. Non-FORK reference_types (PRUNE=1, BATTLE_MODE=3, THOUGHT_REWRITE=4, SUBAGENT_FORK=5) + malformed bytes -> ignored.
	writeTestParentRefsDB(t, dir, nonFork, [][]byte{
		buildForkRefProto(1, parentA, 2),
		buildForkRefProto(3, parentA, 2),
		buildForkRefProto(4, parentA, 2),
		buildForkRefProto(5, parentA, 2),
		[]byte{0xff, 0xff, 0xff}, // truncated varint
		buildForkRefProto(agyTrajectoryReferenceTypeFork, "../escape", 1),
	})
	if got := ResolveAGYForkParent(dir, nonFork); got != "" {
		t.Fatalf("non-fork / malformed rows = %q, want empty", got)
	}

	// 6. DB without parent_references table -> safely returns "".
	noTablePath := filepath.Join(dir, "conversations", noTable+".db")
	db, err := sql.Open("sqlite", noTablePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE steps (idx INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if got := ResolveAGYForkParent(dir, noTable); got != "" {
		t.Fatalf("missing table = %q, want empty", got)
	}

	// 7. Missing DB or unsafe CID -> safely returns "".
	if got := ResolveAGYForkParent(dir, "nonexistent-cid"); got != "" {
		t.Fatalf("missing db = %q, want empty", got)
	}
	if got := ResolveAGYForkParent(dir, "../etc/passwd"); got != "" {
		t.Fatalf("unsafe cid = %q, want empty", got)
	}
}

func TestAGYForkParentCache_ReusesAndThrottles(t *testing.T) {
	dir := t.TempDir()
	convDir := filepath.Join(dir, "conversations")
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cid := "aaaaaaaa-1111-2222-3333-444444444444"
	dbPath := filepath.Join(convDir, cid+".db")

	calls := 0
	nextParent := ""
	p := &AGYProvider{
		forkResolver: func(profileDir, gotCID string) string {
			calls++
			return nextParent
		},
	}
	t0 := time.Unix(1_700_000_000, 0)

	// 1. Before DB exists: resolved once, cached while still absent.
	if got := p.resolveForkParentCachedAt(dir, cid, t0); got != "" || calls != 1 {
		t.Fatalf("before db: got %q calls=%d, want '', 1", got, calls)
	}
	if got := p.resolveForkParentCachedAt(dir, cid, t0.Add(2*time.Second)); got != "" || calls != 1 {
		t.Fatalf("still absent: got %q calls=%d, want '', 1", got, calls)
	}

	// 2. DB file appears -> bypasses throttle immediately!
	if err := os.WriteFile(dbPath, []byte("db-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	tAppear := t0.Add(3 * time.Second)
	if got := p.resolveForkParentCachedAt(dir, cid, tAppear); got != "" || calls != 2 {
		t.Fatalf("db appeared: got %q calls=%d, want '', 2", got, calls)
	}

	// 3. WAL change within agyForkDBMinRefresh is throttled for empty results.
	if err := os.WriteFile(dbPath+"-wal", []byte("wal-1"), 0o644); err != nil {
		t.Fatal(err)
	}
	nextParent = "antigravity-cli:parent-1"
	if got := p.resolveForkParentCachedAt(dir, cid, tAppear.Add(agyForkDBMinRefresh/2)); got != "" || calls != 2 {
		t.Fatalf("wal change inside throttle: got %q calls=%d, want '', 2", got, calls)
	}

	// 4. After throttle window, WAL change triggers re-resolve and finds parent.
	tAfter := tAppear.Add(agyForkDBMinRefresh)
	if got := p.resolveForkParentCachedAt(dir, cid, tAfter); got != "antigravity-cli:parent-1" || calls != 3 {
		t.Fatalf("after throttle: got %q calls=%d, want parent-1, 3", got, calls)
	}

	// 5. Once non-empty parent is found, it is cached permanently even if WAL changes later.
	nextParent = "antigravity-cli:should-not-be-read"
	if err := os.WriteFile(dbPath+"-wal", []byte("wal-2-longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := p.resolveForkParentCachedAt(dir, cid, tAfter.Add(time.Hour)); got != "antigravity-cli:parent-1" || calls != 3 {
		t.Fatalf("immutable parent cache hit: got %q calls=%d, want parent-1, 3", got, calls)
	}
}

func TestResolveAGYTitlePartsAndInspectPaneCached(t *testing.T) {
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, ".gemini", "antigravity-cli")
	procRoot := filepath.Join(tmp, "proc")
	for _, d := range []string{
		filepath.Join(mainDir, "presence"),
		filepath.Join(mainDir, "annotations"),
		filepath.Join(mainDir, "conversations"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const (
		cidTitle   = "cid-with-title"
		cidPreview = "cid-preview-only"
		cidPbtxt   = "cid-with-pbtxt"
		parentUUID = "46a16529-004c-43f6-950b-be2bcb39c345"
	)

	dbPath := filepath.Join(mainDir, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		PRAGMA journal_mode=WAL;
		CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', preview TEXT NOT NULL DEFAULT '');
		INSERT INTO conversation_summaries (conversation_id, title, preview) VALUES ('cid-with-title', 'Explicit Summary Title', 'Summary Preview');
		INSERT INTO conversation_summaries (conversation_id, title, preview) VALUES ('cid-preview-only', '', 'Inherited Parent First Prompt');
		INSERT INTO conversation_summaries (conversation_id, title, preview) VALUES ('cid-with-pbtxt', 'DB Title', 'DB Preview');
	`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	if err := os.WriteFile(filepath.Join(mainDir, "annotations", cidPbtxt+".pbtxt"), []byte(`title:"Annotation Title"`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Verify resolveAGYTitleParts separates explicit title vs preview fallback.
	if title, preview := resolveAGYTitleParts(mainDir, cidPbtxt); title != "Annotation Title" || preview != "" {
		t.Fatalf("cidPbtxt = (%q, %q), want (Annotation Title, '')", title, preview)
	}
	if title, preview := resolveAGYTitleParts(mainDir, cidTitle); title != "Explicit Summary Title" || preview != "Summary Preview" {
		t.Fatalf("cidTitle = (%q, %q), want (Explicit Summary Title, Summary Preview)", title, preview)
	}
	if title, preview := resolveAGYTitleParts(mainDir, cidPreview); title != "" || preview != "Inherited Parent First Prompt" {
		t.Fatalf("cidPreview = (%q, %q), want ('', Inherited Parent First Prompt)", title, preview)
	}
	// ResolveAGYTitle keeps backwards-compatible fallback behavior.
	if got := ResolveAGYTitle(mainDir, cidPreview); got != "Inherited Parent First Prompt" {
		t.Fatalf("ResolveAGYTitle(cidPreview) = %q, want Inherited Parent First Prompt", got)
	}

	// Verify InspectPaneCached populates FallbackTitle & ParentAVSessionID,
	// refreshes both Title and FallbackTitle on cache hit, and picks up a late fork DB.
	setupFakeProcPID(t, procRoot, 900, "agy", []string{"agy"}, nil, map[string]string{
		"9": filepath.Join(mainDir, "presence", cidPreview+".lock"),
	})
	agy := NewAGYProvider(AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: filepath.Join(tmp, "profiles"),
		BinDir:      filepath.Join(tmp, "bin"),
		ProcRoot:    procRoot,
	})
	reg := NewRegistry(agy)
	now := time.Unix(1_700_000_000, 0)
	reg.nowFn = func() time.Time { return now }

	det1, err := reg.InspectPaneCached("%90", "agy", 900, "agy")
	if err != nil || det1 == nil {
		t.Fatalf("InspectPaneCached(1) = %+v, %v", det1, err)
	}
	if det1.Title != "" || det1.FallbackTitle != "Inherited Parent First Prompt" || det1.ParentAVSessionID != "" {
		t.Fatalf("det1 = %+v, want Title='' FallbackTitle='Inherited Parent First Prompt' ParentAVSessionID=''", det1)
	}

	// Now create the fork conversation DB and an annotation .pbtxt while pane cache entry is still fresh.
	writeTestParentRefsDB(t, mainDir, cidPreview, [][]byte{
		buildForkRefProto(agyTrajectoryReferenceTypeFork, parentUUID, 8),
	})
	if err := os.WriteFile(filepath.Join(mainDir, "annotations", cidPreview+".pbtxt"), []byte(`title:"Fork Generated Title"`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)

	det2, err := reg.InspectPaneCached("%90", "agy", 900, "agy")
	if err != nil || det2 == nil {
		t.Fatalf("InspectPaneCached(2) = %+v, %v", det2, err)
	}
	if det2.Title != "Fork Generated Title" || det2.FallbackTitle != "" {
		t.Fatalf("det2 titles after cache hit retitle = (%q, %q), want (Fork Generated Title, '')", det2.Title, det2.FallbackTitle)
	}
	if det2.ParentAVSessionID != "antigravity-cli:"+parentUUID {
		t.Fatalf("det2.ParentAVSessionID = %q, want %q", det2.ParentAVSessionID, "antigravity-cli:"+parentUUID)
	}
}
