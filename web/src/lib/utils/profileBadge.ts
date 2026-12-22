import type { TreeNode } from '../types';

type BadgeNode = Pick<TreeNode, 'agent_type' | 'profile_id' | 'profile_color'>;

/** Color of a session's agent / account badge. */
export function badgeColor(n: BadgeNode): string {
  if (n.profile_color) return n.profile_color;
  if (n.agent_type === 'claude') return '#d98a36';
  if (n.agent_type === 'codex') return '#10b981';
  if (n.agent_type === 'shell') return '#748094';
  if (n.agent_type === 'agy') return '#5b8def';
  return '#748094';
}

/** Text of a session's agent / account badge. */
export function badgeLabel(n: BadgeNode): string {
  if (n.profile_id) return n.profile_id;
  if (n.agent_type === 'claude') return 'claude';
  if (n.agent_type === 'codex') return 'codex';
  if (n.agent_type === 'shell') return 'sh';
  return n.agent_type || 'term';
}
