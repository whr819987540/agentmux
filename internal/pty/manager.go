package pty

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	creackpty "github.com/creack/pty"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// Session represents an attached PTY process handle (e.g. `tmux attach-session`).
type Session interface {
	io.ReadWriteCloser
	Resize(cols, rows uint16) error
	Wait() error
	Terminate() error
}

// AttachOptions configures how `tmux attach-session` attaches to a session.
type AttachOptions struct {
	// DetachOthers passes `-d` to `tmux attach-session`, detaching other clients
	// (such as Windows Terminal). Default false allows simultaneous multi-client viewing.
	DetachOthers bool
}

// Starter starts a PTY attach session for a given tmux session ID.
type Starter func(ctx context.Context, tmuxID string, cols, rows uint16) (Session, error)

// StarterWithOpts starts a PTY attach session with explicit AttachOptions.
type StarterWithOpts func(ctx context.Context, tmuxID string, cols, rows uint16, opts AttachOptions) (Session, error)

// Manager bridges WebSocket clients to `tmux attach-session` PTY processes.
type Manager struct {
	tmuxBin         string
	tmuxSocket      string
	starter         Starter
	starterWithOpts StarterWithOpts
}

// BuildAttachArgs constructs the tmux CLI arguments for attaching to tmuxID.
func BuildAttachArgs(tmuxSocket, tmuxID string, detachOthers bool) []string {
	args := make([]string, 0, 7)
	if tmuxSocket != "" {
		args = append(args, "-L", tmuxSocket)
	}
	args = append(args, "attach-session")
	if detachOthers {
		args = append(args, "-d")
	}
	args = append(args, "-t", tmuxID)
	return args
}

// NewManager creates a Manager backed by `creack/pty` running `<tmuxBin> [-L <socket>] attach-session [-d] -t <tmuxID>`.
// By default `-d` is omitted so AgentMux and external terminals (e.g. Windows Terminal) can co-attach simultaneously.
func NewManager(tmuxBin, tmuxSocket string) *Manager {
	if tmuxBin == "" {
		tmuxBin = tmux.ResolveTmuxBinary()
	}
	m := &Manager{
		tmuxBin:    tmuxBin,
		tmuxSocket: tmuxSocket,
	}
	m.starter = func(ctx context.Context, tmuxID string, cols, rows uint16) (Session, error) {
		return m.defaultStarter(ctx, tmuxID, cols, rows, AttachOptions{})
	}
	m.starterWithOpts = m.defaultStarter
	return m
}

// NewManagerWithStarter creates a Manager with a custom Starter (for unit testing).
func NewManagerWithStarter(starter Starter) *Manager {
	return &Manager{
		starter: starter,
		starterWithOpts: func(ctx context.Context, tmuxID string, cols, rows uint16, _ AttachOptions) (Session, error) {
			return starter(ctx, tmuxID, cols, rows)
		},
	}
}

type osPTYSession struct {
	ptmx     *os.File
	cmd      *exec.Cmd
	once     sync.Once
	termOnce sync.Once
	waitOnce sync.Once
	waitErr  error
}

func (s *osPTYSession) Read(p []byte) (int, error)  { return s.ptmx.Read(p) }
func (s *osPTYSession) Write(p []byte) (int, error) { return s.ptmx.Write(p) }

func (s *osPTYSession) Resize(cols, rows uint16) error {
	return creackpty.Setsize(s.ptmx, &creackpty.Winsize{
		Cols: cols,
		Rows: rows,
	})
}

func (s *osPTYSession) Close() error {
	var err error
	s.once.Do(func() {
		err = s.ptmx.Close()
	})
	return err
}

func (s *osPTYSession) Wait() error {
	s.waitOnce.Do(func() {
		if s.cmd != nil {
			s.waitErr = s.cmd.Wait()
		}
	})
	return s.waitErr
}

// Terminate stops ONLY the `tmux attach-session` client process and closes its PTY fd.
// It NEVER kills the underlying tmux session.
func (s *osPTYSession) Terminate() error {
	s.termOnce.Do(func() {
		_ = s.Close()
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Signal(syscall.SIGHUP)
			_ = s.cmd.Process.Signal(syscall.SIGTERM)
			done := make(chan struct{})
			go func() {
				_ = s.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(500 * time.Millisecond):
				_ = s.cmd.Process.Kill()
				<-done
			}
		}
	})
	return nil
}

func (m *Manager) defaultStarter(_ context.Context, tmuxID string, cols, rows uint16, opts AttachOptions) (Session, error) {
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		return nil, err
	}

	args := BuildAttachArgs(m.tmuxSocket, tmuxID, opts.DetachOthers)

	// Intentionally NOT exec.CommandContext on the attach process lifetime unless Terminate() is called explicitly,
	// and Terminate() only signals the attach client process, leaving the detached tmux session alive.
	cmd := exec.Command(m.tmuxBin, args...)
	rawEnv := os.Environ()
	env := make([]string, 0, len(rawEnv)+2)
	for _, e := range rawEnv {
		if (len(e) >= 5 && e[:5] == "TERM=") || (len(e) >= 10 && e[:10] == "COLORTERM=") {
			continue
		}
		env = append(env, e)
	}
	env = append(env, "TERM=xterm-256color", "COLORTERM=truecolor")
	cmd.Env = env

	ptmx, err := creackpty.StartWithSize(cmd, &creackpty.Winsize{
		Cols: cols,
		Rows: rows,
	})
	if err != nil {
		return nil, fmt.Errorf("start pty for tmux attach %s: %w", tmuxID, err)
	}

	return &osPTYSession{
		ptmx: ptmx,
		cmd:  cmd,
	}, nil
}

type clientControlMsg struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

type serverControlMsg struct {
	Type   string `json:"type"`
	Code   int    `json:"code,omitempty"`
	Body   string `json:"body,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func ClampTerminalSize(cols, rows int) (uint16, uint16) {
	if cols <= 0 {
		cols = 120
	} else if cols < 10 {
		cols = 10
	} else if cols > 500 {
		cols = 500
	}
	if rows <= 0 {
		rows = 40
	} else if rows < 5 {
		rows = 5
	} else if rows > 200 {
		rows = 200
	}
	return uint16(cols), uint16(rows)
}

// BridgeWebSocket attaches to the tmux session over a PTY (shared co-attach by default)
// and relays binary I/O, resize/ping/pong JSON frames, BEL/OSC notifications, and graceful exit notices.
func (m *Manager) BridgeWebSocket(
	ctx context.Context,
	conn *websocket.Conn,
	tmuxID string,
	cols, rows uint16,
	machine *state.Machine,
) error {
	return m.BridgeWebSocketWithOptions(ctx, conn, tmuxID, cols, rows, machine, AttachOptions{})
}

// BridgeWebSocketWithOptions attaches to the tmux session over a PTY using explicit AttachOptions.
func (m *Manager) BridgeWebSocketWithOptions(
	ctx context.Context,
	conn *websocket.Conn,
	tmuxID string,
	cols, rows uint16,
	machine *state.Machine,
	opts AttachOptions,
) error {
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		return err
	}
	c, r := ClampTerminalSize(int(cols), int(rows))

	var (
		sess Session
		err  error
	)
	if m.starterWithOpts != nil {
		sess, err = m.starterWithOpts(ctx, tmuxID, c, r, opts)
	} else {
		sess, err = m.starter(ctx, tmuxID, c, r)
	}
	if err != nil {
		return err
	}
	defer func() {
		_ = sess.Terminate()
	}()

	bridgeCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var writeMu sync.Mutex
	writeFrame := func(msgType websocket.MessageType, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wCtx, wCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer wCancel()
		return conn.Write(wCtx, msgType, payload)
	}
	writeJSON := func(msg serverControlMsg) error {
		data, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		return writeFrame(websocket.MessageText, data)
	}

	var wg sync.WaitGroup
	wg.Add(2)

	// PTY -> WebSocket pump
	go func() {
		defer wg.Done()
		scanner := NewOSCScanner()
		buf := make([]byte, 32*1024)
		for {
			n, readErr := sess.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])

				if err := writeFrame(websocket.MessageBinary, chunk); err != nil {
					cancel()
					return
				}

				sigs := scanner.Feed(chunk)
				for _, sig := range sigs {
					switch sig.Type {
					case "bell":
						_ = writeJSON(serverControlMsg{Type: "bell"})
						if machine != nil {
							machine.HandleBellOrOSC(tmuxID, "")
						}
					case "osc":
						_ = writeJSON(serverControlMsg{Type: "osc", Code: sig.Code, Body: sig.Body})
						if machine != nil {
							machine.HandleBellOrOSC(tmuxID, sig.Body)
						}
					}
				}
				if machine != nil {
					machine.HandlePTYOutput(tmuxID, chunk)
				}
			}
			if readErr != nil {
				_ = sess.Wait()
				// If context wasn't already cancelled by WS close, notify client that attach ended
				if bridgeCtx.Err() == nil {
					_ = writeJSON(serverControlMsg{Type: "closed", Reason: "session_ended"})
					_ = conn.Close(websocket.StatusNormalClosure, "session_ended")
					if machine != nil {
						machine.BroadcastTreeUpdated("session_ended")
					}
				}
				cancel()
				return
			}
		}
	}()

	// WebSocket -> PTY pump
	go func() {
		defer wg.Done()
		for {
			msgType, data, err := conn.Read(bridgeCtx)
			if err != nil {
				cancel()
				return
			}

			switch msgType {
			case websocket.MessageBinary:
				if len(data) > 0 {
					if _, wErr := sess.Write(data); wErr != nil {
						cancel()
						return
					}
					if machine != nil {
						machine.HandlePTYInput(tmuxID, data)
					}
				}

			case websocket.MessageText:
				var ctrl clientControlMsg
				if jsonErr := json.Unmarshal(data, &ctrl); jsonErr != nil {
					continue
				}
				switch ctrl.Type {
				case "resize":
					nc, nr := ClampTerminalSize(ctrl.Cols, ctrl.Rows)
					_ = sess.Resize(nc, nr)
				case "ping":
					if err := writeJSON(serverControlMsg{Type: "pong"}); err != nil {
						cancel()
						return
					}
				}
			}
		}
	}()

	// Wait for cancellation from either pump or parent context, then clean up attach process ONLY.
	<-bridgeCtx.Done()
	_ = sess.Terminate()
	_ = conn.CloseNow()
	wg.Wait()
	return nil
}
