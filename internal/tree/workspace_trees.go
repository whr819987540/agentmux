package tree

import (
	"context"
	"sort"
	"strings"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/store"
)

// workspaceTreeMembers lists, for every top-level tree with more than one node, the
// workspace membership identity of each of its nodes (its node key, AgentsView session
// and tmux generation).
func workspaceTreeMembers(roots []*TreeNode) [][]store.WorkspaceMember {
	var trees [][]store.WorkspaceMember
	for _, root := range roots {
		if root == nil || len(root.Children) == 0 {
			continue
		}
		var nodes []store.WorkspaceMember
		var walk func(n *TreeNode)
		walk = func(n *TreeNode) {
			if n == nil {
				return
			}
			if n.NodeKey != "" {
				nodes = append(nodes, store.WorkspaceMember{
					MemberKey:     n.NodeKey,
					AVSessionID:   n.AVSessionID,
					TmuxSessionID: n.TmuxSessionID,
					TmuxCreatedAt: n.TmuxCreatedAt,
				})
			}
			for _, c := range n.Children {
				walk(c)
			}
		}
		walk(root)
		if len(nodes) > 1 {
			trees = append(trees, nodes)
		}
	}
	return trees
}

// expandWorkspaceTrees records every node of a session tree as a member of each
// workspace the tree belongs to, children forked after the tree joined included. A
// workspace used to remember only the tree's root, so killing the root (when its ghost
// could not be rebuilt) split the children into trees of their own that matched no
// member and the whole tree vanished from the workspace. Workspaces that gained
// members are announced with a workspaces_updated broadcast.
func (b *Builder) expandWorkspaceTrees(ctx context.Context, roots []*TreeNode) {
	if b.store == nil {
		return
	}
	trees := workspaceTreeMembers(roots)
	if len(trees) == 0 {
		return
	}
	changed, err := b.store.ExpandWorkspaceTrees(ctx, trees)
	if err != nil || len(changed) == 0 {
		return
	}
	if b.stateMachine != nil {
		b.stateMachine.BroadcastTreeUpdated("workspaces_updated")
	}
}

func memberMatchesTreeNode(m store.WorkspaceMember, n *TreeNode) bool {
	if n == nil {
		return false
	}
	if m.MemberKey != "" && m.MemberKey == n.NodeKey {
		return true
	}
	if m.AVSessionID != "" && n.AVSessionID != "" && m.AVSessionID == n.AVSessionID {
		return true
	}
	if m.TmuxSessionID != "" && n.TmuxSessionID != "" && m.TmuxSessionID == n.TmuxSessionID {
		return m.TmuxCreatedAt == 0 || n.TmuxCreatedAt == 0 || m.TmuxCreatedAt == n.TmuxCreatedAt
	}
	return false
}

func memberMatchesInspectedLive(m store.WorkspaceMember, it *inspectedLive) bool {
	if it == nil {
		return false
	}
	if m.MemberKey != "" && m.MemberKey == it.nodeKey {
		return true
	}
	if m.AVSessionID != "" && it.detected != nil && it.detected.AVSessionID != "" && m.AVSessionID == it.detected.AVSessionID {
		return true
	}
	if m.TmuxSessionID != "" && it.tmuxSess.ID != "" && m.TmuxSessionID == it.tmuxSess.ID {
		return m.TmuxCreatedAt == 0 || it.tmuxSess.CreatedAt == 0 || m.TmuxCreatedAt == it.tmuxSess.CreatedAt
	}
	return false
}

func collectFlatTreeNodes(root *TreeNode) []*TreeNode {
	var out []*TreeNode
	var walk func(n *TreeNode)
	walk = func(n *TreeNode) {
		if n == nil {
			return
		}
		out = append(out, n)
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	return out
}

// resolveInactiveWorkspaceTrees reconciles workspace member lifecycle states and
// builds pure-ghost session trees for custom workspaces whose live sessions have
// all exited.
//
// Lifecycle transitions per (workspace, tree):
//   - Any tree with at least one live session (active or collapsed): members in
//     legacy/pending/retained are promoted back to active (so a revived tree will
//     prompt again if all of its sessions later exit again).
//   - Any tree with no live sessions, no lost/restoring archive rows, and at least
//     one non-deleted AgentsView session:
//     - members in active -> transitioned to pending (prompts user: keep or remove)
//     - members in pending -> stay pending
//     - members in retained -> stay retained (shown as ghost tree without prompting)
//     - members in legacy -> ignored (avoids prompting on historical pre-feature rows)
//
// While it is unknown whether a tree has ended (a link to a live session may be missing, or
// the archiver has yet to classify a session of it that is gone), its members stay active;
// the tree is shown as if retained, without a prompt.
func (b *Builder) resolveInactiveWorkspaceTrees(
	ctx context.Context,
	roots []*TreeNode,
	inspected []inspectedLive,
	collapsedLive []*inspectedLive,
	avSessions map[string]agentsview.Session,
	fetchedIDs map[string]struct{},
	childLinks map[string]string,
	primaryByAV map[string]*inspectedLive,
	hiddenByAV map[string]*inspectedLive,
	resolveParentAVID func(string) string,
	buildGhostNode func(string) *TreeNode,
	noteAV func(error),
	avFetchFailed bool,
	contsFetchFailed bool,
	includeExitedChildren bool,
) []*InactiveWorkspaceTree {
	if b.store == nil {
		return nil
	}
	workspaces, err := b.store.ListWorkspaces(ctx)
	if err != nil || len(workspaces) == 0 {
		return nil
	}

	var updates []store.WorkspaceLifecycleUpdate
	nonActiveStates := []string{
		store.WorkspaceMemberLifecycleLegacy,
		store.WorkspaceMemberLifecyclePending,
		store.WorkspaceMemberLifecycleRetained,
	}

	// Flatten each active root once so we can match against every workspace.
	rootNodes := make([][]*TreeNode, len(roots))
	for i, r := range roots {
		rootNodes[i] = collectFlatTreeNodes(r)
	}

	// Step 1: Promote members belonging to live active trees or directly matching
	// collapsed live sessions back to 'active', and collect remaining non-legacy
	// AV candidates per workspace.
	type wsCandidates struct {
		ws      store.Workspace
		members []store.WorkspaceMember
	}
	var pendingWorkspaces []wsCandidates
	candidateAVSet := make(map[string]struct{})

	for _, ws := range workspaces {
		if len(ws.Members) == 0 {
			continue
		}
		coveredIdx := make([]bool, len(ws.Members))

		// Active trees in roots
		for i := range roots {
			nodes := rootNodes[i]
			treeMatched := false
			for mi, m := range ws.Members {
				for _, n := range nodes {
					if memberMatchesTreeNode(m, n) {
						treeMatched = true
						coveredIdx[mi] = true
						break
					}
				}
			}
			if !treeMatched {
				continue
			}
			var keys, avs []string
			needsPromote := false
			for mi, m := range ws.Members {
				if !coveredIdx[mi] {
					continue
				}
				// Re-check specifically against this root so unrelated covered rows aren't mixed.
				matchesThisRoot := false
				for _, n := range nodes {
					if memberMatchesTreeNode(m, n) {
						matchesThisRoot = true
						break
					}
				}
				if !matchesThisRoot {
					continue
				}
				if m.LifecycleState != store.WorkspaceMemberLifecycleActive {
					needsPromote = true
				}
				if m.MemberKey != "" {
					keys = append(keys, m.MemberKey)
				}
				if m.AVSessionID != "" {
					avs = append(avs, m.AVSessionID)
				}
			}
			if needsPromote && (len(keys) > 0 || len(avs) > 0) {
				updates = append(updates, store.WorkspaceLifecycleUpdate{
					WorkspaceID:  ws.ID,
					MemberKeys:   keys,
					AVSessionIDs: avs,
					FromStates:   nonActiveStates,
					ToState:      store.WorkspaceMemberLifecycleActive,
				})
			}
		}

		// Collapsed live sessions directly referenced by workspace_members
		var collapsedPromoteKeys, collapsedPromoteAVs []string
		for mi, m := range ws.Members {
			if coveredIdx[mi] {
				continue
			}
			for _, it := range collapsedLive {
				if memberMatchesInspectedLive(m, it) {
					coveredIdx[mi] = true
					if m.LifecycleState != store.WorkspaceMemberLifecycleActive {
						if m.MemberKey != "" {
							collapsedPromoteKeys = append(collapsedPromoteKeys, m.MemberKey)
						}
						if m.AVSessionID != "" {
							collapsedPromoteAVs = append(collapsedPromoteAVs, m.AVSessionID)
						}
					}
					break
				}
			}
		}
		if len(collapsedPromoteKeys) > 0 || len(collapsedPromoteAVs) > 0 {
			updates = append(updates, store.WorkspaceLifecycleUpdate{
				WorkspaceID:  ws.ID,
				MemberKeys:   collapsedPromoteKeys,
				AVSessionIDs: collapsedPromoteAVs,
				FromStates:   nonActiveStates,
				ToState:      store.WorkspaceMemberLifecycleActive,
			})
		}

		var cands []store.WorkspaceMember
		for mi, m := range ws.Members {
			if coveredIdx[mi] {
				continue
			}
			if m.AVSessionID == "" && strings.HasPrefix(m.MemberKey, "av:") {
				m.AVSessionID = strings.TrimSpace(strings.TrimPrefix(m.MemberKey, "av:"))
			}
			if m.AVSessionID == "" {
				// Pure shell / tmux-only session with no AgentsView history cannot
				// be reconstructed as a ghost tree.
				continue
			}
			if m.LifecycleState == store.WorkspaceMemberLifecycleLegacy {
				continue
			}
			cands = append(cands, m)
			candidateAVSet[m.AVSessionID] = struct{}{}
		}
		if len(cands) > 0 {
			pendingWorkspaces = append(pendingWorkspaces, wsCandidates{ws: ws, members: cands})
		}
	}

	commitUpdates := func() {
		if len(updates) == 0 {
			return
		}
		changedWS, err := b.store.SyncWorkspaceMemberLifecycles(ctx, updates)
		if err == nil && len(changedWS) > 0 && b.stateMachine != nil {
			b.stateMachine.BroadcastTreeUpdated("workspaces_updated")
		}
	}

	// Fast path: no inactive candidates across any workspace (zero extra AV/SQL work).
	if len(pendingWorkspaces) == 0 {
		commitUpdates()
		return nil
	}

	// Without a healthy AgentsView client, never transition active -> pending.
	if b.av == nil || avFetchFailed {
		commitUpdates()
		return nil
	}

	// Check lost/restoring sessions so a tmux server crash never triggers "all exited" prompts.
	// A stale historical 'lost' row whose conversation was later revived and cleanly exited
	// or killed (a newer 'exited'/'killed' archive row for the same AVSessionID) does not
	// suppress prompting.
	lostAVs := make(map[string]struct{})
	lostMaxIDByAV := make(map[string]int64)
	lostTmux := make(map[store.TmuxIdentity]struct{})
	supersededLostAVs := make(map[string]bool)
	// Right after the crash the rows are still 'active': the PTY bridges report the end of
	// their sessions at once, the archiver learns why on the next poll. An active row whose
	// session is not in this build's listing is unclassified until then (R4-tree-07). A
	// session destroyed in the UI is 'killed' before the tree is rebuilt.
	unclassifiedAVs := make(map[string]bool)
	unclassifiedTmux := make(map[store.TmuxIdentity]bool)
	goneStatuses := []string{store.ArchiveLost, store.ArchiveRestoring}
	if b.archiver != nil {
		goneStatuses = append(goneStatuses, store.ArchiveActive)
	}
	listed := make(map[store.TmuxIdentity]bool, len(inspected))
	for i := range inspected {
		s := &inspected[i].tmuxSess
		listed[store.TmuxIdentity{TmuxSessionID: s.ID, TmuxCreatedAt: s.CreatedAt}] = true
	}
	if archived, err := b.store.ListSessionArchive(ctx, goneStatuses...); err == nil {
		for _, row := range archived {
			if row.Status == store.ArchiveActive {
				if !listed[row.Identity()] {
					unclassifiedTmux[row.Identity()] = true
					if row.AVSessionID != "" {
						unclassifiedAVs[row.AVSessionID] = true
					}
				}
				continue
			}
			if row.AVSessionID != "" {
				lostAVs[row.AVSessionID] = struct{}{}
				if row.ID > lostMaxIDByAV[row.AVSessionID] {
					lostMaxIDByAV[row.AVSessionID] = row.ID
				}
			}
			if row.TmuxSessionID != "" {
				lostTmux[row.Identity()] = struct{}{}
			}
		}
	}
	if len(lostMaxIDByAV) > 0 {
		if ended, err := b.store.ListSessionArchive(ctx, store.ArchiveExited, store.ArchiveKilled); err == nil {
			for _, row := range ended {
				if row.AVSessionID == "" {
					continue
				}
				if lostID, ok := lostMaxIDByAV[row.AVSessionID]; ok && row.ID > lostID {
					delete(lostAVs, row.AVSessionID)
					supersededLostAVs[row.AVSessionID] = true
				}
			}
		}
	}

	// Step 2: Fetch AgentsView metadata and ancestor chains for inactive candidates,
	// collapsed live sessions (to detect trees still alive via collapsed descendants),
	// and lost sessions (to detect trees lost in a tmux crash).
	// Bypass negative-cache ("unknown ID") hits for inactive candidates so a recently
	// created session that was polled before AgentsView finished indexing it is re-checked.
	if inv, ok := b.av.(agentsview.UnknownCacheInvalidator); ok && inv != nil && len(candidateAVSet) > 0 {
		candIDs := make([]string, 0, len(candidateAVSet))
		for id := range candidateAVSet {
			candIDs = append(candIDs, id)
		}
		inv.InvalidateUnknown(candIDs)
	}
	frontier := make([]string, 0, len(candidateAVSet)+len(collapsedLive)+len(lostAVs))
	frontierSet := make(map[string]struct{})
	enqueue := func(id string) {
		if id == "" {
			return
		}
		if _, done := fetchedIDs[id]; done {
			return
		}
		if _, queued := frontierSet[id]; queued {
			return
		}
		frontierSet[id] = struct{}{}
		frontier = append(frontier, id)
	}
	enqueueWithParents := func(id string) {
		if id == "" {
			return
		}
		if _, done := fetchedIDs[id]; !done {
			enqueue(id)
			return
		}
		// Already fetched; ensure its parent chain is queued too.
		cur := id
		for step := 0; step < 64 && cur != ""; step++ {
			p := resolveParentAVID(cur)
			if p == "" || p == cur {
				break
			}
			if _, done := fetchedIDs[p]; !done {
				enqueue(p)
				break
			}
			cur = p
		}
	}

	for id := range candidateAVSet {
		enqueueWithParents(id)
	}
	for _, it := range collapsedLive {
		if it.detected != nil && it.detected.AVSessionID != "" {
			enqueueWithParents(it.detected.AVSessionID)
		}
	}
	for id := range lostAVs {
		enqueueWithParents(id)
	}
	for id := range unclassifiedAVs {
		enqueueWithParents(id)
	}
	// Conversations in the other panes of live sessions have no node, but they run.
	otherPaneAVs := make(map[string]bool)
	for i := range inspected {
		for _, id := range inspected[i].otherAVs {
			otherPaneAVs[id] = true
			enqueueWithParents(id)
		}
	}
	running := func(id string) bool {
		_, isLive := primaryByAV[id]
		_, isCollapsed := hiddenByAV[id]
		return isLive || isCollapsed || otherPaneAVs[id]
	}

	const maxDepth = 64
	fetchFailed := false
	for depth := 0; depth < maxDepth && len(frontier) > 0; depth++ {
		batch := frontier
		frontier = nil
		frontierSet = make(map[string]struct{})

		toFetch := make([]string, 0, len(batch))
		for _, id := range batch {
			if _, done := fetchedIDs[id]; !done {
				fetchedIDs[id] = struct{}{}
				toFetch = append(toFetch, id)
			}
		}
		if len(toFetch) == 0 {
			break
		}
		fetched, err := b.av.GetSessionsByIDs(ctx, toFetch)
		if err != nil {
			noteAV(err)
			fetchFailed = true
			break
		}
		for _, s := range fetched {
			if s.ID == "" || s.DeletedAt != "" {
				continue
			}
			avSessions[s.ID] = s
		}
		for _, id := range toFetch {
			if _, ok := avSessions[id]; !ok && !running(id) {
				continue
			}
			if p := resolveParentAVID(id); p != "" && p != id {
				enqueue(p)
			}
		}
	}
	if fetchFailed {
		commitUpdates()
		return nil
	}

	// Helper: walk ancestor chain from avID up to its canonical root AV ID.
	canonicalRootAV := func(avID string) string {
		cur := avID
		visited := map[string]bool{cur: true}
		for step := 0; step < maxDepth; step++ {
			p := resolveParentAVID(cur)
			if p == "" || p == cur || visited[p] {
				break
			}
			// Stop if parent metadata doesn't exist anywhere (deleted or unknown).
			if _, isAV := avSessions[p]; !isAV && !running(p) {
				break
			}
			visited[p] = true
			cur = p
		}
		return cur
	}

	// Build sets of canonical root AV IDs that are still live (active, collapsed or in
	// another pane) or lost/restoring in a tmux server crash.
	liveRootAVs := make(map[string]struct{})
	for avID := range primaryByAV {
		liveRootAVs[canonicalRootAV(avID)] = struct{}{}
	}
	for _, nodes := range rootNodes {
		for _, n := range nodes {
			if n.AVSessionID != "" {
				liveRootAVs[canonicalRootAV(n.AVSessionID)] = struct{}{}
			}
		}
	}
	for avID := range hiddenByAV {
		liveRootAVs[canonicalRootAV(avID)] = struct{}{}
	}
	for avID := range otherPaneAVs {
		liveRootAVs[canonicalRootAV(avID)] = struct{}{}
	}

	lostRootAVs := make(map[string]struct{})
	for avID := range lostAVs {
		lostRootAVs[canonicalRootAV(avID)] = struct{}{}
	}
	unclassifiedRootAVs := make(map[string]bool)
	for avID := range unclassifiedAVs {
		unclassifiedRootAVs[canonicalRootAV(avID)] = true
	}

	// Step 3: Per workspace, group inactive candidates by canonical root AV ID and
	// build pure-ghost trees.
	var result []*InactiveWorkspaceTree
	for _, entry := range pendingWorkspaces {
		ws := entry.ws
		groups := make(map[string][]store.WorkspaceMember)
		var groupOrder []string

		for _, m := range entry.members {
			if _, hasAV := avSessions[m.AVSessionID]; !hasAV {
				// Deleted or unknown in AgentsView -> cannot reconstruct ghost node.
				continue
			}
			rootAV := canonicalRootAV(m.AVSessionID)
			if _, isLiveTree := liveRootAVs[rootAV]; isLiveTree {
				// Belongs to a tree that still has a live or collapsed session:
				// keep it in 'active' rather than treating it as inactive.
				if m.LifecycleState != store.WorkspaceMemberLifecycleActive {
					updates = append(updates, store.WorkspaceLifecycleUpdate{
						WorkspaceID:  ws.ID,
						MemberKeys:   []string{m.MemberKey},
						AVSessionIDs: []string{m.AVSessionID},
						FromStates:   nonActiveStates,
						ToState:      store.WorkspaceMemberLifecycleActive,
					})
				}
				continue
			}
			if _, seen := groups[rootAV]; !seen {
				groupOrder = append(groupOrder, rootAV)
			}
			groups[rootAV] = append(groups[rootAV], m)
		}

		for _, rootAV := range groupOrder {
			members := groups[rootAV]
			if _, isLostTree := lostRootAVs[rootAV]; isLostTree {
				continue
			}
			hasLostMember := false
			for _, m := range members {
				if _, ok := lostAVs[m.AVSessionID]; ok {
					hasLostMember = true
					break
				}
				if m.TmuxSessionID != "" && !supersededLostAVs[m.AVSessionID] {
					if _, ok := lostTmux[store.TmuxIdentity{TmuxSessionID: m.TmuxSessionID, TmuxCreatedAt: m.TmuxCreatedAt}]; ok {
						hasLostMember = true
						break
					}
				}
			}
			if hasLostMember {
				continue
			}

			// Determine tree status in this workspace.
			hasActive := false
			hasPending := false
			undecided := contsFetchFailed || unclassifiedRootAVs[rootAV] // R4-tree-06, R4-tree-07
			for _, m := range members {
				if unclassifiedTmux[store.TmuxIdentity{TmuxSessionID: m.TmuxSessionID, TmuxCreatedAt: m.TmuxCreatedAt}] {
					undecided = true
				}
				switch m.LifecycleState {
				case store.WorkspaceMemberLifecycleActive:
					hasActive = true
				case store.WorkspaceMemberLifecyclePending:
					hasPending = true
				}
			}
			status := store.WorkspaceMemberLifecycleRetained
			if hasActive && !undecided || hasPending {
				status = store.WorkspaceMemberLifecyclePending
			}
			if hasActive && !undecided {
				var keys, avs []string
				for _, m := range members {
					if m.MemberKey != "" {
						keys = append(keys, m.MemberKey)
					}
					if m.AVSessionID != "" {
						avs = append(avs, m.AVSessionID)
					}
				}
				updates = append(updates, store.WorkspaceLifecycleUpdate{
					WorkspaceID:  ws.ID,
					MemberKeys:   keys,
					AVSessionIDs: avs,
					FromStates:   []string{store.WorkspaceMemberLifecycleActive, store.WorkspaceMemberLifecycleRetained},
					ToState:      store.WorkspaceMemberLifecyclePending,
				})
			}

			// Build pure-ghost tree for (ws, rootAV) from all member AV IDs + their ancestor chains.
			ghostByKey := make(map[string]*TreeNode)
			ghostParentEdge := make(map[string]string)
			resolved := make(map[string]bool)

			var ensureGhostChain func(avID string, depth int, pathVisited map[string]bool) string
			ensureGhostChain = func(avID string, depth int, pathVisited map[string]bool) string {
				if avID == "" || depth >= maxDepth || pathVisited[avID] {
					return ""
				}
				if _, ok := avSessions[avID]; !ok {
					return ""
				}
				key := "av:" + avID
				if resolved[avID] {
					return key
				}
				pathVisited[avID] = true
				if _, exists := ghostByKey[key]; !exists {
					ghostByKey[key] = buildGhostNode(avID)
				}
				if pAV := resolveParentAVID(avID); pAV != "" && pAV != avID {
					if parentKey := ensureGhostChain(pAV, depth+1, pathVisited); parentKey != "" && !wouldCreateCycle(key, parentKey, ghostParentEdge) {
						ghostParentEdge[key] = parentKey
					}
				}
				delete(pathVisited, avID)
				resolved[avID] = true
				return key
			}

			for _, m := range members {
				ensureGhostChain(m.AVSessionID, 0, make(map[string]bool))
			}

			orderedKeys := make([]string, 0, len(ghostByKey))
			for k := range ghostByKey {
				orderedKeys = append(orderedKeys, k)
			}
			sort.Strings(orderedKeys)

			var treeRoots []*TreeNode
			for _, k := range orderedKeys {
				n := ghostByKey[k]
				pKey := ghostParentEdge[k]
				if pKey == "" || pKey == k {
					treeRoots = append(treeRoots, n)
					continue
				}
				parentNode, ok := ghostByKey[pKey]
				if !ok || wouldCreateCycle(k, pKey, ghostParentEdge) {
					treeRoots = append(treeRoots, n)
					continue
				}
				n.ParentNodeKey = pKey
				parentNode.Children = append(parentNode.Children, n)
			}
			if len(treeRoots) == 0 {
				continue
			}

			if includeExitedChildren && b.av != nil {
				b.expandExitedChildren(
					ctx,
					treeRoots,
					avSessions,
					fetchedIDs,
					childLinks,
					primaryByAV,
					hiddenByAV,
					resolveParentAVID,
					buildGhostNode,
					noteAV,
				)
			}

			applyManualOrder(treeRoots, "", b.store.SessionOrder())
			sortTreeRecursive(treeRoots)
			for _, r := range treeRoots {
				result = append(result, &InactiveWorkspaceTree{
					WorkspaceID: ws.ID,
					TreeKey:     r.NodeKey,
					Status:      status,
					Root:        r,
				})
			}
		}
	}

	commitUpdates()

	sort.SliceStable(result, func(i, j int) bool {
		if result[i].WorkspaceID != result[j].WorkspaceID {
			return NaturalLess(result[i].WorkspaceID, result[j].WorkspaceID)
		}
		if result[i].TreeKey != result[j].TreeKey {
			return compareTreeNodes(result[i].Root, result[j].Root)
		}
		return false
	})
	return result
}
