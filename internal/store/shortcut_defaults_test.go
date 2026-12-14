package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

// R3-M-06: stored bindings still holding a pre-R3-M-06 default move to the new default once;
// customized bindings, and old defaults whose new key is already taken, are kept.
func TestMigrateLegacyShortcutDefaults(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// A map saved by an older version: full, old defaults, plus two customizations.
	// new_project_terminal was moved to Ctrl+Shift+G, the new default of jump_urgent.
	old := map[string]string{
		"font_zoom_in":         "Ctrl++",
		"font_zoom_out":        "Ctrl+-",
		"toggle_sidebar":       "Ctrl+B",
		"toggle_project_tags":  "Ctrl+P",
		"nav_back":             "Alt+ArrowLeft",
		"nav_forward":          "Alt+H",
		"nav_list_prev":        "Alt+Shift+ArrowLeft",
		"nav_list_next":        "Alt+Shift+ArrowRight",
		"new_project_terminal": "Ctrl+Shift+G",
		"jump_urgent":          "Alt+N",
	}
	raw, _ := json.Marshal(old)
	if _, err := st.db.ExecContext(ctx, `INSERT INTO preferences (key, value_json) VALUES ('shortcuts', ?)`, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `DELETE FROM applied_migrations`); err != nil {
		t.Fatal(err)
	}
	st.Close()

	st, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	prefs, err := st.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"toggle_sidebar":       "Ctrl+Shift+B",
		"toggle_project_tags":  "Ctrl+Shift+L",
		"nav_back":             "Ctrl+Shift+ArrowLeft",
		"nav_forward":          "Alt+H",        // customized: kept
		"new_project_terminal": "Ctrl+Shift+G", // customized: kept
		"jump_urgent":          "Alt+N",        // new default taken by new_project_terminal: kept
		"nav_list_prev":        "Alt+Shift+ArrowLeft",
	}
	for action, binding := range want {
		if got := prefs.Shortcuts[action]; got != binding {
			t.Errorf("shortcut[%q] = %q, want %q", action, got, binding)
		}
	}

	// The user binds an old key again: the next start does not move it a second time.
	if _, err := st.UpdatePreferences(ctx, map[string]any{
		"shortcuts": map[string]string{"toggle_sidebar": "Ctrl+B"},
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	prefs, err = st.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := prefs.Shortcuts["toggle_sidebar"]; got != "Ctrl+B" {
		t.Errorf("toggle_sidebar after re-binding = %q, want Ctrl+B (migrated only once)", got)
	}
}

// Without stored shortcuts there is nothing to move: the new defaults apply.
func TestMigrateLegacyShortcutDefaultsWithoutStoredMap(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	prefs, err := st.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Shortcuts["jump_urgent"] != "Ctrl+Shift+G" || prefs.Shortcuts["toggle_sidebar"] != "Ctrl+Shift+B" {
		t.Fatalf("defaults = %+v", prefs.Shortcuts)
	}
	var n int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM applied_migrations WHERE name = ?`, legacyShortcutDefaultsMigration).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration recorded = %d, %v", n, err)
	}
}

// R3-M-13: a stored map from before quick_switch existed, with Ctrl+Shift+K already bound to
// another action: the new action starts unbound, and saving the map again still works.
func TestNewShortcutActionYieldsToStoredBinding(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	stored := DefaultShortcuts()
	delete(stored, "quick_switch")
	stored["toggle_sidebar"] = "Ctrl+Shift+K"
	raw, _ := json.Marshal(stored)
	if _, err := st.db.ExecContext(ctx, `INSERT INTO preferences (key, value_json) VALUES ('shortcuts', ?)`, string(raw)); err != nil {
		t.Fatal(err)
	}
	prefs, err := st.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Shortcuts["quick_switch"] != "" || prefs.Shortcuts["toggle_sidebar"] != "Ctrl+Shift+K" {
		t.Fatalf("shortcuts = %+v", prefs.Shortcuts)
	}
	if _, err := st.UpdatePreferences(ctx, map[string]any{"shortcuts": prefs.Shortcuts}); err != nil {
		t.Fatalf("saving the loaded map again: %v", err)
	}

	// Without a clash the new action gets its default.
	fresh, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	delete(stored, "quick_switch")
	stored["toggle_sidebar"] = "Ctrl+Shift+B"
	raw, _ = json.Marshal(stored)
	if _, err := fresh.db.ExecContext(ctx, `INSERT INTO preferences (key, value_json) VALUES ('shortcuts', ?)`, string(raw)); err != nil {
		t.Fatal(err)
	}
	prefs, err = fresh.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Shortcuts["quick_switch"] != "Ctrl+Shift+K" {
		t.Fatalf("quick_switch = %q, want Ctrl+Shift+K", prefs.Shortcuts["quick_switch"])
	}
}
