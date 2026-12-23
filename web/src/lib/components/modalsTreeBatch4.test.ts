import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { Profile, TreeNode, UpdateStatus, Workspace } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import DeriveModal from './DeriveModal.svelte';
import RenameModal from './RenameModal.svelte';
import ReparentModal from './ReparentModal.svelte';
import SettingsModal from './SettingsModal.svelte';
import TreeNodeItem from './TreeNodeItem.svelte';
import TreeSidebar from './TreeSidebar.svelte';
import UpdateModal from './UpdateModal.svelte';
import WorkspaceModal from './WorkspaceModal.svelte';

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
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function makeWorkspace(overrides: Partial<Workspace> = {}): Workspace {
  return {
    id: 'ws-1',
    name: 'Alpha Workspace',
    color: '#6e8efb',
    description: 'initial desc',
    sort_order: 0,
    members: [],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  };
}

const MIXED_PROFILES: Profile[] = [
  { id: 'agy', label: 'agy', color: '#1565C0', agent_type: 'agy' },
  { id: 'agy2', label: 'agy2', color: '#2E7D32', agent_type: 'agy' },
  { id: 'claude', label: 'claude', color: '#D98A36', agent_type: 'claude' },
];

describe('Batch 4 Svelte 5 component integration tests (modals & tree)', () => {
  let target: HTMLDivElement;
  const mountedComponents: Array<Record<string, unknown>> = [];

  function mountComponent<P extends Record<string, unknown>>(
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    Component: any,
    props?: P,
  ): Record<string, unknown> {
    const instance = mount(Component, { target, props });
    mountedComponents.push(instance);
    flushSync();
    return instance;
  }

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    document.body.style.cursor = '';
    document.body.style.userSelect = '';

    appStore.tree = {
      roots: [],
      collapsed: [],
      unread_count: 0,
      projects: [],
      synced_at: '',
    };
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.workspaceModalOpen = false;
    appStore.editingWorkspaceId = '';
    appStore.workspacePreselectNode = null;
    appStore.typeFilter = 'all';
    appStore.projectFilter = '';
    appStore.profiles = [...MIXED_PROFILES];
    appStore.preferences = {
      ...DEFAULT_PREFERENCES,
      shortcuts: { ...DEFAULT_SHORTCUTS },
    };
    appStore.updateStatus = null;
    appStore.checkingUpdates = false;
    appStore.applyingUpdate = false;
    appStore.restartingAfterUpdate = false;
    appStore.updateActionError = '';
    appStore.settingsModalOpen = false;
    appStore.updateModalOpen = false;
    appStore.deriveModalOpen = false;
    appStore.reparentTargetNode = null;
    appStore.renameTargetNode = null;
    appStore.shortcutRecordingActive = false;
    appStore.authChecking = false;
    appStore.authAuthenticated = true;
    appStore.authGeneration = 0;
    appStore.toastMessage = '';
    delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__;
    delete (window as unknown as Record<string, unknown>).__TAURI__;
  });

  afterEach(() => {
    while (mountedComponents.length > 0) {
      const comp = mountedComponents.pop();
      if (comp) {
        try {
          unmount(comp);
        } catch {
          // already unmounted by test
        }
      }
    }
    target.remove();
    document.body.style.cursor = '';
    document.body.style.userSelect = '';
    vi.restoreAllMocks();
    delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__;
    delete (window as unknown as Record<string, unknown>).__TAURI__;
  });

  it('H-06: TreeSidebar expands collapsed drawer without each_key_duplicate when two collapsed sessions share av_session_id', () => {
    appStore.tree = {
      roots: [],
      collapsed: [
        makeNode({
          node_key: 'av:antigravity-cli:dup-1',
          av_session_id: 'antigravity-cli:dup-1',
          tmux_session_id: '$10',
          tmux_created_at: 1000,
          title: 'Collapsed Copy A',
          collapsed: true,
        }),
        makeNode({
          node_key: 'av:antigravity-cli:dup-1',
          av_session_id: 'antigravity-cli:dup-1',
          tmux_session_id: '$11',
          tmux_created_at: 1005,
          title: 'Collapsed Copy B',
          collapsed: true,
        }),
      ],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    mountComponent(TreeSidebar, {
      width: 304,
      collapsed: false,
      onToggleCollapse: () => {},
      onResizeWidth: () => {},
      onRequestKill: () => {},
    });

    const toggleBtn = target.querySelector<HTMLButtonElement>('.drawer-toggle');
    expect(toggleBtn).not.toBeNull();
    expect(() => {
      toggleBtn!.click();
      flushSync();
    }).not.toThrow();

    const titles = Array.from(target.querySelectorAll('.collapsed-title')).map((el) =>
      el.textContent?.trim(),
    );
    expect(titles).toEqual(['Collapsed Copy A', 'Collapsed Copy B']);
  });

  it('L-10: TreeSidebar cleans up window resize listeners and col-resize cursor on unmount mid-drag', () => {
    const onResizeWidth = vi.fn();
    const sidebar = mountComponent(TreeSidebar, {
      width: 304,
      collapsed: false,
      onToggleCollapse: () => {},
      onResizeWidth,
      onRequestKill: () => {},
    });

    const handle = target.querySelector<HTMLDivElement>('.resize-handle');
    expect(handle).not.toBeNull();

    handle!.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true }));
    flushSync();
    expect(document.body.style.cursor).toBe('col-resize');
    expect(document.body.style.userSelect).toBe('none');

    window.dispatchEvent(new MouseEvent('mousemove', { clientX: 352 }));
    expect(onResizeWidth).toHaveBeenCalledTimes(1);
    expect(onResizeWidth).toHaveBeenLastCalledWith(300);

    // Unmount mid-drag without mouseup
    unmount(sidebar);
    mountedComponents.pop();

    expect(document.body.style.cursor).toBe('');
    expect(document.body.style.userSelect).toBe('');

    window.dispatchEvent(new MouseEvent('mousemove', { clientX: 420 }));
    expect(onResizeWidth).toHaveBeenCalledTimes(1);
  });

  it('H-08: WorkspaceModal preserves user input, search, selection, and delete confirm across background SSE updates', () => {
    const root1 = makeNode({
      node_key: 'av:antigravity-cli:r1',
      av_session_id: 'antigravity-cli:r1',
      tmux_session_id: '$1',
      title: 'Root 1',
    });
    const root2 = makeNode({
      node_key: 'av:antigravity-cli:r2',
      av_session_id: 'antigravity-cli:r2',
      tmux_session_id: '$2',
      title: 'Root 2',
    });
    appStore.tree = {
      roots: [root1, root2],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    appStore.workspaces = [
      makeWorkspace({
        id: 'ws-1',
        name: 'Original Name',
        description: 'Original Desc',
        members: [{ member_key: 'av:antigravity-cli:r1', av_session_id: 'antigravity-cli:r1' }],
      }),
    ];
    appStore.editingWorkspaceId = 'ws-1';
    appStore.workspaceModalOpen = true;

    mountComponent(WorkspaceModal);

    const nameInput = target.querySelector<HTMLInputElement>('#ws-name')!;
    const descInput = target.querySelector<HTMLInputElement>('#ws-desc')!;
    const searchInput = target.querySelector<HTMLInputElement>('.search-input')!;
    expect(nameInput.value).toBe('Original Name');
    expect(descInput.value).toBe('Original Desc');

    // User edits form fields
    nameInput.value = 'My Unsaved Draft';
    nameInput.dispatchEvent(new Event('input', { bubbles: true }));
    descInput.value = 'Draft Description';
    descInput.dispatchEvent(new Event('input', { bubbles: true }));
    searchInput.value = 'Root';
    searchInput.dispatchEvent(new Event('input', { bubbles: true }));

    // Toggle second tree card on
    const cards = target.querySelectorAll<HTMLDivElement>('.picker-tree-card');
    expect(cards.length).toBe(2);
    cards[1].click();

    // Click delete button to enter confirmDelete state
    const deleteTrigger = target.querySelector<HTMLButtonElement>('.danger-text')!;
    deleteTrigger.click();
    flushSync();

    expect(target.textContent).toContain('确认删除工作区');

    // Simulate background SSE tree_updated + workspaces refresh
    appStore.tree = {
      ...appStore.tree,
      roots: [
        { ...root1, state: 'working' },
        { ...root2, state: 'done', unread_done: true },
      ],
      synced_at: '2026-12-13T07:00:00Z',
    };
    appStore.workspaces = [
      makeWorkspace({
        id: 'ws-1',
        name: 'Original Name',
        description: 'Original Desc',
        members: [{ member_key: 'av:antigravity-cli:r1', av_session_id: 'antigravity-cli:r1' }],
        updated_at: '2026-12-13T07:00:00Z',
      }),
    ];
    flushSync();

    // All user input and modal state must survive untouched!
    expect(target.querySelector<HTMLInputElement>('#ws-name')!.value).toBe('My Unsaved Draft');
    expect(target.querySelector<HTMLInputElement>('#ws-desc')!.value).toBe('Draft Description');
    expect(target.querySelector<HTMLInputElement>('.search-input')!.value).toBe('Root');
    expect(target.querySelectorAll('.picker-tree-card.checked').length).toBe(2);
    expect(target.textContent).toContain('确认删除工作区');

    // Switching editingWorkspaceId SHOULD re-initialize the form
    appStore.workspaces = [
      ...appStore.workspaces,
      makeWorkspace({ id: 'ws-2', name: 'Second WS', description: 'Desc 2' }),
    ];
    appStore.editingWorkspaceId = 'ws-2';
    flushSync();
    expect(target.querySelector<HTMLInputElement>('#ws-name')!.value).toBe('Second WS');
    expect(target.querySelector<HTMLInputElement>('#ws-desc')!.value).toBe('Desc 2');
  });

  it('M-08 / L-19: TreeNodeItem hides reparent menu entry for shell and other nodes, shows it for agy and claude', () => {
    const cases: Array<[string, boolean]> = [
      ['agy', true],
      ['claude', true],
      ['shell', false],
      ['other', false],
    ];

    for (const [agentType, shouldShowReparent] of cases) {
      target.innerHTML = '';
      const node = makeNode({
        node_key: `tmux:$1:${agentType}`,
        agent_type: agentType,
        tmux_session_id: '$1',
        title: `${agentType}-node`,
      });
      const comp = mountComponent(TreeNodeItem, {
        node,
        depth: 0,
        openMenuKey: node.node_key,
        onToggleMenu: () => {},
        onRequestKill: () => {},
      });

      const menuText = target.querySelector('.node-menu')?.textContent ?? '';
      expect(menuText.includes('设为某节点的子会话...')).toBe(shouldShowReparent);

      unmount(comp);
      mountedComponents.pop();
    }
  });

  it('R2-L-19: Enter/Space on inline row buttons and menu items keep their native activation instead of selecting the row', () => {
    const node = makeNode({ node_key: 'tmux:$1:100', tmux_session_id: '$1', title: 'row-node' });
    const selectSpy = vi.spyOn(appStore, 'selectNode').mockResolvedValue();
    mountComponent(TreeNodeItem, {
      node,
      depth: 0,
      openMenuKey: node.node_key,
      onToggleMenu: () => {},
      onRequestKill: () => {},
    });

    const keydown = (el: Element, key: string) => {
      const ev = new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true });
      el.dispatchEvent(ev);
      return ev;
    };

    const quickBtn = target.querySelector('.mark-unread-quick')!;
    const menuItem = target.querySelector('.node-menu .menu-item')!;
    for (const el of [quickBtn, menuItem]) {
      for (const key of ['Enter', ' ']) {
        const ev = keydown(el, key);
        expect(ev.defaultPrevented).toBe(false);
      }
    }
    expect(selectSpy).not.toHaveBeenCalled();

    const row = target.querySelector('.tree-row')!;
    const onRow = keydown(row, 'Enter');
    expect(onRow.defaultPrevented).toBe(true);
    expect(selectSpy).toHaveBeenCalledTimes(1);
    keydown(row, ' ');
    expect(selectSpy).toHaveBeenCalledTimes(2);
  });

  it('R2-L-22: Rename, Workspace and Settings modals ignore the Escape that cancels an IME composition', () => {
    const imeEscapes = () => {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', isComposing: true }));
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', keyCode: 229 }));
      flushSync();
    };
    const escape = () => {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
      flushSync();
    };

    const node = makeNode({ tmux_session_id: '$1', tmux_session_name: 'proj-1' });
    appStore.renameTargetNode = node;
    const rename = mountComponent(RenameModal, { node });
    imeEscapes();
    expect(appStore.renameTargetNode).not.toBeNull();
    escape();
    expect(appStore.renameTargetNode).toBeNull();
    unmount(rename);
    mountedComponents.pop();

    appStore.workspaceModalOpen = true;
    const ws = mountComponent(WorkspaceModal);
    imeEscapes();
    expect(appStore.workspaceModalOpen).toBe(true);
    escape();
    expect(appStore.workspaceModalOpen).toBe(false);
    unmount(ws);
    mountedComponents.pop();

    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({}), { status: 200 })));
    try {
      appStore.settingsModalOpen = true;
      mountComponent(SettingsModal);
      imeEscapes();
      expect(appStore.settingsModalOpen).toBe(true);
      escape();
      expect(appStore.settingsModalOpen).toBe(false);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('M-14: DeriveModal lists only AGY profiles as (AGY), no duplicate claude (AGY), and submits consistent agentType/profileId', async () => {
    const submitSpy = vi.spyOn(appStore, 'submitDerive').mockResolvedValue({
      node_key: 'tmux:$99:1000',
      tmux_session_id: '$99',
      tmux_session_name: 'agentmux-test',
    });

    mountComponent(DeriveModal, { parent: null });

    const select = target.querySelector<HTMLSelectElement>('#derive-profile')!;
    const optionTexts = Array.from(select.options).map((o) => o.textContent?.trim());
    const optionValues = Array.from(select.options).map((o) => o.value);

    expect(optionTexts).toEqual(['agy (AGY)', 'agy2 (AGY)', 'claude', 'codex', '仅 Shell']);
    expect(optionValues).toEqual(['agy', 'agy2', 'claude', 'codex', 'shell']);
    expect(optionTexts.some((t) => t === 'claude (AGY)' || t === 'codex (AGY)')).toBe(false);

    // Switch to claude and submit
    select.value = 'claude';
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    const form = target.querySelector<HTMLFormElement>('form.modal-form')!;
    const submitBtn = target.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    await vi.waitFor(() => {
      expect(submitSpy).toHaveBeenCalledTimes(1);
      expect(submitBtn.disabled).toBe(false);
    });
    expect(submitSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({ agentType: 'claude', profileId: 'claude' }),
    );

    // Switch to codex and submit
    select.value = 'codex';
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    await vi.waitFor(() => {
      expect(submitSpy).toHaveBeenCalledTimes(2);
      expect(submitBtn.disabled).toBe(false);
    });
    expect(submitSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({ agentType: 'codex', profileId: 'codex' }),
    );

    // Switch to shell and submit
    select.value = 'shell';
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    await vi.waitFor(() => {
      expect(submitSpy).toHaveBeenCalledTimes(3);
      expect(submitBtn.disabled).toBe(false);
    });
    expect(submitSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({ agentType: 'shell', profileId: '' }),
    );

    // Switch back to agy2 and submit
    select.value = 'agy2';
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    await vi.waitFor(() => {
      expect(submitSpy).toHaveBeenCalledTimes(4);
      expect(submitBtn.disabled).toBe(false);
    });
    expect(submitSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({ agentType: 'agy', profileId: 'agy2' }),
    );
  });

  it('M-14: DeriveModal initialized from a claude parent selects claude cleanly and keeps AGY fallback valid', async () => {
    const submitSpy = vi.spyOn(appStore, 'submitDerive').mockResolvedValue({
      node_key: 'tmux:$98:1000',
      tmux_session_id: '$98',
      tmux_session_name: 'agentmux-claude',
    });

    const claudeParent = makeNode({
      node_key: 'av:claude-code:p1',
      agent_type: 'claude',
      profile_id: 'claude',
      av_session_id: 'claude-code:p1',
    });

    mountComponent(DeriveModal, { parent: claudeParent });

    const select = target.querySelector<HTMLSelectElement>('#derive-profile')!;
    expect(select.value).toBe('claude');

    const form = target.querySelector<HTMLFormElement>('form.modal-form')!;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await Promise.resolve();
    expect(submitSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({ agentType: 'claude', profileId: 'claude' }),
    );
  });

  it('L-09: UpdateModal never shows up-to-date banner for error, checking, checkingUpdates=true, or idle', () => {
    const baseStatus: UpdateStatus = {
      current_version: 'v0.2.8',
      update_available: false,
      state: 'idle',
      can_self_update: true,
    };

    // 1. idle
    appStore.updateStatus = { ...baseStatus, state: 'idle' };
    mountComponent(UpdateModal);
    expect(target.querySelector('.uptodate-box')).toBeNull();
    expect(target.textContent).toContain('尚未检查更新');

    // 2. error
    appStore.updateStatus = {
      ...baseStatus,
      state: 'error',
      last_error: 'GitHub API 502',
    };
    flushSync();
    expect(target.querySelector('.uptodate-box')).toBeNull();
    expect(target.querySelector('.error-box')?.textContent).toContain('GitHub API 502');

    // 3. checking
    appStore.updateStatus = { ...baseStatus, state: 'checking' };
    flushSync();
    expect(target.querySelector('.uptodate-box')).toBeNull();
    expect(target.querySelector('.progress-section')).not.toBeNull();

    // 4. checkingUpdates=true even while state is up_to_date
    appStore.updateStatus = { ...baseStatus, state: 'up_to_date', latest_version: 'v0.2.8' };
    appStore.checkingUpdates = true;
    flushSync();
    expect(target.querySelector('.uptodate-box')).toBeNull();
    expect(target.querySelector('.progress-section')).not.toBeNull();

    // 5. genuine up_to_date
    appStore.checkingUpdates = false;
    flushSync();
    expect(target.querySelector('.uptodate-box')?.textContent).toContain(
      '当前服务端已是最新版本（v0.2.8）',
    );
  });

  it('M-14 + L-09 + L-14: SettingsModal filters AGY default profiles and sends a minimal diff patch without touching auth', async () => {
    appStore.preferences = {
      ...DEFAULT_PREFERENCES,
      theme: 'dark',
      skipped_update_version: '',
      default_profile: 'claude', // stale value from before M-14
      notify_on_done: true,
      shortcuts: { ...DEFAULT_SHORTCUTS },
    };
    appStore.settingsModalOpen = true;

    const savePrefsSpy = vi.spyOn(appStore, 'savePreferences').mockResolvedValue();
    const connectSseSpy = vi.spyOn(appStore, 'connectSSE').mockImplementation(() => {});
    const fetchMock = vi.spyOn(globalThis, 'fetch');

    mountComponent(SettingsModal);

    // M-14: default AGY profile select must NOT contain claude and must normalize stale 'claude' -> 'agy'
    const profileSelect = target.querySelector<HTMLSelectElement>('#pref-default-profile')!;
    const profileValues = Array.from(profileSelect.options).map((o) => o.value);
    expect(profileValues).toEqual(['agy', 'agy2']);
    expect(profileSelect.value).toBe('agy');

    // R2-M-02: the page never holds the access token, so settings neither show nor edit it.
    expect(target.querySelector('#local-token')).toBeNull();
    expect(target.querySelector('input[type="password"]')).toBeNull();

    // Simulate concurrent external changes to theme & skipped_update_version while modal is open
    appStore.preferences = {
      ...appStore.preferences,
      theme: 'light',
      skipped_update_version: 'v0.3.0',
    };
    flushSync();

    const form = target.querySelector<HTMLFormElement>('form.modal-form')!;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await vi.waitFor(() => {
      expect(appStore.settingsModalOpen).toBe(false);
    });

    expect(fetchMock).not.toHaveBeenCalled();
    expect(appStore.authGeneration).toBe(0);
    expect(connectSseSpy).not.toHaveBeenCalled();
    // Patch contains ONLY normalized default_profile ('claude' -> 'agy'), NEVER theme or skipped_update_version!
    expect(savePrefsSpy).toHaveBeenCalledTimes(1);
    expect(savePrefsSpy).toHaveBeenCalledWith({ default_profile: 'agy' });
  });

  it('L-14: SettingsModal tracks externally synced font_size in baseline without a spurious diff patch', async () => {
    appStore.preferences = {
      ...DEFAULT_PREFERENCES,
      default_profile: 'agy',
      font_size: 14,
      notify_on_done: true,
      shortcuts: { ...DEFAULT_SHORTCUTS },
    };
    appStore.settingsModalOpen = true;

    const savePrefsSpy = vi.spyOn(appStore, 'savePreferences').mockResolvedValue();
    mountComponent(SettingsModal);

    // Externally update font_size while modal is open
    appStore.preferences = {
      ...appStore.preferences,
      font_size: 18,
    };
    flushSync();

    // Save without changing any form field manually:
    // externally synced font_size must NOT cause a spurious diff patch!
    const form = target.querySelector<HTMLFormElement>('form.modal-form')!;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await vi.waitFor(() => {
      expect(appStore.settingsModalOpen).toBe(false);
    });
    expect(savePrefsSpy).not.toHaveBeenCalled();
  });

  it('SettingsModal shows type_filter_whole_tree checked by default and saves only the toggled flag', async () => {
    appStore.preferences = {
      ...DEFAULT_PREFERENCES,
      default_profile: 'agy',
      shortcuts: { ...DEFAULT_SHORTCUTS },
    };
    appStore.settingsModalOpen = true;

    const savePrefsSpy = vi.spyOn(appStore, 'savePreferences').mockResolvedValue();
    mountComponent(SettingsModal);

    const row = Array.from(target.querySelectorAll<HTMLLabelElement>('label.checkbox-row')).find(
      (el) => el.textContent?.includes('按会话类型筛选时对同树节点类型豁免'),
    );
    expect(row).toBeTruthy();
    const checkbox = row!.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    expect(checkbox.checked).toBe(true);

    checkbox.click();
    flushSync();
    expect(checkbox.checked).toBe(false);

    const form = target.querySelector<HTMLFormElement>('form.modal-form')!;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await vi.waitFor(() => {
      expect(appStore.settingsModalOpen).toBe(false);
    });
    expect(savePrefsSpy).toHaveBeenCalledTimes(1);
    expect(savePrefsSpy).toHaveBeenCalledWith({ type_filter_whole_tree: false });
  });

  it('SettingsModal edits the terminal upload limit (default 100 MB) and refuses an empty or out-of-range value', async () => {
    appStore.preferences = {
      ...DEFAULT_PREFERENCES,
      default_profile: 'agy',
      shortcuts: { ...DEFAULT_SHORTCUTS },
    };
    appStore.settingsModalOpen = true;

    const savePrefsSpy = vi.spyOn(appStore, 'savePreferences').mockResolvedValue();
    mountComponent(SettingsModal);

    const input = target.querySelector<HTMLInputElement>('#pref-upload-max-mb')!;
    expect(input).toBeTruthy();
    expect(input.value).toBe('100');
    const form = target.querySelector<HTMLFormElement>('form.modal-form')!;
    const setValue = (v: string) => {
      input.value = v;
      input.dispatchEvent(new Event('input', { bubbles: true }));
      flushSync();
    };
    const submit = () => {
      form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
      flushSync();
    };

    for (const bad of ['', '0', '5000', '1.5']) {
      setValue(bad);
      submit();
      await Promise.resolve();
      expect(target.textContent).toContain('终端上传文件大小上限需为 1–4096 之间的整数 (MB)');
      expect(savePrefsSpy).not.toHaveBeenCalled();
      expect(appStore.settingsModalOpen).toBe(true);
    }

    setValue('250');
    submit();
    await vi.waitFor(() => {
      expect(appStore.settingsModalOpen).toBe(false);
    });
    expect(savePrefsSpy).toHaveBeenCalledTimes(1);
    expect(savePrefsSpy).toHaveBeenCalledWith({ upload_max_mb: 250 });
  });

  it('SettingsModal defaults selected_row_style to solid (Scheme B), allows switching to card (Scheme A), and syncs document dataset', async () => {
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.applyThemeToDocument();
    expect(document.documentElement.dataset.selectedRowStyle).toBe('solid');

    appStore.settingsModalOpen = true;
    const savePrefsSpy = vi
      .spyOn(appStore, 'savePreferences')
      .mockImplementation(async (patch) => {
        appStore.preferences = { ...appStore.preferences, ...patch };
        appStore.applyThemeToDocument();
      });

    mountComponent(SettingsModal);
    const select = target.querySelector<HTMLSelectElement>('#pref-selected-row-style')!;
    expect(select).not.toBeNull();
    expect(select.value).toBe('solid');

    select.value = 'card';
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    const form = target.querySelector<HTMLFormElement>('form.modal-form')!;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    await vi.waitFor(() => {
      expect(appStore.settingsModalOpen).toBe(false);
    });
    expect(savePrefsSpy).toHaveBeenCalledTimes(1);
    expect(savePrefsSpy).toHaveBeenCalledWith({ selected_row_style: 'card' });
    expect(document.documentElement.dataset.selectedRowStyle).toBe('card');
  });

  it('R2-M-02: SettingsModal logout expires the session cookie server-side before reloading, and stays put on failure', async () => {
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.settingsModalOpen = true;
    const disconnectSpy = vi.spyOn(appStore, 'disconnectSSE');
    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockRejectedValueOnce(new Error('Failed to fetch'))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    const reloadMock = vi.fn();
    const originalLocation = window.location;
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { ...originalLocation, reload: reloadMock },
    });

    try {
      mountComponent(SettingsModal);
      const logoutBtn = Array.from(target.querySelectorAll<HTMLButtonElement>('button')).find(
        (b) => b.textContent?.includes('退出登录'),
      )!;
      expect(logoutBtn).toBeDefined();

      logoutBtn.click();
      await vi.waitFor(() => {
        expect(target.querySelector('.error-box')?.textContent).toContain('退出登录失败');
      });
      expect(reloadMock).not.toHaveBeenCalled();
      expect(disconnectSpy).not.toHaveBeenCalled();

      logoutBtn.click();
      await vi.waitFor(() => {
        expect(reloadMock).toHaveBeenCalledTimes(1);
      });
      expect(disconnectSpy).toHaveBeenCalled();
      expect(fetchMock).toHaveBeenCalledTimes(2);
      const [url, init] = fetchMock.mock.calls[1] as [string, RequestInit];
      expect(url).toBe('./api/auth/session');
      expect(init.method).toBe('DELETE');
      expect((init.headers as Headers).has('Authorization')).toBe(false);
    } finally {
      Object.defineProperty(window, 'location', { configurable: true, value: originalLocation });
    }
  });

  it('L-09: SettingsModal desktop check_for_updates toasts error/checking/up_to_date accurately and never falsely toasts up-to-date', async () => {
    const responses: Array<Record<string, unknown>> = [
      { phase: 'error', update_available: false, last_error: 'network down', current_version: 'v0.2.8' },
      { phase: 'checking', update_available: false, current_version: 'v0.2.8' },
      { phase: 'idle', update_available: false, current_version: 'v0.2.8' },
      { phase: 'up_to_date', update_available: false, current_version: 'v0.2.8' },
      { phase: 'available', update_available: true, latest_version: 'v0.3.0', current_version: 'v0.2.8' },
    ];
    let checkCallIdx = 0;

    const invokeMock = vi.fn(async (cmd: string) => {
      if (cmd === 'get_update_status') {
        return { phase: 'idle', update_available: false, current_version: 'v0.2.8' };
      }
      if (cmd === 'check_for_updates') {
        return responses[checkCallIdx++];
      }
      return null;
    });

    (window as unknown as { __TAURI_INTERNALS__: { invoke: typeof invokeMock } }).__TAURI_INTERNALS__ = {
      invoke: invokeMock,
    };

    const toastSpy = vi.spyOn(appStore, 'showToast');

    mountComponent(SettingsModal);
    await Promise.resolve();
    flushSync();

    const updateRows = target.querySelectorAll('.update-row');
    expect(updateRows.length).toBe(2);
    const desktopCheckBtn = updateRows[1].querySelector<HTMLButtonElement>('.update-actions .btn')!;

    // 1. error
    desktopCheckBtn.click();
    flushSync();
    await vi.waitFor(() => {
      expect(toastSpy).toHaveBeenCalledTimes(1);
      expect(desktopCheckBtn.disabled).toBe(false);
    });
    expect(toastSpy).toHaveBeenLastCalledWith('检查桌面客户端更新失败: network down');
    expect(updateRows[1].textContent).toContain('检查失败');
    expect(updateRows[1].textContent).not.toContain('已是最新');

    // 2. checking
    desktopCheckBtn.click();
    flushSync();
    await vi.waitFor(() => {
      expect(toastSpy).toHaveBeenCalledTimes(2);
      expect(desktopCheckBtn.disabled).toBe(false);
    });
    expect(toastSpy).toHaveBeenLastCalledWith('正在检查桌面客户端更新，请稍候...');
    expect(updateRows[1].textContent).not.toContain('已是最新');

    // 3. idle -> must NOT falsely toast up-to-date
    desktopCheckBtn.click();
    flushSync();
    await vi.waitFor(() => {
      expect(checkCallIdx).toBe(3);
      expect(desktopCheckBtn.disabled).toBe(false);
    });
    flushSync();
    expect(toastSpy).toHaveBeenCalledTimes(2);
    expect(updateRows[1].textContent).not.toContain('已是最新');

    // 4. up_to_date
    desktopCheckBtn.click();
    flushSync();
    await vi.waitFor(() => {
      expect(toastSpy).toHaveBeenCalledTimes(3);
      expect(desktopCheckBtn.disabled).toBe(false);
    });
    expect(toastSpy).toHaveBeenLastCalledWith('桌面客户端已是最新版本 (v0.2.8)');
    expect(updateRows[1].textContent).toContain('已是最新');

    // 5. available
    desktopCheckBtn.click();
    flushSync();
    await vi.waitFor(() => {
      expect(toastSpy).toHaveBeenCalledTimes(4);
      expect(desktopCheckBtn.disabled).toBe(false);
    });
    expect(toastSpy).toHaveBeenLastCalledWith('发现桌面客户端新版本 v0.3.0');
  });

  it('L-14: ReparentModal filters self, descendants, and duplicate av_session_id nodes and rejects self/descendant manual entry', async () => {
    const grandChild = makeNode({
      node_key: 'av:antigravity-cli:gc',
      av_session_id: 'antigravity-cli:gc',
      tmux_session_id: '$3',
      title: 'GrandChild',
    });
    const child = makeNode({
      node_key: 'av:antigravity-cli:c',
      av_session_id: 'antigravity-cli:c',
      tmux_session_id: '$2',
      title: 'Child',
      children: [grandChild],
    });
    const targetNode = makeNode({
      node_key: 'av:antigravity-cli:target',
      av_session_id: 'antigravity-cli:target',
      tmux_session_id: '$1',
      title: 'Target',
      children: [child],
    });
    const ancestor = makeNode({
      node_key: 'av:antigravity-cli:anc',
      av_session_id: 'antigravity-cli:anc',
      tmux_session_id: '$0',
      title: 'Ancestor',
      children: [targetNode],
    });
    const dupTarget = makeNode({
      node_key: 'tmux:$5:500',
      av_session_id: 'antigravity-cli:target',
      tmux_session_id: '$5',
      title: 'Dup Target',
    });
    const dupDescendant = makeNode({
      node_key: 'tmux:$6:600',
      av_session_id: 'antigravity-cli:gc',
      tmux_session_id: '$6',
      title: 'Dup GrandChild',
    });
    const unrelated = makeNode({
      node_key: 'av:antigravity-cli:other',
      av_session_id: 'antigravity-cli:other',
      tmux_session_id: '$7',
      title: 'Unrelated',
    });

    appStore.tree = {
      roots: [ancestor, dupTarget, dupDescendant, unrelated],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    const reparentSpy = vi.spyOn(appStore, 'reparentNode').mockResolvedValue();

    mountComponent(ReparentModal, { childNode: targetNode });

    const candidateValues = Array.from(target.querySelectorAll('.result-item .result-id')).map(
      (el) => el.textContent?.trim(),
    );
    expect(candidateValues).toEqual(['antigravity-cli:anc', 'antigravity-cli:other']);

    // Manual entry of descendant AV session ID is blocked client-side
    const customInput = target.querySelector<HTMLInputElement>('#reparent-search')!;
    customInput.value = 'antigravity-cli:gc';
    customInput.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();

    const form = target.querySelector<HTMLFormElement>('form.modal-form')!;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    expect(reparentSpy).not.toHaveBeenCalled();
    expect(target.querySelector('.error-box')?.textContent).toContain('不能将当前会话或其子孙会话设为父节点');
  });

  it('M-10: 401 auth lock prevents DeriveModal from hijacking Enter/Escape and cancels SettingsModal shortcut recording', () => {
    // 1. DeriveModal behind AuthGate overlay on 401 lock
    const submitDeriveSpy = vi.spyOn(appStore, 'submitDerive').mockResolvedValue({
      node_key: 'tmux:$99:1000',
      tmux_session_id: '$99',
      tmux_session_name: 'should-not-run',
    });
    appStore.deriveModalOpen = true;
    const deriveComp = mountComponent(DeriveModal, { parent: null });

    appStore.setAuthState({ checking: false, authenticated: false });
    flushSync();

    // Simulate AuthGate token input outside modal receiving Enter
    const authInput = document.createElement('input');
    authInput.id = 'agentmux-token-input';
    document.body.appendChild(authInput);

    const enterEv = new KeyboardEvent('keydown', {
      key: 'Enter',
      code: 'Enter',
      bubbles: true,
      cancelable: true,
    });
    authInput.dispatchEvent(enterEv);
    expect(enterEv.defaultPrevented).toBe(false);
    expect(submitDeriveSpy).not.toHaveBeenCalled();

    const escDeriveEv = new KeyboardEvent('keydown', {
      key: 'Escape',
      code: 'Escape',
      bubbles: true,
      cancelable: true,
    });
    window.dispatchEvent(escDeriveEv);
    expect(appStore.deriveModalOpen).toBe(true);

    unmount(deriveComp);
    mountedComponents.pop();

    // 2. SettingsModal with active shortcut recording on 401 lock
    target.innerHTML = '';
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.settingsModalOpen = true;
    const settingsComp = mountComponent(SettingsModal);

    // Switch to shortcuts tab and begin recording a shortcut
    const navItems = target.querySelectorAll<HTMLButtonElement>('.settings-nav .nav-item');
    navItems[1].click();
    flushSync();
    const recorderBtn = target.querySelector<HTMLButtonElement>('.key-recorder')!;
    recorderBtn.click();
    flushSync();
    expect(appStore.shortcutRecordingActive).toBe(true);

    // 401 lock activates while recording: recording must cancel immediately
    appStore.setAuthState({ checking: false, authenticated: false });
    flushSync();
    expect(appStore.shortcutRecordingActive).toBe(false);

    // Typing into AuthGate token input must NOT be intercepted by capture-phase keydown listener
    const tokenKeyEv = new KeyboardEvent('keydown', {
      key: 'a',
      code: 'KeyA',
      bubbles: true,
      cancelable: true,
    });
    authInput.dispatchEvent(tokenKeyEv);
    expect(tokenKeyEv.defaultPrevented).toBe(false);

    // Escape must NOT close SettingsModal behind AuthGate
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    expect(appStore.settingsModalOpen).toBe(true);

    unmount(settingsComp);
    mountedComponents.pop();

    // 3. WorkspaceModal, UpdateModal, ReparentModal, RenameModal ignore Escape while auth-locked
    target.innerHTML = '';
    const sampleNode = makeNode({ node_key: 'av:a', av_session_id: 'a', tmux_session_id: '$1' });
    appStore.workspaceModalOpen = true;
    appStore.updateModalOpen = true;
    appStore.reparentTargetNode = sampleNode;
    appStore.renameTargetNode = sampleNode;

    mountComponent(WorkspaceModal);
    mountComponent(UpdateModal);
    mountComponent(ReparentModal, { childNode: sampleNode });
    mountComponent(RenameModal, { node: sampleNode });

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    flushSync();

    expect(appStore.workspaceModalOpen).toBe(true);
    expect(appStore.updateModalOpen).toBe(true);
    expect(appStore.reparentTargetNode).toEqual(sampleNode);
    expect(appStore.renameTargetNode).toEqual(sampleNode);

    authInput.remove();
  });

  it('R4-webui-09: ReparentModal submits the highlighted parent after a tree refresh moved it, and none when it is gone', async () => {
    const node = (n: number, title: string) =>
      makeNode({ node_key: `av:claude-code:${n}`, av_session_id: `claude-code:${n}`, tmux_session_id: `$${n}`, title });
    const child = node(1, 'child');
    const setRoots = (...roots: TreeNode[]) => {
      appStore.tree = { ...appStore.tree, roots };
      flushSync();
    };
    setRoots(child, node(2, 'two'), node(3, 'three'));
    const reparent = vi.spyOn(appStore, 'reparentNode').mockResolvedValue();
    mountComponent(ReparentModal, { childNode: child });
    const input = target.querySelector<HTMLInputElement>('#reparent-search')!;
    const press = (k: string) => {
      input.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true }));
      flushSync();
    };
    const highlighted = () => target.querySelector('.result-item.active .result-label')?.textContent?.trim();
    const moveOver = (el: Element, x: number) => {
      el.dispatchEvent(new MouseEvent('mousemove', { bubbles: true, clientX: x, clientY: 5 }));
      flushSync();
    };

    press('ArrowDown');
    press('ArrowDown');
    expect(highlighted()).toBe('three');
    setRoots(child, node(3, 'three'), node(4, 'four'), node(2, 'two'));
    expect(highlighted()).toBe('three');

    // The pointer moves the highlight, but not when the list moves under a still pointer.
    moveOver(target.querySelectorAll('.result-item')[2], 10);
    expect(highlighted()).toBe('two');
    setRoots(child, node(2, 'two'), node(3, 'three'), node(4, 'four'));
    moveOver(target.querySelectorAll('.result-item')[2], 10);
    expect(highlighted()).toBe('two');

    // Gone from the list: the only remaining match is not submitted in its place.
    input.value = 't';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    press('ArrowDown');
    expect(highlighted()).toBe('two');
    setRoots(child, node(3, 'three'));
    press('Enter');
    expect(reparent).not.toHaveBeenCalled();
    expect(target.querySelector('.error-box')?.textContent).toContain('请重新选择');

    press('ArrowDown');
    setRoots(child, node(5, 'ten'), node(3, 'three'));
    press('Enter');
    await Promise.resolve();
    expect(reparent).toHaveBeenCalledWith(child, 'claude-code:3');
  });
});
