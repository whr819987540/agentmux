import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../api';
import type { TreeNode, TreeResponse, Workspace } from '../types';
import { AppStore } from './app.svelte';
import {
  LAST_SELECTION_STORAGE_KEY,
  TREE_FOLDED_STORAGE_KEY,
  foldedAncestorKeys,
  pickInitialSelection,
  readStoredFoldedKeys,
} from '../utils/sidebarMemory';
import {
  attentionLevel,
  buildAttentionFavicon,
  countAttention,
  formatAttentionTitle,
  notificationPermissionLabel,
} from '../utils/attention';
import { describeLoadError } from '../utils/loadError';
import {
  describeDesktopChannel,
  parseDesktopChannelStatus,
  subscribeDesktopChannelStatus,
} from '../utils/desktopBridge';
import { CHUNK_RELOAD_MARK_KEY, lazyModule, reloadOnceAfterChunkError } from '../lazyComponents';
import { installMemoryStorage } from '../testing/memoryStorage';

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

function tree(roots: TreeNode[], extra: Partial<TreeResponse> = {}): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: ['agentmux'], synced_at: 'x', ...extra };
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status });
}

function workspace(id: string, members: Workspace['members']): Workspace {
  return {
    id,
    name: id,
    color: '#6e8efb',
    description: '',
    sort_order: 0,
    members,
    created_at: '',
    updated_at: '',
  };
}

class FakeEventSource {
  static instances: FakeEventSource[] = [];
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
  constructor(public url: string) {
    FakeEventSource.instances.push(this);
  }
  addEventListener(type: string, cb: (ev: MessageEvent) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), cb]);
  }
  emit(type: string, data: unknown): void {
    for (const cb of this.listeners.get(type) ?? []) cb({ data: JSON.stringify(data) } as MessageEvent);
  }
  close(): void {}
}

function focusPosts(fetchMock: ReturnType<typeof vi.fn>): unknown[] {
  return fetchMock.mock.calls
    .filter(([url]) => String(url).includes('/api/focus'))
    .map(([, init]) => JSON.parse(String((init as RequestInit).body)));
}

beforeEach(() => {
  installMemoryStorage(vi.stubGlobal);
  FakeEventSource.instances = [];
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('R3-M-08: initial selection after a (re)load', () => {
  const a = makeNode({ node_key: 'av:agy:a', av_session_id: 'agy:a', tmux_session_id: '$1', tmux_created_at: 100, state: 'idle' });
  const b = makeNode({
    node_key: 'av:agy:b',
    av_session_id: 'agy:b',
    tmux_session_id: '$2',
    tmux_created_at: 200,
    state: 'done',
    unread_done: true,
  });
  const c = makeNode({ node_key: 'av:agy:c', av_session_id: 'agy:c', tmux_session_id: '$3', tmux_created_at: 300, state: 'waiting_input' });

  it('prefers a session waiting for input over the first live one, without clearing anything', async () => {
    const fetchMock = vi.fn(async () => json(tree([a, b, c])));
    vi.stubGlobal('fetch', fetchMock);
    const store = new AppStore();
    await store.refreshTree(false);
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('$3');
    expect(store.tree.roots[2].state).toBe('waiting_input');
    expect(focusPosts(fetchMock)).toHaveLength(0);
  });

  it('reopens the session selected before the reload; landing on it keeps its finished turn unread', async () => {
    const first = new AppStore();
    first.tree = tree([a, b, c]);
    await first.selectNode(b, { passive: true });
    expect(JSON.parse(localStorage.getItem(LAST_SELECTION_STORAGE_KEY)!)).toEqual({
      tmuxSessionId: '$2',
      nodeKey: 'av:agy:b',
      tmuxCreatedAt: 200,
    });

    const fetchMock = vi.fn(async (url: string) => {
      if (String(url).includes('/api/focus')) return json({ unread_count: 0 });
      return json(tree([a, b, c], { unread_count: 2 }));
    });
    vi.stubGlobal('fetch', fetchMock);
    const store = new AppStore();
    await store.refreshTree(false);
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('$2');
    expect(store.selectedNode?.state).toBe('done');
    expect(store.selectedNode?.unread_done).toBe(true);
    expect(focusPosts(fetchMock)).toHaveLength(0);

    // The window regaining focus (or the focus heartbeat) does not mark it read either.
    await store.handleWindowFocusChange(true);
    expect(store.selectedNode?.state).toBe('done');
    expect(focusPosts(fetchMock)).toHaveLength(0);

    // Selecting it explicitly does.
    await store.selectNode(store.selectedNode!);
    expect(store.selectedNode?.state).toBe('idle');
    expect(store.selectedNode?.unread_done).toBe(false);
    expect(focusPosts(fetchMock)).toEqual([
      { client_id: store.clientId, node_key: 'av:agy:b', tmux_session_id: '$2' },
    ]);
  });

  it('does not reopen a reused `$N` that is now another session (R3-M-04 identity)', async () => {
    localStorage.setItem(
      LAST_SELECTION_STORAGE_KEY,
      JSON.stringify({ tmuxSessionId: '$2', tmuxCreatedAt: 200, nodeKey: 'tmux:$2:200' }),
    );
    const other = makeNode({ node_key: 'tmux:$2:999', tmux_session_id: '$2', tmux_created_at: 999 });
    vi.stubGlobal('fetch', vi.fn(async () => json(tree([a, other, c]))));
    const store = new AppStore();
    await store.refreshTree(false);
    expect(store.selectedTmuxSessionID).toBe('$3');
  });

  it('pickInitialSelection searches the active scope before all sessions', () => {
    expect(pickInitialSelection([a], [a, c], null)?.node_key).toBe('av:agy:a');
    expect(pickInitialSelection([a, c], [a, c], null)?.node_key).toBe('av:agy:c');
    expect(pickInitialSelection([], [a, c], null)?.node_key).toBe('av:agy:c');
    expect(pickInitialSelection([a], [a, c], b)?.node_key).toBe('av:agy:b');
    expect(pickInitialSelection([], [], null)).toBeNull();
  });
});

describe('R3-M-07: folded subtrees and jumps', () => {
  const leaf = makeNode({ node_key: 'av:agy:leaf', av_session_id: 'agy:leaf', tmux_session_id: '$9', state: 'waiting_input' });
  const mid = makeNode({ node_key: 'av:agy:mid', av_session_id: 'agy:mid', tmux_session_id: '$8', children: [leaf] });
  const top = makeNode({ node_key: 'av:agy:top', av_session_id: 'agy:top', tmux_session_id: '$7', children: [mid] });
  const other = makeNode({ node_key: 'av:agy:other', av_session_id: 'agy:other', tmux_session_id: '$6' });

  it('remembers folded rows across reloads', () => {
    const store = new AppStore();
    store.toggleTreeFold('av:agy:top');
    expect(JSON.parse(localStorage.getItem(TREE_FOLDED_STORAGE_KEY)!)).toEqual(['av:agy:top']);
    expect(new AppStore().treeFoldedKeys.has('av:agy:top')).toBe(true);
    store.toggleTreeFold('av:agy:top');
    expect(localStorage.getItem(TREE_FOLDED_STORAGE_KEY)).toBeNull();
    expect(readStoredFoldedKeys().size).toBe(0);
  });

  it('selecting a session hidden in a folded subtree unfolds the rows above it', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({})));
    const store = new AppStore();
    store.tree = tree([top, other]);
    store.toggleTreeFold('av:agy:top');
    store.toggleTreeFold('av:agy:mid');
    store.toggleTreeFold('av:agy:other');
    await store.jumpToNextUrgent();
    expect(store.selectedTmuxSessionID).toBe('$9');
    expect([...store.treeFoldedKeys]).toEqual(['av:agy:other']);
    expect(JSON.parse(localStorage.getItem(TREE_FOLDED_STORAGE_KEY)!)).toEqual(['av:agy:other']);
  });

  it('foldedAncestorKeys lists only the folded rows on the path', () => {
    const folded = new Set(['av:agy:top', 'av:agy:other']);
    expect(foldedAncestorKeys([top, other], folded, (n) => n.node_key === 'av:agy:leaf')).toEqual(['av:agy:top']);
    expect(foldedAncestorKeys([top, other], folded, (n) => n.node_key === 'nope')).toEqual([]);
  });

  it('a jump that leaves the workspace or resets a filter says so', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({})));
    const store = new AppStore();
    store.tree = tree([top, other]);
    store.workspaces = [
      workspace('ws-a', [{ member_key: 'av:agy:other', av_session_id: 'agy:other' }]),
      workspace('ws-b', [{ member_key: 'av:agy:top', av_session_id: 'agy:top' }]),
    ];
    store.selectWorkspace('ws-a');
    await store.jumpToNextUrgent();
    expect(store.activeWorkspaceId).toBe('ws-b');
    expect(store.toastMessage).toContain('从工作区「ws-a」切换到「ws-b」');

    store.selectAllScope('elsewhere');
    store.setTypeFilter('claude', null);
    await store.jumpToNextUrgent();
    expect(store.projectFilter).toBe('');
    expect(store.typeFilter).toBe('all');
    expect(store.toastMessage).toContain('清除了项目筛选「elsewhere」');
    expect(store.toastMessage).toContain('类型筛选重置为「全部」');
  });

  it('countAttention counts a folded subtree (the badge on its row)', () => {
    expect(countAttention([top])).toEqual({ waiting: 1, unread: 0 });
    expect(
      countAttention([makeNode({ state: 'done', children: [makeNode({ state: 'working', unread_done: true }), leaf] })]),
    ).toEqual({ waiting: 1, unread: 2 });
  });
});

describe('R3-M-09: waiting and unread are counted apart', () => {
  it('attentionCounts splits the total, and never drops below the server count', () => {
    const store = new AppStore();
    store.tree = tree(
      [
        makeNode({ tmux_session_id: '$1', state: 'waiting_input' }),
        makeNode({ node_key: 'k2', tmux_session_id: '$2', state: 'done' }),
        makeNode({ node_key: 'k3', tmux_session_id: '$3', state: 'idle', unread_done: true }),
      ],
      { unread_count: 3 },
    );
    expect(store.attentionCounts).toEqual({ waiting: 1, unread: 2 });
    store.tree = { ...store.tree, unread_count: 5 };
    expect(store.attentionCounts).toEqual({ waiting: 1, unread: 4 });
  });
});

describe('R3-L-10: attention outside the page', () => {
  it('title and icon carry the counts', () => {
    expect(formatAttentionTitle({ waiting: 0, unread: 0 })).toBe('AgentMux — 会话驾驶舱');
    expect(formatAttentionTitle({ waiting: 2, unread: 1 })).toBe('(2 等待 · 1 未读) AgentMux — 会话驾驶舱');
    expect(formatAttentionTitle({ waiting: 0, unread: 3 })).toBe('(3 未读) AgentMux — 会话驾驶舱');
    expect(attentionLevel({ waiting: 1, unread: 0 })).toBe('waiting');
    expect(attentionLevel({ waiting: 0, unread: 1 })).toBe('unread');
    expect(decodeURIComponent(buildAttentionFavicon('waiting'))).toContain('#f59e0b');
    expect(decodeURIComponent(buildAttentionFavicon('unread'))).toContain('#22c55e');
    expect(decodeURIComponent(buildAttentionFavicon('none'))).not.toContain('<circle');
  });

  it('permission states read in Chinese, with guidance when blocked', () => {
    expect(notificationPermissionLabel('granted').text).toBe('已允许');
    expect(notificationPermissionLabel('default').text).toBe('尚未授权');
    expect(notificationPermissionLabel('denied').hint).toContain('站点信息');
  });

  it('a session changing state while the page is in front shows an in-app toast, not a system notification', () => {
    const created: string[] = [];
    class FakeNotification {
      static permission = 'granted';
      onclick: (() => void) | null = null;
      constructor(title: string) {
        created.push(title);
      }
      close(): void {}
    }
    vi.stubGlobal('Notification', FakeNotification);
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('fetch', vi.fn(async () => json({})));
    const store = new AppStore();
    store.tree = tree([makeNode({ tmux_session_id: '$1' }), makeNode({ node_key: 'k2', tmux_session_id: '$2' })]);
    store.selectedTmuxSessionID = '$1';
    store.connectSSE();
    FakeEventSource.instances[0].emit('state_changed', {
      node_key: 'k2',
      tmux_session_id: '$2',
      title: 'other',
      state: 'waiting_input',
      unread_done: false,
      unread_count: 1,
      should_notify: true,
      timestamp: '',
    });
    expect(created).toHaveLength(0);
    expect(store.toastMessage).toBe('「other」等待输入/审批');
    store.disconnectSSE();
  });

  it('offers browser notifications once something waits, until granted or dismissed', async () => {
    const requestPermission = vi.fn(async () => 'granted' as NotificationPermission);
    vi.stubGlobal('Notification', { permission: 'default', requestPermission });
    const store = new AppStore();
    expect(store.browserNotificationPermission).toBe('default');
    expect(store.showNotificationPrompt).toBe(false);
    store.tree = tree([makeNode({ state: 'waiting_input' })]);
    expect(store.showNotificationPrompt).toBe(true);
    await store.requestBrowserNotifications();
    expect(requestPermission).toHaveBeenCalledTimes(1);
    expect(store.showNotificationPrompt).toBe(false);

    const again = new AppStore();
    vi.stubGlobal('Notification', { permission: 'default', requestPermission });
    again.syncBrowserNotificationPermission();
    again.tree = tree([makeNode({ state: 'waiting_input' })]);
    expect(again.showNotificationPrompt).toBe(true);
    again.dismissNotificationPrompt();
    expect(again.showNotificationPrompt).toBe(false);
    expect(new AppStore().notificationPromptDismissed).toBe(true);
  });
});

describe('R3-L-11: loading and failing are not "empty"', () => {
  it('a first load that fails keeps the reason (mapped) for the sidebar, not the raw message', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => Promise.reject(new TypeError('Failed to fetch'))));
    const store = new AppStore();
    expect(store.treeReady).toBe(false);
    await store.refreshTree(false);
    expect(store.treeReady).toBe(false);
    expect(store.treeLoadError).toContain('无法连接到 AgentMux 服务');
    expect(store.treeLoadError).not.toContain('Failed to fetch');
    expect(store.actionError).toBe('');

    vi.stubGlobal('fetch', vi.fn(async () => json(tree([]))));
    await store.refreshTree(false);
    expect(store.treeReady).toBe(true);
    expect(store.treeLoadError).toBe('');

    vi.stubGlobal('fetch', vi.fn(async () => new Response('<html>502 Bad Gateway</html>', { status: 502 })));
    await store.refreshTree(false);
    expect(store.actionError).toBe('加载会话树失败：服务端出错（HTTP 502）');
  });

  it('describeLoadError maps 401 / 5xx / network / other', () => {
    expect(describeLoadError(new ApiError(401, 'Unauthorized'))).toContain('登录已失效');
    expect(describeLoadError(new ApiError(500, 'tree build failed'))).toBe('加载会话树失败：服务端出错（HTTP 500）：tree build failed');
    expect(describeLoadError(new TypeError('NetworkError when attempting to fetch resource.'))).toContain('无法连接');
    expect(describeLoadError(new ApiError(404, 'not found'), '设置')).toBe('加载设置失败（HTTP 404）：not found');
  });
});

describe('R3-H-04 (Web): desktop notification channel', () => {
  it('only channel_alert === true raises the warning; missing fields mean nothing to show', () => {
    expect(parseDesktopChannelStatus({ channel_alert: true, channel_state: 'auth_failed', channel_detail: ' 401 ' })).toEqual({
      alert: true,
      state: 'auth_failed',
      detail: '401',
    });
    expect(parseDesktopChannelStatus({ channel_alert: 'yes', channel_state: 'error' })?.alert).toBe(false);
    expect(parseDesktopChannelStatus({ unread_count: 3 })).toBeNull();
    expect(parseDesktopChannelStatus(null)).toBeNull();
    expect(describeDesktopChannel({ alert: true, state: 'tls_error', detail: 'unknown CA' })).toContain('证书校验失败');
    expect(describeDesktopChannel({ alert: true, state: 'tls_error', detail: 'unknown CA' })).toContain('unknown CA');
  });

  it('follows the status events and the initial status; does nothing without window.__TAURI__', async () => {
    const seen: unknown[] = [];
    await subscribeDesktopChannelStatus((s) => seen.push(s));
    expect(seen).toEqual([]);

    let handler: ((ev: { payload?: unknown }) => void) | null = null;
    const unlisten = vi.fn();
    const invoke = vi.fn(async () => ({ channel_alert: false, channel_state: 'connected', channel_detail: null }));
    vi.stubGlobal('__TAURI__', {
      core: { invoke },
      event: {
        listen: vi.fn(async (_name: string, cb: (ev: { payload?: unknown }) => void) => {
          handler = cb;
          return unlisten;
        }),
      },
    });
    const stop = await subscribeDesktopChannelStatus((s) => seen.push(s));
    expect(invoke).toHaveBeenCalledWith('get_notification_status');
    expect(seen).toEqual([{ alert: false, state: 'connected', detail: '' }]);
    handler!({ payload: { channel_alert: true, channel_state: 'reconnecting', channel_detail: 'timeout' } });
    expect(seen[1]).toEqual({ alert: true, state: 'reconnecting', detail: 'timeout' });
    stop();
    expect(unlisten).toHaveBeenCalled();
    handler!({ payload: { channel_alert: false } });
    expect(seen).toHaveLength(2);
  });

  it('an older desktop build without the command or event permission shows nothing', async () => {
    vi.stubGlobal('__TAURI__', {
      core: { invoke: vi.fn(async () => Promise.reject(new Error('command not found'))) },
      event: { listen: vi.fn(async () => Promise.reject(new Error('not allowed'))) },
    });
    const seen: unknown[] = [];
    await subscribeDesktopChannelStatus((s) => seen.push(s));
    expect(seen).toEqual([]);
  });
});

describe('R3-L-27: a chunk that fails to load reloads the page once', () => {
  it('reloads once while the server answers; a second failure shows the prompt', async () => {
    const reload = vi.fn();
    await expect(reloadOnceAfterChunkError(reload, async () => true)).resolves.toBe(true);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(sessionStorage.getItem(CHUNK_RELOAD_MARK_KEY)).not.toBeNull();
    // The reloaded page fails again: no loop.
    await expect(reloadOnceAfterChunkError(reload, async () => true)).resolves.toBe(false);
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it('does not reload while the server is unreachable (the page would be lost)', async () => {
    const reload = vi.fn();
    await expect(reloadOnceAfterChunkError(reload, async () => false)).resolves.toBe(false);
    expect(reload).not.toHaveBeenCalled();
    expect(sessionStorage.getItem(CHUNK_RELOAD_MARK_KEY)).toBeNull();
  });

  it('a chunk loading again clears the mark, so a later server swap reloads again', async () => {
    sessionStorage.setItem(CHUNK_RELOAD_MARK_KEY, '1');
    await lazyModule(async () => 'ok')();
    expect(sessionStorage.getItem(CHUNK_RELOAD_MARK_KEY)).toBeNull();
  });
});
