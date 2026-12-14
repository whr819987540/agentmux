import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { TreeNode, TreeResponse } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import { installMemoryStorage } from '../testing/memoryStorage';
import { CHUNK_RELOAD_MARK_KEY } from '../lazyComponents';
import LazyLoadError from './LazyLoadError.svelte';
import TopStatusBar from './TopStatusBar.svelte';
import TreeSidebar from './TreeSidebar.svelte';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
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
    tmux_session_id: '$1',
    tmux_session_name: 'agentmux-1',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function tree(roots: TreeNode[], extra: Partial<TreeResponse> = {}): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: ['agentmux'], synced_at: '', ...extra };
}

const EMPTY_TREE: TreeResponse = tree([]);

async function flushAsync(rounds = 4): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

describe('Round 3 Batch D: attention signals in the UI', () => {
  let host: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  function render(component: unknown, props: Record<string, unknown> = {}): void {
    mounted.push(mount(component as never, { target: host, props }) as Record<string, unknown>);
    flushSync();
  }

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    host = document.createElement('div');
    document.body.appendChild(host);
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.tree = EMPTY_TREE;
    appStore.treeLoaded = false;
    appStore.treeLoadError = '';
    appStore.treeFoldedKeys = new Set();
    appStore.selectedTmuxSessionID = '';
    appStore.selectedNodeKey = '';
    appStore.desktopChannel = null;
  });

  afterEach(() => {
    while (mounted.length) unmount(mounted.pop()!);
    host.remove();
    appStore.tree = EMPTY_TREE;
    appStore.treeLoaded = false;
    appStore.treeLoadError = '';
    appStore.treeFoldedKeys = new Set();
    appStore.desktopChannel = null;
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('R3-M-09: the top bar counts waiting and unread apart, orange only while something waits', () => {
    render(TopStatusBar, { onRequestKill: () => {} });
    const btn = () => host.querySelector<HTMLButtonElement>('[data-testid="attention-jump"]')!;
    const count = (kind: string) =>
      host.querySelector(`[data-testid="attention-${kind}"] .unread-count`)?.textContent?.trim();

    appStore.tree = tree([
      makeNode({ state: 'done' }),
      makeNode({ node_key: 'k2', tmux_session_id: '$2', state: 'idle', unread_done: true }),
    ]);
    flushSync();
    expect(count('waiting')).toBe('0');
    expect(count('unread')).toBe('2');
    expect(btn().classList.contains('has-waiting')).toBe(false);
    expect(btn().classList.contains('has-unread')).toBe(true);

    appStore.tree = tree([
      makeNode({ state: 'waiting_input' }),
      makeNode({ node_key: 'k2', tmux_session_id: '$2', state: 'done' }),
    ]);
    flushSync();
    expect(count('waiting')).toBe('1');
    expect(count('unread')).toBe('1');
    expect(btn().classList.contains('has-waiting')).toBe(true);
    expect(btn().classList.contains('has-unread')).toBe(false);
    expect(btn().title).toContain('1 个会话等待输入');
  });

  it('R3-H-04 (Web): the desktop channel warning shows only for channel_alert === true and opens the client settings', async () => {
    const invoke = vi.fn(async () => undefined);
    vi.stubGlobal('__TAURI__', { core: { invoke } });
    render(TopStatusBar, { onRequestKill: () => {} });
    const pill = () => host.querySelector<HTMLButtonElement>('[data-testid="desktop-channel-alert"]');
    expect(pill()).toBeNull();

    appStore.desktopChannel = { alert: false, state: 'reconnecting', detail: '' };
    flushSync();
    expect(pill()).toBeNull();

    appStore.desktopChannel = { alert: true, state: 'auth_failed', detail: 'HTTP 401' };
    flushSync();
    expect(pill()?.textContent).toContain('桌面通知离线');
    expect(pill()?.title).toContain('鉴权失败');
    expect(pill()?.title).toContain('HTTP 401');
    pill()!.click();
    await flushAsync();
    expect(invoke).toHaveBeenCalledWith('open_settings_dialog');
  });

  it('R3-M-07: a folded row shows how many sessions under it wait or are unread', () => {
    appStore.tree = tree([
      makeNode({
        node_key: 'parent',
        children: [
          makeNode({ node_key: 'c1', tmux_session_id: '$2', state: 'waiting_input' }),
          makeNode({ node_key: 'c2', tmux_session_id: '$3', state: 'done' }),
        ],
      }),
    ]);
    render(TreeSidebar, { onToggleCollapse: () => {}, onResizeWidth: () => {}, onRequestKill: () => {} });
    expect(host.querySelector('[data-testid="fold-attention"]')).toBeNull();

    host.querySelector<HTMLButtonElement>('.chevron-btn')!.click();
    flushSync();
    const badge = host.querySelector<HTMLElement>('[data-testid="fold-attention"]');
    expect(badge).not.toBeNull();
    expect(badge!.querySelector('.fold-waiting')?.textContent).toBe('1');
    expect(badge!.querySelector('.fold-unread')?.textContent).toBe('1');
    expect(badge!.title).toBe('折叠的子会话中：1 个等待输入，1 个未读');
    expect(host.querySelectorAll('.tree-row')).toHaveLength(1);
  });

  it('R3-L-11: the sidebar shows a skeleton while loading and a retry on failure, not "no sessions"', async () => {
    render(TreeSidebar, { onToggleCollapse: () => {}, onResizeWidth: () => {}, onRequestKill: () => {} });
    expect(host.querySelector('[data-testid="tree-skeleton"]')).not.toBeNull();
    expect(host.textContent).not.toContain('没有匹配的活跃会话');

    appStore.treeLoadError = '加载会话树失败：无法连接到 AgentMux 服务，请检查网络或服务是否在运行';
    flushSync();
    expect(host.querySelector('[data-testid="tree-skeleton"]')).toBeNull();
    const err = host.querySelector('[data-testid="tree-load-error"]');
    expect(err?.textContent).toContain('无法连接到 AgentMux 服务');

    const fetchMock = vi.fn(async () => new Response(JSON.stringify(tree([])), { status: 200 }));
    vi.stubGlobal('fetch', fetchMock);
    err!.querySelector<HTMLButtonElement>('button')!.click();
    await flushAsync();
    expect(fetchMock).toHaveBeenCalled();
    expect(host.querySelector('[data-testid="tree-load-error"]')).toBeNull();
    expect(host.textContent).toContain('没有匹配的活跃会话');
  });

  it('R3-M-20 (Web): warns when AgentsView is unavailable, only for agentsview_ok === false', () => {
    appStore.tree = tree([makeNode()]);
    render(TreeSidebar, { onToggleCollapse: () => {}, onResizeWidth: () => {}, onRequestKill: () => {} });
    expect(host.querySelector('[data-testid="agentsview-warning"]')).toBeNull();

    appStore.tree = tree([makeNode()], { agentsview_ok: true });
    flushSync();
    expect(host.querySelector('[data-testid="agentsview-warning"]')).toBeNull();

    appStore.tree = tree([makeNode()], { agentsview_ok: false, agentsview_error: 'dial tcp: connection refused' });
    flushSync();
    const warn = host.querySelector<HTMLElement>('[data-testid="agentsview-warning"]');
    expect(warn?.textContent).toContain('AgentsView 不可用，父子关系暂不完整');
    expect(warn?.title).toContain('connection refused');
  });

  it('R3-L-27: a failed chunk reloads the page once, then shows the manual prompt', async () => {
    const reload = vi.fn();
    vi.stubGlobal('fetch', vi.fn(async () => new Response('<html></html>', { status: 200 })));
    render(LazyLoadError, { what: '对话框', reload });
    await flushAsync();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(sessionStorage.getItem(CHUNK_RELOAD_MARK_KEY)).not.toBeNull();
    expect(host.textContent).toContain('正在刷新页面');

    // The reloaded page fails again: the prompt, no second reload.
    while (mounted.length) unmount(mounted.pop()!);
    render(LazyLoadError, { what: '对话框', reload });
    await flushAsync();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain('对话框加载失败');
    host.querySelector<HTMLButtonElement>('button')!.click();
    expect(reload).toHaveBeenCalledTimes(2);
  });
});
