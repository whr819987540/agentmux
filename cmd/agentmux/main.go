package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/pty"
	"github.com/whr-pc/agentmux/internal/server"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
	"github.com/whr-pc/agentmux/internal/webui"
)

func main() {
	var (
		configPath = flag.String("config", "", "Path to agentmux config.toml")
		listenAddr = flag.String("listen", "", "Override HTTP listen address (e.g. 127.0.0.1:22180)")
		initToken  = flag.Bool("init-token", false, "Ensure auth_token exists in config, print it, and exit")
	)
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if *listenAddr != "" {
		cfg.ListenAddr = *listenAddr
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

	projects, err := config.LoadProjects(cfg.ProjectsTOMLPath)
	if err != nil {
		log.Printf("warning: load projects.toml (%s): %v", cfg.ProjectsTOMLPath, err)
		projects = &config.ProjectRegistry{ByName: make(map[string]config.ProjectInfo)}
	}

	dbPath := filepath.Join(cfg.DataDir, "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		log.Fatalf("open sqlite store (%s): %v", dbPath, err)
	}
	defer func() {
		if cerr := st.Close(); cerr != nil {
			log.Printf("close store: %v", cerr)
		}
	}()

	tmuxClient := tmux.NewClient(cfg.TmuxSocket)
	avClient := agentsview.NewClient(cfg.AgentsViewURL, cfg.AVAuthToken)

	agyProv := provider.NewAGYProvider(provider.AGYOptions{
		MainDir:     cfg.AGYMainDir,
		ProfilesDir: cfg.AGYProfilesDir,
	})
	claudeProv := provider.NewClaudeProvider("")
	reg := provider.NewRegistry(agyProv, claudeProv)

	sm := state.NewMachine(st)
	builder := tree.NewBuilder(tmuxClient, avClient, st, reg, projects, sm)
	syncer := tree.NewContinuationSyncer(st, avClient, tmuxClient, reg, func(reason string) {
		sm.BroadcastTreeUpdated(reason)
	})
	builder.SetOnPendingCIDCallback(syncer.Trigger)

	ptyMgr := pty.NewManager(tmuxClient.Bin(), cfg.TmuxSocket)

	srv := server.New(server.Deps{
		AuthToken:           cfg.AuthToken,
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
		WebUI:               webui.Handler(),
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sm.Start(ctx)
	go sm.RunPoller(ctx, tmuxClient, func(c context.Context) ([]state.LiveSessionInfo, error) {
		return builder.ScanLiveSessions(c)
	})
	go syncer.Start(ctx)

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("agentmux listening on http://%s (data_dir=%s)", cfg.ListenAddr, cfg.DataDir)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		log.Printf("shutting down agentmux...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			log.Printf("http shutdown error: %v", err)
		}
		stop()
		sm.Wait()
	case err := <-errCh:
		stop()
		sm.Wait()
		if err != nil {
			_ = st.Close()
			log.Fatalf("http server error: %v", err)
		}
	}
}
