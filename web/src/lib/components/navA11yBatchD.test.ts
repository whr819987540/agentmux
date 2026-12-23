import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppStore, DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { TreeNode, TreeResponse } from '../types';
import { installMemoryStorage } from '../testing/memoryStorage';
import { DEFAULT_SHORTCUTS, handleGlobalShortcut } from '../utils/shortcuts';
import QuickSwitchModal from './QuickSwitchModal.svelte';
import TreeSidebar from './TreeSidebar.svelte';

function makeNode(key: string, overrides: Partial<TreeNode> = {}, children: TreeNode[] = []): TreeNode {
  const n = key.replace(/\D/g, '') || '0';
  return {
    node_key: `tmux:$${n}:100`,
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#888',
    title: key,
    project: 'agentmux',
    project_color: '#888',
    cwd: '/tmp/work',
    tmux_session_id: `$${n}`,
    tmux_session_name: `sess-${n}`,
    tmux_created_at: 100,
    state: 'idle',
    unread_done: false,
    children,
    ...overrides,
  };
}

function tree(roots: TreeNode[]): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: ['agentmux'], synced_at: '' };
}

/**
 * alpha1 ─┬─ beta2 ── gamma3 (waiting)
 *         └─ delta4
 * omega5
 */
function sampleTree(): TreeResponse {
  return tree([
    makeNode('alpha1', {}, [
      makeNode('beta2', {}, [makeNode('gamma3', { state: 'waiting_input', project: 'web' })]),
      makeNode('delta4'),
    ]),
    makeNode('omega5', { state: 'done' }),
  ]);
}

async function flushAsync(rounds = 4): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

function key(target: EventTarget, k: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const ev = new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(ev);
  flushSync();
  return ev;
}

describe('Round 3 Batch D: navigation, layout and accessibility', () => {
  let host: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  function render(component: unknown, props: Record<string, unknown> = {}): void {
    mounted.push(mount(component as never, { target: host, props }) as Record<string, unknown>);
    flushSync();
  }

  function renderSidebar(): void {
    render(TreeSidebar, {
      width: 304,
      collapsed: false,
      onToggleCollapse: () => {},
      onResizeWidth: () => {},
      onRequestKill: () => {},
    });
  }

  const rows = () => Array.from(host.querySelectorAll<HTMLElement>('[role="treeitem"]'));
  const rowTitles = () => rows().map((r) => r.querySelector('.node-title')?.textContent?.trim());
  const row = (title: string) => rows().find((r) => r.querySelector('.node-title')?.textContent?.trim() === title)!;

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    host = document.createElement('div');
    document.body.appendChild(host);
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.tree = sampleTree();
    appStore.treeLoaded = true;
    appStore.treeLoadError = '';
    appStore.treeFoldedKeys = new Set();
    appStore.treeQuery = '';
    appStore.typeFilter = 'all';
    appStore.projectFilter = '';
    appStore.selectedTmuxSessionID = '$4';
    appStore.selectedNodeKey = 'tmux:$4:100';
    appStore.quickSwitchOpen = false;
    appStore.setAuthState({ checking: false, authenticated: true });
  });

  afterEach(() => {
    while (mounted.length) unmount(mounted.pop()!);
    host.remove();
    appStore.treeQuery = '';
    appStore.quickSwitchOpen = false;
    appStore.treeFoldedKeys = new Set();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('R3-M-13: the name filter keeps matches with their ancestors, ignores folds, and Enter opens the first match', async () => {
    const select = vi.spyOn(appStore, 'selectNode').mockResolvedValue();
    appStore.treeFoldedKeys = new Set(['tmux:$1:100']);
    renderSidebar();
    expect(rowTitles()).toEqual(['alpha1', 'omega5']);

    const input = host.querySelector<HTMLInputElement>('[data-testid="tree-search"]')!;
    input.value = 'GAMMA';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    // The match shows inside its folded parent, with its ancestors for context.
    expect(rowTitles()).toEqual(['alpha1', 'beta2', 'gamma3']);

    // Enter opens the match itself, not the ancestors listed around it.
    key(input, 'Enter');
    await flushAsync();
    expect(select).toHaveBeenLastCalledWith(expect.objectContaining({ tmux_session_id: '$3' }));

    input.value = '$5';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    expect(rowTitles()).toEqual(['omega5']);

    key(input, 'Enter');
    await flushAsync();
    expect(select).toHaveBeenCalledWith(expect.objectContaining({ tmux_session_id: '$5' }));

    input.value = 'nothing-like-this';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    expect(rows()).toHaveLength(0);
    expect(host.textContent).toContain('没有匹配「nothing-like-this」的会话');

    key(input, 'Escape');
    expect(appStore.treeQuery).toBe('');
    // The fold the user chose is back once the filter is cleared.
    expect(rowTitles()).toEqual(['alpha1', 'omega5']);
  });

  it('R3-M-13: a jump to a session the name filter hides clears the filter and says so', async () => {
    const store = new AppStore();
    store.tree = sampleTree();
    store.treeQuery = 'omega';
    const toast = vi.spyOn(store, 'showToast');
    vi.spyOn(store, 'selectNode').mockResolvedValue();
    await store.switchToNode(store.tree.roots[0].children[0].children[0]);
    expect(store.treeQuery).toBe('');
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('清除了名称筛选「omega」'), 5000);
  });

  it('R3-L-14: tree ARIA (flat tree), one Tab stop, and arrow-key navigation', () => {
    renderSidebar();
    expect(host.querySelector('.tree-children[role="group"]')).toBeNull();
    const alpha = row('alpha1');
    expect(alpha.getAttribute('aria-level')).toBe('1');
    expect(alpha.getAttribute('aria-expanded')).toBe('true');
    expect(alpha.getAttribute('aria-setsize')).toBe('2');
    expect(row('delta4').getAttribute('aria-level')).toBe('2');
    expect(row('delta4').getAttribute('aria-posinset')).toBe('2');
    expect(row('delta4').hasAttribute('aria-expanded')).toBe(false);
    expect(row('gamma3').getAttribute('aria-label')).toContain('等待审批或输入');

    // Only the selected row is a Tab stop; inline buttons are not.
    const tabStops = () => rows().filter((r) => r.tabIndex === 0);
    expect(tabStops().map((r) => r.getAttribute('aria-label')?.split('，')[0])).toEqual(['delta4']);
    expect(host.querySelector('.tree-scroll .chevron-btn')?.getAttribute('tabindex')).toBe('-1');

    row('delta4').focus();
    key(document.activeElement!, 'ArrowDown');
    expect(document.activeElement).toBe(row('omega5'));
    expect(tabStops()).toEqual([row('omega5')]);
    key(document.activeElement!, 'Home');
    expect(document.activeElement).toBe(row('alpha1'));
    key(document.activeElement!, 'ArrowRight');
    expect(document.activeElement).toBe(row('beta2'));
    key(document.activeElement!, 'ArrowLeft');
    expect(row('beta2').getAttribute('aria-expanded')).toBe('false');
    expect(rowTitles()).not.toContain('gamma3');
    key(document.activeElement!, 'ArrowLeft');
    expect(document.activeElement).toBe(row('alpha1'));
    key(row('beta2'), 'ArrowRight');
    expect(rowTitles()).toContain('gamma3');
    key(document.activeElement!, 'End');
    expect(document.activeElement).toBe(row('omega5'));
  });

  it('R3-L-09 / R3-L-14: Shift+F10 opens a keyboard menu, Esc closes it and focus returns to the row', () => {
    appStore.workspaces = [
      { id: 'ws1', name: 'Alpha', color: '', description: '', members: [], created_at: '', updated_at: '' },
    ] as never;
    renderSidebar();
    const delta = row('delta4');
    delta.focus();
    key(delta, 'F10', { shiftKey: true });
    const menu = host.querySelector<HTMLElement>('[data-testid="node-menu"]')!;
    expect(menu).not.toBeNull();
    expect(menu.style.position).toBe('fixed');
    const items = Array.from(menu.querySelectorAll<HTMLElement>('[role="menuitem"], [role="menuitemcheckbox"]'));
    expect(menu.querySelectorAll('button:not([role])')).toHaveLength(0);
    expect(document.activeElement).toBe(items[0]);
    key(document.activeElement!, 'ArrowDown');
    expect(document.activeElement).toBe(items[1]);
    key(document.activeElement!, 'ArrowUp');
    key(document.activeElement!, 'ArrowUp');
    expect(document.activeElement).toBe(items[items.length - 1]);

    // The workspace list is one entry that unfolds.
    expect(menu.querySelector('[role="menuitemcheckbox"]')).toBeNull();
    menu.querySelector<HTMLButtonElement>('[data-testid="ws-group-toggle"]')!.click();
    flushSync();
    expect(menu.querySelector('[role="menuitemcheckbox"]')?.textContent).toContain('Alpha');

    key(document.activeElement!, 'Escape');
    expect(host.querySelector('[data-testid="node-menu"]')).toBeNull();
    expect(document.activeElement).toBe(row('delta4'));
    appStore.workspaces = [];
  });

  it('R3-L-22: inline actions are rendered only for the hovered / focused / menu row', () => {
    const many = Array.from({ length: 200 }, (_, i) => makeNode(`row${i + 10}`));
    appStore.tree = tree(many);
    renderSidebar();
    expect(rows()).toHaveLength(200);
    expect(host.querySelectorAll('[data-testid="row-actions"]')).toHaveLength(0);
    const perRow = host.querySelector('.tree-canvas')!.querySelectorAll('*').length / 200;
    // 27 elements per row before (most of them hidden buttons and their icons).
    expect(perRow).toBeLessThan(16);
    rows()[3].dispatchEvent(new Event('pointerenter'));
    flushSync();
    expect(host.querySelectorAll('[data-testid="row-actions"]')).toHaveLength(1);
    rows()[3].dispatchEvent(new Event('pointerleave'));
    flushSync();
    expect(host.querySelectorAll('[data-testid="row-actions"]')).toHaveLength(0);
    rows()[5].focus();
    flushSync();
    expect(host.querySelectorAll('[data-testid="row-actions"]')).toHaveLength(1);
  });

  it('R3-M-13: Ctrl+Shift+K opens the quick switcher, waiting first; ↓ + Enter switches', async () => {
    const opened = handleGlobalShortcut(
      new KeyboardEvent('keydown', { key: 'K', code: 'KeyK', ctrlKey: true, shiftKey: true, cancelable: true }),
      appStore.shortcuts,
      appStore.buildShortcutHandlers(),
    );
    expect(opened).toBe('quick_switch');
    expect(appStore.quickSwitchOpen).toBe(true);
    expect(appStore.hasBlockingModalOpen).toBe(true);

    const switchTo = vi.spyOn(appStore, 'switchToNode').mockResolvedValue();
    render(QuickSwitchModal);
    await flushAsync(1);
    const input = host.querySelector<HTMLInputElement>('[data-testid="quick-switch"] input')!;
    expect(document.activeElement).toBe(input);
    const titles = () =>
      Array.from(host.querySelectorAll('[role="option"] .qs-title')).map((el) => el.textContent?.trim());
    expect(titles()).toEqual(['gamma3', 'omega5', 'alpha1', 'beta2', 'delta4']);
    expect(host.querySelector('[role="option"][aria-selected="true"]')?.textContent).toContain('gamma3');

    input.value = 'a';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    key(input, 'ArrowDown');
    key(input, 'Enter');
    await flushAsync();
    expect(switchTo).toHaveBeenCalledWith(expect.objectContaining({ title: 'omega5' }));
    expect(appStore.quickSwitchOpen).toBe(false);
  });

  it('R4-webui-09: the quick switcher keeps its highlight on the same session when the list is re-ranked', async () => {
    const switchTo = vi.spyOn(appStore, 'switchToNode').mockResolvedValue();
    appStore.tree = tree([makeNode('alpha1'), makeNode('beta2'), makeNode('gamma3')]);
    appStore.quickSwitchOpen = true;
    render(QuickSwitchModal);
    await flushAsync(1);
    const input = host.querySelector<HTMLInputElement>('[data-testid="quick-switch"] input')!;
    const highlighted = () =>
      host.querySelector('[role="option"][aria-selected="true"] .qs-title')?.textContent?.trim();
    expect(highlighted()).toBe('alpha1');

    // The default highlight stays too: gamma goes on top.
    const waiting = makeNode('gamma3', { state: 'waiting_input' });
    appStore.tree = tree([makeNode('alpha1'), makeNode('beta2'), waiting]);
    flushSync();
    expect(highlighted()).toBe('alpha1');

    key(input, 'ArrowDown');
    expect(highlighted()).toBe('beta2');
    // alpha is done, and beta gets its AgentsView id: other positions, another node_key.
    appStore.tree = tree([
      makeNode('alpha1', { state: 'done' }),
      waiting,
      makeNode('beta2', { node_key: 'av:claude-code:2', av_session_id: 'claude-code:2' }),
    ]);
    flushSync();
    expect(highlighted()).toBe('beta2');

    // Another query starts from the top again.
    const query = (value: string) => {
      input.value = value;
      input.dispatchEvent(new Event('input', { bubbles: true }));
      flushSync();
    };
    query('a');
    expect(highlighted()).toBe('gamma3');
    query('');
    key(input, 'ArrowDown');
    key(input, 'ArrowDown');
    key(input, 'Enter');
    await flushAsync();
    expect(switchTo).toHaveBeenCalledWith(expect.objectContaining({ title: 'beta2' }));
  });

  it('R4-webui-10: a mouse click on the row of the open terminal puts the focus into it', () => {
    vi.spyOn(appStore, 'selectNode').mockResolvedValue();
    const terminal = document.createElement('textarea');
    terminal.className = 'xterm-helper-textarea';
    document.body.appendChild(terminal);
    renderSidebar();
    const click = (el: HTMLElement, init: MouseEventInit & { pointerType?: string } = {}) => {
      const rowEl = el.closest<HTMLElement>('[role="treeitem"]')!;
      rowEl.focus(); // what the browser does on mousedown
      const ev = new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1, ...init });
      if (init.pointerType) Object.defineProperty(ev, 'pointerType', { value: init.pointerType });
      el.dispatchEvent(ev);
      flushSync();
      return document.activeElement === terminal;
    };
    try {
      expect(click(row('delta4'), { pointerType: 'mouse' })).toBe(true);
      expect(click(row('delta4').querySelector<HTMLElement>('.node-title')!)).toBe(true);
      // Another session: its own pane takes the focus once it is connected.
      expect(click(row('omega5'), { pointerType: 'mouse' })).toBe(false);
      // A tap would open the soft keyboard; Enter, Space and scripted clicks keep the row focused.
      expect(click(row('delta4'), { pointerType: 'touch' })).toBe(false);
      expect(click(row('delta4'), { detail: 0 })).toBe(false);
      row('delta4').focus();
      key(row('delta4'), 'Enter');
      expect(document.activeElement).toBe(row('delta4'));
      // Inline buttons of the row do their own thing.
      expect(click(row('delta4').querySelector<HTMLElement>('.mark-unread-quick')!)).toBe(false);
      appStore.touchInput = true;
      flushSync();
      expect(click(row('delta4'))).toBe(false);

      appStore.touchInput = false;
      appStore.selectedTmuxSessionID = '$1';
      appStore.selectedNodeKey = 'tmux:$1:100';
      flushSync();
      expect(click(row('alpha1').querySelector<HTMLElement>('.chevron-btn')!)).toBe(false);
    } finally {
      appStore.touchInput = false;
      terminal.remove();
    }
  });
});
