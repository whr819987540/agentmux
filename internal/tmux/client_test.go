package tmux

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type recordedCall struct {
	args []string
}

type fakeRunner struct {
	calls []recordedCall
	fn    func(args []string) (string, error)
}

func (f *fakeRunner) Run(_ context.Context, args ...string) (string, error) {
	cp := append([]string(nil), args...)
	f.calls = append(f.calls, recordedCall{args: cp})
	if f.fn != nil {
		return f.fn(cp)
	}
	return "", nil
}

func TestValidateTmuxID(t *testing.T) {
	for _, valid := range []string{"$0", "$117", "$9999"} {
		if err := ValidateTmuxID(valid); err != nil {
			t.Errorf("ValidateTmuxID(%q) unexpected err: %v", valid, err)
		}
	}
	for _, invalid := range []string{"", "117", "$abc", "%10", "$1;rm -rf", "session"} {
		if err := ValidateTmuxID(invalid); err == nil {
			t.Errorf("ValidateTmuxID(%q) expected error", invalid)
		}
	}
}

func TestListSessionsAndPanes(t *testing.T) {
	ctx := context.Background()
	r := &fakeRunner{
		fn: func(args []string) (string, error) {
			switch args[0] {
			case "list-sessions":
				return "$117\tautodl-tmp-10\t1796960006\t1797008683\t1\tautodl-tmp\n$81\tagentsview-1\t1796782461\t1796789119\t0\t\n", nil
			case "list-panes":
				return "$117\t@1\t1\t0\t%175\t1\tagy\t12345\tagy title\t/home/user/proj\n$117\t@2\t0\t1\t%176\t1\tzsh\t12346\tzsh\t/home/user/proj\n", nil
			default:
				return "", nil
			}
		},
	}
	c := NewClientWithRunner(r, "tmux", "")

	sessions, err := c.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Fatalf("len(sessions) = %d, want 2", len(sessions))
	}
	if sessions[0].ID != "$117" || !sessions[0].Attached || sessions[0].CCProject != "autodl-tmp" {
		t.Fatalf("unexpected session[0]: %+v", sessions[0])
	}
	if sessions[1].Attached || sessions[1].CCProject != "" {
		t.Fatalf("unexpected session[1]: %+v", sessions[1])
	}

	panes, err := c.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(panes) != 2 {
		t.Fatalf("len(panes) = %d, want 2", len(panes))
	}
	if panes[1].WindowBellFlag != true || panes[1].PaneID != "%176" || panes[1].PID != 12346 {
		t.Fatalf("unexpected pane[1]: %+v", panes[1])
	}
}

func TestListSessionsNoServerReturnsEmpty(t *testing.T) {
	r := &fakeRunner{
		fn: func(_ []string) (string, error) {
			return "", errors.New("no server running on /tmp/tmux-1000/default")
		},
	}
	c := NewClientWithRunner(r, "tmux", "")
	sessions, err := c.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("expected nil error on no server, got %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("expected empty sessions, got %+v", sessions)
	}
}

func TestNewRenameKillSendCapture(t *testing.T) {
	ctx := context.Background()
	r := &fakeRunner{
		fn: func(args []string) (string, error) {
			if args[0] == "new-session" {
				return "$200\tautodl-tmp-11\t1797009000\t1797009000\t0\n", nil
			}
			if args[0] == "capture-pane" {
				return "Allow once? [y/n]\n", nil
			}
			return "", nil
		},
	}
	c := NewClientWithRunner(r, "tmux", "")

	sess, err := c.NewSession(ctx, NewSessionOpts{
		Name:      "autodl-tmp-11",
		CWD:       "/tmp/work",
		CCProject: "autodl-tmp",
		Command:   "agy",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sess.ID != "$200" || sess.Name != "autodl-tmp-11" {
		t.Fatalf("unexpected created session: %+v", sess)
	}
	wantNew := []string{"new-session", "-d", "-P", "-F", "#{session_id}\t#{session_name}\t#{session_created}\t#{session_activity}\t#{session_attached}", "-s", "autodl-tmp-11", "-c", "/tmp/work", "agy"}
	if !reflect.DeepEqual(r.calls[0].args, wantNew) {
		t.Errorf("new-session args = %v, want %v", r.calls[0].args, wantNew)
	}
	wantSetOpt := []string{"set-option", "-t", "=$200", "@cc_project", "autodl-tmp"}
	if !reflect.DeepEqual(r.calls[1].args, wantSetOpt) {
		t.Errorf("set-option args = %v, want %v", r.calls[1].args, wantSetOpt)
	}

	if err := c.RenameSession(ctx, "$200", "autodl-tmp-99"); err != nil {
		t.Fatal(err)
	}
	if err := c.SendKeysLiteral(ctx, "%175", "hello world"); err != nil {
		t.Fatal(err)
	}
	out, err := c.CapturePane(ctx, "%175", 10)
	if err != nil || out != "Allow once? [y/n]\n" {
		t.Fatalf("CapturePane = (%q, %v)", out, err)
	}
	if err := c.KillSession(ctx, "$200"); err != nil {
		t.Fatal(err)
	}

	// Invalid IDs rejected before calling runner
	prevCalls := len(r.calls)
	if err := c.RenameSession(ctx, "bad-id", "x"); err == nil {
		t.Error("expected error for invalid RenameSession id")
	}
	if err := c.KillSession(ctx, "bad-id"); err == nil {
		t.Error("expected error for invalid KillSession id")
	}
	if _, err := c.CapturePane(ctx, "$200", 10); err == nil {
		t.Error("expected error for non-pane target in CapturePane")
	}
	if len(r.calls) != prevCalls {
		t.Errorf("runner was called despite validation failure")
	}
}
