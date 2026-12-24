package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// r4CodexHost is a fake /proc plus CODEX_HOME for Codex detection tests. Processes start
// at boot + 1 s, 29 s ago (see setupFakeCodexProc).
type r4CodexHost struct {
	t                    *testing.T
	procRoot, home, repo string
	reg                  *Registry
	now                  time.Time
}

func newR4CodexHost(t *testing.T) *r4CodexHost {
	h := &r4CodexHost{t: t, procRoot: t.TempDir(), home: t.TempDir(), repo: filepath.Join(t.TempDir(), "myrepo"), now: time.Unix(1700000000, 0)}
	h.reg = NewRegistry(NewCodexProviderWithOptions(CodexOptions{ProcRoot: h.procRoot, CodexHome: h.home}))
	h.reg.nowFn = func() time.Time { return h.now }
	return h
}

func r4CID(n int) string { return fmt.Sprintf("019d0000-0000-7000-8000-%012d", n) }

// rollout writes thread n's rollout file, last written age ago. source is the raw JSON of
// session_meta.source.
func (h *r4CodexHost) rollout(n int, source, prompt string, age time.Duration) string {
	h.t.Helper()
	path := filepath.Join(h.home, "sessions", "2026", "12", "24", "rollout-2026-12-24T10-00-00-"+r4CID(n)+".jsonl")
	body := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q,"source":%s}}`+"\n"+
		`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", r4CID(n), h.repo, source, prompt)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		h.t.Fatal(err)
	}
	h.touch(path, age)
	return path
}

func (h *r4CodexHost) touch(path string, age time.Duration) {
	h.t.Helper()
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		h.t.Fatal(err)
	}
}

func (h *r4CodexHost) proc(pid int, args []string, fds map[string]string) {
	h.t.Helper()
	setupFakeCodexProc(h.t, h.procRoot, pid, "codex", args, h.repo, nil, fds)
}

type r4Thread struct {
	n             int
	source, title string
}

func (h *r4CodexHost) stateDB(threads ...r4Thread) {
	h.t.Helper()
	db := createFakeCodexStateDB(h.t, filepath.Join(h.home, "state_5.sqlite"))
	defer db.Close()
	if _, err := db.Exec(`ALTER TABLE threads ADD COLUMN source TEXT NOT NULL DEFAULT ''`); err != nil {
		h.t.Fatal(err)
	}
	for i, th := range threads {
		if _, err := db.Exec(`INSERT INTO threads (id, updated_at, cwd, title, source) VALUES (?, ?, ?, ?, ?)`,
			r4CID(th.n), time.Now().Unix()-int64(i), h.repo, th.title, th.source); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *r4CodexHost) want(pid int, paneTitle string, n int, when string) {
	h.t.Helper()
	det, err := h.reg.InspectPane("codex", pid, paneTitle)
	if err != nil {
		h.t.Fatal(err)
	}
	want := ""
	if n != 0 {
		want = r4CID(n)
	}
	if det.AgentType != "codex" || det.RawCID != want {
		h.t.Fatalf("%s: detected %s %q, want codex %q", when, det.AgentType, det.RawCID, want)
	}
}

const (
	r4CLI      = `"cli"`
	r4Subagent = `{"subagent":{"thread_spawn":{"parent_thread_id":"x","depth":1}}}`
)

var r4Daemon = []string{"/opt/codex/bin/codex", "app-server", "--managed-daemon"}

// R4-state-01: Codex TUIs attach to a shared daemon that holds the rollouts of all their
// threads. A thread open there is not taken, and a subagent's thread is never the pane's.
func TestR4State01_CodexThreadBehindTheSharedDaemon(t *testing.T) {
	for _, stateDB := range []bool{true, false} {
		t.Run(fmt.Sprintf("stateDB=%v", stateDB), func(t *testing.T) {
			h := newR4CodexHost(t)
			main, child := h.rollout(1, r4CLI, "Fix login", time.Second), h.rollout(2, r4Subagent, "Look at auth.go", 0)
			if stateDB {
				h.stateDB(r4Thread{2, r4Subagent, "Look at auth.go"}, r4Thread{1, "cli", "Fix login"})
			}
			h.proc(601, []string{"codex"}, nil)
			h.proc(900, r4Daemon, map[string]string{"10": main, "11": child})
			h.want(601, "⠋ Fix login | myrepo", 1, "TUI attached to the daemon")
		})
	}
}

// R4-state-01: several TUIs in one directory are told apart by "<title> | <directory>",
// where long titles are cut. A TUI without a thread must not get its neighbour's.
func TestR4State01_CodexPanesInOneDirectoryAreToldApartByTitle(t *testing.T) {
	for _, stateDB := range []bool{true, false} {
		t.Run(fmt.Sprintf("stateDB=%v", stateDB), func(t *testing.T) {
			h := newR4CodexHost(t)
			const long = "Please refactor the | storage layer so that every query goes through one helper"
			if stateDB {
				h.stateDB(r4Thread{1, "cli", "Fix login"}, r4Thread{2, "cli", long})
			} else {
				h.rollout(1, r4CLI, "Fix login", 0)
				h.rollout(2, r4CLI, long, 0)
			}
			h.proc(601, []string{"codex"}, nil)
			h.proc(602, []string{"codex"}, nil)
			h.proc(603, []string{"codex"}, nil)
			h.proc(900, r4Daemon, nil)
			h.want(601, "Fix login | myrepo", 1, "short title")
			h.want(602, "⠹ Please refactor the | storage layer so that e... | myrepo", 2, "cut title")
			h.want(601, "[ ! ] Action Required | Fix login | myrepo", 1, "status before the title")
			h.want(603, "myrepo", 0, "no thread yet")
			h.want(603, "Something else | myrepo", 0, "unknown title")
		})
	}
}

// R4-state-01: with a single recent thread in the directory, it still may be another
// TUI's. A TUI alone there needs no title.
func TestR4State01_LoneRecentThreadBelongsToTheTitledPane(t *testing.T) {
	h := newR4CodexHost(t)
	h.stateDB(r4Thread{1, "cli", "Fix login"})
	h.proc(900, r4Daemon, nil)
	h.proc(601, []string{"codex"}, nil)
	h.want(601, "", 1, "alone")
	// A launcher and its child are one TUI, and one resuming a known thread is no rival.
	setupFakeCodexProc(t, h.procRoot, 700, "node", []string{"node", "/usr/lib/node_modules/@openai/codex/bin/codex.js", "resume", r4CID(7)}, h.repo, nil, nil)
	h.proc(701, []string{"codex", "resume", r4CID(7)}, nil)
	h.want(601, "", 1, "next to a TUI with a known thread")
	h.proc(602, []string{"codex"}, nil)
	h.want(601, "Fix login | myrepo", 1, "titled, with a neighbour")
	h.want(602, "myrepo", 0, "a new TUI next to it")
}

// Threads of other app-servers (an editor's) and of `codex exec` belong to them.
func TestR4State01_OtherCodexProcessesKeepTheirThreads(t *testing.T) {
	h := newR4CodexHost(t)
	h.stateDB(r4Thread{1, "vscode", "Editor"}, r4Thread{2, "vscode", "Editor 2"}, r4Thread{3, "exec", "Batch"}, r4Thread{4, "cli", "Mine"})
	h.proc(601, []string{"codex"}, nil)
	h.proc(800, []string{"codex", "app-server"}, map[string]string{"10": h.rollout(1, r4CLI, "Editor", 0), "11": h.rollout(2, r4CLI, "Editor 2", 0)})
	h.proc(801, []string{"codex", "exec", "x"}, map[string]string{"10": h.rollout(3, r4CLI, "Batch", 0)})
	h.want(601, "", 4, "TUI next to an editor and a batch run")
}

// R4-state-02: one Codex process keeps the rollouts of earlier threads (/new, /fork) and
// of its subagents open. The pane shows the main thread written last, whatever the
// descriptor numbers, and a cached detection follows the whole set.
func TestR4State02_CodexFollowsTheCurrentMainThread(t *testing.T) {
	h := newR4CodexHost(t)
	first := h.rollout(1, r4CLI, "First", time.Minute)
	fork := h.rollout(3, r4CLI, "Fork", 10*time.Second)
	child := h.rollout(4, r4Subagent, "Child", 0)
	h.proc(601, []string{"codex"}, map[string]string{"41": first, "45": child, "77": fork})
	h.want(601, "First | myrepo", 3, "after /new, /fork and a subagent")

	inspect := func(when string, n int) {
		t.Helper()
		h.now = h.now.Add(2 * time.Second)
		det, err := h.reg.InspectPaneCached("%1", "codex", 601, "x | myrepo")
		if err != nil || det.RawCID != r4CID(n) {
			t.Fatalf("%s: %+v (%v), want thread %d", when, det, err, n)
		}
	}
	fd := func(name string) string { return filepath.Join(h.procRoot, "601", "fd", name) }
	inspect("cached", 3)
	// The subagent ends and /new opens a rollout on its descriptor.
	if err := os.Remove(fd("45")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(h.rollout(5, r4CLI, "New", 0), fd("45")); err != nil {
		t.Fatal(err)
	}
	inspect("a descriptor of the set was replaced", 5)
	// Nothing changed: no new inspection, although the older thread's file was touched.
	h.touch(first, -time.Minute)
	inspect("unchanged set", 5)
	if err := os.Remove(fd("45")); err != nil {
		t.Fatal(err)
	}
	inspect("the current thread was closed", 1)
}

// R4-state-02: only subagent rollouts open means that the main thread is not known here.
func TestR4State02_SubagentRolloutAloneIsNotThePane(t *testing.T) {
	h := newR4CodexHost(t)
	h.proc(601, []string{"codex"}, map[string]string{"45": h.rollout(4, r4Subagent, "Child", 0)})
	h.want(601, "Fix login | myrepo", 0, "subagent only")
	h.stateDB(r4Thread{1, "cli", "Fix login"})
	h.want(601, "Fix login | myrepo", 1, "main thread from the state DB")
}

// R4-state-02: session_meta (tens of KB with the base instructions) is read once per file.
func TestR4State02_SessionMetaIsReadOnce(t *testing.T) {
	h := newR4CodexHost(t)
	path := h.rollout(1, r4CLI, "First", 0)
	h.proc(601, []string{"codex"}, map[string]string{"41": path})
	h.want(601, "", 1, "first inspection")
	// Same thread, other record: only a new read would notice.
	h.rollout(1, r4Subagent, "First", 0)
	h.want(601, "", 1, "second inspection")
}

// R4-state-05: an initial prompt is a prompt even if it looks like an option or names a
// subcommand.
func TestR4State05_PromptIsNeverAnOptionOrSubcommand(t *testing.T) {
	claude := NewClaudeProviderWithOptions(ClaudeOptions{Binary: "claude"})
	codex := NewCodexProviderWithOptions(CodexOptions{Binary: "codex"})
	for _, tc := range []struct {
		p            AgentProvider
		prompt, want string
	}{
		{claude, "- fix the login bug", "claude -- '- fix the login bug'"},
		{claude, "--version", "claude -- '--version'"},
		// `claude -- update` still runs the updater.
		{claude, "update", "claude -- 'update '"},
		{claude, "setup-token", "claude -- 'setup-token '"},
		{claude, "/init", "claude -- '/init'"},
		{claude, "update the docs", "claude -- 'update the docs'"},
		{codex, "- fix the login bug", "codex -- '- fix the login bug'"},
		{codex, "review", "codex -- 'review'"},
		{codex, "update the docs", "codex -- 'update the docs'"},
	} {
		direct, err := tc.p.BuildLaunchPlan(LaunchRequest{Mode: "direct", InitialPrompt: tc.prompt})
		if err != nil || direct.ShellCommand != WrapResilientShell(tc.want) || direct.PrefillText != "" {
			t.Errorf("direct %q = %+v (%v), want %s", tc.prompt, direct, err, tc.want)
		}
		for _, req := range []LaunchRequest{{Mode: "shell", InitialPrompt: tc.prompt}, {Mode: "shell", PrefillText: tc.prompt}} {
			if shell, err := tc.p.BuildLaunchPlan(req); err != nil || shell.PrefillText != tc.want || shell.ShellCommand != "" {
				t.Errorf("shell %+v = %+v (%v), want prefill %s", req, shell, err, tc.want)
			}
		}
	}
}

// R4-state-06: SessionStart after a compaction carries no state.
func TestR4State06_CompactSessionStartIsIgnored(t *testing.T) {
	for _, p := range []AgentProvider{NewClaudeProvider(""), NewCodexProvider("")} {
		for source, want := range map[string]string{"compact": "", "startup": "session_start", "resume": "session_start", "clear": "session_start", "": "session_start"} {
			sig, err := p.ParseHook([]byte(fmt.Sprintf(`{"hook_event_name":"SessionStart","session_id":%q,"source":%q}`, r4CID(1), source)))
			if err != nil || sig.EventName != want {
				t.Errorf("%s source=%q: %+v (%v), want event %q", p.Type(), source, sig, err, want)
			}
		}
	}
}

// R4-state-07: a pane belongs to the agent nearest to its root process, not to one that
// this agent runs as a tool. Wrappers and their auxiliary processes do not count.
func TestR4State07_NearestAgentOwnsThePane(t *testing.T) {
	type proc struct {
		comm string
		args string
		kids []int
	}
	const sigwitness = "/usr/local/bin/reclaude _helper sigwitness 1"
	for name, tc := range map[string]struct {
		cmd   string
		procs map[int]proc
		want  string
	}{
		"codex runs claude -p":      {"codex", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"codex", "codex", []int{3}}, 3: {"bash", "bash -c x", []int{4}}, 4: {"claude", "claude -p x", nil}}, "codex"},
		"claude runs agy -p":        {"claude", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"claude", "claude", []int{3}}, 3: {"agy", "agy -p x", nil}}, "claude"},
		"codex exec runs claude -p": {"codex", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"codex", "codex exec x", []int{3}}, 3: {"claude", "claude -p x", nil}}, "codex"},
		"claude runs codex":         {"claude", map[int]proc{1: {"claude", "claude", []int{2}}, 2: {"codex", "codex exec x", nil}}, "claude"},
		"agy runs claude -p":        {"agy", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"agy", "agy", []int{3}}, 3: {"claude", "claude -p x", nil}}, "agy"},
		"px-run runs codex, which runs claude": {"px-run", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"px-run", "/bin/sh /usr/bin/px-run codex codex", []int{3}},
			3: {"codex", "codex", []int{4}}, 4: {"claude", "claude -p x", nil}}, "codex"},
		"reclaude runs claude, which runs agy": {"reclaude", map[int]proc{1: {"sh", "sh -lc reclaude", []int{2}}, 2: {"reclaude", "reclaude --resume x", []int{3, 4}},
			3: {"reclaude", sigwitness, nil}, 4: {"claude", "claude --resume x", []int{5}}, 5: {"agy", "agy -p x", nil}}, "claude"},
		"rec runs agy through px-run": {"rec", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"rec", "rec agy", []int{3, 4}},
			3: {"reclaude", sigwitness, nil}, 4: {"px-run", "/bin/sh /usr/bin/px-run x agy", []int{5}}, 5: {"agy", "agy", nil}}, "agy"},
		"rec runs codex":                   {"rec", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"rec", "rec codex", []int{3, 4}}, 3: {"reclaude", sigwitness, nil}, 4: {"codex", "codex", nil}}, "codex"},
		"rec runs claude":                  {"rec", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"rec", "rec", []int{3, 4}}, 3: {"reclaude", sigwitness, nil}, 4: {"claude", "claude", nil}}, "claude"},
		"only an auxiliary process":        {"codex", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"codex", "codex login", nil}}, "codex"},
		"equally near: registration order": {"zsh", map[int]proc{1: {"zsh", "-zsh", []int{2, 3}}, 2: {"claude", "claude", nil}, 3: {"agy", "agy", nil}}, "agy"},
		"no agent":                         {"zsh", map[int]proc{1: {"zsh", "-zsh", []int{2}}, 2: {"make", "make claude", nil}}, "shell"},
	} {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			procRoot := filepath.Join(tmp, "proc")
			for pid, p := range tc.procs {
				setupFakeProcPID(t, procRoot, pid, p.comm, strings.Fields(p.args), p.kids, nil)
			}
			agy := NewAGYProvider(AGYOptions{MainDir: filepath.Join(tmp, "agy"), ProfilesDir: filepath.Join(tmp, "profiles"), BinDir: filepath.Join(tmp, "bin"), ProcRoot: procRoot})
			r := NewRegistry(agy, NewClaudeProviderWithOptions(ClaudeOptions{ProcRoot: procRoot, ConfigDir: filepath.Join(tmp, "claude")}),
				NewCodexProviderWithOptions(CodexOptions{ProcRoot: procRoot, CodexHome: filepath.Join(tmp, "codex")}))
			det, err := r.InspectPane(tc.cmd, 1, "")
			if err != nil || det.AgentType != tc.want {
				t.Fatalf("detected %+v (%v), want %s", det, err, tc.want)
			}
		})
	}
	// Without readable process information the pane's command decides, as before.
	r := NewRegistry(NewClaudeProvider(t.TempDir()), NewCodexProviderWithOptions(CodexOptions{ProcRoot: t.TempDir(), CodexHome: t.TempDir()}))
	if det, _ := r.InspectPane("codex", 1, ""); det == nil || det.AgentType != "codex" {
		t.Fatalf("command only: %+v", det)
	}
}

// R4F-04: reclaude is one executable behind several names. As recodex / recx it starts
// Codex, and beside the agent it runs helpers of its own; only the name it was started
// with tells, the executable is always reclaude.
func TestR4F04_ReclaudeNamesThatAreNotClaude(t *testing.T) {
	const exe = "/home/u/.local/bin/reclaude"
	type proc struct {
		comm, exe, args string
		kids            []int
	}
	helper := proc{"reclaude", exe, exe + " _helper sigwitness 1", nil}
	const codexExe = "/usr/lib/node_modules/@openai/codex/vendor/x86_64/bin/codex"
	shell := proc{"zsh", "/usr/bin/zsh", "-zsh", []int{2}}
	for name, tc := range map[string]struct {
		cmd   string
		procs map[int]proc
		want  string
	}{
		"recodex runs codex": {"recodex", map[int]proc{1: shell, 2: {"recodex", exe, "recodex", []int{3, 4}},
			3: {"codex", codexExe, codexExe + " --no-daemon", nil}, 4: helper}, "codex"},
		"recx runs codex through node": {"recx", map[int]proc{1: shell, 2: {"recx", exe, exe[:len(exe)-8] + "recx resume", []int{3}},
			3: {"node", "/usr/bin/node", "node /usr/lib/node_modules/@openai/codex/bin/codex.js", nil}}, "codex"},
		"recodex, whose codex runs claude -p": {"recodex", map[int]proc{1: shell, 2: {"recodex", exe, "recodex", []int{3}},
			3: {"codex", codexExe, "codex", []int{4}}, 4: {"claude", "/opt/claude/versions/2.1/claude", "claude -p x", nil}}, "codex"},
		"recodex has not started codex yet": {"recodex", map[int]proc{1: shell, 2: {"recodex", exe, "recodex", []int{3}}, 3: helper}, "other"},
		"rec runs claude": {"rec", map[int]proc{1: shell, 2: {"rec", exe, "rec", []int{3, 4}},
			3: {"claude", "/home/u/.local/bin/claude", "claude", nil}, 4: helper}, "claude"},
		"rec has not started claude yet": {"rec", map[int]proc{1: shell, 2: {"rec", exe, "rec --resume x", []int{3}}, 3: helper}, "claude"},
		"reclaude --resume":              {"reclaude", map[int]proc{1: shell, 2: {"reclaude", exe, "reclaude --resume x", nil}}, "claude"},
	} {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			procRoot := filepath.Join(tmp, "proc")
			for pid, p := range tc.procs {
				setupFakeClaudeProc(t, procRoot, pid, fakeClaudeProcOpts{comm: p.comm, exe: p.exe, cmdline: strings.Fields(p.args), children: p.kids})
			}
			r := NewRegistry(NewClaudeProviderWithOptions(ClaudeOptions{ProcRoot: procRoot, ConfigDir: filepath.Join(tmp, "claude")}),
				NewCodexProviderWithOptions(CodexOptions{ProcRoot: procRoot, CodexHome: filepath.Join(tmp, "codex")}))
			det, err := r.InspectPane(tc.cmd, 1, "")
			if err != nil || det.AgentType != tc.want {
				t.Fatalf("detected %+v (%v), want %s", det, err, tc.want)
			}
		})
	}
}
