package tmux

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	OptionCCProject  = "@cc_project"
	OptionNameOrigin = "@agentmux_name_origin"

	nameOriginManualPrefix = "manual:"
	nameOriginAutoPrefix   = "auto:"
)

var (
	tmuxSessionIDRe        = regexp.MustCompile(`^\$\d+$`)
	tmuxPaneIDRe           = regexp.MustCompile(`^%\d+$`)
	tmuxInvalidNameCharsRe = regexp.MustCompile(`[.:\s]+`)
)

// SanitizeSessionName normalizes a tmux session name by replacing invalid
// characters (dots, colons, whitespace) with hyphens and trimming edge hyphens.
func SanitizeSessionName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = tmuxInvalidNameCharsRe.ReplaceAllString(name, "-")
	return strings.Trim(name, "-")
}

// ManualNameOrigin encodes @agentmux_name_origin for a user-supplied session name.
func ManualNameOrigin(name string) string {
	return nameOriginManualPrefix + strings.TrimSpace(name)
}

// AutoNameOrigin encodes @agentmux_name_origin for an auto-incremented default session name.
func AutoNameOrigin(name string) string {
	return nameOriginAutoPrefix + strings.TrimSpace(name)
}

func ValidateTmuxID(id string) error {
	if !tmuxSessionIDRe.MatchString(id) {
		return fmt.Errorf("invalid tmux session id %q", id)
	}
	return nil
}

func ValidatePaneID(id string) error {
	if !tmuxPaneIDRe.MatchString(id) {
		return fmt.Errorf("invalid tmux pane id %q", id)
	}
	return nil
}

func ValidateTarget(target string) error {
	if tmuxSessionIDRe.MatchString(target) || tmuxPaneIDRe.MatchString(target) {
		return nil
	}
	return fmt.Errorf("invalid tmux target %q", target)
}

// formatTarget validates/normalizes a tmux target.
// Session IDs ($N) and pane IDs (%N) are already exact identifiers in tmux;
// prefixing them with "=" is invalid for commands like set-option and send-keys
// ("=" is only for exact session/window name matching).
func formatTarget(target string) string {
	return target
}

func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

type Session struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CreatedAt  int64  `json:"created_at"`
	ActivityAt int64  `json:"activity_at"`
	Attached   bool   `json:"attached"`
	CCProject  string `json:"cc_project"`
	NameOrigin string `json:"name_origin,omitempty"`
}

type Pane struct {
	SessionID      string `json:"session_id"`
	WindowID       string `json:"window_id"`
	WindowActive   bool   `json:"window_active"`
	WindowBellFlag bool   `json:"window_bell_flag"`
	// WindowActivity is #{window_activity} (unix seconds) of the window holding the pane:
	// tmux bumps it whenever any pane of that window produces output. Unlike
	// #{session_activity}, which only moves on client key input or attach, it also sees
	// output nobody typed for (an initial prompt, input sent with send-keys, an agent
	// resuming on its own).
	WindowActivity int64  `json:"window_activity"`
	PaneID         string `json:"pane_id"`
	PaneActive     bool   `json:"pane_active"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	Command        string `json:"command"`
	PID            int    `json:"pid"`
	Title          string `json:"title"`
	CWD            string `json:"cwd"`
}

type NewSessionOpts struct {
	Name       string
	CWD        string
	CCProject  string
	NameOrigin string
	Command    string
}

type Runner interface {
	Run(ctx context.Context, args ...string) (string, error)
}

type Client interface {
	ListSessions(ctx context.Context) ([]Session, error)
	ListPanes(ctx context.Context) ([]Pane, error)
	NewSession(ctx context.Context, opts NewSessionOpts) (Session, error)
	RenameSession(ctx context.Context, tmuxID, newName string) error
	KillSession(ctx context.Context, tmuxID string) error
	SendKeysLiteral(ctx context.Context, target, text string) error
	SendKeys(ctx context.Context, target string, keys ...string) error
	CapturePane(ctx context.Context, paneID string, lines int) (string, error)
	SetOption(ctx context.Context, tmuxID, key, value string) error
	Bin() string
	Socket() string
}

// SnapshotLister is implemented by clients that list sessions and panes with a single
// tmux invocation (R3-M-24). The poller and Build used to run list-sessions and
// list-panes back to back: two processes per scan, and a window in which a session
// could appear in one list and not the other.
type SnapshotLister interface {
	ListSessionsAndPanes(ctx context.Context) ([]Session, []Pane, error)
}

// BatchCapturer is implemented by clients that capture several panes with a single
// tmux invocation (R3-M-24). The returned map holds the panes captured successfully
// (each text exactly as CapturePane returns it); on error it may still hold the panes
// captured before tmux stopped.
type BatchCapturer interface {
	CapturePanes(ctx context.Context, paneIDs []string, lines int) (map[string]string, error)
}

// DefaultCommandTimeout bounds every tmux command run by ExecRunner. tmux commands
// AgentMux issues (list-*, capture-pane, new/kill/rename-session, send-keys,
// set-option) normally finish in milliseconds; a wedged tmux server must not stall
// the poller, the continuation syncer or an HTTP handler forever (R2-L-12).
const DefaultCommandTimeout = 5 * time.Second

// ErrCommandTimeout is wrapped by errors from tmux commands that exceeded their timeout.
var ErrCommandTimeout = errors.New("tmux command timed out")

// IsTimeout reports whether err is a tmux command timeout or a context deadline.
func IsTimeout(err error) bool {
	return errors.Is(err, ErrCommandTimeout) || errors.Is(err, context.DeadlineExceeded)
}

var (
	timeoutLogMu   sync.Mutex
	timeoutLogLast = map[string]time.Time{}
)

// timeoutLogInterval rate-limits LogIfTimeout per component so a hung tmux server
// logs once in a while instead of on every 2s poll.
const timeoutLogInterval = 30 * time.Second

// LogIfTimeout logs err (at most once per timeoutLogInterval per component) when it
// is a tmux timeout, and reports whether it was one.
func LogIfTimeout(component string, err error) bool {
	if err == nil || !IsTimeout(err) {
		return false
	}
	timeoutLogMu.Lock()
	now := time.Now()
	last, seen := timeoutLogLast[component]
	shouldLog := !seen || now.Sub(last) >= timeoutLogInterval
	if shouldLog {
		timeoutLogLast[component] = now
	}
	timeoutLogMu.Unlock()
	if shouldLog {
		log.Printf("%s: tmux call timed out: %v", component, err)
	}
	return true
}

type ExecRunner struct {
	TmuxBin string
	Socket  string
	// Timeout bounds each command; <= 0 means DefaultCommandTimeout.
	Timeout time.Duration
}

func ResolveTmuxBinary() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidate := filepath.Join(home, ".local", "bin", "tmux")
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	if p, err := exec.LookPath("tmux"); err == nil {
		return p
	}
	return "tmux"
}

// scrubbedEnvVars lists environment variables that must never reach a tmux
// process spawned by AgentMux. The first tmux command that finds no running
// server forks one, and that server copies the client's environment into its
// global environment, from which every pane inherits.
var scrubbedEnvVars = map[string]struct{}{
	// systemd service-manager context. Leaking it into panes makes an agentmux
	// started by hand inside tmux believe it runs under systemd (INVOCATION_ID),
	// so after a self-update it exits instead of re-executing itself.
	"INVOCATION_ID":         {},
	"JOURNAL_STREAM":        {},
	"NOTIFY_SOCKET":         {},
	"SYSTEMD_EXEC_PID":      {},
	"MANAGERPID":            {},
	"WATCHDOG_PID":          {},
	"WATCHDOG_USEC":         {},
	"LISTEN_PID":            {},
	"LISTEN_FDS":            {},
	"LISTEN_FDNAMES":        {},
	"MEMORY_PRESSURE_WATCH": {},
	"MEMORY_PRESSURE_WRITE": {},
	"CREDENTIALS_DIRECTORY": {},
	// AgentMux secrets that can be supplied through the environment
	// (see config.SecretEnvVars); every pane would otherwise be able to read them.
	"AGENTMUX_AUTH_TOKEN": {},
	"AGENTMUX_AV_TOKEN":   {},
}

// SanitizedEnviron returns a copy of environ (KEY=VALUE entries) without the
// service-manager variables and AgentMux secrets listed in scrubbedEnvVars.
// Use it for every tmux process AgentMux spawns.
func SanitizedEnviron(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if _, drop := scrubbedEnvVars[key]; drop {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// GlobalArgs returns the tmux options that precede the command of every tmux process
// AgentMux starts (including the PTY attach client).
//
// -u marks the client as UTF-8 whatever the locale. Without it, a service started
// with LANG=C gets every tab and non-ASCII character of tmux's output replaced by
// "_", so no listing can be parsed (R4-state-04). It sets the same client flag a
// UTF-8 locale sets, so it changes nothing there.
//
// A socket with a "/" is a socket path (-S); anything else is the name of a socket in
// tmux's own socket directory (-L); empty is the default server (R4-server-02).
func GlobalArgs(socket string) []string {
	switch {
	case socket == "":
		return []string{"-u"}
	case strings.Contains(socket, "/"):
		return []string{"-u", "-S", socket}
	default:
		return []string{"-u", "-L", socket}
	}
}

func (r *ExecRunner) Run(ctx context.Context, args ...string) (string, error) {
	bin := r.TmuxBin
	if bin == "" {
		bin = ResolveTmuxBinary()
	}
	fullArgs := append(GlobalArgs(r.Socket), args...)

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultCommandTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, fullArgs...)
	cmd.Env = SanitizedEnviron(os.Environ())
	// Do not wait forever for stdout/stderr after the process was killed (e.g. if a
	// forked tmux server inherited the pipes).
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return stdout.String(), fmt.Errorf("tmux %s: %w", strings.Join(args, " "), ctxErr)
		}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return stdout.String(), fmt.Errorf("tmux %s: %w after %s", strings.Join(args, " "), ErrCommandTimeout, timeout)
		}
		errText := strings.TrimSpace(stderr.String())
		if errText == "" {
			errText = err.Error()
		}
		return stdout.String(), fmt.Errorf("tmux %s: %w (%s)", strings.Join(args, " "), err, errText)
	}
	return stdout.String(), nil
}

type ExecClient struct {
	runner Runner
	bin    string
	socket string
}

func NewClient(socket string) *ExecClient {
	bin := ResolveTmuxBinary()
	return &ExecClient{
		runner: &ExecRunner{TmuxBin: bin, Socket: socket},
		bin:    bin,
		socket: socket,
	}
}

func NewClientWithRunner(runner Runner, bin, socket string) *ExecClient {
	if bin == "" {
		bin = "tmux"
	}
	return &ExecClient{
		runner: runner,
		bin:    bin,
		socket: socket,
	}
}

func (c *ExecClient) Bin() string    { return c.bin }
func (c *ExecClient) Socket() string { return c.socket }

func isNoServerError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "no server running") ||
		strings.Contains(msg, "no sessions") ||
		strings.Contains(msg, "can't find session") {
		return true
	}
	// On modern tmux (3.x), querying a socket that has never been started yet
	// (e.g. fresh boot before any tmux session exists) fails with ENOENT:
	// "error connecting to /tmp/tmux-<uid>/<sock> (No such file or directory)".
	// Other "error connecting to ..." failures (Permission denied, Connection
	// refused, etc.), "lost server", and "server exited unexpectedly" indicate
	// real socket/daemon errors and must NOT be treated as an empty session list.
	if strings.Contains(msg, "error connecting to") && strings.Contains(msg, "no such file or directory") {
		return true
	}
	return false
}

// unparsedError reports a listing that has output but no line AgentMux understands.
// It must not pass for "no sessions": callers would drop the state of every live
// session (R4-state-04). Only the start of the output is quoted.
func unparsedError(command, out string) error {
	const maxQuoted = 120
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if r := []rune(line); len(r) > maxQuoted {
		line = string(r[:maxQuoted]) + "..."
	}
	return fmt.Errorf("tmux %s: cannot parse output starting with %q", command, line)
}

func (c *ExecClient) ListSessions(ctx context.Context) ([]Session, error) {
	const format = "#{session_id}\t#{session_name}\t#{session_created}\t#{session_activity}\t#{session_attached}\t#{@cc_project}\t#{@agentmux_name_origin}"
	out, err := c.runner.Run(ctx, "list-sessions", "-F", format)
	if err != nil {
		if isNoServerError(err) {
			return nil, nil
		}
		return nil, err
	}

	var sessions []Session
	for _, line := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 7)
		if len(parts) < 5 {
			continue
		}
		created, _ := strconv.ParseInt(parts[2], 10, 64)
		activity, _ := strconv.ParseInt(parts[3], 10, 64)
		attached := parts[4] != "" && parts[4] != "0"
		ccProj := ""
		if len(parts) >= 6 {
			ccProj = strings.TrimSpace(parts[5])
		}
		nameOrigin := ""
		if len(parts) >= 7 {
			nameOrigin = strings.TrimSpace(parts[6])
		}
		sessions = append(sessions, Session{
			ID:         parts[0],
			Name:       parts[1],
			CreatedAt:  created,
			ActivityAt: activity,
			Attached:   attached,
			CCProject:  ccProj,
			NameOrigin: nameOrigin,
		})
	}
	if len(sessions) == 0 && strings.TrimSpace(out) != "" {
		return nil, unparsedError("list-sessions", out)
	}
	return sessions, nil
}

func (c *ExecClient) ListPanes(ctx context.Context) ([]Pane, error) {
	// Keep #{pane_title} as the LAST column so any literal '\t' inside pane titles
	// stays in parts[12] with SplitN(..., 13) and never shifts/corrupts CWD or prior fields.
	const format = "#{session_id}\t#{window_id}\t#{window_active}\t#{window_bell_flag}\t#{pane_id}\t#{pane_active}\t#{pane_current_command}\t#{pane_pid}\t#{pane_current_path}\t#{pane_width}\t#{pane_height}\t#{window_activity}\t#{pane_title}"
	out, err := c.runner.Run(ctx, "list-panes", "-a", "-F", format)
	if err != nil {
		if isNoServerError(err) {
			return nil, nil
		}
		return nil, err
	}

	var panes []Pane
	for _, line := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 13)
		if len(parts) < 13 {
			continue
		}
		pid, _ := strconv.Atoi(parts[7])
		width, _ := strconv.Atoi(parts[9])
		height, _ := strconv.Atoi(parts[10])
		windowActivity, _ := strconv.ParseInt(parts[11], 10, 64)
		panes = append(panes, Pane{
			SessionID:      parts[0],
			WindowID:       parts[1],
			WindowActive:   parts[2] == "1",
			WindowBellFlag: parts[3] == "1",
			WindowActivity: windowActivity,
			PaneID:         parts[4],
			PaneActive:     parts[5] == "1",
			Width:          width,
			Height:         height,
			Command:        parts[6],
			PID:            pid,
			CWD:            parts[8],
			Title:          parts[12],
		})
	}
	if len(panes) == 0 && strings.TrimSpace(out) != "" {
		return nil, unparsedError("list-panes", out)
	}
	return panes, nil
}

// snapshotFormat is list-panes' format for ListSessionsAndPanes: the pane columns of
// ListPanes followed by the session columns of ListSessions. tmux resolves session
// formats and session user options (@cc_project, @agentmux_name_origin) in pane
// context. #{pane_title} stays LAST so a '\t' inside a title cannot shift any other
// column.
const snapshotFormat = "#{session_id}\t#{window_id}\t#{window_active}\t#{window_bell_flag}\t#{pane_id}\t#{pane_active}\t#{pane_current_command}\t#{pane_pid}\t#{pane_current_path}\t#{pane_width}\t#{pane_height}\t#{window_activity}" +
	"\t#{session_name}\t#{session_created}\t#{session_activity}\t#{session_attached}\t#{@cc_project}\t#{@agentmux_name_origin}\t#{pane_title}"

const snapshotFields = 19

// ListSessionsAndPanes returns what ListSessions and ListPanes return, from a single
// `list-panes -a` (R3-M-24). Every tmux session has at least one pane, so the
// sessions are those of the panes, in tmux's listing order (the order list-sessions
// uses too).
func (c *ExecClient) ListSessionsAndPanes(ctx context.Context) ([]Session, []Pane, error) {
	out, err := c.runner.Run(ctx, "list-panes", "-a", "-F", snapshotFormat)
	if err != nil {
		if isNoServerError(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	var (
		sessions []Session
		panes    []Pane
	)
	seen := make(map[string]bool)
	for _, line := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", snapshotFields)
		if len(parts) < snapshotFields {
			continue
		}
		pid, _ := strconv.Atoi(parts[7])
		width, _ := strconv.Atoi(parts[9])
		height, _ := strconv.Atoi(parts[10])
		windowActivity, _ := strconv.ParseInt(parts[11], 10, 64)
		panes = append(panes, Pane{
			SessionID:      parts[0],
			WindowID:       parts[1],
			WindowActive:   parts[2] == "1",
			WindowBellFlag: parts[3] == "1",
			WindowActivity: windowActivity,
			PaneID:         parts[4],
			PaneActive:     parts[5] == "1",
			Width:          width,
			Height:         height,
			Command:        parts[6],
			PID:            pid,
			CWD:            parts[8],
			Title:          parts[18],
		})
		if seen[parts[0]] {
			continue
		}
		seen[parts[0]] = true
		created, _ := strconv.ParseInt(parts[13], 10, 64)
		activity, _ := strconv.ParseInt(parts[14], 10, 64)
		sessions = append(sessions, Session{
			ID:         parts[0],
			Name:       parts[12],
			CreatedAt:  created,
			ActivityAt: activity,
			Attached:   parts[15] != "" && parts[15] != "0",
			CCProject:  strings.TrimSpace(parts[16]),
			NameOrigin: strings.TrimSpace(parts[17]),
		})
	}
	if len(panes) == 0 && strings.TrimSpace(out) != "" {
		return nil, nil, unparsedError("list-panes", out)
	}
	return sessions, panes, nil
}

// CapturePanes captures several panes with one tmux invocation (R3-M-24): a command
// list "capture-pane ... ; display-message -p <marker> ; capture-pane ..." where each
// marker is a per-call random token on a line of its own, so pane content cannot fake
// it. tmux stops a command list at the first failing command (e.g. a pane that has
// just closed): the panes before it are returned with the error.
func (c *ExecClient) CapturePanes(ctx context.Context, paneIDs []string, lines int) (map[string]string, error) {
	if lines <= 0 {
		lines = 10
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	tag := "agentmux-capture-" + hex.EncodeToString(nonce[:])
	ids := make([]string, 0, len(paneIDs))
	args := make([]string, 0, len(paneIDs)*11)
	for _, id := range paneIDs {
		if err := ValidatePaneID(id); err != nil {
			return nil, err
		}
		if len(ids) > 0 {
			args = append(args, ";")
		}
		args = append(args, "capture-pane", "-p", "-t", id, "-S", fmt.Sprintf("-%d", lines), ";",
			"display-message", "-p", fmt.Sprintf("%s-%d", tag, len(ids)))
		ids = append(ids, id)
	}
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	stdout, err := c.runner.Run(ctx, args...)
	rest := stdout
	for i, id := range ids {
		marker := fmt.Sprintf("%s-%d\n", tag, i)
		idx := strings.Index(rest, marker)
		if idx < 0 || (idx > 0 && rest[idx-1] != '\n') {
			break
		}
		out[id] = rest[:idx]
		rest = rest[idx+len(marker):]
	}
	if err == nil && len(out) != len(ids) {
		err = fmt.Errorf("tmux capture-pane: unexpected batch output for %d panes", len(ids))
	}
	return out, err
}

func (c *ExecClient) NewSession(ctx context.Context, opts NewSessionOpts) (Session, error) {
	const format = "#{session_id}\t#{session_name}\t#{session_created}\t#{session_activity}\t#{session_attached}"
	args := []string{"new-session", "-d", "-P", "-F", format}
	if opts.Name != "" {
		args = append(args, "-s", opts.Name)
	}
	if opts.CWD != "" {
		args = append(args, "-c", opts.CWD)
	}
	if opts.Command != "" {
		args = append(args, opts.Command)
	}

	out, err := c.runner.Run(ctx, args...)
	if err != nil {
		return Session{}, err
	}
	line := strings.TrimSpace(out)
	parts := strings.SplitN(line, "\t", 5)
	if len(parts) < 5 {
		return Session{}, fmt.Errorf("unexpected new-session output: %q", out)
	}
	created, _ := strconv.ParseInt(parts[2], 10, 64)
	activity, _ := strconv.ParseInt(parts[3], 10, 64)
	sess := Session{
		ID:         parts[0],
		Name:       parts[1],
		CreatedAt:  created,
		ActivityAt: activity,
		Attached:   parts[4] != "" && parts[4] != "0",
		CCProject:  opts.CCProject,
	}

	if opts.CCProject != "" && ValidateTmuxID(sess.ID) == nil {
		if err := c.SetOption(ctx, sess.ID, OptionCCProject, opts.CCProject); err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_ = c.KillSession(cleanupCtx, sess.ID)
			cancel()
			return Session{}, err
		}
	}
	if opts.NameOrigin != "" && ValidateTmuxID(sess.ID) == nil {
		if err := c.SetOption(ctx, sess.ID, OptionNameOrigin, opts.NameOrigin); err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_ = c.KillSession(cleanupCtx, sess.ID)
			cancel()
			return Session{}, err
		}
		sess.NameOrigin = opts.NameOrigin
	}
	return sess, nil
}

func (c *ExecClient) RenameSession(ctx context.Context, tmuxID, newName string) error {
	if err := ValidateTmuxID(tmuxID); err != nil {
		return err
	}
	if strings.TrimSpace(newName) == "" {
		return errors.New("new session name cannot be empty")
	}
	_, err := c.runner.Run(ctx, "rename-session", "-t", formatTarget(tmuxID), "--", newName)
	return err
}

func (c *ExecClient) KillSession(ctx context.Context, tmuxID string) error {
	if err := ValidateTmuxID(tmuxID); err != nil {
		return err
	}
	_, err := c.runner.Run(ctx, "kill-session", "-t", formatTarget(tmuxID))
	return err
}

func (c *ExecClient) SendKeysLiteral(ctx context.Context, target, text string) error {
	if err := ValidateTarget(target); err != nil {
		return err
	}
	_, err := c.runner.Run(ctx, "send-keys", "-l", "-t", formatTarget(target), "--", text)
	return err
}

func (c *ExecClient) SendKeys(ctx context.Context, target string, keys ...string) error {
	if err := ValidateTarget(target); err != nil {
		return err
	}
	args := make([]string, 0, 3+len(keys))
	args = append(args, "send-keys", "-t", formatTarget(target))
	args = append(args, keys...)
	_, err := c.runner.Run(ctx, args...)
	return err
}

func (c *ExecClient) CapturePane(ctx context.Context, paneID string, lines int) (string, error) {
	if err := ValidatePaneID(paneID); err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = 10
	}
	return c.runner.Run(ctx, "capture-pane", "-p", "-t", paneID, "-S", fmt.Sprintf("-%d", lines))
}

func (c *ExecClient) SetOption(ctx context.Context, tmuxID, key, value string) error {
	if err := ValidateTmuxID(tmuxID); err != nil {
		return err
	}
	if strings.TrimSpace(key) == "" {
		return errors.New("option key cannot be empty")
	}
	_, err := c.runner.Run(ctx, "set-option", "-t", formatTarget(tmuxID), "--", key, value)
	return err
}

// IsNoServerRunning reports whether err says that no tmux server runs on the socket
// at all: "no server running on <socket>" (stale socket file, e.g. after
// kill-server or a crash) or "error connecting to <socket> (No such file or
// directory)" (socket never created, e.g. after a reboot). Unlike isNoServerError it
// does not match "no sessions" / "can't find session", and timeouts, permission
// errors or a server dying mid-command never match: only this explicit answer may
// mark archived sessions as lost (R2-F-01).
func IsNoServerRunning(err error) bool {
	if err == nil || IsTimeout(err) {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "no server running") {
		return true
	}
	return strings.Contains(msg, "error connecting to") && strings.Contains(msg, "no such file or directory")
}

// SessionIdentity identifies one tmux session generation.
type SessionIdentity struct {
	ID        string
	CreatedAt int64
}

// ServerProbe is a fresh, authoritative answer to "is the tmux server running, and
// which sessions does it have?".
type ServerProbe struct {
	Running  bool
	Sessions []SessionIdentity
	// ServerStarted is the running server's #{start_time} (Unix seconds; 0 when
	// unknown, e.g. a server without sessions). A session created before it cannot
	// belong to this server: its own server has gone away since (R3-L-07).
	ServerStarted int64
}

// Has reports whether the probe saw the session generation (id, createdAt).
func (p ServerProbe) Has(id string, createdAt int64) bool {
	for _, s := range p.Sessions {
		if s.ID == id && s.CreatedAt == createdAt {
			return true
		}
	}
	return false
}

// ServerProber is implemented by clients that can probe the tmux server.
type ServerProber interface {
	ProbeServer(ctx context.Context) (ServerProbe, error)
}

// ProbeServer lists the sessions of the tmux server. Running is false only when tmux
// explicitly reports that no server runs (IsNoServerRunning); every other failure,
// including timeouts, is returned as an error so callers can retry later.
func (c *ExecClient) ProbeServer(ctx context.Context) (ServerProbe, error) {
	out, err := c.runner.Run(ctx, "list-sessions", "-F", "#{session_id}\t#{session_created}\t#{start_time}")
	if err != nil {
		if IsNoServerRunning(err) {
			return ServerProbe{Running: false}, nil
		}
		if isNoServerError(err) {
			// "no sessions": the server answered but has no sessions.
			return ServerProbe{Running: true}, nil
		}
		return ServerProbe{}, err
	}
	probe := ServerProbe{Running: true}
	for _, line := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		id, rest, ok := strings.Cut(line, "\t")
		if !ok || ValidateTmuxID(id) != nil {
			// The columns hold only IDs and numbers, so any other line means the listing
			// is unreadable. A probe with made-up or missing sessions would mark live
			// sessions as lost (R4-state-04).
			return ServerProbe{}, unparsedError("list-sessions", line)
		}
		createdRaw, startRaw, _ := strings.Cut(rest, "\t")
		created, _ := strconv.ParseInt(strings.TrimSpace(createdRaw), 10, 64)
		probe.Sessions = append(probe.Sessions, SessionIdentity{ID: id, CreatedAt: created})
		if started, err := strconv.ParseInt(strings.TrimSpace(startRaw), 10, 64); err == nil && started > 0 {
			probe.ServerStarted = started
		}
	}
	return probe, nil
}
