import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setUnauthorizedHandler } from '../api';
import { installMemoryStorage } from '../testing/memoryStorage';
import type { InactiveWorkspaceTree, Note, NoteMeta, TreeNode, TreeResponse, Workspace } from '../types';
import { readAllNoteDrafts, storeNoteDraft } from '../utils/noteDrafts';
import { AppStore, NOTE_DRAFT_SETTLE_MS, TREE_UPDATED_REFRESH_DEBOUNCE_MS } from './app.svelte';

/** Round 4 follow-ups: answers that arrive late, and the marks and cleanup of note drafts. */

function makeNode(overrides: Partial<TreeNode>): TreeNode {
  return {
    node_key: 'tmux:$1:1',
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

const live = (n: number) =>
  makeNode({ node_key: `tmux:$${n}:${n}`, tmux_session_id: `$${n}`, tmux_created_at: n });
const ghost = makeNode({ node_key: 'av:agy:x', av_session_id: 'agy:x', kind: 'ghost', state: 'ghost' });
const exited = (status: InactiveWorkspaceTree['status']): InactiveWorkspaceTree => ({
  workspace_id: 'ws-1',
  tree_key: 'av:agy:x',
  status,
  root: ghost,
});

function tree(roots: TreeNode[], extra: Partial<TreeResponse> = {}): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: ['agentmux'], synced_at: '', agentsview_ok: true, ...extra };
}

function workspace(id: string, extra: Partial<Workspace> = {}): Workspace {
  return {
    id, name: id, color: '#6e8efb', description: '', sort_order: 0, created_at: '', updated_at: '',
    members: [{ member_key: 'av:agy:x', av_session_id: 'agy:x' }, { member_key: 'tmux:$1:1' }], ...extra,
  };
}

function note(id: string, extra: Partial<Note> = {}): Note {
  return {
    id, title: id, anchor: {}, revision: 1, size: 4, created_at: '', updated_at: '', content: 'text', ...extra,
  };
}

function meta(n: Note): NoteMeta {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  const { content, ...rest } = n;
  return rest;
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status });
}

class FakeEventSource {
  static last: FakeEventSource;
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  private listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
  constructor(public url: string) {
    FakeEventSource.last = this;
  }
  addEventListener(type: string, cb: (ev: MessageEvent) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), cb]);
  }
  emit(type: string, data: unknown): void {
    for (const cb of this.listeners.get(type) ?? []) cb({ data: JSON.stringify(data) } as MessageEvent);
  }
  close(): void {}
}

const snapshot = (t: TreeResponse) =>
  FakeEventSource.last.emit('snapshot', { tree: t, states: {}, unread_count: 0 });

describe('Round 4 follow-ups: store', () => {
  let store: AppStore;
  /** What the server holds. */
  let server: { tree: TreeResponse; workspaces: Workspace[]; notes: Note[] };
  /** GETs of a path held back until released; each answers with the state it was asked at. */
  let held: Array<{ path: string; release: () => void }>;
  let holding: string;
  let listDown: boolean;
  let gets: string[];

  const idle = () => vi.advanceTimersByTimeAsync(0);
  const count = (path: string) => gets.filter((u) => u.includes(path)).length;

  function respond(method: string, url: string, body: Record<string, unknown> | null): Response {
    if (method === 'GET') {
      if (url.includes('/api/tree')) return json(server.tree);
      if (url.includes('/api/workspaces')) return json({ workspaces: server.workspaces });
      if (url.endsWith('/api/notes')) {
        if (listDown) return json({ error: 'boom' }, 500);
        return json({ notes: server.notes.map(meta) });
      }
      const n = server.notes.find((x) => url.endsWith(`/api/notes/${x.id}`));
      if (n) return json(n);
      if (url.includes('/api/notes/')) return json({ error: 'not found' }, 404);
      if (url.includes('/api/auth/check')) return json({ authenticated: true });
      return json({});
    }
    if (url.includes('/inactive-trees/keep')) {
      server.tree = tree(server.tree.roots, { inactive_workspace_trees: [exited('retained')] });
      return json(server.workspaces[0]);
    }
    if (url.includes('/members/remove')) {
      const gone = (body?.member_keys ?? []) as string[];
      server.tree = tree(server.tree.roots);
      server.workspaces = server.workspaces.map((w) => ({
        ...w,
        members: w.members.filter((m) => !gone.includes(m.member_key)),
      }));
      return json(server.workspaces[0]);
    }
    if (url.includes('/members')) {
      server.workspaces = server.workspaces.map((w) => ({ ...w, members: [{ member_key: 'tmux:$1:1' }] }));
      return json(server.workspaces[0]);
    }
    if (url.includes('/api/workspaces')) {
      const id = url.split('/').pop()!;
      if (method === 'DELETE') {
        server.workspaces = server.workspaces.filter((w) => w.id !== id);
        return new Response(null, { status: 204 });
      }
      if (method === 'PATCH') {
        server.workspaces = server.workspaces.map((w) => (w.id === id ? { ...w, name: String(body?.name) } : w));
        return json(server.workspaces.find((w) => w.id === id));
      }
      const created = workspace('ws-new', { members: [] });
      server.workspaces = [...server.workspaces, created];
      return json(created);
    }
    if (url.includes('/api/notes')) {
      if (method === 'DELETE') {
        server.notes = server.notes.filter((n) => !url.includes(`/${n.id}`));
        return new Response(null, { status: 204 });
      }
      const created = note('nt_new', { title: '' });
      server.notes = [...server.notes, created];
      return json(created, 201);
    }
    return json({ unread_count: 0 });
  }

  /** Sends the held GETs' answers, oldest first. */
  async function releaseHeld(): Promise<void> {
    holding = '';
    for (const h of held.splice(0)) h.release();
    await idle();
  }

  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal('EventSource', FakeEventSource);
    installMemoryStorage((name, value) => vi.stubGlobal(name, value));
    setUnauthorizedHandler(null);
    server = { tree: tree([live(1)]), workspaces: [workspace('ws-1')], notes: [] };
    held = [];
    holding = '';
    listDown = false;
    gets = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method ?? 'GET';
        const body = typeof init?.body === 'string' ? JSON.parse(init.body) : null;
        if (method === 'GET') gets.push(url);
        const answer = respond(method, url, body);
        if (method === 'GET' && holding && url.includes(holding)) {
          await new Promise<void>((release) => held.push({ path: url, release }));
        }
        return answer;
      }),
    );
    store = new AppStore();
  });

  afterEach(() => {
    store.disconnectSSE();
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  describe('R4F-15: an "all exited" prompt just answered', () => {
    beforeEach(async () => {
      server.tree = tree([live(1)], { inactive_workspace_trees: [exited('pending')] });
      await store.loadWorkspaces();
      await store.refreshTree(false);
      expect(store.activeInactiveTreePrompt?.tree_key).toBe('av:agy:x');
    });

    it.each(['keep', 'remove'])('does not come back with an older tree (%s)', async (choice) => {
      holding = '/api/tree';
      const older = store.refreshTree(false);
      await idle();
      const entry = store.activeInactiveTreePrompt!;
      await (choice === 'keep' ? store.keepInactiveWorkspaceTree(entry) : store.removeInactiveWorkspaceTree(entry));
      expect(store.activeInactiveTreePrompt).toBeNull();
      // Something else changed meanwhile: it must still get here.
      server.tree = { ...server.tree, roots: [live(1), live(2)] };

      const shown: Array<string | undefined> = [];
      holding = '';
      const release = held.splice(0);
      release[0].release();
      await older;
      shown.push(store.activeInactiveTreePrompt?.tree_key);
      await idle();
      shown.push(store.activeInactiveTreePrompt?.tree_key);
      expect(shown).toEqual([undefined, undefined]);
      expect(store.tree.roots).toHaveLength(2);
      expect(store.loadingTree).toBe(false);
    });

    it('does not come back with a slow stream snapshot either', async () => {
      store.connectSSE();
      const older = server.tree;
      await store.keepInactiveWorkspaceTree(store.activeInactiveTreePrompt!);
      snapshot(older);
      expect(store.activeInactiveTreePrompt).toBeNull();
      await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
      expect(store.tree.inactive_workspace_trees?.[0].status).toBe('retained');

      // The next stream's snapshot is newer than the change.
      store.connectSSE();
      snapshot(tree([live(1), live(3)]));
      expect(store.tree.roots).toHaveLength(2);
    });
  });

  describe('R4F-16: a workspace list older than a change made here', () => {
    beforeEach(async () => {
      await store.loadWorkspaces();
      store.tree = server.tree;
      holding = '/api/workspaces';
    });

    /** `change` runs while an older list is on its way; returns the names once all settled. */
    async function overtake(change: () => Promise<unknown>): Promise<string[]> {
      const older = store.loadWorkspaces();
      await idle();
      await change();
      // Another window's news, only in a list asked for again.
      server.workspaces = [...server.workspaces, workspace('ws-other', { name: 'other' })];
      await releaseHeld();
      await older;
      return store.workspaces.map((w) => w.name);
    }

    it('keeps a new workspace and the scope on it', async () => {
      const names = await overtake(() => store.saveNewWorkspace({ name: 'ws-new', color: '#fff' }));
      expect(store.activeWorkspaceId).toBe('ws-new');
      expect(names).toEqual(['ws-1', 'ws-new', 'other']);
    });

    it('keeps a rename, a deletion and changed members', async () => {
      expect(await overtake(() => store.saveUpdatedWorkspace('ws-1', { name: 'renamed' }))).toEqual(['renamed', 'other']);
      server.workspaces = server.workspaces.slice(0, 1);
      holding = '/api/workspaces';
      await overtake(() => store.addTreeToWorkspace('ws-1', store.tree.roots[0]));
      expect(store.workspaces[0].members[0].member_key).toBe('tmux:$1:1');
      server.workspaces = server.workspaces.slice(0, 1);
      holding = '/api/workspaces';
      await overtake(() => store.removeTreeFromWorkspace('ws-1', store.tree.roots[0]));
      expect(store.workspaces[0].members).toEqual([]);
      server.workspaces = server.workspaces.slice(0, 1);
      holding = '/api/workspaces';
      expect(await overtake(() => store.removeWorkspace('ws-1'))).toEqual(['other']);
    });

    it('lists a new workspace once when a reload brought it before the answer', async () => {
      const real = globalThis.fetch;
      let release!: () => void;
      vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
        const res = await real(input, init);
        if (init?.method === 'POST') await new Promise<void>((r) => (release = r));
        return res;
      });
      holding = '';
      const created = store.saveNewWorkspace({ name: 'ws-new', color: '#fff' });
      await idle();
      await store.loadWorkspaces();
      release();
      await created;
      expect(store.workspaces.map((w) => w.id)).toEqual(['ws-1', 'ws-new']);
    });

    it('ignores the older of two lists', async () => {
      const first = store.loadWorkspaces();
      await idle();
      server.workspaces = [workspace('ws-1', { name: 'newer' })];
      const second = store.loadWorkspaces();
      await idle();
      held[1].release();
      await second;
      held[0].release();
      await first;
      expect(store.workspaces[0].name).toBe('newer');
      expect(count('/api/workspaces')).toBe(3);
    });
  });

  describe('R4F-20: a note list older than a change made here', () => {
    beforeEach(async () => {
      server.notes = [note('nt_1', { title: 'old' })];
      await store.loadNotes();
      holding = '/api/notes';
    });

    it('does not take back a title just saved', async () => {
      const older = store.loadNotes();
      await idle();
      server.notes = [note('nt_1', { title: 'new', revision: 2 }), note('nt_2')];
      store.applyNoteSaved(server.notes[0]);
      const titles: string[][] = [];
      holding = '';
      held.splice(0)[0].release();
      await vi.advanceTimersByTimeAsync(0);
      titles.push(store.notes.map((n) => n.title));
      await older;
      expect(titles).toEqual([['new', 'nt_2']]);
    });

    it('does not close a note just created, nor bring back one just deleted', async () => {
      const node = live(1);
      store.tree = tree([node]);
      let older = store.loadNotes();
      await idle();
      await store.createNoteFor(node);
      await releaseHeld();
      await older;
      expect(store.selectedNoteId).toBe('nt_new');
      expect(store.notes.map((n) => n.id)).toEqual(['nt_1', 'nt_new']);

      holding = '/api/notes';
      older = store.loadNotes();
      await idle();
      store.requestDeleteNote(store.notes[0]);
      await store.confirmDeleteNote();
      await releaseHeld();
      await older;
      expect(store.notes.map((n) => n.id)).toEqual(['nt_new']);
    });
  });

  describe('R4F-18: notes with a draft are marked', () => {
    const park = (id: string, content = 'unsaved edits', owner = 'gone.1') =>
      storeNoteDraft(id, owner, { content, title: id, baseRevision: 1 });
    const marked = () => [...store.noteIdsWithDraft].sort();

    async function reload(): Promise<void> {
      store = new AppStore();
      await store.bootstrap();
      await vi.advanceTimersByTimeAsync(250);
    }

    it('after a reload, until the draft is gone', async () => {
      server.notes = [note('nt_1'), note('nt_2')];
      park('nt_1');
      park('nt_gone');
      vi.advanceTimersByTime(60_000);
      await reload();
      expect(marked()).toEqual(['nt_1']);
      // Opened and saved here (or in another tab: a `storage` event).
      localStorage.clear();
      window.dispatchEvent(new StorageEvent('storage', { key: null }));
      await vi.advanceTimersByTimeAsync(250);
      expect(marked()).toEqual([]);
    });

    it('not while another tab only stores one on the way to a save', async () => {
      server.notes = [note('nt_1')];
      await reload();
      const announce = () =>
        window.dispatchEvent(new StorageEvent('storage', { key: 'agentmux:note-draft:nt_1:tab2.1' }));
      for (let i = 0; i < 5; i++) {
        park('nt_1', `typing ${i}`, 'tab2.1');
        announce();
        await vi.advanceTimersByTimeAsync(1000);
        expect(marked()).toEqual([]);
      }
      localStorage.clear();
      announce();
      await vi.advanceTimersByTimeAsync(NOTE_DRAFT_SETTLE_MS * 2);
      expect(marked()).toEqual([]);
      // One that stays is marked by itself.
      park('nt_1', 'could not be saved', 'tab2.1');
      announce();
      await vi.advanceTimersByTimeAsync(NOTE_DRAFT_SETTLE_MS + 250);
      expect(marked()).toEqual(['nt_1']);
    });

    it('not for a leftover whose save arrived, which is removed', async () => {
      server.notes = [note('nt_1', { content: '- [x] a', size: 7, revision: 2 }), note('nt_2', { content: '- [ ] a', size: 7, revision: 2 })];
      park('nt_1', '- [x] a');
      park('nt_2', '- [x] a');
      vi.advanceTimersByTime(60_000);
      await reload();
      // Same length, but a checkbox differs: only the text can tell.
      expect(marked()).toEqual(['nt_2']);
      expect(readAllNoteDrafts().map((d) => d.noteId)).toEqual(['nt_2']);
      expect(count('/api/notes/nt_')).toBe(2);
      await store.loadNotes();
      await vi.advanceTimersByTimeAsync(250);
      expect(count('/api/notes/nt_')).toBe(2);
    });
  });

  describe('R4F-19: drafts of notes that no longer exist', () => {
    const DAY = 24 * 60 * 60 * 1000;
    const left = () => readAllNoteDrafts().map((d) => d.noteId).sort();
    const later = (days: number) => vi.setSystemTime(Date.now() + days * DAY);

    beforeEach(() => {
      server.notes = [note('nt_1')];
      storeNoteDraft('nt_1', 'a.1', { content: 'x', title: '', baseRevision: 1 });
      storeNoteDraft('nt_gone', 'a.1', { content: 'x', title: '', baseRevision: 1 });
    });

    it('go once the note has been missing for 30 days', async () => {
      await store.loadNotes();
      later(29);
      await store.loadNotes();
      expect(left()).toEqual(['nt_1', 'nt_gone']);
      later(1);
      await store.loadNotes();
      expect(left()).toEqual(['nt_1']);
      expect(localStorage.length).toBe(1);
    });

    it('stay when the list cannot be loaded, and when it is not one', async () => {
      await store.loadNotes();
      later(60);
      listDown = true;
      await store.loadNotes();
      expect(left()).toEqual(['nt_1', 'nt_gone']);
      vi.stubGlobal('fetch', async () => json({}));
      await store.loadNotes();
      expect(left()).toEqual(['nt_1', 'nt_gone']);
    });

    it('stay when an old draft first meets another data directory, and start over when the note is back', async () => {
      later(90);
      const own = server.notes;
      server.notes = [];
      await store.loadNotes();
      expect(left()).toEqual(['nt_1', 'nt_gone']);
      later(20);
      server.notes = own;
      await store.loadNotes();
      later(15);
      server.notes = [];
      await store.loadNotes();
      expect(left()).toEqual(['nt_1']);
    });

    it('go with the note when it is deleted here, except those of other pages', async () => {
      await store.loadNotes();
      storeNoteDraft('nt_1', `${store.clientId}.1`, { content: 'mine', title: '', baseRevision: 1 });
      store.requestDeleteNote(store.notes[0]);
      await store.confirmDeleteNote();
      expect(readAllNoteDrafts().filter((d) => d.noteId === 'nt_1').map((d) => d.content)).toEqual(['x']);
    });
  });
});
