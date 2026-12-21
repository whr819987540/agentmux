package tree

import (
	"context"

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
