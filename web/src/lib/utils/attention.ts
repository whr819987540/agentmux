import type { TreeNode } from '../types';

/**
 * R3-M-09: the two kinds of "needs you" a session can signal. They used to be one number
 * ("待处理") painted in the approval orange even when nothing waited for input:
 * - waiting: the agent waits for an approval or input (`waiting_input`), urgent;
 * - unread: a turn finished (`done` / `unread_done`) and nobody looked at it yet.
 */
export interface AttentionCounts {
  waiting: number;
  unread: number;
}

export function isWaitingNode(node: TreeNode): boolean {
  return node.kind === 'live' && node.state === 'waiting_input';
}

/** A finished turn nobody looked at (never counted together with waiting). */
export function isUnreadNode(node: TreeNode): boolean {
  return (
    node.kind === 'live' &&
    node.state !== 'waiting_input' &&
    (node.state === 'done' || Boolean(node.unread_done))
  );
}

/** Counts waiting / unread live sessions in `nodes` and all their descendants. */
export function countAttention(nodes: readonly TreeNode[] | undefined): AttentionCounts {
  const out: AttentionCounts = { waiting: 0, unread: 0 };
  const walk = (list: readonly TreeNode[]) => {
    for (const node of list) {
      if (isWaitingNode(node)) out.waiting += 1;
      else if (isUnreadNode(node)) out.unread += 1;
      if (node.children?.length) walk(node.children);
    }
  };
  if (nodes?.length) walk(nodes);
  return out;
}

/** Counts manually highlighted live sessions in `nodes` and all their descendants. */
export function countHighlighted(nodes: readonly TreeNode[] | undefined): number {
  let count = 0;
  const walk = (list: readonly TreeNode[]) => {
    for (const node of list) {
      if (node.kind === 'live' && node.highlighted) count += 1;
      if (node.children?.length) walk(node.children);
    }
  };
  if (nodes?.length) walk(nodes);
  return count;
}

export const BASE_DOCUMENT_TITLE = 'AgentMux — 会话驾驶舱';

/**
 * R3-L-10: the tab title carries the counts so a background tab still says something is
 * waiting: "(2 等待 · 1 未读) AgentMux — 会话驾驶舱".
 */
export function formatAttentionTitle(counts: AttentionCounts, base = BASE_DOCUMENT_TITLE): string {
  const parts: string[] = [];
  if (counts.waiting > 0) parts.push(`${counts.waiting} 等待`);
  if (counts.unread > 0) parts.push(`${counts.unread} 未读`);
  return parts.length > 0 ? `(${parts.join(' · ')}) ${base}` : base;
}

export type AttentionLevel = 'none' | 'unread' | 'waiting';

export function attentionLevel(counts: AttentionCounts): AttentionLevel {
  if (counts.waiting > 0) return 'waiting';
  if (counts.unread > 0) return 'unread';
  return 'none';
}

const FAVICON_BADGE_COLORS: Record<Exclude<AttentionLevel, 'none'>, string> = {
  waiting: '#f59e0b',
  unread: '#22c55e',
};

/**
 * R3-L-10: the tab icon (an SVG data URL): the AgentMux mark, plus an orange dot while a
 * session waits for input or a green one while only finished turns are unread.
 */
export function buildAttentionFavicon(level: AttentionLevel): string {
  const badge =
    level === 'none'
      ? ''
      : `<circle cx="24" cy="8" r="7" fill="${FAVICON_BADGE_COLORS[level]}" stroke="#0f1115" stroke-width="2"/>`;
  const svg =
    '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32">' +
    '<rect x="2" y="2" width="28" height="28" rx="7" fill="#1f2430"/>' +
    '<path d="M9 21l5-5-5-5M16 22h7" fill="none" stroke="#8fb4ff" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"/>' +
    badge +
    '</svg>';
  return `data:image/svg+xml,${encodeURIComponent(svg)}`;
}

/** R3-L-10: the browser's notification permission, in the UI's language. */
export function notificationPermissionLabel(permission: NotificationPermission | 'unsupported'): {
  text: string;
  hint: string;
} {
  switch (permission) {
    case 'granted':
      return { text: '已允许', hint: '' };
    case 'denied':
      return {
        text: '已被浏览器拒绝',
        hint: '请点击地址栏左侧的站点信息图标，在「通知」一项中改为允许后刷新页面',
      };
    case 'unsupported':
      return { text: '当前浏览器不支持', hint: '' };
    default:
      return { text: '尚未授权', hint: '' };
  }
}
