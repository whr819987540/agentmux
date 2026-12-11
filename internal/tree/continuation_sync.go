package tree

import (
	"context"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

const (
	defaultSyncInterval = 3 * time.Second
	defaultSyncTimeout  = 10 * time.Minute
)

type ContinuationSyncer struct {
	store     *store.Store
	av        agentsview.Client
	tmux      tmux.Client
	registry  *provider.Registry
	onUpdate  func(reason string)
	interval  time.Duration
	timeout   time.Duration
	nowFn     func() time.Time
	triggerCh chan struct{}
}

func NewContinuationSyncer(
	st *store.Store,
	avClient agentsview.Client,
	tmuxClient tmux.Client,
	reg *provider.Registry,
	onUpdate func(reason string),
) *ContinuationSyncer {
	return &ContinuationSyncer{
		store:     st,
		av:        avClient,
		tmux:      tmuxClient,
		registry:  reg,
		onUpdate:  onUpdate,
		interval:  defaultSyncInterval,
		timeout:   defaultSyncTimeout,
		nowFn:     time.Now,
		triggerCh: make(chan struct{}, 1),
	}
}

func (s *ContinuationSyncer) SetNowFunc(fn func() time.Time) {
	if fn != nil {
		s.nowFn = fn
	}
}

func (s *ContinuationSyncer) Trigger() {
	select {
	case s.triggerCh <- struct{}{}:
	default:
	}
}

func (s *ContinuationSyncer) Start(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.SyncOnce(ctx)
		case <-s.triggerCh:
			_ = s.SyncOnce(ctx)
		}
	}
}

func (s *ContinuationSyncer) SyncOnce(ctx context.Context) error {
	if s.store == nil {
		return nil
	}
	pending, err := s.store.ListPendingContinuations(ctx, "pending")
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}

	sessions, err := s.tmux.ListSessions(ctx)
	if err != nil {
		return err
	}
	liveByID := make(map[string]tmux.Session, len(sessions))
	for _, ts := range sessions {
		liveByID[ts.ID] = ts
	}

	var panesBySess map[string][]tmux.Pane
	needPaneInspect := false
	for _, row := range pending {
		if row.ChildAVSessionID == "" {
			needPaneInspect = true
			break
		}
	}
	if needPaneInspect {
		panes, err := s.tmux.ListPanes(ctx)
		if err == nil {
			panesBySess = make(map[string][]tmux.Pane)
			for _, p := range panes {
				panesBySess[p.SessionID] = append(panesBySess[p.SessionID], p)
			}
		}
	}

	now := s.nowFn().UTC()
	changed := false
	reason := ""

	for _, row := range pending {
		ts, alive := liveByID[row.TmuxSessionID]
		if !alive || (row.TmuxCreatedAt != 0 && ts.CreatedAt != row.TmuxCreatedAt) {
			if row.ChildAVSessionID == "" {
				if err := s.store.DeletePendingContinuationByID(ctx, row.ID); err == nil {
					changed = true
					reason = "pending_pruned"
				}
			} else {
				if err := s.store.MarkPendingContinuationFailed(ctx, row.ID, "tmux session closed before sync"); err == nil {
					changed = true
					reason = "pending_failed"
				}
			}
			continue
		}

		if row.ChildAVSessionID == "" && s.registry != nil {
			for _, pane := range panesBySess[row.TmuxSessionID] {
				det, err := s.registry.InspectPane(pane.Command, pane.PID, pane.Title)
				if err == nil && det != nil && det.AVSessionID != "" {
					row.ChildCID = det.RawCID
					row.ChildAVSessionID = det.AVSessionID
					if err := s.store.UpdatePendingContinuationChild(ctx, row.ID, det.RawCID, det.AVSessionID); err == nil {
						changed = true
						reason = "pending_cid_detected"
					}
					break
				}
			}
		}

		if row.ChildAVSessionID == "" || s.av == nil {
			continue
		}

		err := s.av.PutContinuation(ctx, row.ChildAVSessionID, row.ParentAVSessionID)
		switch {
		case err == nil:
			if markErr := s.store.MarkPendingContinuationSynced(ctx, row.ID); markErr == nil {
				changed = true
				reason = "continuation_synced"
			}
		case agentsview.IsBadRequest(err):
			if markErr := s.store.MarkPendingContinuationFailed(ctx, row.ID, err.Error()); markErr == nil {
				changed = true
				reason = "continuation_failed"
			}
		case agentsview.IsNotFound(err):
			if createdAt, parseErr := time.Parse(time.RFC3339Nano, row.CreatedAt); parseErr == nil {
				if now.Sub(createdAt) > s.timeout {
					if markErr := s.store.MarkPendingContinuationFailed(ctx, row.ID, "timed out waiting for agentsview ingestion (404)"); markErr == nil {
						changed = true
						reason = "continuation_timeout"
					}
				}
			}
		default:
			if createdAt, parseErr := time.Parse(time.RFC3339Nano, row.CreatedAt); parseErr == nil {
				if now.Sub(createdAt) > s.timeout {
					if markErr := s.store.MarkPendingContinuationFailed(ctx, row.ID, err.Error()); markErr == nil {
						changed = true
						reason = "continuation_failed"
					}
				}
			}
		}
	}

	if changed && s.onUpdate != nil {
		s.onUpdate(reason)
	}
	return nil
}
