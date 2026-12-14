import { describe, expect, it } from 'vitest';
import type { TreeNode } from '../types';
import { findAdjacentListTerminal, listVisibleTerminals, revealTreeRow } from './listNavigation';

function live(key: string, children: TreeNode[] = []): TreeNode {
  return {
    node_key: key,
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#888',
    title: key,
    project: 'proj',
    project_color: '#888',
    cwd: '/tmp',
    state: 'idle',
    unread_done: false,
    tmux_session_id: `$${key}`,
    children,
  };
}

function ghost(key: string, children: TreeNode[] = []): TreeNode {
  return { ...live(key, children), kind: 'ghost', tmux_session_id: undefined };
}

// a
// ├─ a1
// │  └─ a1x
// └─ g (ghost)
//    └─ g1
// b
const roots = [live('a', [live('a1', [live('a1x')]), ghost('g', [live('g1')])]), live('b')];
const none = new Set<string>();

function keys(nodes: TreeNode[]): string[] {
  return nodes.map((n) => n.node_key);
}

function next(selected: string, folded = none, delta: 1 | -1 = 1): string | undefined {
  return findAdjacentListTerminal(roots, folded, `$${selected}`, selected, delta)?.node_key;
}

describe('listVisibleTerminals', () => {
  it('lists live terminals in sidebar order, parents before children, skipping ghosts', () => {
    expect(keys(listVisibleTerminals(roots))).toEqual(['a', 'a1', 'a1x', 'g1', 'b']);
  });

  it('skips rows hidden inside folded subtrees', () => {
    expect(keys(listVisibleTerminals(roots, new Set(['a1', 'g'])))).toEqual(['a', 'a1', 'b']);
    expect(keys(listVisibleTerminals(roots, new Set(['a'])))).toEqual(['a', 'b']);
  });
});

describe('findAdjacentListTerminal', () => {
  it('moves down and up the list', () => {
    expect(next('a')).toBe('a1');
    expect(next('a1x')).toBe('g1');
    expect(next('g1', none, -1)).toBe('a1x');
    expect(next('a1', none, -1)).toBe('a');
  });

  it('wraps around at both ends', () => {
    expect(next('b')).toBe('a');
    expect(next('a', none, -1)).toBe('b');
  });

  it('jumps over folded subtrees', () => {
    expect(next('a', new Set(['a']))).toBe('b');
    expect(next('b', new Set(['a']), -1)).toBe('a');
    expect(next('a1', new Set(['a1']))).toBe('g1');
  });

  it('starts at the top (down) or bottom (up) without a selection in the list', () => {
    expect(findAdjacentListTerminal(roots, none, '', '', 1)?.node_key).toBe('a');
    expect(findAdjacentListTerminal(roots, none, '', '', -1)?.node_key).toBe('b');
    expect(findAdjacentListTerminal(roots, none, '$elsewhere', 'elsewhere', 1)?.node_key).toBe('a');
  });

  it('anchors on a selected ghost row', () => {
    expect(findAdjacentListTerminal(roots, none, '', 'g', 1)?.node_key).toBe('g1');
    expect(findAdjacentListTerminal(roots, none, '', 'g', -1)?.node_key).toBe('a1x');
  });

  it('anchors on a selection hidden inside a folded subtree', () => {
    const folded = new Set(['a1']);
    expect(next('a1x', folded)).toBe('g1');
    expect(next('a1x', folded, -1)).toBe('a1');
  });

  it('prefers the tmux session match over a stale node key', () => {
    expect(findAdjacentListTerminal(roots, none, '$a1x', 'a', 1)?.node_key).toBe('g1');
  });

  it('returns null when there is no other terminal to move to', () => {
    expect(findAdjacentListTerminal([live('solo')], none, '$solo', 'solo', 1)).toBeNull();
    expect(findAdjacentListTerminal([ghost('g')], none, '', '', 1)).toBeNull();
    expect(findAdjacentListTerminal([], none, '', '', -1)).toBeNull();
  });
});

describe('revealTreeRow', () => {
  function setup(rowTop: number, rowBottom: number) {
    const viewport = document.createElement('div');
    viewport.className = 'tree-scroll';
    const row = document.createElement('div');
    viewport.appendChild(row);
    viewport.scrollTop = 100;
    viewport.getBoundingClientRect = () => ({ top: 50, bottom: 350 }) as DOMRect;
    row.getBoundingClientRect = () => ({ top: rowTop, bottom: rowBottom }) as DOMRect;
    return { viewport, row };
  }

  it('scrolls up just enough for a row above the viewport', () => {
    const { viewport, row } = setup(20, 50);
    revealTreeRow(row);
    expect(viewport.scrollTop).toBe(70);
  });

  it('scrolls down just enough for a row below the viewport', () => {
    const { viewport, row } = setup(340, 370);
    revealTreeRow(row);
    expect(viewport.scrollTop).toBe(120);
  });

  it('leaves a fully visible row alone', () => {
    const { viewport, row } = setup(100, 130);
    revealTreeRow(row);
    expect(viewport.scrollTop).toBe(100);
  });
});
