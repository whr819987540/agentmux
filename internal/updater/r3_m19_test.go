package updater

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	userCgroup   = "0::/user.slice/user-1000.slice/user@1000.service/app.slice/agentmux.service\n"
	systemCgroup = "0::/system.slice/agentmux.service\n"
	v1Cgroup     = "12:pids:/user.slice/user-1000.slice/user@1000.service/agentmux.service\n1:name=systemd:/user.slice/user-1000.slice/user@1000.service/agentmux.service\n"
)

func fakeProbe(invocation, cgroup, show string, showErr error, gotArgs *[]string) SystemdProbe {
	return SystemdProbe{
		Getenv: func(k string) string {
			if k == "INVOCATION_ID" {
				return invocation
			}
			return ""
		},
		ReadFile: func(p string) ([]byte, error) {
			if p != "/proc/self/cgroup" {
				return nil, os.ErrNotExist
			}
			return []byte(cgroup), nil
		},
		Systemctl: func(_ context.Context, args ...string) ([]byte, error) {
			if gotArgs != nil {
				*gotArgs = args
			}
			return []byte(show), showErr
		},
	}
}

// R3-M-19: before a self-update exits for its restart, the unit must restart it
// (Restart=) and must not kill the tmux server in its cgroup (KillMode=).
func TestR3M19_SupervisorCheck(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		probe     SystemdProbe
		ok        bool
		exit      int
		problems  []string
		fixHas    []string
		wantUnit  string
		wantUser  bool
		wantArgs0 string
	}{
		{name: "not under systemd", probe: fakeProbe("", "", "", nil, nil), ok: true},
		{name: "shipped unit", probe: fakeProbe("abc", userCgroup, "KillMode=process\nRestart=always\nRestartForceExitStatus=\n", nil, nil),
			ok: true, exit: 0, wantUnit: "agentmux.service", wantUser: true, wantArgs0: "--user"},
		{name: "pre-#42 host without the drop-in", probe: fakeProbe("abc", userCgroup, "KillMode=control-group\nRestart=always\n", nil, nil),
			ok: false, problems: []string{"KillMode=control-group"}, fixHas: []string{"KillMode=process", "~/.config/systemd/user/agentmux.service.d", "systemctl --user daemon-reload"}},
		{name: "mixed kills the cgroup too", probe: fakeProbe("abc", userCgroup, "KillMode=mixed\nRestart=always\n", nil, nil),
			ok: false, problems: []string{"KillMode=mixed"}},
		{name: "on-failure restarts on a non-zero exit", probe: fakeProbe("abc", userCgroup, "KillMode=process\nRestart=on-failure\n", nil, nil),
			ok: true, exit: RestartExitCode},
		{name: "forced exit status", probe: fakeProbe("abc", userCgroup, "KillMode=process\nRestart=no\nRestartForceExitStatus=75 SIGHUP\n", nil, nil),
			ok: true, exit: RestartExitCode},
		{name: "never restarted", probe: fakeProbe("abc", userCgroup, "KillMode=process\nRestart=no\n", nil, nil),
			ok: false, problems: []string{"Restart=no"}, fixHas: []string{"Restart=always"}},
		{name: "both wrong", probe: fakeProbe("abc", userCgroup, "KillMode=control-group\nRestart=on-abnormal\n", nil, nil),
			ok: false, problems: []string{"KillMode=control-group", "Restart=on-abnormal"}, fixHas: []string{"KillMode=process\\nRestart=always"}},
		{name: "system unit", probe: fakeProbe("abc", systemCgroup, "KillMode=control-group\nRestart=always\n", nil, nil),
			ok: false, wantUnit: "agentmux.service", wantUser: false, fixHas: []string{"/etc/systemd/system/agentmux.service.d", "sudo systemctl daemon-reload"}},
		{name: "cgroup v1", probe: fakeProbe("abc", v1Cgroup, "KillMode=process\nRestart=always\n", nil, nil),
			ok: true, wantUnit: "agentmux.service", wantUser: true},
		{name: "systemctl fails: fail closed", probe: fakeProbe("abc", userCgroup, "", errors.New("Failed to connect to bus"), nil),
			ok: false, problems: []string{"cannot read the unit settings", "Failed to connect to bus"}},
		{name: "no unit in cgroup", probe: fakeProbe("abc", "0::/user.slice/user-1000.slice/session-2.scope\n", "", nil, nil),
			ok: false, problems: []string{"cannot tell which systemd unit"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var args []string
			p := tc.probe
			inner := p.Systemctl
			p.Systemctl = func(ctx context.Context, a ...string) ([]byte, error) {
				args = a
				return inner(ctx, a...)
			}
			st := p.Check(ctx)
			if st.SelfUpdateOK != tc.ok {
				t.Fatalf("SelfUpdateOK = %v, want %v (%+v)", st.SelfUpdateOK, tc.ok, st)
			}
			if tc.ok && st.ExitCode != tc.exit {
				t.Fatalf("ExitCode = %d, want %d", st.ExitCode, tc.exit)
			}
			if tc.ok != (st.Reason() == "") {
				t.Fatalf("Reason() = %q with ok=%v", st.Reason(), tc.ok)
			}
			joined := strings.Join(st.Problems, " | ")
			for _, want := range tc.problems {
				if !strings.Contains(joined, want) {
					t.Fatalf("problems %q do not mention %q", joined, want)
				}
			}
			for _, want := range tc.fixHas {
				if !strings.Contains(st.Fix, want) || !strings.Contains(st.Reason(), want) {
					t.Fatalf("fix %q does not contain %q", st.Fix, want)
				}
			}
			if tc.wantUnit != "" && (st.Unit != tc.wantUnit || st.UserUnit != tc.wantUser) {
				t.Fatalf("unit = %q user=%v, want %q user=%v", st.Unit, st.UserUnit, tc.wantUnit, tc.wantUser)
			}
			if tc.wantArgs0 != "" && (len(args) == 0 || args[0] != tc.wantArgs0) {
				t.Fatalf("systemctl args = %v, want leading %q", args, tc.wantArgs0)
			}
			if tc.wantUnit != "" && !tc.wantUser && len(args) > 0 && args[0] == "--user" {
				t.Fatalf("system unit queried with --user: %v", args)
			}
		})
	}
}

// R3-M-19: an unsafe unit shows up in /api/update/status as "cannot self-update"
// with the fix (StartApply re-evaluates the same check before downloading).
func TestR3M19_UnsafeUnitDisablesSelfUpdate(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "agentmux")
	if err := os.WriteFile(exe, []byte("\x7fELFold"), 0o755); err != nil {
		t.Fatal(err)
	}
	probe := fakeProbe("abc", userCgroup, "KillMode=control-group\nRestart=always\n", nil, nil)
	mgr := NewManager(Options{
		CurrentVersion: "v0.1.0", GOOS: "linux", GOARCH: "amd64", ExecutablePath: exe,
		SupervisorCheck: func(ctx context.Context) (bool, string) {
			st := probe.Check(ctx)
			return st.SelfUpdateOK, st.Reason()
		},
	})
	st := mgr.Status()
	if st.CanSelfUpdate || !strings.Contains(st.SelfUpdateReason, "KillMode=control-group") || !strings.Contains(st.SelfUpdateReason, "KillMode=process") {
		t.Fatalf("status = %+v, want self-update disabled with the KillMode fix", st)
	}
}

// R3-M-19: `agentmux --rollback` swaps the binary with the copy kept by the
// last update; running it again rolls forward. Without a copy it refuses.
func TestR3M19_RollbackSwapsWithPrevious(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "agentmux")
	if _, err := Rollback(exe); !errors.Is(err, ErrNoPrevious) {
		t.Fatalf("rollback without .prev: err = %v, want ErrNoPrevious", err)
	}

	oldBin, newBin := []byte("\x7fELF old v0.6.6"), []byte("\x7fELF new v0.6.7 crashes")
	if err := os.WriteFile(exe, oldBin, 0o755); err != nil {
		t.Fatal(err)
	}
	// What a self-update does: keep the current binary, then rename the new one in.
	if err := KeepPrevious(exe); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, ".staged")
	if err := os.WriteFile(staged, newBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, exe); err != nil {
		t.Fatal(err)
	}
	read := func(p string) []byte { b, _ := os.ReadFile(p); return b }
	if !bytes.Equal(read(exe), newBin) || !bytes.Equal(read(exe+".prev"), oldBin) {
		t.Fatal("update did not keep the previous binary")
	}

	res, err := Rollback(exe)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(exe), oldBin) || !bytes.Equal(read(exe+".prev"), newBin) || res.Kept != exe+".prev" {
		t.Fatalf("after rollback exe=%q prev=%q res=%+v", read(exe), read(exe+".prev"), res)
	}
	if info, _ := os.Stat(exe); info.Mode().Perm()&0o111 == 0 {
		t.Fatal("restored binary is not executable")
	}
	if _, err := Rollback(exe); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(exe), newBin) || !bytes.Equal(read(exe+".prev"), oldBin) {
		t.Fatal("second rollback did not roll forward")
	}
	// No temporary files are left behind.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("directory holds %v, want only agentmux and agentmux.prev", names)
	}

	// A non-executable .prev is refused.
	if err := os.Chmod(exe+".prev", 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(exe); err == nil {
		t.Fatal("rollback to a non-executable file succeeded")
	}
}

func TestR3M19_UnitFromCgroup(t *testing.T) {
	for in, want := range map[string][2]string{
		userCgroup:   {"agentmux.service", "user"},
		systemCgroup: {"agentmux.service", "system"},
		v1Cgroup:     {"agentmux.service", "user"},
		"0::/user.slice/user-1000.slice/user@1000.service/init.scope\n": {"", "system"},
		"": {"", "system"},
	} {
		unit, user := UnitFromCgroup([]byte(in))
		kind := "system"
		if user {
			kind = "user"
		}
		if unit != want[0] || (unit != "" && kind != want[1]) {
			t.Fatalf("UnitFromCgroup(%q) = %q %s, want %q %s", in, unit, kind, want[0], want[1])
		}
	}
}
