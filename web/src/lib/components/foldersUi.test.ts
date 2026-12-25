import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { SessionFolder, SessionFolderItem, TreeNode } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import { MemoryStorage } from '../testing/memoryStorage';
import { FOLDER_DRAG_MIME } from '../utils/folderTree';
import { NODE_DRAG_MIME } from '../utils/relationDrop';
import FolderDropModal from './FolderDropModal.svelte';
import FolderModal from './FolderModal.svelte';
import TreeSidebar from './TreeSidebar.svelte';

function makeNode(overrides: Partial<TreeNode> & { node_key: string }): TreeNode {
  return {
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#d98a36',
    title: overrides.node_key,
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function makeFolder(overrides: Partial<SessionFolder> & { id: string; name: string }): SessionFolder {
  return {
    scope: {},
    sort_order: 1,
    created_at: '2026-12-25T00:00:00.000Z',
    updated_at: '2026-12-25T00:00:00.000Z',
    ...overrides,
  };
}

function makeItem(overrides: Partial<SessionFolderItem> & { folder_id: string }): SessionFolderItem {
  return {
    updated_at: '2026-12-25T00:00:00.000Z',
    ...overrides,
  };
}

async function flushPromises(): Promise<void> {
  for (let i = 0; i < 4; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

function dragEvent(type: string, types: string[], clientY = 50): DragEvent {
  const ev = new Event(type, { bubbles: true, cancelable: true }) as DragEvent;
  const store = new Map<string, string>();
  Object.defineProperty(ev, 'clientY', { value: clientY });
  Object.defineProperty(ev, 'dataTransfer', {
    value: {
      types,
      effectAllowed: 'move',
      dropEffect: 'move',
      setData: (k: string, v: string) => store.set(k, v),
      getData: (k: string) => store.get(k) ?? '',
    },
  });
  return ev;
}

interface Call {
  method: string;
  url: string;
  body: Record<string, unknown> | null;
}

describe('folders UI: root & in-tree categorization, modals, and drag-and-drop', () => {
  const mounted: Array<ReturnType<typeof mount>> = [];
  let target: HTMLDivElement;
  let calls: Call[];

  function mockServer(initialFolders: SessionFolder[] = [], initialItems: SessionFolderItem[] = []) {
    let folders = [...initialFolders];
    let items = [...initialItems];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = (init?.method ?? 'GET').toUpperCase();
        const body = typeof init?.body === 'string' ? JSON.parse(init.body) : null;
        calls.push({ method, url, body });

        if (url.includes('/api/folders/membership') && method === 'PUT') {
          const fid = String(body?.folder_id ?? '');
          const av = String(body?.av_session_id ?? '');
          const tmux = String(body?.tmux_session_id ?? '');
          items = items.filter((it) => !(av && it.av_session_id === av) && !(tmux && it.tmux_session_id === tmux));
          if (fid) {
            items.push(
              makeItem({
                folder_id: fid,
                av_session_id: av || undefined,
                tmux_session_id: tmux || undefined,
              }),
            );
          }
          return new Response(null, { status: 204 });
        }
        if (url.includes('/api/folders/reorder') && method === 'POST') {
          return new Response(null, { status: 204 });
        }
        if (url.includes('/api/folders') && method === 'POST') {
          const created = makeFolder({
            id: `fld_new_${folders.length + 1}`,
            name: String(body?.name ?? 'New'),
            color: String(body?.color ?? ''),
            scope: (body?.scope as SessionFolder['scope']) ?? {},
            parent_folder_id: String(body?.parent_folder_id ?? '') || undefined,
            sort_order: folders.length + 1,
          });
          folders = [...folders, created];
          return new Response(JSON.stringify(created), {
            status: 201,
            headers: { 'Content-Type': 'application/json' },
          });
        }
        if (url.includes('/api/folders/') && method === 'PATCH') {
          const id = decodeURIComponent(url.split('/api/folders/')[1].split('?')[0]);
          folders = folders.map((f) =>
            f.id === id
              ? {
                  ...f,
                  name: body?.name !== undefined ? String(body.name) : f.name,
                  color: body?.color !== undefined ? String(body.color) : f.color,
                  parent_folder_id:
                    body?.parent_folder_id !== undefined
                      ? String(body.parent_folder_id) || undefined
                      : f.parent_folder_id,
                }
              : f,
          );
          const updated = folders.find((f) => f.id === id)!;
          return new Response(JSON.stringify(updated), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          });
        }
        if (url.includes('/api/folders') && method === 'GET') {
          return new Response(JSON.stringify({ folders, items }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          });
        }
        if (url.includes('/api/continuations/') && (method === 'DELETE' || method === 'PUT')) {
          return new Response(null, { status: method === 'DELETE' ? 204 : 200 });
        }
        if (url.includes('/api/tree')) {
          return new Response(JSON.stringify(appStore.tree), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          });
        }
        return new Response(JSON.stringify({}), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }),
    );
  }

  beforeEach(() => {
    vi.stubGlobal('localStorage', new MemoryStorage());
    vi.stubGlobal('sessionStorage', new MemoryStorage());
    calls = [];
    target = document.createElement('div');
    document.body.appendChild(target);

    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.projectFilter = '';
    appStore.typeFilter = 'all';
    appStore.treeQuery = '';
    appStore.notes = [];
    appStore.folders = [];
    appStore.folderItems = [];
    appStore.folderModal = null;
    appStore.folderDeleteTarget = null;
    appStore.folderDropConfirm = null;
    appStore.treeFoldedKeys = new Set();
    appStore.treeLoadError = '';
    appStore.selectedNodeKey = '';
    appStore.selectedTmuxSessionID = '';
    appStore.selectedNoteId = '';
    appStore.endNodeDrag();
    appStore.endFolderDrag();
  });

  afterEach(() => {
    while (mounted.length > 0) unmount(mounted.pop()!);
    target.remove();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('renders nested root folders and in-tree folders, folds them with attention badges', () => {
    const childWaiting = makeNode({
      node_key: 'av:c1',
      av_session_id: 'c1',
      tmux_session_id: '$11',
      tmux_created_at: 110,
      parent_node_key: 'av:r1',
      title: 'Waiting child',
      state: 'waiting_input',
    });
    const root1 = makeNode({
      node_key: 'av:r1',
      av_session_id: 'r1',
      tmux_session_id: '$1',
      tmux_created_at: 10,
      title: 'Root Alpha',
      children: [childWaiting],
    });
    const root2 = makeNode({
      node_key: 'av:r2',
      av_session_id: 'r2',
      tmux_session_id: '$2',
      tmux_created_at: 20,
      title: 'Root Beta',
    });

    appStore.tree = {
      roots: [root1, root2],
      collapsed: [],
      unread_count: 1,
      projects: ['agentmux'],
      synced_at: '2026-12-25T00:00:00.000Z',
    };
    appStore.folders = [
      makeFolder({ id: 'fld_root', name: '重点项目', color: '#6e8efb', sort_order: 1 }),
      makeFolder({ id: 'fld_sub', name: '子分组', parent_folder_id: 'fld_root', sort_order: 1 }),
      makeFolder({ id: 'fld_in', name: '子树分类', scope: { av_session_id: 'r1' }, sort_order: 1 }),
    ];
    appStore.folderItems = [
      makeItem({ folder_id: 'fld_sub', av_session_id: 'r1' }),
      makeItem({ folder_id: 'fld_in', av_session_id: 'c1' }),
    ];

    mounted.push(
      mount(TreeSidebar, {
        target,
        props: {
          onToggleCollapse: () => {},
          onResizeWidth: () => {},
          onRequestKill: () => {},
        },
      }),
    );
    flushSync();

    // Folders render before ungrouped roots; all 3 folders + 3 sessions visible when expanded.
    const rows = Array.from(target.querySelectorAll<HTMLElement>('[role="treeitem"]')).map(
      (el) => el.dataset.nodeKey,
    );
    expect(rows).toEqual([
      'folder:fld_root',
      'folder:fld_sub',
      'av:r1',
      'folder:fld_in',
      'av:c1',
      'av:r2',
    ]);

    // Click root folder to fold it -> children hide and waiting badge shows "1".
    const rootFolderRow = target.querySelector<HTMLElement>('[data-folder-id="fld_root"][data-testid="folder-row"]')!;
    rootFolderRow.click();
    flushSync();

    const rowsAfterFold = Array.from(target.querySelectorAll<HTMLElement>('[role="treeitem"]')).map(
      (el) => el.dataset.nodeKey,
    );
    expect(rowsAfterFold).toEqual(['folder:fld_root', 'av:r2']);
    expect(rootFolderRow.querySelector('.fold-waiting')?.textContent?.trim()).toBe('1');
  });

  it('creates a root folder from header button + FolderModal and assigns via session context menu', async () => {
    const r1 = makeNode({ node_key: 'av:r1', av_session_id: 'r1', tmux_session_id: '$1', title: 'Root 1' });
    appStore.tree = {
      roots: [r1],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '2026-12-25T00:00:00.000Z',
    };
    mockServer();

    mounted.push(
      mount(TreeSidebar, {
        target,
        props: { onToggleCollapse: () => {}, onResizeWidth: () => {}, onRequestKill: () => {} },
      }),
    );
    flushSync();

    // Click header create-folder button -> opens folderModal.
    target.querySelector<HTMLButtonElement>('[data-testid="new-root-folder-btn"]')!.click();
    flushSync();
    expect(appStore.folderModal?.mode).toBe('create');

    // Mount FolderModal and submit "规划".
    const modalHost = document.createElement('div');
    target.appendChild(modalHost);
    const modalInst = mount(FolderModal, { target: modalHost, props: { state: appStore.folderModal! } });
    mounted.push(modalInst);
    flushSync();

    const input = modalHost.querySelector<HTMLInputElement>('[data-testid="folder-name-input"]')!;
    input.value = '规划';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    modalHost.querySelector<HTMLButtonElement>('[data-testid="folder-submit-btn"]')!.click();
    await flushPromises();

    expect(calls.some((c) => c.method === 'POST' && c.url.includes('/api/folders') && c.body?.name === '规划')).toBe(
      true,
    );
    expect(appStore.folders.map((f) => f.name)).toEqual(['规划']);

    // Open session context menu -> expand "文件夹归类" -> click "规划" to assign r1.
    const row = target.querySelector<HTMLElement>('.tree-row[data-node-key="av:r1"]')!;
    row.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 40, clientY: 40 }));
    flushSync();

    target.querySelector<HTMLButtonElement>('[data-testid="folder-group-toggle"]')!.click();
    flushSync();
    target.querySelector<HTMLButtonElement>('[data-testid="folder-choice-item"]')!.click();
    await flushPromises();

    const assignCall = calls.find((c) => c.method === 'PUT' && c.url.includes('/api/folders/membership'));
    expect(assignCall?.body?.folder_id).toBe(appStore.folders[0].id);
    expect(assignCall?.body?.av_session_id).toBe('r1');
  });

  it('directly assigns on same-scope drag onto folder, and opens FolderDropModal on cross-scope drag', async () => {
    const child = makeNode({
      node_key: 'av:c1',
      av_session_id: 'c1',
      tmux_session_id: '$11',
      parent_node_key: 'av:r1',
      title: 'Child 1',
    });
    const r1 = makeNode({
      node_key: 'av:r1',
      av_session_id: 'r1',
      tmux_session_id: '$1',
      title: 'Root 1',
      children: [child],
    });
    const fRoot = makeFolder({ id: 'fld_root', name: '根文件夹', sort_order: 1 });
    appStore.tree = {
      roots: [r1],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '2026-12-25T00:00:00.000Z',
    };
    appStore.folders = [fRoot];
    mockServer([fRoot], []);

    mounted.push(
      mount(TreeSidebar, {
        target,
        props: { onToggleCollapse: () => {}, onResizeWidth: () => {}, onRequestKill: () => {} },
      }),
    );
    flushSync();

    const folderSlot = target.querySelector<HTMLElement>('[data-folder-id="fld_root"] .folder-row-slot')!;

    // 1) Same-scope drag: root r1 -> fRoot assigns directly without modal.
    appStore.beginNodeDrag(r1);
    flushSync();
    folderSlot.dispatchEvent(dragEvent('dragover', [NODE_DRAG_MIME]));
    folderSlot.dispatchEvent(dragEvent('drop', [NODE_DRAG_MIME]));
    await flushPromises();

    expect(appStore.folderDropConfirm).toBeNull();
    expect(
      calls.some(
        (c) =>
          c.method === 'PUT' &&
          c.url.includes('/api/folders/membership') &&
          c.body?.folder_id === 'fld_root' &&
          c.body?.av_session_id === 'r1',
      ),
    ).toBe(true);

    // 2) Cross-scope drag: child c1 -> fRoot opens FolderDropModal.
    calls = [];
    appStore.beginNodeDrag(child);
    flushSync();
    folderSlot.dispatchEvent(dragEvent('dragover', [NODE_DRAG_MIME]));
    folderSlot.dispatchEvent(dragEvent('drop', [NODE_DRAG_MIME]));
    flushSync();

    expect(appStore.folderDropConfirm).not.toBeNull();
    expect(appStore.folderDropConfirm?.targetParentAvId).toBe('');

    const dropHost = document.createElement('div');
    target.appendChild(dropHost);
    mounted.push(
      mount(FolderDropModal, {
        target: dropHost,
        props: { pending: appStore.folderDropConfirm! },
      }),
    );
    flushSync();

    dropHost.querySelector<HTMLButtonElement>('[data-testid="folder-drop-confirm-btn"]')!.click();
    await flushPromises();

    expect(calls.some((c) => c.method === 'DELETE' && c.url.includes('/api/continuations/c1'))).toBe(true);
    expect(
      calls.some(
        (c) =>
          c.method === 'PUT' &&
          c.url.includes('/api/folders/membership') &&
          c.body?.folder_id === 'fld_root' &&
          c.body?.av_session_id === 'c1',
      ),
    ).toBe(true);
    expect(appStore.folderDropConfirm).toBeNull();
  });

  it('supports folder-on-folder nesting drag and root-ungroup drop zone', async () => {
    const r1 = makeNode({ node_key: 'av:r1', av_session_id: 'r1', tmux_session_id: '$1', title: 'Root 1' });
    const f1 = makeFolder({ id: 'fld_1', name: 'Folder 1', sort_order: 1 });
    const f2 = makeFolder({ id: 'fld_2', name: 'Folder 2', sort_order: 2 });
    const it1 = makeItem({ folder_id: 'fld_1', av_session_id: 'r1' });

    appStore.tree = {
      roots: [r1],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '2026-12-25T00:00:00.000Z',
    };
    appStore.folders = [f1, f2];
    appStore.folderItems = [it1];
    mockServer([f1, f2], [it1]);

    mounted.push(
      mount(TreeSidebar, {
        target,
        props: { onToggleCollapse: () => {}, onResizeWidth: () => {}, onRequestKill: () => {} },
      }),
    );
    flushSync();

    // Drag f2 onto middle of f1 -> nests f2 inside f1 via PATCH.
    const f1Row = target.querySelector<HTMLElement>('[data-folder-id="fld_1"][data-testid="folder-row"]')!;
    vi.spyOn(f1Row, 'getBoundingClientRect').mockReturnValue({
      top: 0,
      bottom: 30,
      height: 30,
      left: 0,
      right: 200,
      width: 200,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    });
    const f1Slot = target.querySelector<HTMLElement>('[data-folder-id="fld_1"] .folder-row-slot')!;
    appStore.beginFolderDrag(f2);
    flushSync();
    f1Slot.dispatchEvent(dragEvent('dragover', [FOLDER_DRAG_MIME], 15));
    f1Slot.dispatchEvent(dragEvent('drop', [FOLDER_DRAG_MIME], 15));
    await flushPromises();

    expect(
      calls.some(
        (c) =>
          c.method === 'PATCH' &&
          c.url.includes('/api/folders/fld_2') &&
          c.body?.parent_folder_id === 'fld_1',
      ),
    ).toBe(true);

    // Drag grouped root r1 onto root-ungroup-drop -> unassigns (folder_id: "").
    calls = [];
    appStore.beginNodeDrag(r1);
    flushSync();
    const ungroupZone = target.querySelector<HTMLElement>('[data-testid="root-ungroup-drop"]')!;
    expect(ungroupZone).not.toBeNull();
    ungroupZone.dispatchEvent(dragEvent('dragover', [NODE_DRAG_MIME]));
    ungroupZone.dispatchEvent(dragEvent('drop', [NODE_DRAG_MIME]));
    await flushPromises();

    expect(
      calls.some(
        (c) =>
          c.method === 'PUT' &&
          c.url.includes('/api/folders/membership') &&
          c.body?.folder_id === '' &&
          c.body?.av_session_id === 'r1',
      ),
    ).toBe(true);
  });
});
