package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func dbFileModes(t *testing.T, path string) map[string]os.FileMode {
	t.Helper()
	modes := map[string]os.FileMode{}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(path + suffix)
		if err != nil {
			t.Fatalf("state.db%s: %v", suffix, err)
		}
		modes[suffix] = info.Mode().Perm()
	}
	return modes
}

// R4-server-08: state.db holds note texts and launch commands but was readable by every
// local user. Databases created by older versions are tightened too; the directory,
// which the user may share, is not touched.
func TestR4_DatabaseFilesAreOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	path := filepath.Join(dir, "state.db")
	check := func(what string) {
		t.Helper()
		for suffix, mode := range dbFileModes(t, path) {
			if mode != 0o600 {
				t.Errorf("%s: state.db%s mode = %v, want 0600", what, suffix, mode)
			}
		}
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("%s: directory mode = %v, %v; want it unchanged (0755)", what, info.Mode(), err)
		}
	}

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateNote(context.Background(), NoteAnchor{AVSessionID: "a"}, "n", "kept"); err != nil {
		t.Fatal(err)
	}
	check("new database")

	// An older version's database whose server crashed: -wal and -shm are still there.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		old := filepath.Join(dir, "old.db") + suffix
		if err := os.WriteFile(old, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.Close()
	path = filepath.Join(dir, "old.db")
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	check("existing database")
	if notes, err := st.ListNotes(context.Background()); err != nil || len(notes) != 1 {
		t.Fatalf("notes after reopening = %+v, %v", notes, err)
	}
}
