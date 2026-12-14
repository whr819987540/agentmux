import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildWsUrl } from '../api';
import type { TreeNode, TreeResponse } from '../types';
import {
  AppStore,
  historyEntryMatchesNode,
  pushTerminalHistory,
  resolveLiveHistoryEntry,
  resolveSelectedNode,
} from './app.svelte';

function makeNode(overrides: Partial<TreeNode>): TreeNode {
  return {
    node_key: 'tmux:$1:100',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '#1565C0',
    title: 'session',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function tree(roots: TreeNode[]): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: ['agentmux'], synced_at: '' };
}

// Before: agent X runs in `$3` (created at 100); a plain shell S runs in `$5`.
const X_BEFORE = makeNode({ node_key: 'av:agy:X', tmux_session_id: '$3', tmux_created_at: 100, title: 'X' });
const SHELL_BEFORE = makeNode({ node_key: 'tmux:$5:150', tmux_session_id: '$5', tmux_created_at: 150, title: 'S' });
// After a tmux server restart and auto-restore: X is `$4`; `$3` and `$5` belong to new sessions.
const Z_AFTER = makeNode({ node_key: 'tmux:$3:200', tmux_session_id: '$3', tmux_created_at: 200, title: 'Z' });
const X_AFTER = makeNode({ node_key: 'av:agy:X', tmux_session_id: '$4', tmux_created_at: 300, title: 'X' });
const W_AFTER = makeNode({ node_key: 'tmux:$5:400', tmux_session_id: '$5', tmux_created_at: 400, title: 'W' });
const AFTER = tree([Z_AFTER, X_AFTER, W_AFTER]);

function applySnapshot(store: AppStore, t: TreeResponse): void {
  (store as unknown as { applyTreeSnapshot(next: TreeResponse): void }).applyTreeSnapshot(t);
}

describe('Round 3 Batch C: R3-M-04 (Web) `$N` + creation time as the session identity', () => {
  beforeEach(() => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response('{}', { status: 200 })),
    );
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('resolveSelectedNode never resolves a reused `$N` to another session', () => {
    expect(resolveSelectedNode(AFTER, '$3', 'av:agy:X', 100)?.title).toBe('X');
    expect(resolveSelectedNode(AFTER, '$5', 'tmux:$5:150', 150)).toBeNull();
    // Unknown creation time (older server, or a session just created): `$N` alone still works.
    expect(resolveSelectedNode(AFTER, '$3', '', 0)?.title).toBe('Z');
    expect(resolveSelectedNode(tree([makeNode({ tmux_session_id: '$3' })]), '$3', '', 100)).not.toBeNull();
  });

  it('a snapshot after a tmux restart moves the selection to the same agent, not to the reused `$N`', async () => {
    const store = new AppStore();
    applySnapshot(store, tree([X_BEFORE, SHELL_BEFORE]));
    await store.selectNode(X_BEFORE);
    expect(store.selectedTmuxCreatedAt).toBe(100);
    const keyBefore = store.terminalSessionKey;

    applySnapshot(store, AFTER);
    expect(store.selectedTmuxSessionID).toBe('$4');
    expect(store.selectedTmuxCreatedAt).toBe(300);
    expect(store.selectedNode?.title).toBe('X');
    expect(store.terminalSessionKey).not.toBe(keyBefore);
  });

  it('a selected plain shell whose `$N` was reused is cleared instead of following the new session', async () => {
    const store = new AppStore();
    applySnapshot(store, tree([X_BEFORE, SHELL_BEFORE]));
    await store.selectNode(SHELL_BEFORE);

    applySnapshot(store, AFTER);
    expect(store.selectedNode?.title).not.toBe('W');
    expect(store.selectedTmuxSessionID).not.toBe('$5');
  });

  it('the same `$N` coming back as a new session rebuilds the terminal (key changes)', async () => {
    const store = new AppStore();
    applySnapshot(store, tree([X_BEFORE]));
    await store.selectNode(X_BEFORE);
    const keyBefore = store.terminalSessionKey;

    // X restored and handed `$3` again, with a new creation time.
    applySnapshot(store, tree([{ ...X_BEFORE, tmux_created_at: 500 }]));
    expect(store.selectedTmuxSessionID).toBe('$3');
    expect(store.selectedTmuxCreatedAt).toBe(500);
    expect(store.terminalSessionKey).not.toBe(keyBefore);
  });

  it('learning the creation time of a just-created session does not rebuild its terminal', () => {
    const store = new AppStore();
    store.selectedTmuxSessionID = '$7';
    store.selectedNodeKey = 'tmux:$7:0';
    const keyBefore = store.terminalSessionKey;
    applySnapshot(store, tree([makeNode({ node_key: 'tmux:$7:700', tmux_session_id: '$7', tmux_created_at: 700 })]));
    expect(store.selectedTmuxCreatedAt).toBe(700);
    expect(store.terminalSessionKey).toBe(keyBefore);
  });

  it('navigation history resolves entries by `$N` + creation time, then by node key', () => {
    const entry = { tmuxSessionId: '$3', tmuxCreatedAt: 100, nodeKey: 'av:agy:X', title: 'X', project: '' };
    expect(resolveLiveHistoryEntry(AFTER, entry)?.title).toBe('X');
    expect(historyEntryMatchesNode(entry, Z_AFTER)).toBe(false);
    expect(historyEntryMatchesNode(entry, X_AFTER)).toBe(true);
    const shell = { tmuxSessionId: '$5', tmuxCreatedAt: 150, nodeKey: 'tmux:$5:150', title: 'S', project: '' };
    expect(resolveLiveHistoryEntry(AFTER, shell)).toBeNull();

    // A new session in a reused `$N` is a new history entry, not an update of the old one.
    const pushed = pushTerminalHistory([shell], 0, {
      tmuxSessionId: '$5',
      tmuxCreatedAt: 400,
      nodeKey: 'tmux:$5:400',
      title: 'W',
      project: '',
    });
    expect(pushed.history.map((e) => e.title)).toEqual(['S', 'W']);
  });

  it('history entries follow the session to its new `$N` after a snapshot', async () => {
    const store = new AppStore();
    applySnapshot(store, tree([X_BEFORE, SHELL_BEFORE]));
    await store.selectNode(SHELL_BEFORE);
    await store.selectNode(X_BEFORE);
    applySnapshot(store, AFTER);
    const xEntry = store.navHistory.find((e) => e.nodeKey === 'av:agy:X');
    expect(xEntry?.tmuxSessionId).toBe('$4');
    expect(xEntry?.tmuxCreatedAt).toBe(300);
    // Back from X must not land on W, the new session in the shell's old `$5`.
    expect(store.backHistoryTarget).toBeNull();
  });

  it('buildWsUrl adds created_at only when the creation time is known', () => {
    expect(buildWsUrl('$3', 80, 24, 'http://127.0.0.1:22180/', 100)).toBe(
      'ws://127.0.0.1:22180/ws/pty/%243?cols=80&rows=24&created_at=100',
    );
    expect(buildWsUrl('$3', 80, 24, 'http://127.0.0.1:22180/', 0)).toBe(
      'ws://127.0.0.1:22180/ws/pty/%243?cols=80&rows=24',
    );
  });
});
