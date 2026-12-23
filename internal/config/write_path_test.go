package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveWritePath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(parts ...string) string { return filepath.Join(append([]string{dir}, parts...)...) }
	mustNot := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	mustNot(os.MkdirAll(at("repo", "sub"), 0o755))
	mustNot(os.WriteFile(at("repo", "real"), nil, 0o600))
	mustNot(os.Symlink("repo/real", at("link")))
	mustNot(os.Symlink("link", at("link2")))
	mustNot(os.Symlink("repo/sub", at("dirlink")))
	// Relative to the directory the link is really in (repo/sub), not to "dirlink/..".
	mustNot(os.Symlink("../new", at("repo", "sub", "up")))
	mustNot(os.Symlink("self", at("self")))
	mustNot(os.Symlink("missing-dir/file", at("lost")))

	for _, tc := range []struct{ path, want string }{
		{at("repo", "real"), at("repo", "real")},
		{at("link"), at("repo", "real")},
		{at("link2"), at("repo", "real")},
		{at("dirlink", "up"), at("repo", "new")},
		{at("not-there"), at("not-there")},
		{at("no-dir", "not-there"), at("no-dir", "not-there")}, // the caller creates the directory
		{at("self"), ""},
		{at("lost"), ""},
	} {
		got, err := ResolveWritePath(tc.path)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("ResolveWritePath(%s) = %q, %v; want %q", tc.path, got, err, tc.want)
		}
	}
}
