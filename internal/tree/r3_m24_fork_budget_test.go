package tree

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// simTmux is a tmux.Runner that plays a tmux server: it expands list-* formats from
// per-pane variables, answers capture-pane / display-message command lists, and counts
// the tmux processes AgentMux would have forked.
type simTmux struct {
	mu       sync.Mutex
	panes    []map[string]string // format variables per pane
	content  map[string]string   // pane id -> screen
	forks    int
	bySubcmd map[string]int
}

var simFormatVarRe = regexp.MustCompile(`#\{([^}]+)\}`)

func (s *simTmux) expand(format string, vars map[string]string) string {
	return simFormatVarRe.ReplaceAllStringFunc(format, func(m string) string {
		return vars[m[2:len(m)-1]]
	})
}

func (s *simTmux) Run(_ context.Context, args ...string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forks++
	s.bySubcmd[args[0]]++
	var out strings.Builder
	cmd := []string{}
	flush := func() {
		if len(cmd) == 0 {
			return
		}
		switch cmd[0] {
		case "list-sessions":
			seen := map[string]bool{}
			for _, p := range s.panes {
				if !seen[p["session_id"]] {
					seen[p["session_id"]] = true
					out.WriteString(s.expand(cmd[len(cmd)-1], p) + "\n")
				}
			}
		case "list-panes":
			for _, p := range s.panes {
				out.WriteString(s.expand(cmd[len(cmd)-1], p) + "\n")
			}
		case "capture-pane":
			// capture-pane -p ends every line, the last one included, with '\n'.
			out.WriteString(strings.TrimSuffix(s.content[cmd[3]], "\n") + "\n")
		case "display-message":
			out.WriteString(cmd[len(cmd)-1] + "\n")
		}
		cmd = cmd[:0]
	}
	for _, a := range args {
		if a == ";" {
			flush()
			continue
		}
		cmd = append(cmd, a)
	}
	flush()
	return out.String(), nil
}

// cmdProvider detects an agent purely from the pane command (no /proc).
type cmdProvider struct{ typ string }

func (p cmdProvider) Type() string                                   { return p.typ }
func (p cmdProvider) MatchCommand(cmd string, _ int) bool            { return cmd == p.typ }
func (p cmdProvider) Profiles() []provider.Profile                   { return []provider.Profile{{ID: p.typ}} }
func (p cmdProvider) ParseHook([]byte) (*provider.HookSignal, error) { return nil, nil }
func (p cmdProvider) BuildLaunchPlan(provider.LaunchRequest) (provider.LaunchPlan, error) {
	return provider.LaunchPlan{}, nil
}
func (p cmdProvider) InspectPane(_ string, pid int, _ string) (*provider.DetectedSession, error) {
	return &provider.DetectedSession{AgentType: p.typ, Profile: &provider.Profile{ID: p.typ}}, nil
}

// R3-M-24: tmux processes forked by the poller (Builder.PollLiveSessions + PollTick) in
// a busy but ordinary 30 s: 45 sessions / 55 panes; 3 hook-less Claude sessions working
// with output every tick, 2 hooked Claude sessions working quietly (long tool call),
// 10 idle agy TUIs redrawing every tick, the rest idle shells.
//
// Before: list-sessions + list-panes + one capture-pane per working session on every
// tick (7 per tick here). After: one list-panes and one batched capture per tick.
func TestR3M24_PollerForkBudget(t *testing.T) {
	sim := &simTmux{content: map[string]string{}, bySubcmd: map[string]int{}}
	var activeClaude, quietClaude, agyIdle []string
	pane := 0
	for i := 0; i < 45; i++ {
		cmd := "zsh"
		switch {
		case i < 3:
			cmd = "claude"
		case i < 5:
			cmd = "claude"
		case i < 15:
			cmd = "agy"
		}
		sid := fmt.Sprintf("$%d", i)
		npanes := 1
		if i%5 == 4 {
			npanes = 2
		}
		for j := 0; j < npanes; j++ {
			pid := fmt.Sprintf("%%%d", pane)
			pcmd := cmd
			if j > 0 {
				pcmd = "zsh"
			}
			sim.panes = append(sim.panes, map[string]string{
				"session_id": sid, "session_name": fmt.Sprintf("s-%d", i), "session_created": fmt.Sprint(1000 + i),
				"session_activity": "1700000000", "session_attached": "0",
				"window_id": fmt.Sprintf("@%d", pane), "window_active": "1", "window_bell_flag": "0",
				"pane_id": pid, "pane_active": "1", "pane_current_command": pcmd, "pane_pid": fmt.Sprint(5000 + pane),
				"pane_current_path": "/tmp", "pane_width": "120", "pane_height": "40", "window_activity": "1700000000", "pane_title": "t",
			})
			sim.content[pid] = "$ "
			if j == 0 {
				switch {
				case i < 3:
					activeClaude = append(activeClaude, pid)
				case i < 5:
					quietClaude = append(quietClaude, sid)
				case i < 15:
					agyIdle = append(agyIdle, pid)
				}
			}
			pane++
		}
	}
	bump := func(paneIDs []string, tick int) {
		for _, p := range sim.panes {
			for _, id := range paneIDs {
				if p["pane_id"] == id {
					p["window_activity"] = fmt.Sprint(1700000000 + 2*tick)
				}
			}
		}
	}

	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	sm := state.NewMachine(nil)
	sm.SetNowFunc(func() time.Time { return now })
	client := tmux.NewClientWithRunner(sim, "tmux", "")
	reg := provider.NewRegistry(cmdProvider{typ: "agy"}, cmdProvider{typ: "claude"})
	b := NewBuilder(client, nil, nil, reg, &config.ProjectRegistry{}, sm)

	poll := func() {
		seq := sm.BeginLiveSnapshot()
		_ = seq
		live, err := b.PollLiveSessions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sm.PollTick(ctx, client, live)
	}
	poll() // registers the sessions
	for _, sid := range quietClaude {
		_ = sm.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", TmuxSessionID: sid, EventName: "pre_invocation"})
	}
	sim.mu.Lock()
	sim.forks, sim.bySubcmd = 0, map[string]int{}
	sim.mu.Unlock()

	const ticks = 15
	for tick := 1; tick <= ticks; tick++ {
		now = now.Add(2 * time.Second)
		for _, id := range activeClaude {
			sim.content[id] = fmt.Sprintf("● working\n✢ Thinking… (%ds)", tick)
		}
		bump(activeClaude, tick)
		bump(agyIdle, tick)
		poll()
	}
	for _, sid := range quietClaude {
		if st := sm.GetNodeState("", sid, "", "claude").State; st != state.StateWorking {
			t.Fatalf("quiet hooked session %s = %s, want working", sid, st)
		}
	}
	t.Logf("tmux processes in %d ticks (%ds): %d (%.2f/s) by subcommand %v",
		ticks, 2*ticks, sim.forks, float64(sim.forks)/float64(2*ticks), sim.bySubcmd)
	if sim.forks > 2*ticks {
		t.Fatalf("poller forked %d tmux processes in %d ticks, want <= %d (one list-panes + one batched capture per tick)", sim.forks, ticks, 2*ticks)
	}
}
