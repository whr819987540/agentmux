import { describe, expect, it } from 'vitest';
import type { TreeNode } from '../types';
import { filterTreeByQuery, nodeMatchesQuery, rankQuickSwitchNodes } from './treeSearch';

function node(key: string, overrides: Partial<TreeNode> = {}, children: TreeNode[] = []): TreeNode {
  return {
    node_key: key,
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '',
    title: key,
    project: 'agentmux',
    project_color: '',
    cwd: '/tmp',
    tmux_session_id: `$${key.replace(/\D/g, '') || '0'}`,
    tmux_session_name: `sess-${key}`,
    state: 'idle',
    unread_done: false,
    children,
    ...overrides,
  };
}

describe('R3-M-13: session search', () => {
  it('matches every token against title, tmux name, project and $ID ($ tokens exactly)', () => {
    const n = node('n3', { title: 'Fix login bug', project: 'web-shop', tmux_session_id: '$31' });
    expect(nodeMatchesQuery(n, 'login')).toBe(true);
    expect(nodeMatchesQuery(n, 'LOGIN shop')).toBe(true);
    expect(nodeMatchesQuery(n, 'sess-n3')).toBe(true);
    expect(nodeMatchesQuery(n, 'login backend')).toBe(false);
    expect(nodeMatchesQuery(n, '$31')).toBe(true);
    expect(nodeMatchesQuery(n, '$3')).toBe(false);
    expect(nodeMatchesQuery(n, '   ')).toBe(false);
  });

  it('keeps the matches with their ancestors, drops the rest, and shares unchanged subtrees', () => {
    const leaf = node('n4', { title: 'deploy script' });
    const keep = node('n5', { title: 'deploy docs' });
    const other = node('n6', { title: 'unrelated' });
    const parent = node('n2', { title: 'parent' }, [leaf, other]);
    const untouched = node('n7', { title: 'deploy root' }, [keep]);
    const roots = [node('n1', { title: 'root' }, [parent]), untouched, node('n8', { title: 'nothing' })];

    expect(filterTreeByQuery(roots, '')).toBe(roots);
    const out = filterTreeByQuery(roots, 'deploy');
    expect(out.map((r) => r.node_key)).toEqual(['n1', 'n7']);
    expect(out[0].children[0].node_key).toBe('n2');
    expect(out[0].children[0].children.map((c) => c.node_key)).toEqual(['n4']);
    // A subtree where everything matches keeps its identity.
    expect(out[1]).toBe(untouched);
  });

  it('quick switch: live terminals only, waiting first, then unread, then most recently visited', () => {
    const nodes = [
      node('n1', { title: 'alpha' }),
      node('n2', { title: 'beta', state: 'done' }),
      node('n3', { title: 'gamma', state: 'waiting_input' }),
      node('n4', { title: 'delta' }),
      node('g5', { title: 'ghost', kind: 'ghost', tmux_session_id: undefined }),
    ];
    const order = (query: string, recent: string[] = []) =>
      rankQuickSwitchNodes(nodes, query, recent).map((n) => n.title);
    expect(order('')).toEqual(['gamma', 'beta', 'alpha', 'delta']);
    expect(order('', ['$4', '$1'])).toEqual(['gamma', 'beta', 'delta', 'alpha']);
    // A better text match wins within the same urgency group.
    expect(order('a', [])).toEqual(['gamma', 'beta', 'alpha', 'delta']);
    expect(order('delta')).toEqual(['delta']);
    expect(order('$3')).toEqual(['gamma']);
    expect(order('ghost')).toEqual([]);
  });

  it('quick switch ranks manually highlighted sessions after waiting/unread and before normal idle sessions', () => {
    const nodes = [
      node('n1', { title: 'alpha' }),
      node('n2', { title: 'beta', state: 'done' }),
      node('n3', { title: 'gamma', state: 'waiting_input' }),
      node('n4', { title: 'delta', state: 'shell', highlighted: true }),
    ];
    const titles = rankQuickSwitchNodes(nodes, '').map((n) => n.title);
    expect(titles).toEqual(['gamma', 'beta', 'delta', 'alpha']);
  });
});

describe('session search with note titles', () => {
  it('keeps a session (and its ancestors) whose note title matches', () => {
    const child = node('c1', { title: 'worker' });
    const other = node('o2', { title: 'unrelated' });
    const root = node('r1', { title: 'root' }, [child, other]);
    const noteTitles: Record<string, string> = { c1: '接口设计 review' };
    const out = filterTreeByQuery([root], '设计', (n, tokens) =>
      tokens.every((t) => (noteTitles[n.node_key] ?? '').toLowerCase().includes(t)),
    );
    expect(out).toHaveLength(1);
    expect(out[0].children.map((c) => c.node_key)).toEqual(['c1']);
    expect(filterTreeByQuery([root], '设计')).toEqual([]);
  });
});
