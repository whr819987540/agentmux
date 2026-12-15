import { afterEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../stores/app.svelte';
import type { TreeNode, TreeResponse } from '../types';
import { collectSyncFailures, syncFailureToast, takeNewSyncFailures } from './syncFailures';

const DIR = '/home/u/.rec/claude/accounts/60147/config/projects';
const REASON_DIR = `AgentsView 没有导入该会话所在的目录 ${DIR}，在 AgentsView 中添加该目录后会自动同步`;

function node(overrides: Partial<TreeNode>): TreeNode {
  return {
    node_key: 'tmux:$1:1',
    kind: 'live',
    agent_type: 'claude',
    title: 'child',
    tmux_session_id: '$1',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  } as TreeNode;
}

function tree(roots: TreeNode[]): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: [], synced_at: '' };
}

describe('sync failure reporting helpers', () => {
  const failedDir = node({
    node_key: 'tmux:$2:2',
    title: 'late child',
    pending_sync: true,
    pending_status: 'failed',
    pending_reason: REASON_DIR,
    pending_dir: DIR,
  });
  const failedPlain = node({
    node_key: 'tmux:$3:3',
    title: 'other',
    pending_sync: true,
    pending_status: 'failed',
    pending_reason: '该会话还没有开始对话',
  });
  const pending = node({ node_key: 'tmux:$4:4', pending_sync: true, pending_status: 'pending' });

  it('collects failed relations anywhere in the tree', () => {
    const roots = [node({ children: [failedPlain, node({ node_key: 'x', children: [failedDir] })] }), pending];
    expect(collectSyncFailures(roots).map((f) => f.title)).toEqual(['other', 'late child']);
  });

  it('reports each failure once, and again after it recovered', () => {
    const seen = new Set<string>();
    expect(takeNewSyncFailures(collectSyncFailures([failedDir]), seen)).toHaveLength(1);
    expect(takeNewSyncFailures(collectSyncFailures([failedDir]), seen)).toHaveLength(0);
    expect(takeNewSyncFailures([], seen)).toHaveLength(0);
    expect(takeNewSyncFailures(collectSyncFailures([failedDir]), seen)).toHaveLength(1);
    // A changed reason is reported too.
    const changed = { ...failedDir, pending_reason: 'AgentsView 一直没有收录该会话', pending_dir: '' };
    expect(takeNewSyncFailures(collectSyncFailures([changed]), seen)).toHaveLength(1);
  });

  it('builds one toast, leading with the failure that names a directory', () => {
    expect(syncFailureToast([])).toBeNull();
    const one = syncFailureToast(collectSyncFailures([failedDir]))!;
    expect(one.message).toBe(`「late child」父子关系同步失败：${REASON_DIR}`);
    expect(one.dir).toBe(DIR);
    const two = syncFailureToast(collectSyncFailures([failedPlain, failedDir]))!;
    expect(two.message).toContain('2 个会话的父子关系同步失败');
    expect(two.message).toContain('「late child」');
    expect(two.dir).toBe(DIR);
  });
});

describe('appStore: toast for newly failed relations', () => {
  afterEach(() => {
    appStore.disconnectSSE();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    appStore.toastMessage = '';
    appStore.toastAction = null;
  });

  it('toasts the reason once and copies the directory', async () => {
    appStore.setAuthState({ checking: false, authenticated: true });
    const failed = node({
      node_key: 'tmux:$9:9',
      tmux_session_id: '$9',
      title: 'autodl-tmp-31',
      pending_sync: true,
      pending_status: 'failed',
      pending_reason: REASON_DIR,
      pending_dir: DIR,
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify(tree([failed])), { status: 200 })),
    );
    const writeText = vi.fn(async () => {});
    vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText } });

    await appStore.refreshTree(true);
    expect(appStore.toastMessage).toBe(`「autodl-tmp-31」父子关系同步失败：${REASON_DIR}`);
    expect(appStore.toastAction?.label).toBe('复制目录');

    appStore.runToastAction();
    await Promise.resolve();
    await Promise.resolve();
    expect(writeText).toHaveBeenCalledWith(DIR);
    expect(appStore.toastMessage).toBe(`已复制目录：${DIR}`);

    // The same failure in the next snapshot is not toasted again.
    appStore.toastMessage = '';
    await appStore.refreshTree(true);
    expect(appStore.toastMessage).toBe('');
  });
});
