package tree

import (
	"context"
	"strings"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/store"
)

// memberAVSessionID returns the AgentsView session a membership refers to ("" if none).
func memberAVSessionID(m store.WorkspaceMember) string {
	if m.AVSessionID != "" {
		return m.AVSessionID
	}
	if id, ok := strings.CutPrefix(m.MemberKey, "av:"); ok {
		return strings.TrimSpace(id)
	}
	return ""
}

// unsyncedParents maps the known child sessions of rows (pending and failed relations, by
// ascending ID) to their parents. It applies to live and exited children alike, so that
// building a tree and removing one agree on what belongs together (R4-tree-04).
func unsyncedParents(rows []store.PendingContinuation) map[string]string {
	parents := make(map[string]string, len(rows))
	for _, row := range rows {
		if row.ChildAVSessionID != "" && row.ParentAVSessionID != "" && row.ChildAVSessionID != row.ParentAVSessionID {
			parents[row.ChildAVSessionID] = row.ParentAVSessionID
		}
	}
	return parents
}

// MembersOfSameTrees returns the AgentsView session IDs of the members that belong to the
// session trees of the sessions treeAVIDs without being listed there.
//
// A client removing a tree from a workspace names the nodes it shows, but a workspace
// records every node (ExpandWorkspaceTrees): exited children, which the tree leaves out,
// and collapsed sessions would stay behind and later bring the whole tree back.
func (b *Builder) MembersOfSameTrees(ctx context.Context, members []store.WorkspaceMember, treeAVIDs []string) ([]string, error) {
	listed := make(map[string]bool, len(treeAVIDs))
	frontier := make([]string, 0, len(treeAVIDs)+len(members))
	for _, id := range treeAVIDs {
		if id = strings.TrimSpace(id); id != "" && !listed[id] {
			listed[id] = true
			frontier = append(frontier, id)
		}
	}
	var others []string
	seen := make(map[string]bool)
	for _, m := range members {
		if id := memberAVSessionID(m); id != "" && !listed[id] && !seen[id] {
			seen[id] = true
			others = append(others, id)
		}
	}
	if b.av == nil || len(listed) == 0 || len(others) == 0 {
		return nil, nil
	}
	frontier = append(frontier, others...)

	// Parents are resolved like in build(): a relation still being synced first, then
	// AgentsView's own parent, then a logical continuation.
	var pendingParent map[string]string
	if b.store != nil {
		rows, err := b.store.ListPendingContinuations(ctx, "pending", "failed")
		if err != nil {
			return nil, err
		}
		pendingParent = unsyncedParents(rows)
	}
	conts, err := b.av.GetContinuations(ctx)
	if err != nil {
		return nil, err
	}
	logicalParent := continuationsToMap(conts)
	sessions := make(map[string]agentsview.Session)
	parentOf := func(id string) string {
		for _, p := range []string{pendingParent[id], sessions[id].ParentSessionID, logicalParent[id]} {
			if p != "" && p != id {
				return p
			}
		}
		return ""
	}

	const maxDepth = 64
	fetched := make(map[string]bool)
	for depth := 0; depth < maxDepth && len(frontier) > 0; depth++ {
		batch := make([]string, 0, len(frontier))
		for _, id := range frontier {
			if !fetched[id] {
				fetched[id] = true
				batch = append(batch, id)
			}
		}
		if len(batch) == 0 {
			break
		}
		got, err := b.av.GetSessionsByIDs(ctx, batch)
		if err != nil {
			return nil, err
		}
		for _, s := range got {
			if s.ID != "" && s.DeletedAt == "" {
				sessions[s.ID] = s
			}
		}
		frontier = frontier[:0:0]
		for _, id := range batch {
			if p := parentOf(id); p != "" && !fetched[p] {
				frontier = append(frontier, p)
			}
		}
	}

	rootOf := func(id string) string {
		visited := map[string]bool{id: true}
		for {
			p := parentOf(id)
			_, known := sessions[p]
			if p == "" || visited[p] || (!known && !listed[p]) {
				return id // a deleted or unknown parent is not part of the tree
			}
			visited[p] = true
			id = p
		}
	}
	roots := make(map[string]bool, len(listed))
	for id := range listed {
		roots[rootOf(id)] = true
	}
	var out []string
	for _, id := range others {
		if roots[rootOf(id)] {
			out = append(out, id)
		}
	}
	return out, nil
}
