import {
  buildWorkspaceMembersForTree,
  flattenTree,
  memberMatchesNode,
} from '../stores/app.svelte';
import type { TreeNode, WorkspaceMember } from '../types';

/**
 * R4-webui-04: which session trees are ticked in the workspace dialog.
 *
 * Only what the user ticked or unticked is recorded; every other tree follows the workspace's
 * members as they are now. A node_key is no identity for this: a new session's `tmux:` key
 * becomes `av:` once AgentsView lists it, `/clear` changes it, and a tree splits when its root
 * is killed. A choice therefore remembers the sessions of the tree the way a workspace does
 * (tmux id + creation time, or AV id).
 */
export interface TreeChoice {
  sessions: WorkspaceMember[];
  checked: boolean;
}

export function chooseTree(root: TreeNode, checked: boolean): TreeChoice {
  return { sessions: buildWorkspaceMembersForTree([root], root), checked };
}

/**
 * Whether `root` is ticked, given the user's choices (newest first) and the workspace members.
 * A choice made for this tree decides. A tree that was only split or merged since is judged by
 * its sessions: as in a workspace, one session that belongs pulls in the whole tree.
 */
export function isTreeChecked(
  root: TreeNode,
  choices: readonly TreeChoice[],
  members: readonly WorkspaceMember[],
): boolean {
  const choiceFor = (node: TreeNode) =>
    choices.find((choice) => choice.sessions.some((session) => memberMatchesNode(session, node)));
  const own = choiceFor(root);
  if (own) return own.checked;
  return flattenTree([root]).some(
    (node) => choiceFor(node)?.checked ?? members.some((member) => memberMatchesNode(member, node)),
  );
}
