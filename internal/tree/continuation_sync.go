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
	defaultSyncInterval   = 3 * time.Second
	defaultSyncTimeout    = 10 * time.Minute
	defaultNoChildTimeout = 30 * time.Minute
)

type ContinuationSyncer struct {
	store          *store.Store
	av             agentsview.Client
	tmux           tmux.Client
	registry       *provider.Registry
	onUpdate       func(reason string)
	interval       time.Duration
	timeout        time.Duration
	noChildTimeout time.Duration
	nowFn          func() time.Time
	triggerCh      chan struct{}
}

func NewContinuationSyncer(
	st *store.Store,
	avClient agentsview.Client,
	tmuxClient tmux.Client,
	reg *provider.Registry,
	onUpdate func(reason string),
) *ContinuationSyncer {
	return &ContinuationSyncer{
		store:          st,
		av:             avClient,
		tmux:           tmuxClient,
		registry:       reg,
		onUpdate:       onUpdate,
		interval:       defaultSyncInterval,
		timeout:        defaultSyncTimeout,
		noChildTimeout: defaultNoChildTimeout,
		nowFn:          time.Now,
		triggerCh:      make(chan struct{}, 1),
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
	if s.registry != nil {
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
		tmuxAlive := alive && (row.TmuxCreatedAt == 0 || ts.CreatedAt == row.TmuxCreatedAt)
		if !tmuxAlive {
			if row.ChildAVSessionID == "" {
				if err := s.store.DeletePendingContinuationByID(ctx, row.ID); err == nil {
					changed = true
					reason = "pending_pruned"
				}
				continue
			}
			if s.av == nil {
				if err := s.store.MarkPendingContinuationFailed(ctx, row.ID, "tmux session closed before sync"); err == nil {
					changed = true
					reason = "pending_failed"
				}
				continue
			}
			// Tmux exited/recycled after ChildAVSessionID was already detected:
			// still attempt PutContinuation and retry until synced or timeout.
		} else if s.registry != nil && panesBySess != nil {
			if det := detectLiveChildSession(s.registry, panesBySess[row.TmuxSessionID]); det != nil &&
				det.AVSessionID != "" &&
				det.AVSessionID != row.ChildAVSessionID &&
				det.AVSessionID != row.ParentAVSessionID {
				detectedAtStr := now.Format(time.RFC3339Nano)
				if err := s.store.UpdatePendingContinuationChildAt(ctx, row.ID, det.RawCID, det.AVSessionID, now); err == nil {
					row.ChildCID = det.RawCID
					row.ChildAVSessionID = det.AVSessionID
					row.ChildDetectedAt = detectedAtStr
					changed = true
					reason = "pending_cid_detected"
				}
			}
		}

		if row.ChildAVSessionID == "" {
			if s.noChildTimeout > 0 {
				if createdAt, ok := pendingCreatedAt(row); ok && now.Sub(createdAt) > s.noChildTimeout {
					if markErr := s.store.MarkPendingContinuationFailed(ctx, row.ID, "timed out waiting for child session ID"); markErr == nil {
						changed = true
						reason = "continuation_timeout"
					}
				}
			}
			continue
		}
		if s.av == nil {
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
			if since, ok := pendingTimeoutSince(row); (!ok && !tmuxAlive) || (ok && now.Sub(since) > s.timeout) {
				if markErr := s.store.MarkPendingContinuationFailed(ctx, row.ID, "timed out waiting for agentsview ingestion (404)"); markErr == nil {
					changed = true
					reason = "continuation_timeout"
				}
			}
		default:
			if since, ok := pendingTimeoutSince(row); (!ok && !tmuxAlive) || (ok && now.Sub(since) > s.timeout) {
				if markErr := s.store.MarkPendingContinuationFailed(ctx, row.ID, err.Error()); markErr == nil {
					changed = true
					reason = "continuation_failed"
				}
			}
		}
	}

	if changed && s.onUpdate != nil {
		s.onUpdate(reason)
	}
	return nil
}

func detectLiveChildSession(reg *provider.Registry, sessPanes []tmux.Pane) *provider.DetectedSession {
	for _, cand := range rankSessionPanes(reg, sessPanes) {
		if cand.detected != nil && cand.detected.AVSessionID != "" {
			return cand.detected
		}
	}
	return nil
}

func pendingTimeoutSince(row store.PendingContinuation) (time.Time, bool) {
	for _, raw := range []string{row.ChildDetectedAt, row.UpdatedAt, row.CreatedAt} {
		if raw == "" {
			continue
		}
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

func pendingCreatedAt(row store.PendingContinuation) (time.Time, bool) {
	for _, raw := range []string{row.CreatedAt, row.UpdatedAt} {
		if raw == "" {
			continue
		}
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}
