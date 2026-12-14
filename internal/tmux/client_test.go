package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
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
				return "$117\tautodl-tmp-10\t1796960006\t1797008683\t1\tautodl-tmp\tauto:autodl-tmp-10\n$81\tagentsview-1\t1796782461\t1796789119\t0\t\n", nil
			case "list-panes":
				return "$117\t@1\t1\t0\t%175\t1\tagy\t12345\t/home/user/proj\t162\t47\t1797008690\tagy title\n$117\t@2\t0\t1\t%176\t1\tzsh\t12346\t/home/user/proj\t80\t24\t1797008600\tzsh\n", nil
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
	if sessions[0].ID != "$117" || !sessions[0].Attached || sessions[0].CCProject != "autodl-tmp" || sessions[0].NameOrigin != "auto:autodl-tmp-10" {
		t.Fatalf("unexpected session[0]: %+v", sessions[0])
	}
	if sessions[1].Attached || sessions[1].CCProject != "" || sessions[1].NameOrigin != "" {
		t.Fatalf("unexpected session[1]: %+v", sessions[1])
	}

	panes, err := c.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(panes) != 2 {
		t.Fatalf("len(panes) = %d, want 2", len(panes))
	}
	if panes[0].CWD != "/home/user/proj" || panes[0].Title != "agy title" || panes[0].Width != 162 || panes[0].Height != 47 || panes[0].WindowActivity != 1797008690 {
		t.Fatalf("unexpected pane[0]: %+v", panes[0])
	}
	if panes[1].WindowBellFlag != true || panes[1].PaneID != "%176" || panes[1].PID != 12346 || panes[1].CWD != "/home/user/proj" || panes[1].Title != "zsh" || panes[1].Width != 80 || panes[1].Height != 24 || panes[1].WindowActivity != 1797008600 {
		t.Fatalf("unexpected pane[1]: %+v", panes[1])
	}
}

func TestListPanes_TabInPaneTitlePreservesCWD(t *testing.T) {
	ctx := context.Background()
	r := &fakeRunner{
		fn: func(args []string) (string, error) {
			if args[0] == "list-panes" {
				// pane_title is the last column and contains multiple literal tabs
				return "$12\t@1\t1\t0\t%55\t1\tagy\t4242\t/home/user/my-project\t120\t40\t1797008690\ttitle\twith\ttabs\n", nil
			}
			return "", nil
		},
	}
	c := NewClientWithRunner(r, "tmux", "")

	panes, err := c.ListPanes(ctx)
	if err != nil {
		t.Fatalf("ListPanes failed: %v", err)
	}
	if len(panes) != 1 {
		t.Fatalf("len(panes) = %d, want 1", len(panes))
	}
	if panes[0].CWD != "/home/user/my-project" || panes[0].WindowActivity != 1797008690 {
		t.Fatalf("pane = %+v, want CWD %q and window activity 1797008690", panes[0], "/home/user/my-project")
	}
	if panes[0].Title != "title\twith\ttabs" {
		t.Fatalf("pane.Title = %q, want %q", panes[0].Title, "title\twith\ttabs")
	}
}

func TestListSessionsAndPanes_ErrorClassification(t *testing.T) {
	noServerCases := []string{
		"no server running on /tmp/tmux-1000/default",
		"no sessions",
		"can't find session: $1",
		"error connecting to /tmp/tmux-1000/default (No such file or directory)",
	}
	for _, msg := range noServerCases {
		r := &fakeRunner{
			fn: func(_ []string) (string, error) {
				return "", errors.New(msg)
			},
		}
		c := NewClientWithRunner(r, "tmux", "")
		sessions, err := c.ListSessions(context.Background())
		if err != nil || len(sessions) != 0 {
			t.Errorf("ListSessions(%q) = (%+v, %v), want (nil, nil)", msg, sessions, err)
		}
		panes, err := c.ListPanes(context.Background())
		if err != nil || len(panes) != 0 {
			t.Errorf("ListPanes(%q) = (%+v, %v), want (nil, nil)", msg, panes, err)
		}
	}

	fatalCases := []string{
		"error connecting to /tmp/tmux-1000/default (Permission denied)",
		"error connecting to /tmp/tmux-1000/default (Connection refused)",
		"error connecting to /tmp/tmux-1000/default (Operation not permitted)",
		"error connecting to /tmp/tmux-1000/default",
		"lost server",
		"server exited unexpectedly",
		"no current client",
	}
	for _, msg := range fatalCases {
		r := &fakeRunner{
			fn: func(_ []string) (string, error) {
				return "", errors.New(msg)
			},
		}
		c := NewClientWithRunner(r, "tmux", "")
		if _, err := c.ListSessions(context.Background()); err == nil {
			t.Errorf("ListSessions(%q) returned nil error, want error propagated", msg)
		}
		if _, err := c.ListPanes(context.Background()); err == nil {
			t.Errorf("ListPanes(%q) returned nil error, want error propagated", msg)
		}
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
	wantSetOpt := []string{"set-option", "-t", "$200", "--", "@cc_project", "autodl-tmp"}
	if !reflect.DeepEqual(r.calls[1].args, wantSetOpt) {
		t.Errorf("set-option args = %v, want %v", r.calls[1].args, wantSetOpt)
	}

	if err := c.RenameSession(ctx, "$200", "autodl-tmp-99"); err != nil {
		t.Fatal(err)
	}
	wantRename := []string{"rename-session", "-t", "$200", "--", "autodl-tmp-99"}
	if !reflect.DeepEqual(r.calls[2].args, wantRename) {
		t.Errorf("rename-session args = %v, want %v", r.calls[2].args, wantRename)
	}
	if err := c.SendKeysLiteral(ctx, "%175", "hello world"); err != nil {
		t.Fatal(err)
	}
	if err := c.SendKeysLiteral(ctx, "$200", "session target"); err != nil {
		t.Fatal(err)
	}
	wantSendSess := []string{"send-keys", "-l", "-t", "$200", "--", "session target"}
	if !reflect.DeepEqual(r.calls[4].args, wantSendSess) {
		t.Errorf("send-keys (session target) args = %v, want %v", r.calls[4].args, wantSendSess)
	}
	if err := c.SendKeys(ctx, "$200", "Enter"); err != nil {
		t.Fatal(err)
	}
	wantSendKey := []string{"send-keys", "-t", "$200", "Enter"}
	if !reflect.DeepEqual(r.calls[5].args, wantSendKey) {
		t.Errorf("send-keys Enter args = %v, want %v", r.calls[5].args, wantSendKey)
	}
	out, err := c.CapturePane(ctx, "%175", 10)
	if err != nil || out != "Allow once? [y/n]\n" {
		t.Fatalf("CapturePane = (%q, %v)", out, err)
	}
	if err := c.KillSession(ctx, "$200"); err != nil {
		t.Fatal(err)
	}
	wantKill := []string{"kill-session", "-t", "$200"}
	if !reflect.DeepEqual(r.calls[7].args, wantKill) {
		t.Errorf("kill-session args = %v, want %v", r.calls[7].args, wantKill)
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

func TestNewSessionRollsBackOnSetOptionError(t *testing.T) {
	ctx := context.Background()
	r := &fakeRunner{
		fn: func(args []string) (string, error) {
			switch args[0] {
			case "new-session":
				return "$201\tautodl-tmp-12\t1797009001\t1797009001\t0\n", nil
			case "set-option":
				return "", errors.New("set-option failed")
			default:
				return "", nil
			}
		},
	}
	c := NewClientWithRunner(r, "tmux", "")

	sess, err := c.NewSession(ctx, NewSessionOpts{
		Name:      "autodl-tmp-12",
		CWD:       "/tmp",
		CCProject: "autodl-tmp",
	})
	if err == nil {
		t.Fatalf("expected error from NewSession when SetOption fails, got sess=%+v", sess)
	}
	if sess.ID != "" {
		t.Errorf("expected empty session on rollback, got %+v", sess)
	}
	if len(r.calls) != 3 {
		t.Fatalf("expected 3 runner calls (new-session, set-option, kill-session), got %d: %+v", len(r.calls), r.calls)
	}
	wantKill := []string{"kill-session", "-t", "$201"}
	if !reflect.DeepEqual(r.calls[2].args, wantKill) {
		t.Errorf("rollback call = %v, want %v", r.calls[2].args, wantKill)
	}
}

func TestNewSessionSetsNameOriginAndRollsBackOnError(t *testing.T) {
	ctx := context.Background()
	r := &fakeRunner{
		fn: func(args []string) (string, error) {
			switch args[0] {
			case "new-session":
				return "$205\tmy-feature\t1797009005\t1797009005\t0\n", nil
			default:
				return "", nil
			}
		},
	}
	c := NewClientWithRunner(r, "tmux", "")

	sess, err := c.NewSession(ctx, NewSessionOpts{
		Name:       "my-feature",
		CWD:        "/tmp",
		CCProject:  "agentmux",
		NameOrigin: ManualNameOrigin("my-feature"),
	})
	if err != nil {
		t.Fatalf("NewSession unexpected error: %v", err)
	}
	if sess.NameOrigin != "manual:my-feature" {
		t.Fatalf("sess.NameOrigin = %q, want manual:my-feature", sess.NameOrigin)
	}
	wantOriginOpt := []string{"set-option", "-t", "$205", "--", OptionNameOrigin, "manual:my-feature"}
	if len(r.calls) != 3 || !reflect.DeepEqual(r.calls[2].args, wantOriginOpt) {
		t.Fatalf("expected 3 calls ending with %v, got %+v", wantOriginOpt, r.calls)
	}

	// Failure setting @agentmux_name_origin rolls back session via kill-session.
	rFail := &fakeRunner{
		fn: func(args []string) (string, error) {
			switch args[0] {
			case "new-session":
				return "$206\tauto-1\t1797009006\t1797009006\t0\n", nil
			case "set-option":
				if len(args) >= 5 && args[4] == OptionNameOrigin {
					return "", errors.New("origin option failed")
				}
				return "", nil
			default:
				return "", nil
			}
		},
	}
	cFail := NewClientWithRunner(rFail, "tmux", "")
	if _, err := cFail.NewSession(ctx, NewSessionOpts{
		Name:       "auto-1",
		CCProject:  "agentmux",
		NameOrigin: AutoNameOrigin("auto-1"),
	}); err == nil {
		t.Fatalf("expected error when setting %s fails", OptionNameOrigin)
	}
	wantKill := []string{"kill-session", "-t", "$206"}
	if len(rFail.calls) != 4 || !reflect.DeepEqual(rFail.calls[3].args, wantKill) {
		t.Fatalf("expected rollback kill-session %v, got %+v", wantKill, rFail.calls)
	}
}

func TestRenameAndSetOption_FlagLikeValuesUseDoubleDash(t *testing.T) {
	ctx := context.Background()
	r := &fakeRunner{}
	c := NewClientWithRunner(r, "tmux", "")

	if err := c.RenameSession(ctx, "$7", "-weird-name"); err != nil {
		t.Fatalf("RenameSession failed: %v", err)
	}
	wantRename := []string{"rename-session", "-t", "$7", "--", "-weird-name"}
	if !reflect.DeepEqual(r.calls[0].args, wantRename) {
		t.Fatalf("rename-session args = %v, want %v", r.calls[0].args, wantRename)
	}

	if err := c.SetOption(ctx, "$7", "@cc_project", "-g"); err != nil {
		t.Fatalf("SetOption failed: %v", err)
	}
	wantOpt := []string{"set-option", "-t", "$7", "--", "@cc_project", "-g"}
	if !reflect.DeepEqual(r.calls[1].args, wantOpt) {
		t.Fatalf("set-option args = %v, want %v", r.calls[1].args, wantOpt)
	}
}

func TestExecClient_RealTmuxLifecycle(t *testing.T) {
	bin := ResolveTmuxBinary()
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("tmux binary %q unavailable: %v", bin, err)
	}

	sock := fmt.Sprintf("agentmux-unit-%d-%d", os.Getpid(), time.Now().UnixNano())
	c := NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	defer func() {
		_, _ = c.runner.Run(context.Background(), "kill-server")
	}()

	// Before any server starts on this fresh socket, ListSessions returns empty without error.
	if initSessions, err := c.ListSessions(ctx); err != nil || len(initSessions) != 0 {
		t.Fatalf("initial ListSessions on fresh socket = (%+v, %v), want empty nil err", initSessions, err)
	}

	tmpDir := t.TempDir()
	sess, err := c.NewSession(ctx, NewSessionOpts{
		Name:       "autodl-tmp-1",
		CWD:        tmpDir,
		CCProject:  "autodl-tmp",
		NameOrigin: AutoNameOrigin("autodl-tmp-1"),
		Command:    "/bin/sh",
	})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	if err := ValidateTmuxID(sess.ID); err != nil {
		t.Fatalf("unexpected session id %q: %v", sess.ID, err)
	}
	if sess.Name != "autodl-tmp-1" || sess.CCProject != "autodl-tmp" || sess.NameOrigin != "auto:autodl-tmp-1" {
		t.Fatalf("unexpected session metadata: %+v", sess)
	}

	sessions, err := c.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions failed: %v", err)
	}
	if len(sessions) != 1 || sessions[0].ID != sess.ID || sessions[0].CCProject != "autodl-tmp" || sessions[0].NameOrigin != "auto:autodl-tmp-1" {
		t.Fatalf("ListSessions = %+v, want session %s with @cc_project=autodl-tmp and @agentmux_name_origin=auto:autodl-tmp-1", sessions, sess.ID)
	}

	if err := c.SetOption(ctx, sess.ID, "@cc_project", "agentmux"); err != nil {
		t.Fatalf("SetOption failed: %v", err)
	}
	sessions, err = c.ListSessions(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].CCProject != "agentmux" {
		t.Fatalf("after SetOption, ListSessions = (%+v, %v), want @cc_project=agentmux", sessions, err)
	}

	panes, err := c.ListPanes(ctx)
	if err != nil || len(panes) != 1 {
		t.Fatalf("ListPanes = (%+v, %v), want 1 pane", panes, err)
	}

	// Verify SendKeysLiteral / SendKeys work with both session ID ($N) and pane ID (%N)
	if err := c.SendKeysLiteral(ctx, sess.ID, "echo AGENTMUX_OK"); err != nil {
		t.Fatalf("SendKeysLiteral(sessionID) failed: %v", err)
	}
	if err := c.SendKeys(ctx, sess.ID, "Enter"); err != nil {
		t.Fatalf("SendKeys(sessionID) failed: %v", err)
	}
	if err := c.SendKeysLiteral(ctx, panes[0].PaneID, "echo PANE_OK"); err != nil {
		t.Fatalf("SendKeysLiteral(paneID) failed: %v", err)
	}
	if err := c.SendKeys(ctx, panes[0].PaneID, "Enter"); err != nil {
		t.Fatalf("SendKeys(paneID) failed: %v", err)
	}

	var captured string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		captured, err = c.CapturePane(ctx, panes[0].PaneID, 20)
		if err == nil && strings.Contains(captured, "AGENTMUX_OK") && strings.Contains(captured, "PANE_OK") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil || !strings.Contains(captured, "AGENTMUX_OK") || !strings.Contains(captured, "PANE_OK") {
		t.Fatalf("CapturePane = (%q, %v), expected AGENTMUX_OK and PANE_OK", captured, err)
	}

	if err := c.RenameSession(ctx, sess.ID, "autodl-tmp-renamed"); err != nil {
		t.Fatalf("RenameSession failed: %v", err)
	}
	sessions, err = c.ListSessions(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].Name != "autodl-tmp-renamed" {
		t.Fatalf("after RenameSession, ListSessions = (%+v, %v)", sessions, err)
	}

	if err := c.SetOption(ctx, sess.ID, "@cc_project", "-dash-proj"); err != nil {
		t.Fatalf("SetOption(-dash-proj) failed: %v", err)
	}
	sessions, err = c.ListSessions(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].CCProject != "-dash-proj" {
		t.Fatalf("after SetOption(-dash-proj), ListSessions = (%+v, %v)", sessions, err)
	}

	if err := c.RenameSession(ctx, sess.ID, "-dash-renamed"); err != nil {
		t.Fatalf("RenameSession(-dash-renamed) failed: %v", err)
	}
	sessions, err = c.ListSessions(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].Name != "-dash-renamed" {
		t.Fatalf("after RenameSession(-dash-renamed), ListSessions = (%+v, %v)", sessions, err)
	}

	if err := c.KillSession(ctx, sess.ID); err != nil {
		t.Fatalf("KillSession failed: %v", err)
	}
	// Killing the sole session causes the isolated tmux daemon to exit asynchronously;
	// connecting mid-exit can transiently return "server exited unexpectedly", which
	// ExecClient intentionally propagates instead of swallowing as 0 sessions.
	killDeadline := time.Now().Add(2 * time.Second)
	for {
		sessions, err = c.ListSessions(ctx)
		if err == nil && len(sessions) == 0 {
			break
		}
		if time.Now().After(killDeadline) {
			t.Fatalf("after KillSession, ListSessions = (%+v, %v), want empty", sessions, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// R2-M-11: Layer 3 detects hook-less agents starting to work from #{window_activity},
// because tmux moves it on any output of a pane in that window, while
// #{session_activity} only moves on client key input / attach: output nobody typed for
// (initial prompt, send-keys, an agent resuming on its own) leaves it untouched.
func TestExecClient_RealTmuxWindowActivityTracksPaneOutput(t *testing.T) {
	bin := ResolveTmuxBinary()
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("tmux binary %q unavailable: %v", bin, err)
	}

	sock := fmt.Sprintf("agentmux-unit-wa-%d-%d", os.Getpid(), time.Now().UnixNano())
	c := NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	defer func() {
		_, _ = c.runner.Run(context.Background(), "kill-server")
	}()

	sess, err := c.NewSession(ctx, NewSessionOpts{
		Name:    "window-activity",
		CWD:     t.TempDir(),
		Command: "while :; do echo tick; sleep 0.2; done",
	})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	// A second, silent window of the same session keeps its own activity time.
	if _, err := c.runner.Run(ctx, "new-window", "-d", "-t", sess.ID, "sleep 60"); err != nil {
		t.Fatalf("new-window failed: %v", err)
	}

	deadline := time.Now().Add(6 * time.Second)
	for {
		sessions, err := c.ListSessions(ctx)
		if err != nil || len(sessions) != 1 {
			t.Fatalf("ListSessions = (%+v, %v), want 1 session", sessions, err)
		}
		panes, err := c.ListPanes(ctx)
		if err != nil || len(panes) != 2 {
			t.Fatalf("ListPanes = (%+v, %v), want 2 panes", panes, err)
		}
		var busy, silent Pane
		for _, p := range panes {
			if p.WindowActive {
				busy = p
			} else {
				silent = p
			}
		}
		if sessions[0].ActivityAt != sess.ActivityAt {
			t.Fatalf("session_activity moved from %d to %d without any client input", sess.ActivityAt, sessions[0].ActivityAt)
		}
		if busy.WindowActivity > sess.ActivityAt && busy.WindowActivity > silent.WindowActivity && silent.WindowActivity != 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("window_activity did not follow pane output: session_activity=%d busy=%+v silent=%+v", sess.ActivityAt, busy, silent)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// R2-L-12: a wedged tmux command is killed after the runner timeout instead of
// blocking its caller (poller, syncer, HTTP handler) forever.
func TestExecRunner_TimesOutHungCommand(t *testing.T) {
	dir := t.TempDir()
	fake := dir + "/tmux"
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &ExecRunner{TmuxBin: fake, Timeout: 200 * time.Millisecond}
	start := time.Now()
	_, err := r.Run(context.Background(), "list-sessions")
	elapsed := time.Since(start)
	if err == nil || !errors.Is(err, ErrCommandTimeout) || !IsTimeout(err) {
		t.Fatalf("Run error = %v, want ErrCommandTimeout", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("Run took %v, the timeout was not enforced", elapsed)
	}

	// A caller's own deadline is reported as such (and still counts as a timeout).
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	r.Timeout = time.Minute
	_, err = r.Run(ctx, "list-sessions")
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || !IsTimeout(err) {
		t.Fatalf("Run error with caller deadline = %v, want context.DeadlineExceeded", err)
	}
	if IsTimeout(errors.New("tmux list-sessions: exit status 1 (no server running)")) {
		t.Fatal("ordinary tmux errors must not be classified as timeouts")
	}
}
