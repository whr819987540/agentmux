package tree

import (
	"context"

	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
)

// syncFolders keeps folder scopes and session-folder memberships synced with live
// sessions as they gain AgentsView IDs, revive, or switch conversations (/clear).
func (b *Builder) syncFolders(ctx context.Context, inspected []inspectedLive) {
	if b.store == nil || len(inspected) == 0 {
		return
	}
	live := make([]store.SessionOrderEntry, 0, len(inspected))
	for i := range inspected {
		it := &inspected[i]
		e := store.SessionOrderEntry{TmuxSessionID: it.tmuxSess.ID, TmuxCreatedAt: it.tmuxSess.CreatedAt}
		if it.detected != nil {
			e.AVSessionID = it.detected.AVSessionID
		}
		live = append(live, e)
	}
	if changed, err := b.store.SyncFolders(ctx, live); err == nil && changed && b.stateMachine != nil {
		b.stateMachine.BroadcastFoldersUpdated(state.FoldersUpdatedPayload{Reason: "synced"})
	}
}
