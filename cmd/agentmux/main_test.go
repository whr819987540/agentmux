package main

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/server"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
)

func TestPerformRestartCancelsContextFirstWithLiveSSE(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	var closeOnce sync.Once
	defer closeOnce.Do(func() { _ = st.Close() })

	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	sm := state.NewMachine(st)
	sm.Start(ctx)

	srv := server.New(server.Deps{
		AuthToken:    "tok-restart",
		Store:        st,
		StateMachine: sm,
	})

	var (
		eventsMu sync.Mutex
		events   []string
	)
	record := func(ev string) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	}

	var handlerWG sync.WaitGroup
	var bgWG sync.WaitGroup

	// Simulate background poller/syncer that must unwind on ctx cancellation before SQLite closes.
	bgStarted := make(chan struct{})
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		close(bgStarted)
		<-ctx.Done()
		time.Sleep(40 * time.Millisecond)
		// Verify SQLite is still usable while background worker unwinds.
		if _, pErr := st.GetPreferences(context.Background()); pErr != nil {
			t.Errorf("store unavailable before background worker exited: %v", pErr)
		}
		record("bg_done")
	}()
	<-bgStarted

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	httpSrv := &http.Server{
		Handler:     trackRequests(&handlerWG, srv.Handler()),
		BaseContext: func(_ net.Listener) context.Context { return ctx },
	}
	serveDone := make(chan error, 1)
	go func() {
		err := httpSrv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		serveDone <- err
	}()

	// Connect a live SSE client to /api/events and wait for the initial snapshot frame
	// so handleEventsSSE is guaranteed to be blocked in <-r.Context().Done().
	httpClient := &http.Client{Timeout: 0}
	resp, err := httpClient.Get("http://" + ln.Addr().String() + "/api/events?token=tok-restart")
	if err != nil {
		t.Fatalf("connect SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	gotSnapshot := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: snapshot") {
			gotSnapshot = true
			break
		}
	}
	if !gotSnapshot {
		t.Fatalf("did not receive initial SSE snapshot (scan err=%v)", scanner.Err())
	}

	sseEOF := make(chan struct{})
	go func() {
		for scanner.Scan() {
		}
		close(sseEOF)
	}()

	var execPathGot string
	start := time.Now()
	_, err = performRestart(
		"/usr/local/bin/agentmux-updated",
		shutdownDeps{
			stop: func() {
				record("stop")
				stop()
			},
			httpSrv: httpSrv,
			waitBG: func() {
				handlerWG.Wait()
				bgWG.Wait()
				record("wait_bg_done")
			},
			waitSM: func() {
				sm.Wait()
				record("wait_sm_done")
			},
			closeStore: func() {
				record("close_store")
				closeOnce.Do(func() {
					_ = st.Close()
				})
			},
			timeout: 5 * time.Second,
		},
		restartHooks{
			isSystemd: func() bool { return false },
			execFn: func(argv0 string, _ []string, _ []string) error {
				record("exec")
				execPathGot = argv0
				return nil
			},
		},
	)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("performRestart error = %v", err)
	}

	// Must complete rapidly — definitely NOT hitting the 5s httpSrv.Shutdown timeout!
	if elapsed >= time.Second {
		t.Fatalf("performRestart took %v with live SSE client, want < 1s", elapsed)
	}
	if execPathGot != "/usr/local/bin/agentmux-updated" {
		t.Fatalf("exec argv0 = %q, want /usr/local/bin/agentmux-updated", execPathGot)
	}

	select {
	case <-sseEOF:
	case <-time.After(time.Second):
		t.Fatalf("SSE client stream did not close cleanly after restart shutdown")
	}

	if sErr := <-serveDone; sErr != nil {
		t.Fatalf("httpSrv.Serve returned unexpected error: %v", sErr)
	}

	eventsMu.Lock()
	gotEvents := append([]string(nil), events...)
	eventsMu.Unlock()

	idx := func(name string) int {
		for i, ev := range gotEvents {
			if ev == name {
				return i
			}
		}
		return -1
	}

	stopIdx := idx("stop")
	bgIdx := idx("bg_done")
	waitBGIdx := idx("wait_bg_done")
	waitSMIdx := idx("wait_sm_done")
	closeIdx := idx("close_store")
	execIdx := idx("exec")

	if stopIdx != 0 {
		t.Fatalf("expected stop to be first event, got sequence: %v", gotEvents)
	}
	if bgIdx < 0 || waitBGIdx < 0 || waitSMIdx < 0 || closeIdx < 0 || execIdx < 0 {
		t.Fatalf("missing expected lifecycle events in %v", gotEvents)
	}
	if !(stopIdx < bgIdx && bgIdx < waitBGIdx && waitBGIdx < waitSMIdx && waitSMIdx < closeIdx && closeIdx < execIdx) {
		t.Fatalf("unexpected restart event order: %v", gotEvents)
	}
}

func TestPerformRestartUnderSystemdSkipsExec(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	var (
		closed bool
		execed bool
	)
	code, err := performRestart(
		"/usr/local/bin/agentmux-updated",
		shutdownDeps{
			stop:       stop,
			closeStore: func() { closed = true },
			timeout:    time.Second,
		},
		restartHooks{
			isSystemd: func() bool { return true },
			exitCode:  func() int { return 75 },
			execFn: func(string, []string, []string) error {
				execed = true
				return nil
			},
		},
	)
	if err != nil {
		t.Fatalf("performRestart under systemd error = %v", err)
	}
	// R3-M-19: the exit status the unit needs to restart (here Restart=on-failure).
	if code != 75 {
		t.Fatalf("exit code = %d, want 75", code)
	}
	if ctx.Err() == nil {
		t.Errorf("expected root ctx to be cancelled")
	}
	if !closed {
		t.Errorf("expected closeStore to be called")
	}
	if execed {
		t.Errorf("did not expect execFn to be called under systemd")
	}
}

func TestGracefulShutdownWaitsForHijackedHandlerAndRespectsTimeout(t *testing.T) {
	t.Run("hijacked_handler_unwinds_before_close_store", func(t *testing.T) {
		ctx, stop := context.WithCancel(context.Background())
		defer stop()

		var (
			mu        sync.Mutex
			events    []string
			handlerWG sync.WaitGroup
		)
		record := func(ev string) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}

		hijackedReady := make(chan struct{})
		mux := http.NewServeMux()
		mux.HandleFunc("/hijack", func(w http.ResponseWriter, r *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n\r\n")
			_ = rw.Flush()
			close(hijackedReady)

			<-r.Context().Done()
			time.Sleep(40 * time.Millisecond)
			record("hijacked_done")
		})

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		httpSrv := &http.Server{
			Handler:     trackRequests(&handlerWG, mux),
			BaseContext: func(_ net.Listener) context.Context { return ctx },
		}
		go func() { _ = httpSrv.Serve(ln) }()

		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("GET /hijack HTTP/1.1\r\nHost: localhost\r\n\r\n"))

		select {
		case <-hijackedReady:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for hijacked handler")
		}

		start := time.Now()
		err = gracefulShutdown(shutdownDeps{
			stop:       stop,
			httpSrv:    httpSrv,
			waitBG:     handlerWG.Wait,
			closeStore: func() { record("close_store") },
			timeout:    3 * time.Second,
		})
		if err != nil {
			t.Fatalf("gracefulShutdown error = %v", err)
		}
		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Fatalf("gracefulShutdown took %v, want < 1s", elapsed)
		}

		mu.Lock()
		got := append([]string(nil), events...)
		mu.Unlock()
		if len(got) != 2 || got[0] != "hijacked_done" || got[1] != "close_store" {
			t.Fatalf("expected [hijacked_done close_store], got %v", got)
		}
	})

	t.Run("bounded_timeout_for_stuck_worker", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)

		closed := false
		start := time.Now()
		err := gracefulShutdown(shutdownDeps{
			waitBG:     func() { <-release },
			closeStore: func() { closed = true },
			timeout:    80 * time.Millisecond,
		})
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("gracefulShutdown err = %v, want context.DeadlineExceeded", err)
		}
		if !closed {
			t.Fatalf("expected closeStore to still run after bounded timeout")
		}
		if elapsed > time.Second {
			t.Fatalf("bounded shutdown took too long: %v", elapsed)
		}
	})
}

func TestLoadProjectsOrFallbackPreservesHotReload(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	projDir := filepath.Join(home, "projects", "demo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pPath := filepath.Join(home, "projects.toml")
	if err := os.WriteFile(pPath, []byte("[demo\ninvalid"), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := loadProjectsOrFallback(pPath)
	if _, ok := reg.Lookup("demo"); ok {
		t.Fatalf("expected lookup to fail while projects.toml is invalid")
	}

	valid := "[demo]\nhost = \"local\"\npath = \"~/projects/demo\"\ncolor = \"#abcdef\"\n"
	if err := os.WriteFile(pPath, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}

	info, ok := reg.Lookup("demo")
	if !ok {
		t.Fatalf("expected fallback registry from main to hot-reload fixed projects.toml")
	}
	if info.Color != "#abcdef" || info.ExpandedPath != projDir {
		t.Fatalf("unexpected reloaded project info: %+v", info)
	}
}
