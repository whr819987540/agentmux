package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// whrpcPane is one tmux pane of the synthetic host.
type whrpcPane struct {
	id, cmd string
	pid     int
	title   string
}

// buildWhrpcProc lays out a /proc tree shaped like the host measured in the R3 audit
// (45 sessions / 55 panes): 26 AGY panes (zsh -> agy with 20 threads and ~35 open
// descriptors, the presence lock listed last), 19 Claude panes (zsh -> claude with 25
// threads and two 5-thread children, a sessions/<pid>.json and a 100 KiB transcript),
// 10 idle shells.
func buildWhrpcProc(tb testing.TB) (*Registry, []whrpcPane) {
	tb.Helper()
	tmp := tb.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	mainDir := filepath.Join(tmp, ".gemini", "antigravity-cli")
	cfgDir := filepath.Join(tmp, ".claude")
	for _, d := range []string{filepath.Join(mainDir, "presence"), filepath.Join(cfgDir, "sessions")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			tb.Fatal(err)
		}
	}
	must := func(err error) {
		if err != nil {
			tb.Fatal(err)
		}
	}
	proc := func(pid int, comm string, cmdline []string, threads int, children []int, fds map[string]string, extra map[string]string) {
		dir := filepath.Join(procRoot, strconv.Itoa(pid))
		must(os.MkdirAll(filepath.Join(dir, "fd"), 0o755))
		must(os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644))
		must(os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(cmdline, "\x00")+"\x00"), 0o644))
		must(os.WriteFile(filepath.Join(dir, "stat"), []byte(buildFakeProcStat(pid, comm, "4242")+"\n"), 0o644))
		for i := 0; i < threads; i++ {
			tid := pid
			if i > 0 {
				tid = pid*100 + i
			}
			taskDir := filepath.Join(dir, "task", strconv.Itoa(tid))
			must(os.MkdirAll(taskDir, 0o755))
			kids := ""
			if i == 0 {
				var s []string
				for _, c := range children {
					s = append(s, strconv.Itoa(c))
				}
				kids = strings.Join(s, " ")
			}
			must(os.WriteFile(filepath.Join(taskDir, "children"), []byte(kids), 0o644))
		}
		for name, target := range fds {
			must(os.Symlink(target, filepath.Join(dir, "fd", name)))
		}
		for name, content := range extra {
			if strings.HasPrefix(content, "->") {
				must(os.Symlink(strings.TrimPrefix(content, "->"), filepath.Join(dir, name)))
				continue
			}
			must(os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
		}
	}

	var panes []whrpcPane
	env := strings.Repeat("SOME_VAR=some-value-padding-padding\x00", 80)
	pad := `{"type":"assistant","content":"` + strings.Repeat("x", 1000) + `"}` + "\n"
	for i := 0; i < 55; i++ {
		shell := 10000 + i*10
		pane := whrpcPane{id: fmt.Sprintf("%%%d", i), pid: shell}
		switch {
		case i < 26:
			agent := shell + 1
			fds := map[string]string{}
			for fd := 10; fd < 45; fd++ {
				fds[strconv.Itoa(fd)] = "/dev/null"
			}
			fds["9"] = filepath.Join(mainDir, "presence", fmt.Sprintf("conv-%d.lock", i))
			proc(shell, "zsh", []string{"-zsh"}, 1, []int{agent}, nil, nil)
			proc(agent, "agy", []string{"agy"}, 20, nil, fds, nil)
			pane.cmd, pane.title = "agy", "agy"
		case i < 45:
			agent, kid1, kid2 := shell+1, shell+2, shell+3
			cwd := fmt.Sprintf("/home/u/proj%d", i)
			cid := fmt.Sprintf("%08d-1111-4111-8111-111111111111", i)
			proc(shell, "zsh", []string{"-zsh"}, 1, []int{agent}, nil, nil)
			proc(agent, "claude", []string{"claude"}, 25, []int{kid1, kid2}, nil, map[string]string{
				"environ": env + "CLAUDE_CONFIG_DIR=" + cfgDir + "\x00", "cwd": "->" + cwd, "exe": "->/opt/claude/versions/2.1/claude",
			})
			proc(kid1, "node", []string{"node", "mcp-server"}, 5, nil, nil, nil)
			proc(kid2, "bash", []string{"bash", "-c", "make"}, 5, nil, nil, nil)
			must(os.WriteFile(filepath.Join(cfgDir, "sessions", strconv.Itoa(agent)+".json"),
				[]byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"procStart":"4242"}`, agent, cid, cwd)), 0o644))
			projDir := filepath.Join(cfgDir, "projects", encodeClaudeCWD(cwd))
			must(os.MkdirAll(projDir, 0o755))
			must(os.WriteFile(filepath.Join(projDir, cid+".jsonl"),
				[]byte(`{"type":"ai-title","aiTitle":"Title"}`+"\n"+strings.Repeat(pad, 100)), 0o644))
			pane.cmd, pane.title = "claude", "✳ Title"
		default:
			proc(shell, "zsh", []string{"-zsh"}, 1, nil, nil, nil)
			pane.cmd, pane.title = "zsh", "user@host:~"
		}
		panes = append(panes, pane)
	}
	agy := NewAGYProvider(AGYOptions{MainDir: mainDir, ProfilesDir: filepath.Join(tmp, "profiles"), BinDir: filepath.Join(tmp, "bin"), ProcRoot: procRoot})
	agy.titleResolver = func(string, string) string { return "agy title" }
	return NewRegistry(agy, NewClaudeProviderWithOptions(ClaudeOptions{ProcRoot: procRoot, ConfigDir: cfgDir})), panes
}

func pollWhrpcPanes(tb testing.TB, r *Registry, panes []whrpcPane, cached bool) {
	for _, p := range panes {
		var det *DetectedSession
		if cached {
			det, _ = r.InspectPaneCached(p.id, p.cmd, p.pid, p.title)
		} else {
			det, _ = r.InspectPane(p.cmd, p.pid, p.title)
		}
		if (p.cmd == "agy" || p.cmd == "claude") && (det == nil || det.AVSessionID == "") {
			tb.Fatalf("pane %s (%s) not detected: %+v", p.id, p.cmd, det)
		}
	}
}

// BenchmarkR3M23_PollAllPanes is one poll tick over the 55 panes: a full /proc
// inspection of every pane (before) vs. the pane detection cache in steady state
// (after; each pane is re-inspected every 10-15 s, i.e. every 5th-7th tick).
func BenchmarkR3M23_PollAllPanes(b *testing.B) {
	for _, mode := range []struct {
		name   string
		cached bool
	}{{"full_inspect", false}, {"pane_cache", true}} {
		b.Run(mode.name, func(b *testing.B) {
			r, panes := buildWhrpcProc(b)
			now := time.Unix(1700000000, 0)
			r.nowFn = func() time.Time { return now }
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				now = now.Add(2 * time.Second) // one poll tick
				pollWhrpcPanes(b, r, panes, mode.cached)
			}
		})
	}
}

// TestR3M23_PollTicksForSyscallCount runs 15 poll ticks (30 s) over the synthetic host
// when R3M23_MODE is set, for counting file syscalls from outside, e.g.
//
//	go test -c -o /tmp/p.test ./internal/provider
//	R3M23_MODE=setup|full_inspect|pane_cache strace -f -c -e trace=%file,read,getdents64 /tmp/p.test -test.run TestR3M23_PollTicksForSyscallCount
//
// and subtracting the "setup" run (which only builds the tree).
func TestR3M23_PollTicksForSyscallCount(t *testing.T) {
	mode := os.Getenv("R3M23_MODE")
	if mode == "" {
		t.Skip("set R3M23_MODE=setup|full_inspect|pane_cache to run")
	}
	r, panes := buildWhrpcProc(t)
	if mode == "setup" {
		return
	}
	now := time.Unix(1700000000, 0)
	r.nowFn = func() time.Time { return now }
	for tick := 0; tick < 15; tick++ {
		now = now.Add(2 * time.Second)
		pollWhrpcPanes(t, r, panes, mode == "pane_cache")
	}
}
