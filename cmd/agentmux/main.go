package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/archive"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/pty"
	"github.com/whr-pc/agentmux/internal/server"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
	"github.com/whr-pc/agentmux/internal/updater"
	"github.com/whr-pc/agentmux/internal/version"
	"github.com/whr-pc/agentmux/internal/webui"
)

func main() {
	// Subcommands (R3-M-21, R3-L-16) come before the server's flags.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "doctor":
			home, _ := os.UserHomeDir()
			os.Exit(runDoctor(os.Args[2:], os.Stdout, os.Stderr, defaultDoctorDeps(home)))
		case "hooks":
			home, err := homeDir()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(runHooks(os.Args[2:], os.Stdout, os.Stderr, home, os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("CODEX_HOME")))
		case "help":
			printUsage(os.Stdout, flag.CommandLine)
			return
		}
	}

	var (
		configPath  = flag.String("config", "", "Path to agentmux config.toml (default $AGENTMUX_CONFIG or ~/.config/agentmux/config.toml)")
		listenAddr  = flag.String("listen", "", "Override HTTP listen address (e.g. 127.0.0.1:22180)")
		initToken   = flag.Bool("init-token", false, "Ensure auth_token exists in config, print it, and exit")
		rotateToken = flag.Bool("rotate-token", false, "Replace auth_token in config with a new one, print it, and exit; restart the service and update every client afterwards")
		showVersion = flag.Bool("version", false, "Print AgentMux server version and exit")
		rollback    = flag.Bool("rollback", false, "Swap the binary with the copy the last self-update kept (<binary>.prev) and exit; restart the service afterwards")
	)
	flag.Usage = func() { printUsage(flag.CommandLine.Output(), flag.CommandLine) }
	flag.Parse()
	if flag.NArg() > 0 {
		os.Exit(rejectExtraArg(os.Stderr, flag.Arg(0), flag.CommandLine))
	}

	if *showVersion {
		fmt.Printf("agentmux %s\n", version.Normalized())
		return
	}
	if *rollback {
		// Before the config and the store: a version that cannot start must still
		// be able to roll back (R3-M-19).
		os.Exit(runRollback(os.Stdout, os.Stderr, executablePath()))
	}
	startedAt := time.Now()

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	for _, w := range cfg.Warnings {
		log.Printf("warning: %s", w)
	}
	if *listenAddr != "" {
		cfg.ListenAddr = *listenAddr
	}
	if *rotateToken {
		os.Exit(runRotateToken(os.Stdout, os.Stderr, cfg))
	}

	generated, err := cfg.EnsureAuthToken()
	if err != nil {
		log.Fatalf("ensure auth token: %v", err)
	}
	if *initToken {
		fmt.Println(cfg.AuthToken)
		return
	}
	if generated {
		log.Printf("generated new auth_token in %s", cfg.ConfigPath)
	}
	if cfg.AVAuthToken == "" {
		// R3-M-20: used to be silent; an AgentsView that requires a token then
		// answers 401 and the tree goes flat with no hint why.
		log.Printf("warning: no AgentsView token found (auth_token in %s, or %s); AgentsView requests are sent without credentials", cfg.AgentsViewConfigPath, config.EnvAVAuthToken)
	}

	// R3-M-19: a self-update exits so systemd starts the new binary. Check once
	// at startup, and again (cached) whenever the update status is evaluated, that
	// the unit restarts agentmux and does not kill tmux on the way.
	supervisor := updater.NewCachedSupervisorCheck(updater.DefaultSystemdProbe().Check, 30*time.Second)
	if st := supervisor.Status(context.Background()); st.UnderSystemd {
		if st.SelfUpdateOK {
			log.Printf("systemd unit %s: KillMode=%s Restart=%s; self-update restarts with exit status %d", st.Unit, st.KillMode, st.Restart, st.ExitCode)
		} else {
			log.Printf("warning: systemd unit %s: %s", st.Unit, st.Reason())
		}
	}

	projects := loadProjectsOrFallback(cfg.ProjectsTOMLPath)

	dbPath := filepath.Join(cfg.DataDir, "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		log.Fatalf("open sqlite store (%s): %v", dbPath, err)
	}
	var closeStoreOnce sync.Once
	closeStore := func() {
		closeStoreOnce.Do(func() {
			if cerr := st.Close(); cerr != nil {
				log.Printf("close store: %v", cerr)
			}
		})
	}
	defer closeStore()

	tmuxClient := tmux.NewClient(cfg.TmuxSocket)
	avClient := agentsview.NewClient(cfg.AgentsViewURL, cfg.AVAuthToken)

	agyProv := provider.NewAGYProvider(provider.AGYOptions{
		MainDir:     cfg.AGYMainDir,
		ProfilesDir: cfg.AGYProfilesDir,
	})
	claudeProv := provider.NewClaudeProvider("")
	codexProv := provider.NewCodexProvider("")
	reg := provider.NewRegistry(agyProv, claudeProv, codexProv)

	sm := state.NewMachine(st)
	builder := tree.NewBuilder(tmuxClient, avClient, st, reg, projects, sm)
	syncer := tree.NewContinuationSyncer(st, avClient, tmuxClient, reg, func(reason string) {
		sm.BroadcastTreeUpdated(reason)
	})
	builder.SetOnPendingCIDCallback(syncer.Trigger)
	// R3-L-24: the poller hands its tmux listing to the syncer every poll.
	builder.SetContinuationSyncer(syncer)
	// Session archive (R2-F-01): every poll records the live sessions; sessions lost
	// with their tmux server can be restored from the UI.
	sessionArchive := archive.New(archive.Options{
		Store:    st,
		Prober:   tmuxClient,
		Registry: reg,
		OnChange: func(reason string) { sm.BroadcastTreeUpdated(reason) },
	})
	builder.SetArchiver(sessionArchive)

	ptyMgr := pty.NewManager(tmuxClient.Bin(), cfg.TmuxSocket)

	restartCh := make(chan string, 1)
	updMgr := updater.NewManager(updater.Options{
		CurrentVersion: version.Normalized(),
		Repo:           cfg.UpdateRepo,
		SupervisorCheck: func(ctx context.Context) (bool, string) {
			st := supervisor.Status(ctx)
			return st.SelfUpdateOK, st.Reason()
		},
		OnStatusChange: func(status updater.Status) {
			if prefs, err := st.GetPreferences(context.Background()); err == nil {
				status.SkippedVersion = prefs.SkippedUpdateVersion
			}
			sm.BroadcastUpdateStatus(status)
		},
		OnRestart: func(exePath string) {
			go func() {
				// Allow SSE update_status frame and HTTP response to flush before shutting down.
				time.Sleep(350 * time.Millisecond)
				select {
				case restartCh <- exePath:
				default:
				}
			}()
		},
	})

	srv := server.New(server.Deps{
		AuthToken:           cfg.AuthToken,
		AllowedOrigins:      cfg.WSAllowedOrigins,
		DataDir:             cfg.DataDir,
		AgentsViewPublicURL: cfg.AgentsViewPublicURL,
		Store:               st,
		Tmux:                tmuxClient,
		AV:                  avClient,
		Registry:            reg,
		Projects:            projects,
		Builder:             builder,
		Syncer:              syncer,
		StateMachine:        sm,
		PTYManager:          ptyMgr,
		Updater:             updMgr,
		WebUI:               webui.Handler(),
		Runtime: server.RuntimeInfo{
			ListenAddr:        cfg.ListenAddr,
			ConfigPath:        cfg.ConfigPath,
			AgentsViewURL:     cfg.AgentsViewURL,
			AVTokenConfigured: cfg.AVAuthToken != "",
			StartedAt:         startedAt,
			Executable:        executablePath(),
			Supervisor:        supervisor.Status,
			PollerHealth:      sm.PollerHealth(),
			AgentsViewHealth:  builder.AgentsViewHealth(),
		},
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var bgWG sync.WaitGroup
	startBG := func(fn func()) {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			fn()
		}()
	}

	sessionArchive.SetOnStartupReconciled(func() { srv.AutoRestoreOnStartup(ctx) })
	// The startup auto-restore is a tracked background task: shutdown waits for it
	// (and its bookkeeping) before closing the store (R3-M-01). The archiver starts
	// it from the poller goroutine, which startBG already tracks.
	sessionArchive.SetSpawner(startBG)

	sm.Start(ctx)
	startBG(func() {
		sm.RunPoller(ctx, tmuxClient, func(c context.Context) ([]state.LiveSessionInfo, error) {
			return builder.PollLiveSessions(c)
		})
	})
	startBG(func() {
		syncer.Start(ctx)
	})
	startBG(func() {
		updMgr.RunPeriodic(ctx, func(c context.Context) bool {
			prefs, err := st.GetPreferences(c)
			if err != nil {
				return true
			}
			return prefs.AutoCheckUpdates
		})
	})

	var handlerWG sync.WaitGroup
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           trackRequests(&handlerWG, srv.Handler()),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("agentmux %s listening on http://%s (data_dir=%s)", version.Normalized(), cfg.ListenAddr, cfg.DataDir)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	waitAllBackground := func() {
		handlerWG.Wait()
		bgWG.Wait()
	}

	select {
	case <-ctx.Done():
		log.Printf("shutting down agentmux...")
		if err := gracefulShutdown(shutdownDeps{
			stop:       stop,
			httpSrv:    httpSrv,
			waitBG:     waitAllBackground,
			waitSM:     sm.Wait,
			closeStore: closeStore,
			timeout:    5 * time.Second,
		}); err != nil {
			log.Printf("shutdown warning: %v", err)
		}
	case exePath := <-restartCh:
		log.Printf("self-update installed; restarting agentmux (%s)...", exePath)
		code, err := performRestart(
			exePath,
			shutdownDeps{
				stop:       stop,
				httpSrv:    httpSrv,
				waitBG:     waitAllBackground,
				waitSM:     sm.Wait,
				closeStore: closeStore,
				timeout:    5 * time.Second,
			},
			restartHooks{
				isSystemd: func() bool { return os.Getenv("INVOCATION_ID") != "" },
				exitCode:  func() int { return supervisor.Status(context.Background()).ExitCode },
				execFn:    syscall.Exec,
			},
		)
		if err != nil {
			log.Fatalf("re-exec updated binary %s failed: %v", exePath, err)
		}
		if code != 0 {
			os.Exit(code)
		}
	case err := <-errCh:
		if sErr := gracefulShutdown(shutdownDeps{
			stop:       stop,
			waitBG:     waitAllBackground,
			waitSM:     sm.Wait,
			closeStore: closeStore,
			timeout:    5 * time.Second,
		}); sErr != nil {
			log.Printf("shutdown warning: %v", sErr)
		}
		if err != nil {
			log.Fatalf("http server error: %v", err)
		}
	}
}

func loadProjectsOrFallback(path string) *config.ProjectRegistry {
	projects, err := config.LoadProjects(path)
	if err != nil {
		log.Printf("warning: load projects.toml (%s): %v", path, err)
		return config.NewFallbackProjectRegistry(path)
	}
	return projects
}

func trackRequests(wg *sync.WaitGroup, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wg.Add(1)
		defer wg.Done()
		next.ServeHTTP(w, r)
	})
}

type shutdownDeps struct {
	stop       func()
	httpSrv    *http.Server
	waitBG     func()
	waitSM     func()
	closeStore func()
	timeout    time.Duration
}

type restartHooks struct {
	isSystemd func() bool
	// exitCode is the status to exit with under systemd (R3-M-19): 0 when the
	// unit restarts on a clean exit, updater.RestartExitCode when it restarts
	// only on failure (or forces a restart for that status).
	exitCode func() int
	execFn   func(argv0 string, argv []string, envv []string) error
}

// gracefulShutdown cancels the root context FIRST so long-lived SSE streams,
// hijacked WebSocket PTY bridges, and background workers unwind immediately,
// then shuts down the HTTP server and waits (bounded by timeout) for active
// handlers, background goroutines, and the state machine before closing SQLite.
func gracefulShutdown(deps shutdownDeps) error {
	timeout := deps.timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	if deps.stop != nil {
		deps.stop()
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var firstErr error
	if deps.httpSrv != nil {
		if err := deps.httpSrv.Shutdown(shutdownCtx); err != nil {
			firstErr = err
			_ = deps.httpSrv.Close()
		}
	}

	if err := waitWithContext(shutdownCtx, func() {
		if deps.waitBG != nil {
			deps.waitBG()
		}
		if deps.waitSM != nil {
			deps.waitSM()
		}
	}); err != nil && firstErr == nil {
		firstErr = err
	}

	if deps.closeStore != nil {
		deps.closeStore()
	}
	return firstErr
}

// performRestart shuts down and starts the updated binary: under systemd it
// returns the exit status the caller must exit with so systemd restarts the
// service; otherwise it re-execs exePath in place.
func performRestart(exePath string, deps shutdownDeps, hooks restartHooks) (int, error) {
	if err := gracefulShutdown(deps); err != nil {
		log.Printf("shutdown warning during restart: %v", err)
	}
	if hooks.isSystemd != nil && hooks.isSystemd() {
		code := 0
		if hooks.exitCode != nil {
			code = hooks.exitCode()
		}
		log.Printf("running under systemd; exiting with status %d so systemd restarts the updated binary", code)
		return code, nil
	}
	execFn := hooks.execFn
	if execFn == nil {
		execFn = syscall.Exec
	}
	return 0, execFn(exePath, os.Args, os.Environ())
}

// executablePath is the resolved path of the running binary.
func executablePath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return p
}

// runRollback implements --rollback (R3-M-19).
func runRollback(stdout, stderr io.Writer, exePath string) int {
	if exePath == "" {
		fmt.Fprintln(stderr, "agentmux --rollback: cannot resolve the path of this binary")
		return 1
	}
	res, err := updater.Rollback(exePath)
	if err != nil {
		fmt.Fprintf(stderr, "agentmux --rollback: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Restored %s from %s (built %s).\n", res.Executable, res.Restored, res.RestoredModTime.Format(time.RFC3339))
	if res.Kept != "" {
		fmt.Fprintf(stdout, "The replaced version is now %s; run --rollback again to switch back.\n", res.Kept)
	}
	fmt.Fprintln(stdout, "Restart the service to run it, e.g.: systemctl --user restart agentmux.service")
	fmt.Fprintln(stdout, "(A service that keeps crashing picks the restored binary up on its next automatic restart.)")
	return 0
}

func waitWithContext(ctx context.Context, fn func()) error {
	if fn == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
