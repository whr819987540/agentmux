import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppStore, DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { TreeNode, TreeResponse, Workspace } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import { NODE_DRAG_MIME } from '../utils/relationDrop';
import { TYPE_FILTER_STORAGE_KEY } from '../utils/typeFilterScope';
import RelationDropModal from './RelationDropModal.svelte';
import ReparentModal from './ReparentModal.svelte';
import TreeNodeItem from './TreeNodeItem.svelte';
import TreeSidebar from './TreeSidebar.svelte';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'tmux:$1:100',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy4',
    profile_color: '#1565C0',
    title: 'session',
    project: 'autodl-tmp',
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
    name: 'Alpha',
    color: '#6e8efb',
    description: '',
    sort_order: 0,
    members: [],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  };
}

function makeTree(roots: TreeNode[]): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: [], synced_at: '' };
}

function stubStorage(): Map<string, string> {
  const map = new Map<string, string>();
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => map.get(k) ?? null,
    setItem: (k: string, v: string) => {
      map.set(k, String(v));
    },
    removeItem: (k: string) => {
      map.delete(k);
    },
  });
  return map;
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

const agyA = makeNode({
  node_key: 'av:antigravity-cli:a',
  av_session_id: 'antigravity-cli:a',
  tmux_session_id: '$1',
  title: 'AGY A',
});
const claudeB = makeNode({
  node_key: 'av:claude-code:b',
  av_session_id: 'claude-code:b',
  tmux_session_id: '$2',
  agent_type: 'claude',
  profile_id: 'claude',
  title: 'Claude B',
});
const shellC = makeNode({
  node_key: 'tmux:$3:300',
  tmux_session_id: '$3',
  agent_type: 'other',
  profile_id: '',
  title: 'zsh C',
});

describe('per-workspace agent type filter (store)', () => {
  let storage: Map<string, string>;

  beforeEach(() => {
    storage = stubStorage();
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('remembers a separate filter for each workspace and for the all scope', () => {
    const store = new AppStore();
    const ws1 = makeWorkspace({
      id: 'ws-1',
      members: [{ member_key: agyA.node_key, av_session_id: 'antigravity-cli:a' }, { member_key: claudeB.node_key, av_session_id: 'claude-code:b' }],
    });
    const ws2 = makeWorkspace({
      id: 'ws-2',
      name: 'Beta',
      members: [{ member_key: agyA.node_key, av_session_id: 'antigravity-cli:a' }, { member_key: claudeB.node_key, av_session_id: 'claude-code:b' }],
    });
    store.workspaces = [ws1, ws2];
    store.tree = makeTree([agyA, claudeB, shellC]);

    store.selectWorkspace('ws-1');
    store.typeFilter = 'agy';
    expect(store.filteredRoots.map((n) => n.node_key)).toEqual([agyA.node_key]);

    store.selectWorkspace('ws-2');
    expect(store.typeFilter).toBe('all');
    store.typeFilter = 'claude';
    expect(store.filteredRoots.map((n) => n.node_key)).toEqual([claudeB.node_key]);

    store.selectAllScope('');
    expect(store.typeFilter).toBe('all');
    store.typeFilter = 'other';
    expect(store.filteredRoots.map((n) => n.node_key)).toEqual([shellC.node_key]);

    store.selectWorkspace('ws-1');
    expect(store.typeFilter).toBe('agy');
    store.selectWorkspace('ws-2');
    expect(store.typeFilter).toBe('claude');

    expect(JSON.parse(storage.get(TYPE_FILTER_STORAGE_KEY)!)).toEqual({
      'ws-1': 'agy',
      'ws-2': 'claude',
      __all__: 'other',
    });

    const rehydrated = new AppStore();
    rehydrated.workspaces = [ws1, ws2];
    rehydrated.selectWorkspace('ws-2');
    expect(rehydrated.typeFilter).toBe('claude');
  });

  it('drops the filter of a deleted workspace and of workspaces gone from the server', async () => {
    storage.set(
      TYPE_FILTER_STORAGE_KEY,
      JSON.stringify({ 'ws-1': 'agy', 'ws-2': 'claude', 'ws-stale': 'other', __all__: 'agy' }),
    );
    const fetchMock = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (String(url).includes('/api/workspaces') && init?.method === 'DELETE') {
        return new Response(null, { status: 204 });
      }
      if (String(url).includes('/api/workspaces')) {
        return jsonResponse({ workspaces: [makeWorkspace({ id: 'ws-1' }), makeWorkspace({ id: 'ws-2' })] });
      }
      return jsonResponse({});
    });
    vi.stubGlobal('fetch', fetchMock);

    const store = new AppStore();
    await store.loadWorkspaces();
    expect(store.typeFilterByScope).toEqual({ 'ws-1': 'agy', 'ws-2': 'claude', __all__: 'agy' });

    store.selectWorkspace('ws-2');
    expect(await store.removeWorkspace('ws-2')).toBe(true);
    expect(store.typeFilterByScope).toEqual({ 'ws-1': 'agy', __all__: 'agy' });
    expect(store.typeFilter).toBe('agy');
    expect(JSON.parse(storage.get(TYPE_FILTER_STORAGE_KEY)!)).toEqual({ 'ws-1': 'agy', __all__: 'agy' });
  });
});

describe('workspace filter, searchable reparent picker, and drag & drop relations (components)', () => {
  let target: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  function mountComponent(Component: any, props?: Record<string, unknown>): void {
    mounted.push(mount(Component, { target, props }));
    flushSync();
  }

  function dragEvent(type: string, types: string[] = [NODE_DRAG_MIME]): Event {
    const ev = new Event(type, { bubbles: true, cancelable: true });
    const data = new Map<string, string>();
    Object.defineProperty(ev, 'dataTransfer', {
      value: {
        types,
        effectAllowed: 'all',
        dropEffect: 'none',
        setData: (k: string, v: string) => {
          data.set(k, v);
          if (!types.includes(k)) types.push(k);
        },
        getData: (k: string) => data.get(k) ?? '',
      },
    });
    return ev;
  }

  beforeEach(() => {
    stubStorage();
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.tree = makeTree([]);
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.typeFilterByScope = {};
    appStore.hiddenProjectTagScopes = [];
    appStore.projectFilter = '';
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.reparentTargetNode = null;
    appStore.relationDrop = null;
    appStore.endNodeDrag();
    appStore.authChecking = false;
    appStore.authAuthenticated = true;
    appStore.toastMessage = '';
  });

  afterEach(() => {
    while (mounted.length) unmount(mounted.pop()!);
    target.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('TreeSidebar filter chips switch with the active workspace', () => {
    const members = [
      { member_key: agyA.node_key, av_session_id: 'antigravity-cli:a' },
      { member_key: claudeB.node_key, av_session_id: 'claude-code:b' },
    ];
    appStore.workspaces = [
      makeWorkspace({ id: 'ws-1', name: 'Alpha', members }),
      makeWorkspace({ id: 'ws-2', name: 'Beta', members }),
    ];
    appStore.tree = makeTree([agyA, claudeB, shellC]);
    appStore.selectWorkspace('ws-1');

    mountComponent(TreeSidebar, {
      onToggleCollapse: () => {},
      onResizeWidth: () => {},
      onRequestKill: () => {},
    });

    const chip = (label: string) =>
      Array.from(target.querySelectorAll<HTMLButtonElement>('.seg-btn')).find(
        (b) => b.textContent?.trim() === label,
      )!;
    const activeChip = () => target.querySelector('.seg-btn.active')?.textContent?.trim();

    chip('AGY').click();
    flushSync();
    expect(activeChip()).toBe('AGY');
    expect(target.querySelectorAll('.tree-row')).toHaveLength(1);

    appStore.selectWorkspace('ws-2');
    flushSync();
    expect(activeChip()).toBe('全部');
    expect(target.querySelectorAll('.tree-row')).toHaveLength(2);
    expect(target.querySelector('.segmented-filter')?.getAttribute('aria-label')).toContain('Beta');

    appStore.selectWorkspace('ws-1');
    flushSync();
    expect(activeChip()).toBe('AGY');
  });

  it('TreeSidebar keeps Claude children inside an AGY tree under the AGY filter when type_filter_whole_tree is enabled', () => {
    const claudeChild = makeNode({
      node_key: 'av:claude-code:autodl-16',
      av_session_id: 'claude-code:autodl-16',
      tmux_session_id: '$16',
      agent_type: 'claude',
      profile_id: 'claude',
      title: 'autodl-tmp-16',
    });
    const agyParent = makeNode({
      node_key: 'av:antigravity-cli:parent-1',
      av_session_id: 'antigravity-cli:parent-1',
      tmux_session_id: '$10',
      agent_type: 'agy',
      profile_id: 'agy',
      title: 'AGY Parent',
      children: [claudeChild],
    });
    appStore.tree = makeTree([agyParent, claudeB]);

    mountComponent(TreeSidebar, {
      onToggleCollapse: () => {},
      onResizeWidth: () => {},
      onRequestKill: () => {},
    });

    const chip = (label: string) =>
      Array.from(target.querySelectorAll<HTMLButtonElement>('.seg-btn')).find(
        (b) => b.textContent?.trim() === label,
      )!;
    const rowTitles = () =>
      Array.from(target.querySelectorAll<HTMLElement>('.tree-row .node-title')).map((el) =>
        el.textContent?.trim(),
      );

    chip('AGY').click();
    flushSync();
    // Default ON: AGY Parent + its Claude child appear; standalone Claude B does not
    expect(rowTitles()).toEqual(['AGY Parent', 'autodl-tmp-16']);

    // Disabled: only AGY Parent appears under AGY filter
    appStore.preferences = { ...appStore.preferences, type_filter_whole_tree: false };
    flushSync();
    expect(rowTitles()).toEqual(['AGY Parent']);
  });

  it('TreeSidebar project tag toggle hides project names only in the active workspace', () => {
    const members = [
      { member_key: agyA.node_key, av_session_id: 'antigravity-cli:a' },
      { member_key: claudeB.node_key, av_session_id: 'claude-code:b' },
    ];
    appStore.workspaces = [
      makeWorkspace({ id: 'ws-1', name: 'Alpha', members }),
      makeWorkspace({ id: 'ws-2', name: 'Beta', members }),
    ];
    appStore.tree = makeTree([agyA, claudeB, shellC]);
    appStore.selectWorkspace('ws-1');

    mountComponent(TreeSidebar, {
      onToggleCollapse: () => {},
      onResizeWidth: () => {},
      onRequestKill: () => {},
    });

    const toggle = () => target.querySelector<HTMLButtonElement>('.project-tag-toggle')!;
    const tagCount = () => target.querySelectorAll('.project-tag').length;

    expect(tagCount()).toBe(2);
    expect(toggle().getAttribute('aria-pressed')).toBe('true');
    expect(toggle().title).toContain('Alpha');

    toggle().click();
    flushSync();
    expect(tagCount()).toBe(0);
    expect(toggle().getAttribute('aria-pressed')).toBe('false');

    appStore.selectWorkspace('ws-2');
    flushSync();
    expect(tagCount()).toBe(2);
    expect(toggle().getAttribute('aria-pressed')).toBe('true');

    appStore.selectAllScope('');
    flushSync();
    expect(tagCount()).toBe(3);

    appStore.selectWorkspace('ws-1');
    flushSync();
    expect(tagCount()).toBe(0);
  });

  it('ReparentModal filters by typed keywords and submits the highlighted match with Enter', async () => {
    const parent12 = makeNode({
      node_key: 'av:antigravity-cli:c5d95a73-c650-4c38-b56a-7c73bac494f8',
      av_session_id: 'antigravity-cli:c5d95a73-c650-4c38-b56a-7c73bac494f8',
      raw_cid: 'c5d95a73-c650-4c38-b56a-7c73bac494f8',
      tmux_session_id: '$187',
      tmux_session_name: 'autodl-tmp-12',
      title: 'weird jsonl title',
    });
    const other = makeNode({
      node_key: 'av:antigravity-cli:zz',
      av_session_id: 'antigravity-cli:zz',
      tmux_session_id: '$5',
      tmux_session_name: 'autodl-tmp-5',
      title: 'Other',
    });
    const child15 = makeNode({
      node_key: 'av:antigravity-cli:ee60',
      av_session_id: 'antigravity-cli:ee60',
      tmux_session_id: '$200',
      tmux_session_name: 'autodl-tmp-15',
      title: 'Child 15',
    });
    appStore.tree = makeTree([parent12, other, child15]);
    const spy = vi.spyOn(appStore, 'reparentNode').mockResolvedValue();

    mountComponent(ReparentModal, { childNode: child15 });
    const input = target.querySelector<HTMLInputElement>('#reparent-search')!;
    expect(document.activeElement).toBe(input);
    expect(target.querySelectorAll('.result-item')).toHaveLength(2);

    input.value = 'tmp-12';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    const rows = target.querySelectorAll('.result-item');
    expect(rows).toHaveLength(1);
    expect(rows[0].textContent).toContain('autodl-tmp-12');

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    flushSync();
    await Promise.resolve();
    expect(spy).toHaveBeenCalledWith(child15, 'antigravity-cli:c5d95a73-c650-4c38-b56a-7c73bac494f8');
  });

  it('ReparentModal resolves a pasted bare UUID to the full AV session ID on save', async () => {
    const parent12 = makeNode({
      node_key: 'av:antigravity-cli:c5d95a73-c650-4c38-b56a-7c73bac494f8',
      av_session_id: 'antigravity-cli:c5d95a73-c650-4c38-b56a-7c73bac494f8',
      raw_cid: 'c5d95a73-c650-4c38-b56a-7c73bac494f8',
      tmux_session_id: '$187',
    });
    const child15 = makeNode({ node_key: 'av:antigravity-cli:ee60', av_session_id: 'antigravity-cli:ee60', tmux_session_id: '$200' });
    appStore.tree = makeTree([parent12, child15]);
    const spy = vi.spyOn(appStore, 'reparentNode').mockResolvedValue();

    mountComponent(ReparentModal, { childNode: child15 });
    const input = target.querySelector<HTMLInputElement>('#reparent-search')!;
    input.value = 'c5d95a73-c650-4c38-b56a-7c73bac494f8';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();

    target
      .querySelector<HTMLFormElement>('form.modal-form')!
      .dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    await Promise.resolve();
    expect(spy).toHaveBeenCalledWith(child15, 'antigravity-cli:c5d95a73-c650-4c38-b56a-7c73bac494f8');
  });

  it('ReparentModal supports arrow-key navigation and click selection', async () => {
    const p1 = makeNode({ node_key: 'av:antigravity-cli:p1', av_session_id: 'antigravity-cli:p1', tmux_session_id: '$11', title: 'Alpha one' });
    const p2 = makeNode({ node_key: 'av:antigravity-cli:p2', av_session_id: 'antigravity-cli:p2', tmux_session_id: '$12', title: 'Alpha two' });
    const child = makeNode({ node_key: 'av:antigravity-cli:ch', av_session_id: 'antigravity-cli:ch', tmux_session_id: '$13', title: 'Child' });
    appStore.tree = makeTree([p1, p2, child]);
    const spy = vi.spyOn(appStore, 'reparentNode').mockResolvedValue();

    mountComponent(ReparentModal, { childNode: child });
    const input = target.querySelector<HTMLInputElement>('#reparent-search')!;
    input.value = 'alpha';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();

    // Ambiguous query + save without choosing asks the user to pick one
    target
      .querySelector<HTMLFormElement>('form.modal-form')!
      .dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    expect(spy).not.toHaveBeenCalled();
    expect(target.querySelector('.error-box')?.textContent).toContain('2 个匹配');

    // No cursor until the user navigates; the first ArrowDown lands on the top item
    expect(target.querySelector('.result-item.active')).toBeNull();
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }));
    flushSync();
    expect(target.querySelector('.result-item.active')?.textContent).toContain('Alpha one');
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }));
    flushSync();
    expect(target.querySelector('.result-item.active')?.textContent).toContain('Alpha two');

    target.querySelectorAll<HTMLElement>('.result-item')[0].click();
    flushSync();
    expect(target.querySelector('.result-item.selected')?.textContent).toContain('Alpha one');

    target
      .querySelector<HTMLFormElement>('form.modal-form')!
      .dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    await Promise.resolve();
    expect(spy).toHaveBeenCalledWith(child, 'antigravity-cli:p1');
  });

  it('R2-L-24: ReparentModal never submits the default first candidate on Enter, honours IME / repeat, and submits an arrow-key choice', async () => {
    const p1 = makeNode({ node_key: 'av:antigravity-cli:p1', av_session_id: 'antigravity-cli:p1', tmux_session_id: '$11', title: 'Alpha one' });
    const p2 = makeNode({ node_key: 'av:antigravity-cli:p2', av_session_id: 'antigravity-cli:p2', tmux_session_id: '$12', title: 'Alpha two' });
    const child = makeNode({ node_key: 'av:antigravity-cli:ch', av_session_id: 'antigravity-cli:ch', tmux_session_id: '$13', title: 'Child' });
    appStore.tree = makeTree([p1, p2, child]);
    let resolveReparent: () => void = () => {};
    const spy = vi
      .spyOn(appStore, 'reparentNode')
      .mockImplementation(() => new Promise<void>((resolve) => (resolveReparent = resolve)));

    mountComponent(ReparentModal, { childNode: child });
    const input = target.querySelector<HTMLInputElement>('#reparent-search')!;
    const press = (init: KeyboardEventInit) =>
      input.dispatchEvent(new KeyboardEvent('keydown', { bubbles: true, cancelable: true, ...init }));

    // Accidental Enter right after opening (empty query): prompt instead of submitting
    press({ key: 'Enter' });
    flushSync();
    await Promise.resolve();
    expect(spy).not.toHaveBeenCalled();
    expect(target.querySelector('.error-box')?.textContent).toContain('请选择');

    // Enter while an IME candidate list is open, or held down, does nothing
    press({ key: 'ArrowDown' });
    flushSync();
    press({ key: 'Enter', isComposing: true });
    press({ key: 'Enter', keyCode: 229 });
    press({ key: 'Enter', repeat: true });
    flushSync();
    await Promise.resolve();
    expect(spy).not.toHaveBeenCalled();

    // Arrow-key choice + Enter submits that item, and a second Enter while saving is ignored
    press({ key: 'ArrowDown' });
    flushSync();
    press({ key: 'Enter' });
    flushSync();
    await Promise.resolve();
    expect(spy).toHaveBeenCalledTimes(1);
    expect(spy).toHaveBeenCalledWith(child, 'antigravity-cli:p2');
    press({ key: 'Enter' });
    flushSync();
    await Promise.resolve();
    expect(spy).toHaveBeenCalledTimes(1);
    resolveReparent();
  });

  it('R2-L-22: ReparentModal Escape that cancels an IME candidate list keeps the modal open', () => {
    const child = makeNode({ node_key: 'av:antigravity-cli:ch', av_session_id: 'antigravity-cli:ch', tmux_session_id: '$13', title: 'Child' });
    appStore.tree = makeTree([child]);
    appStore.reparentTargetNode = child;
    mountComponent(ReparentModal, { childNode: child });

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', isComposing: true }));
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', keyCode: 229 }));
    expect(appStore.reparentTargetNode).not.toBeNull();

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
    expect(appStore.reparentTargetNode).toBeNull();
  });

  it('dragging one terminal onto another opens the relation dialog, which saves the chosen parent', async () => {
    const source = makeNode({ node_key: 'av:antigravity-cli:src', av_session_id: 'antigravity-cli:src', tmux_session_id: '$21', title: 'Source' });
    const dest = makeNode({ node_key: 'av:antigravity-cli:dst', av_session_id: 'antigravity-cli:dst', tmux_session_id: '$22', title: 'Dest' });
    appStore.tree = makeTree([source, dest]);

    mountComponent(TreeNodeItem, { node: source, depth: 0, openMenuKey: '', onToggleMenu: () => {}, onRequestKill: () => {} });
    mountComponent(TreeNodeItem, { node: dest, depth: 0, openMenuKey: '', onToggleMenu: () => {}, onRequestKill: () => {} });
    const [srcRow, dstRow] = Array.from(target.querySelectorAll<HTMLElement>('.tree-row'));
    expect(srcRow.getAttribute('draggable')).toBe('true');

    const types: string[] = [];
    srcRow.dispatchEvent(dragEvent('dragstart', types));
    flushSync();
    expect(types).toContain(NODE_DRAG_MIME);
    expect(appStore.dragSourceNode?.node_key).toBe(source.node_key);
    expect(srcRow.classList.contains('dragging')).toBe(true);

    const over = dragEvent('dragover');
    dstRow.dispatchEvent(over);
    flushSync();
    expect(over.defaultPrevented).toBe(true);
    expect(dstRow.classList.contains('drop-target')).toBe(true);

    // Hovering the source itself is not a valid drop
    const selfOver = dragEvent('dragover');
    srcRow.dispatchEvent(selfOver);
    expect(selfOver.defaultPrevented).toBe(false);

    // File drags from the desktop are ignored by tree rows
    const fileOver = dragEvent('dragover', ['Files']);
    dstRow.dispatchEvent(fileOver);
    expect(fileOver.defaultPrevented).toBe(false);

    dstRow.dispatchEvent(dragEvent('drop'));
    flushSync();
    expect(appStore.dragSourceNode).toBeNull();
    expect(appStore.relationDrop?.source.node_key).toBe(source.node_key);
    expect(appStore.relationDrop?.target.node_key).toBe(dest.node_key);
    expect(appStore.hasBlockingModalOpen).toBe(true);

    const fetchMock = vi.fn().mockImplementation(async (url: string) => {
      if (String(url).includes('/api/continuations/')) return jsonResponse({ status: 'synced' });
      if (String(url).includes('/api/tree')) return jsonResponse(makeTree([{ ...dest, children: [{ ...source, parent_node_key: dest.node_key }] }]));
      return jsonResponse({});
    });
    vi.stubGlobal('fetch', fetchMock);

    mountComponent(RelationDropModal, { source: appStore.relationDrop!.source, target: appStore.relationDrop!.target });
    const buttons = target.querySelectorAll<HTMLButtonElement>('.option-btn');
    expect(buttons).toHaveLength(3);
    const under = target.querySelector<HTMLButtonElement>('[data-option="source_under_target"]')!;
    const beside = target.querySelector<HTMLButtonElement>('[data-option="source_beside_target"]')!;
    expect(under.disabled).toBe(false);
    expect(beside.disabled).toBe(true);
    expect(beside.textContent).toContain('已经同为根节点');

    under.click();
    await vi.waitFor(() => expect(appStore.relationDrop).toBeNull());
    const putCall = fetchMock.mock.calls.find(([u]) => String(u).includes('/api/continuations/'))!;
    expect(String(putCall[0])).toContain(encodeURIComponent('antigravity-cli:src'));
    expect((putCall[1] as RequestInit).method).toBe('PUT');
    expect(JSON.parse(String((putCall[1] as RequestInit).body))).toEqual({
      previous_session_id: 'antigravity-cli:dst',
    });
    expect(appStore.toastMessage).toContain('已更新父子关系');
  });

  it('relation dialog detaches via DELETE when moving beside a root node, and Escape closes it', async () => {
    const parent = makeNode({ node_key: 'av:antigravity-cli:p', av_session_id: 'antigravity-cli:p', tmux_session_id: '$31', title: 'P' });
    const child = makeNode({ node_key: 'av:antigravity-cli:c', av_session_id: 'antigravity-cli:c', tmux_session_id: '$32', title: 'C', parent_node_key: 'av:antigravity-cli:p' });
    parent.children = [child];
    const root2 = makeNode({ node_key: 'av:antigravity-cli:r', av_session_id: 'antigravity-cli:r', tmux_session_id: '$33', title: 'R' });
    appStore.tree = makeTree([parent, root2]);

    const fetchMock = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (String(url).includes('/api/continuations/') && init?.method === 'DELETE') return new Response(null, { status: 204 });
      if (String(url).includes('/api/tree')) return jsonResponse(makeTree([parent, root2]));
      return jsonResponse({});
    });
    vi.stubGlobal('fetch', fetchMock);

    appStore.relationDrop = { source: child, target: root2 };
    mountComponent(RelationDropModal, { source: child, target: root2 });
    const beside = target.querySelector<HTMLButtonElement>('[data-option="source_beside_target"]')!;
    expect(beside.disabled).toBe(false);
    expect(beside.textContent).toContain('解除');
    beside.click();
    await vi.waitFor(() => expect(appStore.relationDrop).toBeNull());
    const delCall = fetchMock.mock.calls.find(([u]) => String(u).includes('/api/continuations/'))!;
    expect((delCall[1] as RequestInit).method).toBe('DELETE');
    expect(String(delCall[0])).toContain(encodeURIComponent('antigravity-cli:c'));

    while (mounted.length) unmount(mounted.pop()!);
    appStore.relationDrop = { source: child, target: root2 };
    mountComponent(RelationDropModal, { source: child, target: root2 });
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    flushSync();
    expect(appStore.relationDrop).toBeNull();
  });

  it('plain shell rows are not draggable', () => {
    appStore.tree = makeTree([shellC]);
    mountComponent(TreeNodeItem, { node: shellC, depth: 0, openMenuKey: '', onToggleMenu: () => {}, onRequestKill: () => {} });
    const row = target.querySelector<HTMLElement>('.tree-row')!;
    expect(row.getAttribute('draggable')).toBe('false');
    const start = dragEvent('dragstart', []);
    row.dispatchEvent(start);
    expect(start.defaultPrevented).toBe(true);
    expect(appStore.dragSourceNode).toBeNull();
  });
});
