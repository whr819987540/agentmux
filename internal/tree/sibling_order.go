package tree

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
)

// Order of sibling sessions.
//
// Siblings are ordered by title (compareTreeNodes) until the user arranges them by hand;
// the arranged ones then come first, in that order, and sessions that join later follow
// by title. Whether a session is live never matters, so destroying or reviving a
// terminal leaves its node where it is.

var (
	// ErrOrderNodeNotFound means a session to reorder is not in the current tree.
	ErrOrderNodeNotFound = errors.New("session is not in the tree")
	// ErrNotSiblings means the two sessions do not share a parent.
	ErrNotSiblings = errors.New("sessions are not siblings")
)

// orderLookup finds the manual position of a node in one sibling group.
type orderLookup struct {
	exact  map[store.SessionOrderEntry]int
	byAV   map[string]int
	byTmux map[store.TmuxIdentity]int
}

func newOrderLookup(entries []store.SessionOrderEntry) orderLookup {
	l := orderLookup{
		exact:  make(map[store.SessionOrderEntry]int, len(entries)),
		byAV:   make(map[string]int, len(entries)),
		byTmux: make(map[store.TmuxIdentity]int, len(entries)),
	}
	for i, e := range entries {
		l.exact[e] = i
		if _, seen := l.byAV[e.AVSessionID]; e.AVSessionID != "" && !seen {
			l.byAV[e.AVSessionID] = i
		}
		if e.TmuxSessionID != "" {
			l.byTmux[store.TmuxIdentity{TmuxSessionID: e.TmuxSessionID, TmuxCreatedAt: e.TmuxCreatedAt}] = i
		}
	}
	return l
}

func (l orderLookup) index(n *TreeNode) (int, bool) {
	e := orderEntry(n)
	if i, ok := l.exact[e]; ok {
		return i, true
	}
	if i, ok := l.byAV[e.AVSessionID]; ok {
		return i, true
	}
	i, ok := l.byTmux[store.TmuxIdentity{TmuxSessionID: e.TmuxSessionID, TmuxCreatedAt: e.TmuxCreatedAt}]
	return i, ok
}

func orderEntry(n *TreeNode) store.SessionOrderEntry {
	return store.SessionOrderEntry{
		AVSessionID:   n.AVSessionID,
		TmuxSessionID: n.TmuxSessionID,
		TmuxCreatedAt: n.TmuxCreatedAt,
	}
}

// applyManualOrder marks the children of parentAVID ("" for roots), and everything below
// them, with their manual positions. Call it before sortTreeRecursive.
func applyManualOrder(nodes []*TreeNode, parentAVID string, order store.SessionOrder) {
	if len(order) == 0 {
		return
	}
	if entries := order[parentAVID]; len(entries) > 0 {
		lookup := newOrderLookup(entries)
		for _, n := range nodes {
			if i, ok := lookup.index(n); ok {
				n.manualPos = i + 1
				n.ManualOrder = true
			}
		}
	}
	for _, n := range nodes {
		if n.AVSessionID != "" {
			applyManualOrder(n.Children, n.AVSessionID, order)
		}
	}
}

// assignRootOrder numbers all top-level trees, the exited ones of workspaces included, so
// clients can put both kinds of a workspace's trees into one order.
func assignRootOrder(roots []*TreeNode, inactive []*InactiveWorkspaceTree) {
	for i, n := range allRoots(roots, inactive) {
		n.OrderIndex = i + 1
	}
}

func allRoots(roots []*TreeNode, inactive []*InactiveWorkspaceTree) []*TreeNode {
	all := slices.Clone(roots)
	for _, t := range inactive {
		all = append(all, t.Root)
	}
	sort.SliceStable(all, func(i, j int) bool { return compareTreeNodes(all[i], all[j]) })
	return all
}

// syncSessionOrder keeps the manual order attached to the live sessions while their
// identities change (see store.SyncSessionOrder).
func (b *Builder) syncSessionOrder(ctx context.Context, inspected []inspectedLive) {
	if b.store == nil || len(b.store.SessionOrder()) == 0 {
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
	_ = b.store.SyncSessionOrder(ctx, live) // retried by the next poll
}

// recordLiveTitles remembers the titles of live conversations, for their nodes to keep
// after the terminal is gone. Only titles resolved with the conversation's AgentsView
// metadata count: without it a title is a stand-in.
func (b *Builder) recordLiveTitles(ctx context.Context, live []state.LiveSessionInfo, avSessions map[string]agentsview.Session) {
	if b.store == nil {
		return
	}
	titles := make(map[string]store.SessionTitle, len(live))
	for _, l := range live {
		s, ok := avSessions[l.AVSessionID]
		if !ok || l.NodeKey != "av:"+l.AVSessionID {
			continue
		}
		titles[l.AVSessionID] = store.SessionTitle{Title: l.Title, AVDisplayName: strings.TrimSpace(s.DisplayName)}
	}
	_ = b.store.RecordSessionTitles(ctx, titles) // retried by the next poll
}

// ghostTitle is the title of an exited session: the one it last showed while live, unless
// it was renamed in AgentsView since.
func (b *Builder) ghostTitle(s agentsview.Session, fallback string) string {
	if last, ok := b.store.SessionTitle(s.ID); ok {
		if dn := strings.TrimSpace(s.DisplayName); dn == "" || dn == last.AVDisplayName {
			return last.Title
		}
	}
	return resolveGhostTitle(s, fallback)
}

// MoveSibling puts the session nodeKey directly before or after its sibling targetKey and
// keeps the whole group in that order from then on. The group is taken from the full
// tree, so siblings the client does not show (exited, filtered out) keep their place.
func (b *Builder) MoveSibling(ctx context.Context, nodeKey, targetKey string, before bool) error {
	if b.store == nil {
		return errors.New("store unavailable")
	}
	b.reorderMu.Lock()
	defer b.reorderMu.Unlock()

	roots, err := b.currentRoots(ctx)
	if err != nil {
		return err
	}
	parentAVID, siblings, node, ok := findSiblings(roots, "", nodeKey)
	if !ok {
		return ErrOrderNodeNotFound
	}
	target := indexOfNode(siblings, targetKey)
	if target < 0 {
		if _, _, _, ok := findSiblings(roots, "", targetKey); !ok {
			return ErrOrderNodeNotFound
		}
		return ErrNotSiblings
	}
	if target == node {
		return nil
	}

	stored := b.store.SessionOrder()[parentAVID]
	entries, at := mergeStoredOrder(siblings, stored)
	moved := entries[at[node]]
	from, to := at[node], at[target]
	entries = slices.Delete(entries, from, from+1)
	if from < to {
		to--
	}
	if !before {
		to++
	}
	if to == from {
		return nil // already there: keep a group in default order that way
	}
	entries = slices.Insert(entries, to, moved)
	if err := b.store.SetSessionOrder(ctx, parentAVID, entries); err != nil {
		return err
	}
	b.broadcastReordered()
	return nil
}

// ResetSiblingOrder puts the siblings of nodeKey (itself included) back to the default
// order.
func (b *Builder) ResetSiblingOrder(ctx context.Context, nodeKey string) error {
	if b.store == nil {
		return errors.New("store unavailable")
	}
	b.reorderMu.Lock()
	defer b.reorderMu.Unlock()

	roots, err := b.currentRoots(ctx)
	if err != nil {
		return err
	}
	parentAVID, _, _, ok := findSiblings(roots, "", nodeKey)
	if !ok {
		return ErrOrderNodeNotFound
	}
	if len(b.store.SessionOrder()[parentAVID]) == 0 {
		return nil
	}
	if err := b.store.SetSessionOrder(ctx, parentAVID, nil); err != nil {
		return err
	}
	b.broadcastReordered()
	return nil
}

func (b *Builder) broadcastReordered() {
	if b.stateMachine != nil {
		b.stateMachine.BroadcastTreeUpdated("sessions_reordered")
	}
}

// currentRoots builds the full tree now (a shared build may be up to a second old) and
// returns all top-level nodes in order, those of exited workspace trees included.
func (b *Builder) currentRoots(ctx context.Context) ([]*TreeNode, error) {
	res, err := b.build(ctx, BuildOptions{IncludeExitedChildren: true})
	if err != nil {
		return nil, err
	}
	// An exited tree is listed once per workspace that holds it.
	seen := map[string]bool{}
	return slices.DeleteFunc(allRoots(res.Tree.Roots, res.Tree.InactiveWorkspaceTrees), func(n *TreeNode) bool {
		dup := seen[n.NodeKey]
		seen[n.NodeKey] = true
		return dup
	}), nil
}

// findSiblings searches nodes, the children of parentAVID, and everything below them for
// key. It returns the parent's AgentsView session ID ("" for the root level), all of its
// children and the index of the match among them.
func findSiblings(nodes []*TreeNode, parentAVID, key string) (string, []*TreeNode, int, bool) {
	if i := indexOfNode(nodes, key); i >= 0 {
		return parentAVID, nodes, i, true
	}
	for _, n := range nodes {
		if parent, siblings, i, ok := findSiblings(n.Children, n.AVSessionID, key); ok {
			return parent, siblings, i, true
		}
	}
	return "", nil, 0, false
}

func indexOfNode(nodes []*TreeNode, key string) int {
	return slices.IndexFunc(nodes, func(n *TreeNode) bool { return matchesNodeKey(n, key) })
}

// matchesNodeKey also accepts the tmux:<sid>:<created> key a session had before
// AgentsView knew its conversation: the client's tree may be that old.
func matchesNodeKey(n *TreeNode, key string) bool {
	if key == "" {
		return false
	}
	return n.NodeKey == key ||
		n.TmuxSessionID != "" && key == "tmux:"+n.TmuxSessionID+":"+strconv.FormatInt(n.TmuxCreatedAt, 10)
}

// mergeStoredOrder lists the whole sibling group: the siblings in tree order plus the
// stored entries no sibling matches (a destroyed tree outside every workspace, a collapsed
// session, or an exited one while AgentsView is down) at the place they had. at[i] is the
// index of siblings[i] in the result.
func mergeStoredOrder(siblings []*TreeNode, stored []store.SessionOrderEntry) (entries []store.SessionOrderEntry, at []int) {
	lookup := newOrderLookup(stored)
	matched := make([]bool, len(stored))
	for _, n := range siblings {
		if i, ok := lookup.index(n); ok {
			matched[i] = true
		}
	}
	next := 0 // stored entries before this one are placed
	placeAbsent := func(until int) {
		for ; next < until; next++ {
			if !matched[next] {
				entries = append(entries, stored[next])
			}
		}
	}
	at = make([]int, len(siblings))
	for i, n := range siblings {
		if pos, ok := lookup.index(n); ok {
			placeAbsent(pos)
		} else {
			placeAbsent(len(stored)) // unarranged siblings come after all arranged ones
		}
		at[i] = len(entries)
		entries = append(entries, orderEntry(n))
	}
	placeAbsent(len(stored))
	return entries, at
}
