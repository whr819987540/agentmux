import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppStore, DEFAULT_PREFERENCES, SHORTCUT_DEFAULTS_NOTICE_KEY, appStore } from '../stores/app.svelte';
import { installMemoryStorage } from '../testing/memoryStorage';
import type { TreeNode, UpdateStatus } from '../types';
import { DEFAULT_SHORTCUTS, LEGACY_DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import DeriveModal from './DeriveModal.svelte';
import ProjectModal from './ProjectModal.svelte';
import SettingsModal from './SettingsModal.svelte';
import ShortcutsModal from './ShortcutsModal.svelte';
import TopStatusBar from './TopStatusBar.svelte';
import UpdateModal from './UpdateModal.svelte';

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

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status });
}

async function flushAsync(rounds = 4): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

function key(k: string, init: KeyboardEventInit = {}): void {
  window.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init }));
  flushSync();
}

function clickBackdrop(root: ParentNode): void {
  const backdrop = root.querySelector<HTMLElement>('.modal-backdrop')!;
  backdrop.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
  backdrop.dispatchEvent(new MouseEvent('click', { bubbles: true }));
  flushSync();
}

describe('Round 3 Batch D: dialogs and keyboard (R3-M-06, R3-M-10, R3-M-11, R3-L-12)', () => {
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
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.tree = { roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
  });

  afterEach(() => {
    while (mounted.length) unmount(mounted.pop()!);
    host.remove();
    appStore.deriveModalOpen = false;
    appStore.projectTargetNode = null;
    appStore.settingsModalOpen = false;
    appStore.shortcutsHelpOpen = false;
    appStore.updateModalOpen = false;
    appStore.updateModalCollapsed = false;
    appStore.applyingUpdate = false;
    appStore.updateStatus = null;
    appStore.shortcutDefaultsNotice = [];
    appStore.disconnectSSE();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('R3-M-10: DeriveModal cannot be closed while creating, so a failure stays visible', async () => {
    let fail!: (err: Error) => void;
    vi.spyOn(appStore, 'submitDerive').mockImplementation(
      () => new Promise((_, reject) => (fail = reject)),
    );
    appStore.deriveModalOpen = true;
    render(DeriveModal, { parent: null });
    // R3-L-12: focus starts in the directory field, not on the card.
    await flushAsync(1);
    expect(document.activeElement?.id).toBe('derive-cwd');

    host.querySelector<HTMLFormElement>('form.modal-form')!.dispatchEvent(
      new Event('submit', { bubbles: true, cancelable: true }),
    );
    flushSync();
    key('Escape');
    clickBackdrop(host);
    expect(appStore.deriveModalOpen).toBe(true);
    const cancel = Array.from(host.querySelectorAll<HTMLButtonElement>('.modal-footer .btn')).find(
      (b) => b.textContent?.trim() === '取消',
    )!;
    expect(cancel.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>('.close-btn')!.disabled).toBe(true);

    fail(new Error('tmux new-session failed'));
    await flushAsync();
    expect(host.querySelector('.error-box')?.textContent).toContain('tmux new-session failed');
    key('Escape');
    expect(appStore.deriveModalOpen).toBe(false);
  });

  it('R3-M-10: a backdrop click keeps what was typed; Esc during IME composition does not close ProjectModal', async () => {
    const toast = vi.spyOn(appStore, 'showToast');
    appStore.projectTargetNode = makeNode();
    render(ProjectModal, { node: makeNode() });
    const input = host.querySelector<HTMLInputElement>('#project-input')!;
    input.value = 'new-project';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();

    clickBackdrop(host);
    expect(appStore.projectTargetNode).not.toBeNull();
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('未保存的输入'), 2500);

    key('Escape', { isComposing: true });
    expect(appStore.projectTargetNode).not.toBeNull();
    key('Escape');
    expect(appStore.projectTargetNode).toBeNull();
  });

  it('R3-M-10: the update dialog collapses into a top-bar progress pill while downloading, and comes back', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({})));
    appStore.updateStatus = {
      current_version: 'v1.0.0',
      latest_version: 'v1.1.0',
      update_available: true,
      state: 'downloading',
      can_self_update: true,
      download_bytes: 42,
      total_bytes: 100,
    } as UpdateStatus;
    appStore.applyingUpdate = true;
    appStore.updateModalOpen = true;
    render(TopStatusBar, { onRequestKill: () => {} });
    const modalHost = document.createElement('div');
    host.appendChild(modalHost);
    const modal = mount(UpdateModal, { target: modalHost });
    flushSync();
    expect(host.querySelector('[data-testid="update-progress-pill"]')).toBeNull();

    modalHost.querySelector<HTMLButtonElement>('[data-testid="update-collapse"]')!.click();
    flushSync();
    unmount(modal);
    expect(appStore.updateModalOpen).toBe(false);
    const pill = host.querySelector<HTMLButtonElement>('[data-testid="update-progress-pill"]');
    expect(pill?.textContent).toContain('更新中 42%');

    // The server announcing the restart does not pop the collapsed dialog back up.
    appStore.handleUpdateStatusEvent({ ...appStore.updateStatus!, state: 'restarting' });
    flushSync();
    expect(appStore.updateModalOpen).toBe(false);
    expect(host.querySelector('[data-testid="update-progress-pill"]')?.textContent).toContain('正在重启');

    host.querySelector<HTMLButtonElement>('[data-testid="update-progress-pill"]')!.click();
    flushSync();
    expect(appStore.updateModalOpen).toBe(true);

    // Collapsed again, a failed update reopens the dialog with the error instead of vanishing.
    appStore.handleUpdateStatusEvent({ ...appStore.updateStatus!, state: 'downloading' });
    appStore.closeUpdateModal();
    flushSync();
    expect(appStore.updateModalOpen).toBe(false);
    appStore.handleUpdateStatusEvent({
      ...appStore.updateStatus!,
      state: 'error',
      last_error: 'checksum mismatch',
    });
    flushSync();
    expect(appStore.updateModalOpen).toBe(true);
    expect(appStore.updateActionError).toBe('checksum mismatch');
    expect(host.querySelector('[data-testid="update-progress-pill"]')).toBeNull();
  });

  it('R3-M-06: the cheat sheet lists every binding and opens the shortcuts tab of the settings', async () => {
    appStore.shortcutsHelpOpen = true;
    render(ShortcutsModal);
    const sheet = host.querySelector('[data-testid="shortcuts-modal"]')!;
    expect(sheet.textContent).toContain('折叠 / 展开侧边栏');
    expect(sheet.textContent?.replace(/\s+/g, '')).toContain('Ctrl+Shift+B');
    expect(sheet.textContent?.replace(/\s+/g, '')).toContain('Ctrl+Shift+G');
    expect(sheet.textContent).not.toContain('截走终端按键');

    Array.from(host.querySelectorAll<HTMLButtonElement>('button'))
      .find((b) => b.textContent?.includes('在设置中修改'))!
      .click();
    flushSync();
    expect(appStore.shortcutsHelpOpen).toBe(false);
    expect(appStore.settingsModalOpen).toBe(true);
    while (mounted.length) unmount(mounted.pop()!);

    // SettingsModal starts on the shortcuts tab and marks a binding that takes a terminal key.
    appStore.preferences = {
      ...appStore.preferences,
      shortcuts: { ...DEFAULT_SHORTCUTS, toggle_sidebar: 'Ctrl+B' },
    };
    render(SettingsModal);
    // R3-L-12: it opens focused on its current section, not on a form control.
    await flushAsync(1);
    expect(document.activeElement?.textContent).toContain('快捷键');
    expect(document.activeElement?.getAttribute('aria-current')).toBe('page');
    expect(host.querySelector('[data-testid="terminal-capture-toggle_sidebar"]')?.getAttribute('title')).toContain(
      'tmux 前缀',
    );
    expect(host.querySelector('[data-testid="terminal-capture-jump_urgent"]')).toBeNull();
  });

  it('R3-M-06: the new defaults are announced once per browser', async () => {
    const legacyStored = { ...DEFAULT_SHORTCUTS, ...LEGACY_DEFAULT_SHORTCUTS, toggle_sidebar: 'Ctrl+Shift+B' };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json({ preferences: { ...DEFAULT_PREFERENCES, shortcuts: legacyStored } })),
    );
    const store = new AppStore();
    await store.loadPreferences();
    // Only the binding now on its new default is listed (the rest kept their custom keys).
    expect(store.shortcutDefaultsNotice).toEqual(['toggle_sidebar']);
    store.dismissShortcutDefaultsNotice();
    expect(localStorage.getItem(SHORTCUT_DEFAULTS_NOTICE_KEY)).toBe('1');

    const again = new AppStore();
    await again.loadPreferences();
    expect(again.shortcutDefaultsNotice).toEqual([]);
  });
});

describe('R3-M-11: undo for one-click relation and visibility changes', () => {
  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('解除父子关系 offers 撤销, which writes the old parent back', async () => {
    const calls: Array<{ url: string; method: string; body: unknown }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        calls.push({ url, method: init?.method ?? 'GET', body: init?.body ? JSON.parse(String(init.body)) : null });
        if (url.includes('/api/tree')) {
          return json({ roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' });
        }
        return json({ ok: true });
      }),
    );
    const store = new AppStore();
    const child = makeNode({
      node_key: 'av:agy:child',
      av_session_id: 'agy:child',
      tmux_session_id: '$2',
      parent_node_key: 'av:agy:parent',
    });
    const parent = makeNode({ node_key: 'av:agy:parent', av_session_id: 'agy:parent', children: [child] });
    store.tree = { roots: [parent], collapsed: [], unread_count: 0, projects: [], synced_at: '' };

    await store.unparentNode(child);
    expect(store.toastMessage).toBe('已解除父子关系');
    expect(store.toastAction?.label).toBe('撤销');
    const before = calls.length;
    store.runToastAction();
    await flushAsync();
    const undo = calls.slice(before).find((c) => c.method === 'PUT' && c.url.includes('continuations'));
    expect(undo?.url).toContain(encodeURIComponent('agy:child'));
    expect(undo?.body).toEqual({ previous_session_id: 'agy:parent' });
    expect(store.toastMessage).toBe('已恢复父子关系');
    expect(store.toastAction).toBeNull();
  });

  it('收起 offers 撤销, which restores the session', async () => {
    const calls: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        calls.push(`${init?.method ?? 'GET'} ${url}`);
        if (url.includes('/api/tree')) {
          return json({ roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' });
        }
        return json({ ok: true });
      }),
    );
    const store = new AppStore();
    const node = makeNode({ title: 'build' });
    store.tree = { roots: [node], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
    await store.collapseNode(node);
    expect(store.toastMessage).toBe('已收起 build');
    store.runToastAction();
    await flushAsync();
    expect(calls.some((c) => c.startsWith('POST') && c.includes('/sessions/%241/restore'))).toBe(true);
    expect(store.toastMessage).toBe('已恢复 build');
  });
});
