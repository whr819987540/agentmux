import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { Note, NoteMeta, TreeNode } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import { MemoryStorage } from '../testing/memoryStorage';
import { readNoteDraft } from '../utils/noteDrafts';
import NotePane from './NotePane.svelte';
import TreeNodeItem from './TreeNodeItem.svelte';
import TreeSidebar from './TreeSidebar.svelte';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'av:claude:parent',
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#d98a36',
    title: 'Parent task',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    av_session_id: 'claude:parent',
    tmux_session_id: '$1',
    tmux_created_at: 100,
    tmux_session_name: 'agentmux-1',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function makeNote(overrides: Partial<Note> = {}): Note {
  return {
    id: 'nt_1',
    title: '设计笔记',
    anchor: { av_session_id: 'claude:parent', tmux_session_id: '$1', tmux_created_at: 100, title: 'Parent task' },
    revision: 1,
    size: 0,
    created_at: '2026-12-19T00:00:00.000Z',
    updated_at: '2026-12-19T00:00:00.000Z',
    content: '',
    ...overrides,
  };
}

function meta(n: Note): NoteMeta {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  const { content, ...rest } = n;
  return rest;
}

async function flushPromises(): Promise<void> {
  for (let i = 0; i < 4; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

interface Call {
  method: string;
  url: string;
  body: Record<string, unknown> | null;
}

/** A fetch stub answering the note API from an in-memory note. */
function noteServer(initial: Note) {
  let note = { ...initial };
  const calls: Call[] = [];
  let conflictNext = false;
  /** Set while PATCH answers are held back; calling it lets them through. */
  let release: (() => void) | null = null;
  let gate: Promise<void> = Promise.resolve();
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const method = (init?.method ?? 'GET').toUpperCase();
    const body = typeof init?.body === 'string' ? (JSON.parse(init.body) as Record<string, unknown>) : null;
    calls.push({ method, url, body });
    if (url.includes('/api/notes/') && method === 'GET') {
      return new Response(JSON.stringify(note), { status: 200 });
    }
    if (url.includes('/api/notes/') && method === 'PATCH') {
      await gate;
      if (conflictNext || body?.base_revision !== note.revision) {
        conflictNext = false;
        note = { ...note, revision: note.revision + 1, content: 'remote edit' };
        return new Response(JSON.stringify({ error: 'conflict', current: note }), { status: 409 });
      }
      note = {
        ...note,
        content: typeof body?.content === 'string' ? body.content : note.content,
        title: typeof body?.title === 'string' ? body.title : note.title,
        revision: note.revision + 1,
      };
      return new Response(JSON.stringify(note), { status: 200 });
    }
    if (url.endsWith('/api/notes') && method === 'POST') {
      const created = makeNote({ id: 'nt_new', title: '', anchor: body?.anchor as Note['anchor'] });
      return new Response(JSON.stringify(created), { status: 201 });
    }
    if (url.includes('/api/focus')) {
      return new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 });
    }
    return new Response('{}', { status: 200 });
  });
  return {
    fetchMock,
    calls,
    patches: () => calls.filter((c) => c.method === 'PATCH'),
    get note() {
      return note;
    },
    conflictOnNextSave() {
      conflictNext = true;
    },
    holdSaves() {
      gate = new Promise((resolve) => (release = resolve));
    },
    releaseSaves() {
      release?.();
    },
  };
}

describe('Markdown notes UI', () => {
  let target: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  function mountComponent(Component: any, props: Record<string, unknown>): void {
    mounted.push(mount(Component, { target, props }));
    flushSync();
  }

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.typeFilter = 'all';
    appStore.projectFilter = '';
    appStore.selectedNodeKey = '';
    appStore.selectedTmuxSessionID = '';
    appStore.selectedNoteId = '';
    appStore.noteEditRequest = '';
    appStore.notes = [];
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    vi.stubGlobal('localStorage', new MemoryStorage());
  });

  afterEach(() => {
    while (mounted.length > 0) {
      const c = mounted.pop();
      if (c) unmount(c);
    }
    appStore.disconnectSSE();
    appStore.notes = [];
    appStore.selectedNoteId = '';
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    target.remove();
  });

  it('renders notes as child rows of their session and opens them on click', async () => {
    const server = noteServer(makeNote());
    vi.stubGlobal('fetch', server.fetchMock);
    const parent = makeNode({ children: [makeNode({ node_key: 'av:claude:child', av_session_id: 'claude:child', title: 'Child', tmux_session_id: '$2' })] });
    appStore.tree = { roots: [parent], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
    appStore.notes = [meta(makeNote())];

    mountComponent(TreeNodeItem, {
      get node() {
        return appStore.tree.roots[0];
      },
      openMenuKey: '',
      onToggleMenu: () => {},
      onRequestKill: () => {},
    });

    const rows = Array.from(target.querySelectorAll<HTMLElement>('[role="treeitem"]'));
    // Parent, then its note (first child), then the child session.
    expect(rows.map((r) => r.dataset.nodeKey)).toEqual(['av:claude:parent', 'note:nt_1', 'av:claude:child']);
    const noteRow = rows[1];
    expect(noteRow.textContent).toContain('设计笔记');
    expect(noteRow.getAttribute('aria-level')).toBe('2');
    expect(noteRow.getAttribute('aria-setsize')).toBe('2');

    noteRow.click();
    await flushPromises();
    expect(appStore.selectedNoteId).toBe('nt_1');
    expect(appStore.selectedNodeKey).toBe('');
    expect(noteRow.classList.contains('selected')).toBe(true);
  });

  it('gives a leaf session with a note a fold toggle, and a folded badge', () => {
    const parent = makeNode();
    appStore.tree = { roots: [parent], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
    appStore.notes = [meta(makeNote())];
    let folded = new Set<string>();
    mountComponent(TreeNodeItem, {
      get node() {
        return appStore.tree.roots[0];
      },
      get collapsedKeys() {
        return folded;
      },
      onToggleExpand: () => {},
      openMenuKey: '',
      onToggleMenu: () => {},
      onRequestKill: () => {},
    });
    expect(target.querySelector('.chevron-btn')).not.toBeNull();
    expect(target.querySelector('[data-testid="note-row"]')).not.toBeNull();
    unmount(mounted.pop()!);
    folded = new Set(['av:claude:parent']);
    mountComponent(TreeNodeItem, {
      node: parent,
      collapsedKeys: folded,
      onToggleExpand: () => {},
      openMenuKey: '',
      onToggleMenu: () => {},
      onRequestKill: () => {},
    });
    expect(target.querySelector('[data-testid="note-row"]')).toBeNull();
    expect(target.querySelector('[data-testid="fold-notes"]')?.textContent).toContain('1');
  });

  it('R4F-18: marks notes with a draft in the tree and in the orphan list', () => {
    const parent = makeNode();
    const orphan = makeNote({ id: 'nt_2', title: '孤立的', anchor: { av_session_id: 'claude:gone', title: 'Gone' } });
    appStore.tree = { roots: [parent], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
    appStore.notes = [meta(makeNote()), meta(orphan)];
    mountComponent(TreeSidebar, {});
    const row = () => target.querySelector<HTMLElement>('[data-testid="note-row"]')!;
    const drawer = target.querySelector<HTMLElement>('[data-testid="orphan-notes"]')!;
    expect(target.querySelector('.draft-tag')).toBeNull();

    appStore.noteIdsWithDraft = new Set(['nt_1', 'nt_2']);
    flushSync();
    expect(row().querySelector('[data-testid="note-draft-tag"]')?.textContent).toBe('草稿');
    expect(row().getAttribute('aria-label')).toBe('笔记：设计笔记，有未保存的草稿');
    // The closed drawer says so too.
    expect(drawer.querySelector('.drawer-toggle')?.textContent).toContain('草稿');
    drawer.querySelector<HTMLButtonElement>('.drawer-toggle')!.click();
    flushSync();
    expect(drawer.querySelector('.orphan-open')?.textContent).toContain('有未保存的草稿');

    appStore.noteIdsWithDraft = new Set();
    flushSync();
    expect(target.querySelector('.draft-tag')).toBeNull();
    expect(appStore.selectedNoteId).toBe('');
  });

  it('adds a note from the session menu and opens it for editing', async () => {
    const server = noteServer(makeNote());
    vi.stubGlobal('fetch', server.fetchMock);
    const parent = makeNode();
    appStore.tree = { roots: [parent], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
    mountComponent(TreeNodeItem, {
      node: parent,
      openMenuKey: parent.node_key,
      onToggleMenu: () => {},
      onRequestKill: () => {},
    });
    const item = target.querySelector<HTMLButtonElement>('[data-testid="add-note-item"]');
    expect(item).not.toBeNull();
    item!.click();
    await flushPromises();
    const post = server.calls.find((c) => c.method === 'POST' && c.url.endsWith('/api/notes'));
    expect(post?.body?.anchor).toEqual({
      title: 'Parent task',
      av_session_id: 'claude:parent',
      tmux_session_id: '$1',
      tmux_created_at: 100,
    });
    expect(appStore.selectedNoteId).toBe('nt_new');
    expect(appStore.noteEditRequest).toBe('nt_new');
    expect(appStore.notes.map((n) => n.id)).toContain('nt_new');
  });

  it('autosaves edits after a pause and saves immediately on Ctrl+S', async () => {
    const server = noteServer(makeNote({ content: '' }));
    vi.stubGlobal('fetch', server.fetchMock);
    appStore.notes = [meta(makeNote())];
    appStore.selectedNoteId = 'nt_1';
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();

    // An empty note opens in edit mode.
    const editor = target.querySelector<HTMLTextAreaElement>('[data-testid="note-editor"]');
    expect(editor).not.toBeNull();
    editor!.value = '# Hello';
    editor!.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    expect(target.querySelector('[data-testid="note-save-state"]')?.textContent).toContain('未保存');

    await new Promise((r) => setTimeout(r, 900));
    await flushPromises();
    expect(server.patches()).toHaveLength(1);
    expect(server.patches()[0].body).toMatchObject({ base_revision: 1, content: '# Hello' });
    expect(target.querySelector('[data-testid="note-save-state"]')?.textContent).toContain('已保存');

    editor!.value = '# Hello\n\nmore';
    editor!.dispatchEvent(new Event('input', { bubbles: true }));
    editor!.dispatchEvent(new KeyboardEvent('keydown', { key: 's', ctrlKey: true, bubbles: true }));
    await flushPromises();
    expect(server.patches()).toHaveLength(2);
    expect(server.patches()[1].body).toMatchObject({ base_revision: 2, content: '# Hello\n\nmore' });
  });

  it('shows a conflict banner on 409 and can load the remote version', async () => {
    const server = noteServer(makeNote({ content: 'start' }));
    vi.stubGlobal('fetch', server.fetchMock);
    appStore.notes = [meta(makeNote())];
    appStore.selectedNoteId = 'nt_1';
    localStorage.setItem('agentmux:note-mode', 'edit');
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();

    server.conflictOnNextSave();
    const editor = target.querySelector<HTMLTextAreaElement>('[data-testid="note-editor"]')!;
    editor.value = 'mine';
    editor.dispatchEvent(new Event('input', { bubbles: true }));
    editor.dispatchEvent(new KeyboardEvent('keydown', { key: 's', ctrlKey: true, bubbles: true }));
    await flushPromises();

    const banner = target.querySelector('[data-testid="note-conflict"]');
    expect(banner).not.toBeNull();
    const load = Array.from(banner!.querySelectorAll('button')).find((b) => b.textContent?.includes('载入远端版本'));
    load!.click();
    await flushPromises();
    expect(target.querySelector('[data-testid="note-conflict"]')).toBeNull();
    expect(target.querySelector<HTMLTextAreaElement>('[data-testid="note-editor"]')!.value).toBe('remote edit');
  });

  it('writes a checkbox clicked in the preview back to the Markdown source', async () => {
    const server = noteServer(makeNote({ content: '# Todo\n\n- [ ] first\n- [ ] second\n' }));
    vi.stubGlobal('fetch', server.fetchMock);
    appStore.notes = [meta(makeNote())];
    appStore.selectedNoteId = 'nt_1';
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();

    const boxes = target.querySelectorAll<HTMLInputElement>('[data-testid="note-preview"] input.md-task-box');
    expect(boxes).toHaveLength(2);
    expect(boxes[1].disabled).toBe(false);
    boxes[1].click();
    flushSync();
    await new Promise((r) => setTimeout(r, 350));
    await flushPromises();
    expect(server.patches()).toHaveLength(1);
    expect(server.patches()[0].body?.content).toBe('# Todo\n\n- [ ] first\n- [x] second\n');
    const after = target.querySelectorAll<HTMLInputElement>('[data-testid="note-preview"] input.md-task-box');
    expect(after[1].checked).toBe(true);
  });

  it('keeps a clicked checkbox checked, and unchecks it when the source cannot be changed', async () => {
    const server = noteServer(makeNote({ content: '- [ ] first\n- [ ] second\n' }));
    vi.stubGlobal('fetch', server.fetchMock);
    appStore.notes = [meta(makeNote())];
    appStore.selectedNoteId = 'nt_1';
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();
    const box = () =>
      target.querySelectorAll<HTMLInputElement>('[data-testid="note-preview"] input.md-task-box')[1];

    // For a real click the browser runs microtasks (Svelte's render) between the listeners and
    // its own handling of the click; `.click()` does not, so render at that point by hand.
    const render = () => flushSync();
    target.addEventListener('click', render);
    box().click();
    target.removeEventListener('click', render);
    flushSync();
    expect(box().checked).toBe(true);
    await new Promise((r) => setTimeout(r, 350));
    await flushPromises();
    expect(server.note.content).toBe('- [ ] first\n- [x] second\n');

    // With an unresolved conflict the note is not edited, so the checkbox must not move.
    server.conflictOnNextSave();
    box().click();
    await new Promise((r) => setTimeout(r, 350));
    await flushPromises();
    expect(target.querySelector('[data-testid="note-conflict"]')).not.toBeNull();
    const before = box().checked;
    box().click();
    flushSync();
    expect(box().checked).toBe(before);
  });

  function openEditor(value: string): HTMLTextAreaElement {
    const editor = target.querySelector<HTMLTextAreaElement>('[data-testid="note-editor"]')!;
    type(editor, value);
    return editor;
  }

  function type(editor: HTMLTextAreaElement, value: string): void {
    editor.value = value;
    editor.dispatchEvent(new Event('input', { bubbles: true }));
  }

  function pressSave(editor: HTMLTextAreaElement): void {
    editor.dispatchEvent(new KeyboardEvent('keydown', { key: 's', ctrlKey: true, bubbles: true }));
  }

  it('saves the rest after the save in flight when the note is left', async () => {
    const server = noteServer(makeNote({ content: 'start' }));
    vi.stubGlobal('fetch', server.fetchMock);
    const toast = vi.spyOn(appStore, 'showToast');
    appStore.notes = [meta(makeNote())];
    appStore.selectedNoteId = 'nt_1';
    localStorage.setItem('agentmux:note-mode', 'edit');
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();

    server.holdSaves();
    const editor = openEditor('start one');
    pressSave(editor);
    type(editor, 'start one two');
    unmount(mounted.pop()!);
    // Reopened at once: it must not load the text from before the pending saves.
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();
    expect(server.patches()).toHaveLength(1);
    server.releaseSaves();
    await flushPromises();
    await flushPromises();

    expect(server.patches().map((c) => c.body?.base_revision)).toEqual([1, 2]);
    expect(server.note.content).toBe('start one two');
    expect(toast).not.toHaveBeenCalled();
    expect(target.querySelector<HTMLTextAreaElement>('[data-testid="note-editor"]')!.value).toBe('start one two');
  });

  it('keeps conflicting edits when the note is left and offers them again', async () => {
    const server = noteServer(makeNote({ content: 'start' }));
    vi.stubGlobal('fetch', server.fetchMock);
    const toast = vi.spyOn(appStore, 'showToast');
    appStore.notes = [meta(makeNote())];
    appStore.selectedNoteId = 'nt_1';
    localStorage.setItem('agentmux:note-mode', 'edit');
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();

    server.conflictOnNextSave();
    const editor = openEditor('mine');
    pressSave(editor);
    await flushPromises();
    type(editor, 'mine, and more');
    unmount(mounted.pop()!);
    await flushPromises();
    expect(toast.mock.calls.at(-1)?.[0]).toContain('已暂存');

    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();
    const banner = target.querySelector('[data-testid="note-conflict"]');
    expect(banner).not.toBeNull();
    expect(target.querySelector<HTMLTextAreaElement>('[data-testid="note-editor"]')!.value).toBe('mine, and more');

    Array.from(banner!.querySelectorAll('button'))
      .find((b) => b.textContent?.includes('用我的版本覆盖'))!
      .click();
    await flushPromises();
    expect(server.note.content).toBe('mine, and more');
    expect(readNoteDraft('nt_1')).toBeNull();
  });

  it('keeps edits whose save failed on leaving and saves them when the note is opened again', async () => {
    const server = noteServer(makeNote({ content: 'start' }));
    let offline = false;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (offline && init?.method === 'PATCH') throw new TypeError('Failed to fetch');
        return server.fetchMock(input, init);
      }),
    );
    appStore.notes = [meta(makeNote())];
    appStore.selectedNoteId = 'nt_1';
    localStorage.setItem('agentmux:note-mode', 'edit');
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();
    offline = true;
    openEditor('written offline');
    unmount(mounted.pop()!);
    await flushPromises();
    expect(readNoteDraft('nt_1')?.content).toBe('written offline');

    offline = false;
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();
    await new Promise((r) => setTimeout(r, 900));
    await flushPromises();
    expect(server.note.content).toBe('written offline');
    expect(readNoteDraft('nt_1')).toBeNull();
  });

  it('continues lists on Enter but leaves IME composition alone', async () => {
    const server = noteServer(makeNote({ content: '- a' }));
    vi.stubGlobal('fetch', server.fetchMock);
    appStore.notes = [meta(makeNote())];
    appStore.selectedNoteId = 'nt_1';
    localStorage.setItem('agentmux:note-mode', 'edit');
    mountComponent(NotePane, { noteId: 'nt_1' });
    await flushPromises();

    const editor = target.querySelector<HTMLTextAreaElement>('[data-testid="note-editor"]')!;
    editor.setSelectionRange(3, 3);
    const composing = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true, isComposing: true });
    editor.dispatchEvent(composing);
    expect(composing.defaultPrevented).toBe(false);
    expect(editor.value).toBe('- a');

    const enter = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
    editor.dispatchEvent(enter);
    flushSync();
    expect(enter.defaultPrevented).toBe(true);
    expect(editor.value).toBe('- a\n- ');
  });
});
