package tree

import (
	"context"

	"github.com/whr-pc/agentmux/internal/store"
)

// Which conversation of a tmux session an unsynced relation belongs to (R4F-09).
//
// It is the one of the pane the child was started in. The user may run other agents in
// further panes of the session; switching between them must not hand the relation over.

// PaneConversation is a pane of a tmux session and the conversation it runs ("" if none).
type PaneConversation struct {
	PaneID      string
	AVSessionID string
}

// RelationShown reports whether row, an unsynced relation of a tmux session, is about what
// the session's node in the tree stands for. panes are the panes of the session, the one the
// node is made from first.
func RelationShown(row store.PendingContinuation, panes []PaneConversation) bool {
	if len(panes) == 0 {
		return row.Status == "pending" || row.ChildAVSessionID == ""
	}
	shown, paneExists := panes[0], false
	for i, p := range panes {
		paneExists = paneExists || p.PaneID == row.ChildPaneID
		if row.ChildAVSessionID != "" && p.AVSessionID == row.ChildAVSessionID {
			return i == 0
		}
	}
	// The child does not run (any more). A failed relation is about that child alone: after
	// /clear the pane runs another conversation (R4-tree-05).
	if row.Status == "failed" && row.ChildAVSessionID != "" {
		return false
	}
	switch {
	case row.ChildPaneID == "" || row.ChildPaneID == shown.PaneID:
		return true
	case paneExists:
		return false
	default:
		return row.ChildAVSessionID == "" // a known child ended with its pane
	}
}

// nextChild returns the pane whose conversation row's relation moves on to, or nil when it
// stays as it is: waiting for its child, or with a child that still runs in some pane. It
// follows the pane of the child (a first conversation without content is replaced by
// /clear or a restart of the agent). Only while that pane is unknown, or closed before any
// child was known, it takes the best pane with a conversation. cands is ranked
// (rankSessionPanes).
func nextChild(row store.PendingContinuation, cands []paneCandidate) *paneCandidate {
	var own, best *paneCandidate
	for i := range cands {
		c := &cands[i]
		av := ""
		if c.detected != nil {
			av = c.detected.AVSessionID
		}
		if av != "" && av == row.ChildAVSessionID {
			return nil
		}
		if c.pane.PaneID != "" && c.pane.PaneID == row.ChildPaneID {
			own = c
		}
		if best == nil && av != "" {
			best = c
		}
	}
	next := best
	if own != nil {
		next = own
	} else if row.ChildPaneID != "" && row.ChildAVSessionID != "" {
		return nil // the child ended with its pane
	}
	if next == nil || next.detected == nil || next.detected.AVSessionID == "" || next.detected.AVSessionID == row.ParentAVSessionID {
		return nil
	}
	return next
}

// paneConversations describes ranked panes for RelationShown.
func paneConversations(cands []paneCandidate) []PaneConversation {
	out := make([]PaneConversation, 0, len(cands))
	for _, c := range cands {
		p := PaneConversation{PaneID: c.pane.PaneID}
		if c.detected != nil {
			p.AVSessionID = c.detected.AVSessionID
		}
		out = append(out, p)
	}
	return out
}

// recordChildPane remembers the pane row's child was found in.
func recordChildPane(ctx context.Context, st *store.Store, row *store.PendingContinuation, paneID string) {
	if paneID != "" && paneID != row.ChildPaneID && st.SetPendingContinuationPane(ctx, row.ID, paneID) == nil {
		row.ChildPaneID = paneID
	}
}
