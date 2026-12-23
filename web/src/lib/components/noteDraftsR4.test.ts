import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setUnauthorizedHandler } from '../api';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import { MemoryStorage } from '../testing/memoryStorage';
import type { Note, NoteMeta, TreeNode, Workspace } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import NotePane from './NotePane.svelte';

/**
 * R4-webui-01/02/03/11, R4-webstore-01/06/09: whatever happens between typing and a confirmed
 * save, the text is never lost and never replaces somebody else's version without asking.
 */

const DRAFT_PREFIX = 'agentmux:note-draft:';
/** Longer than the autosave debounce. */
const AUTOSAVE = 1000;

function makeNote(overrides: Partial<Note> = {}): Note {
  return {
    id: 'nt_1',
    title: '笔记',
    anchor: { av_session_id: 'claude:parent', title: 'Parent' },
    revision: 5,
    size: 0,
    created_at: '2026-12-19T00:00:00.000Z',
    updated_at: '2026-12-19T00:00:00.000Z',
    content: 'base',
    ...overrides,
  };
}

function meta(n: Note): NoteMeta {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  const { content, ...rest } = n;
  return rest;
}

interface Patch {
  base_revision: number;
  content?: string;
  title?: string;
  keepalive: boolean;
}

/** An in-memory note API that behaves like the server (revision check, trimmed titles). */
class NoteServer {
  note: Note;
  patches: Patch[] = [];
  /** PATCH: 'ok', refused connection, 401, applied but unanswered, or never answered. */
  mode: 'ok' | 'down' | 'unauthorized' | 'answer-lost' | 'hang' = 'ok';
  /** Requests still open; they fail when the page that sent them goes away. */
  private open = new Set<() => void>();

  constructor(note: Note) {
    this.note = note;
  }

  /** Another device saves the note. */
  editElsewhere(change: Partial<Note>): void {
    this.note = { ...this.note, ...change, revision: this.note.revision + 1 };
  }

  apply(body: Partial<Patch>): void {
    this.editElsewhere({
      content: body.content ?? this.note.content,
      title: (body.title ?? this.note.title).trim(),
    });
  }

  dropConnections(): void {
    for (const fail of [...this.open]) fail();
    this.open.clear();
  }

  fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = String(input);
    const method = (init?.method ?? 'GET').toUpperCase();
    if (!url.includes('/api/notes/')) return new Response('{}', { status: 200 });
    if (method === 'GET') return new Response(JSON.stringify(this.note), { status: 200 });
    const body = JSON.parse(String(init?.body)) as Patch;
    this.patches.push({ ...body, keepalive: Boolean(init?.keepalive) });
    if (this.mode === 'down') throw new TypeError('Failed to fetch');
    if (this.mode === 'unauthorized') return new Response('', { status: 401 });
    if (this.mode === 'hang' || this.mode === 'answer-lost') {
      if (this.mode === 'answer-lost') this.apply(body);
      await new Promise<void>((_resolve, reject) => {
        const fail = () => reject(new TypeError('Failed to fetch'));
        this.open.add(fail);
        init?.signal?.addEventListener('abort', fail);
      });
    }
    if (body.base_revision !== this.note.revision) {
      return new Response(JSON.stringify({ error: 'conflict', current: this.note }), { status: 409 });
    }
    this.apply(body);
    return new Response(JSON.stringify(this.note), { status: 200 });
  };
}

describe('R4: note drafts', () => {
  let server: NoteServer;
  let toasts: string[];
  const panes: Pane[] = [];

  /** One open note editor (a window, or one visit to the note). */
  class Pane {
    root = document.createElement('div');
    private component: Record<string, unknown>;

    constructor() {
      document.body.appendChild(this.root);
      this.component = mount(NotePane, { target: this.root, props: { noteId: 'nt_1' } });
      flushSync();
      panes.push(this);
    }

    get editor(): HTMLTextAreaElement {
      return this.root.querySelector<HTMLTextAreaElement>('[data-testid="note-editor"]')!;
    }
    get titleInput(): HTMLInputElement {
      return this.root.querySelector<HTMLInputElement>('.note-title-input')!;
    }
    get conflict(): HTMLElement | null {
      return this.root.querySelector<HTMLElement>('[data-testid="note-conflict"]');
    }
    get state(): string {
      return this.root.querySelector('[data-testid="note-save-state"]')?.textContent?.trim() ?? '';
    }

    type(value: string): void {
      this.editor.value = value;
      this.editor.dispatchEvent(new Event('input', { bubbles: true }));
      flushSync();
    }
    typeTitle(value: string): void {
      this.titleInput.value = value;
      this.titleInput.dispatchEvent(new Event('input', { bubbles: true }));
      flushSync();
    }
    click(label: string): void {
      Array.from(this.root.querySelectorAll('button'))
        .find((b) => b.textContent?.includes(label))!
        .click();
      flushSync();
    }
    /** The note is left for something else in the same page. */
    async leave(): Promise<void> {
      if (!panes.includes(this)) return;
      panes.splice(panes.indexOf(this), 1);
      unmount(this.component);
      this.root.remove();
      await wait(0);
    }
  }

  async function wait(ms: number): Promise<void> {
    await vi.advanceTimersByTimeAsync(ms);
    flushSync();
  }

  async function open(): Promise<Pane> {
    const pane = new Pane();
    await wait(0);
    return pane;
  }

  /**
   * The page of `pane` goes away: `pagehide`, then nothing of it runs any more. Only what is in
   * localStorage at that moment is left, and its open requests are cancelled.
   */
  async function closePage(pane: Pane): Promise<void> {
    window.dispatchEvent(new Event('pagehide'));
    const left = Object.entries(stored());
    const mode = server.mode;
    server.mode = 'down';
    server.dropConnections();
    await pane.leave();
    await wait(AUTOSAVE);
    server.mode = mode === 'unauthorized' || mode === 'down' ? 'down' : 'ok';
    const fresh = new MemoryStorage();
    for (const [k, v] of left) fresh.setItem(k, v);
    vi.stubGlobal('localStorage', fresh);
    server.patches = [];
    toasts.length = 0;
  }

  function stored(): Record<string, string> {
    const out: Record<string, string> = {};
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i)!;
      out[key] = localStorage.getItem(key)!;
    }
    return out;
  }

  function drafts(): { content: string; title: string; baseRevision: number }[] {
    return Object.entries(stored())
      .filter(([k]) => k.startsWith(DRAFT_PREFIX))
      .map(([, v]) => JSON.parse(v));
  }

  beforeEach(() => {
    vi.useFakeTimers();
    const storage = new MemoryStorage();
    storage.setItem('agentmux:note-mode', 'edit');
    vi.stubGlobal('localStorage', storage);
    server = new NoteServer(makeNote());
    vi.stubGlobal('fetch', vi.fn(server.fetch));
    toasts = [];
    vi.spyOn(appStore, 'showToast').mockImplementation((msg) => void toasts.push(msg));
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.tree = { roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
    appStore.notes = [meta(server.note)];
    appStore.selectedNoteId = 'nt_1';
    appStore.remoteNoteChange = null;
  });

  afterEach(async () => {
    server.mode = 'down';
    server.dropConnections();
    while (panes.length > 0) await panes[0].leave();
    setUnauthorizedHandler(null);
    appStore.notes = [];
    appStore.selectedNoteId = '';
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  describe('R4-webui-01: a conflict stays a conflict', () => {
    async function conflicted(): Promise<Pane> {
      const pane = await open();
      server.editElsewhere({ content: 'theirs' });
      pane.type('mine');
      await wait(AUTOSAVE);
      expect(pane.conflict).not.toBeNull();
      return pane;
    }

    it('however often the note is left and opened again', async () => {
      let pane = await conflicted();
      for (let round = 0; round < 3; round++) {
        await pane.leave();
        expect(drafts().map((d) => [d.content, d.baseRevision])).toEqual([['mine', 5]]);
        pane = await open();
        await wait(AUTOSAVE * 2);
        expect(pane.conflict).not.toBeNull();
        expect(pane.editor.value).toBe('mine');
        expect(server.note.content).toBe('theirs');
      }
      pane.click('用我的版本覆盖');
      await wait(0);
      expect(server.note.content).toBe('mine');
      expect(drafts()).toEqual([]);
    });

    it('when the browser tab is hidden with the restored banner open, then reloaded', async () => {
      const pane = await conflicted();
      await pane.leave();
      const again = await open();
      vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
      document.dispatchEvent(new Event('visibilitychange'));
      expect(drafts()[0].baseRevision).toBe(5);
      await closePage(again);
      const reloaded = await open();
      await wait(AUTOSAVE * 2);
      expect(reloaded.conflict).not.toBeNull();
      expect(server.note.content).toBe('theirs');
    });

    it('and loading the remote version drops the draft for good', async () => {
      const pane = await conflicted();
      await pane.leave();
      const again = await open();
      again.click('载入远端版本');
      expect(again.editor.value).toBe('theirs');
      await again.leave();
      expect(drafts()).toEqual([]);
    });

    it('text typed under the banner is kept without any event of the page', async () => {
      const pane = await conflicted();
      pane.type('mine, longer');
      await wait(AUTOSAVE);
      expect(drafts().map((d) => [d.content, d.baseRevision])).toEqual([['mine, longer', 5]]);
    });
  });

  describe('R4-webui-02: a page that goes away', () => {
    it('after a failed save: the text is back after the reload and gets saved', async () => {
      const pane = await open();
      server.mode = 'down';
      pane.type('ten minutes of work');
      await wait(AUTOSAVE);
      expect(pane.state).toBe('保存失败');
      await closePage(pane);
      server.mode = 'ok';
      const again = await open();
      expect(again.editor.value).toBe('ten minutes of work');
      expect(toasts.join()).toContain('已恢复');
      await wait(AUTOSAVE);
      expect(server.note.content).toBe('ten minutes of work');
      expect(drafts()).toEqual([]);
    });

    it('without any event (crash): a failed save has already kept the text', async () => {
      const pane = await open();
      server.mode = 'down';
      pane.type('written before the crash');
      await wait(AUTOSAVE);
      expect(drafts().map((d) => d.content)).toEqual(['written before the crash']);
    });

    it('after a failed save, when somebody else changed the note meanwhile: asks', async () => {
      const pane = await open();
      server.mode = 'down';
      pane.type('mine');
      await wait(AUTOSAVE);
      await closePage(pane);
      server.mode = 'ok';
      server.editElsewhere({ content: 'theirs' });
      const again = await open();
      await wait(AUTOSAVE * 2);
      expect(again.conflict).not.toBeNull();
      expect(again.editor.value).toBe('mine');
      expect(server.note.content).toBe('theirs');
    });

    it('because the session expired (401 reloads the desktop client)', async () => {
      const pane = await open();
      let atReload: string[] = [];
      setUnauthorizedHandler(() => {
        // The gate reloads once; the save sent while unloading fails the same way.
        setUnauthorizedHandler(null);
        window.dispatchEvent(new Event('pagehide'));
        atReload = drafts().map((d) => d.content);
      });
      server.mode = 'unauthorized';
      pane.type('typed while signed out');
      await wait(AUTOSAVE);
      expect(atReload).toEqual(['typed while signed out']);
      await closePage(pane);
      server.mode = 'ok';
      const again = await open();
      await wait(AUTOSAVE);
      expect(again.editor.value).toBe('typed while signed out');
      expect(server.note.content).toBe('typed while signed out');
    });

    it('with a note too large for a keepalive request', async () => {
      const big = '汉'.repeat(21_000);
      const pane = await open();
      server.mode = 'hang';
      pane.type(big);
      window.dispatchEvent(new Event('pagehide'));
      expect(server.patches.map((p) => p.keepalive)).toEqual([false]);
      expect(drafts().map((d) => d.content)).toEqual([big]);
      await closePage(pane);
      const again = await open();
      await wait(AUTOSAVE);
      expect(again.editor.value).toBe(big);
      expect(server.note.content).toBe(big);
      expect(drafts()).toEqual([]);
    });

    it('while a save that never answers holds back the next one, also after leaving the note', async () => {
      const pane = await open();
      server.mode = 'hang';
      pane.type('first');
      await wait(AUTOSAVE);
      pane.type('first, second');
      await pane.leave();
      // Closed now, nothing of the page runs any more.
      expect(drafts().map((d) => d.content)).toEqual(['first, second']);
    });

    it('lets the browser ask when the storage is full', async () => {
      const pane = await open();
      const leave = () => {
        const e = new Event('beforeunload', { cancelable: true });
        window.dispatchEvent(e);
        return e.defaultPrevented;
      };
      expect(leave()).toBe(false);
      pane.type('unsaved');
      expect(leave()).toBe(false);
      vi.spyOn(localStorage, 'setItem').mockImplementation(() => {
        throw new DOMException('full', 'QuotaExceededError');
      });
      expect(leave()).toBe(true);
    });
  });

  describe('R4-webui-02: the save arrived, but the page was gone before the answer', () => {
    it('leaves no draft and no false conflict, though the server trimmed the title', async () => {
      const pane = await open();
      server.mode = 'answer-lost';
      pane.typeTitle('计划  ');
      pane.type('saved on the way out');
      await closePage(pane);
      expect(server.note.title).toBe('计划');
      expect(drafts()).toHaveLength(1);
      const again = await open();
      await wait(AUTOSAVE);
      expect(again.conflict).toBeNull();
      expect(again.state).toContain('已保存');
      expect(server.patches).toEqual([]);
      expect(toasts).toEqual([]);
      expect(drafts()).toEqual([]);
    });

    it('asks when another device has changed it since', async () => {
      const pane = await open();
      server.mode = 'answer-lost';
      pane.type('mine');
      await closePage(pane);
      server.editElsewhere({ content: 'mine, continued elsewhere' });
      const again = await open();
      await wait(AUTOSAVE * 2);
      expect(again.conflict).not.toBeNull();
      expect(server.note.content).toBe('mine, continued elsewhere');
    });

    it('continues on top of its own save when more had been typed', async () => {
      const pane = await open();
      server.mode = 'answer-lost';
      pane.type('one');
      await wait(AUTOSAVE);
      pane.type('one two');
      await closePage(pane);
      expect(server.note.content).toBe('one');
      const again = await open();
      expect(again.conflict).toBeNull();
      expect(again.editor.value).toBe('one two');
      await wait(AUTOSAVE);
      expect(server.note.content).toBe('one two');
      expect(drafts()).toEqual([]);
    });
  });

  it('a save whose answer got lost is not mistaken for somebody else’s edit', async () => {
    const pane = await open();
    server.mode = 'answer-lost';
    pane.type('one');
    await wait(AUTOSAVE);
    server.dropConnections();
    await wait(0);
    expect(pane.state).toBe('保存失败');
    server.mode = 'ok';
    pane.type('one two');
    await wait(AUTOSAVE);
    expect(pane.conflict).toBeNull();
    expect(server.note.content).toBe('one two');
    expect(drafts()).toEqual([]);
  });

  it('a save that never answers ends as failed and can be sent again', async () => {
    const pane = await open();
    server.mode = 'hang';
    pane.type('text');
    await wait(AUTOSAVE);
    expect(pane.state).toBe('保存中…');
    await wait(60_000);
    expect(pane.state).toBe('保存失败');
    server.mode = 'ok';
    pane.click('重试');
    await wait(0);
    expect(server.note.content).toBe('text');
  });

  it('a revision without a text change (the note was moved) does not interrupt editing', async () => {
    const pane = await open();
    server.editElsewhere({ anchor: { av_session_id: 'claude:other' } });
    pane.type('mine');
    await wait(AUTOSAVE);
    expect(pane.conflict).toBeNull();
    expect(server.note.content).toBe('mine');

    pane.type('mine again');
    server.editElsewhere({ anchor: { av_session_id: 'claude:third' } });
    appStore.remoteNoteChange = { id: 'nt_1', revision: server.note.revision, seq: 100 };
    await wait(AUTOSAVE);
    expect(pane.conflict).toBeNull();
    expect(server.note.content).toBe('mine again');
  });

  describe('R4-webui-03: two tabs of one browser', () => {
    it('a save in one tab leaves the draft the other tab parked', async () => {
      const tab1 = await open();
      const tab2 = await open();
      tab2.type('tab2 v1');
      await wait(AUTOSAVE);
      tab1.type('a long text from tab1');
      await wait(AUTOSAVE);
      expect(tab1.conflict).not.toBeNull();
      await tab1.leave();

      tab2.type('tab2 v2');
      await wait(AUTOSAVE);
      expect(server.note.content).toBe('tab2 v2');
      expect(drafts().map((d) => d.content)).toEqual(['a long text from tab1']);

      const again = await open();
      expect(again.conflict).not.toBeNull();
      expect(again.editor.value).toBe('a long text from tab1');
      expect(server.note.content).toBe('tab2 v2');
    });

    it('drafts of both tabs survive and come back one after the other', async () => {
      const tab1 = await open();
      const tab2 = await open();
      server.mode = 'down';
      tab1.type('from tab1');
      await wait(AUTOSAVE);
      tab2.type('from tab2');
      await wait(AUTOSAVE);
      await tab1.leave();
      await closePage(tab2);
      expect(drafts().map((d) => d.content).sort()).toEqual(['from tab1', 'from tab2']);

      server.mode = 'ok';
      const first = await open();
      const shown = first.editor.value;
      expect(toasts.join()).toContain('另有 1 份');
      await wait(AUTOSAVE);
      expect(server.note.content).toBe(shown);
      await first.leave();

      const second = await open();
      await wait(AUTOSAVE * 2);
      expect(second.conflict).not.toBeNull();
      expect([shown, second.editor.value].sort()).toEqual(['from tab1', 'from tab2']);
      expect(server.note.content).toBe(shown);
    });

    it('a second visit in the same page does not overwrite its earlier draft', async () => {
      const first = await open();
      server.mode = 'down';
      first.type('older');
      await first.leave();
      const older = stored();
      // A newer draft of another tab is restored first.
      localStorage.setItem(
        `${DRAFT_PREFIX}nt_1:elsewhere`,
        JSON.stringify({ content: 'newer', title: '笔记', baseRevision: 5, savedAt: Date.now() + 1000 }),
      );
      const second = await open();
      expect(second.editor.value).toBe('newer');
      second.type('newer, edited');
      await wait(AUTOSAVE);
      for (const [k, v] of Object.entries(older)) expect(localStorage.getItem(k)).toBe(v);
      expect(drafts().map((d) => d.content).sort()).toEqual(['newer, edited', 'older']);
    });

    it('restoring the same draft in both tabs saves it once, without a conflict', async () => {
      const lost = await open();
      server.mode = 'down';
      lost.type('restored twice');
      await closePage(lost);
      server.mode = 'ok';
      const tab1 = await open();
      const tab2 = await open();
      await wait(AUTOSAVE * 2);
      for (const tab of [tab1, tab2]) {
        expect(tab.conflict).toBeNull();
        expect(tab.state).toContain('已保存');
      }
      expect(server.note.content).toBe('restored twice');
      expect(server.note.revision).toBe(6);
      expect(drafts()).toEqual([]);
    });
  });

  it('R4-webstore-06: a note changed while the stream was down loads into the open editor', async () => {
    const pane = await open();
    server.editElsewhere({ content: 'from another device' });
    const base = server.fetch;
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) =>
      String(input).endsWith('/api/notes')
        ? new Response(JSON.stringify({ notes: [meta(server.note)] }), { status: 200 })
        : base(input, init),
    );
    await appStore.loadNotes();
    await wait(0);
    expect(pane.editor.value).toBe('from another device');
    expect(pane.conflict).toBeNull();
    pane.type('from another device, continued');
    await wait(AUTOSAVE);
    expect(server.note.content).toBe('from another device, continued');
  });

  it('R4-webstore-09: opening the session of a note switches to the workspace keeping it', async () => {
    const root: TreeNode = {
      node_key: 'av:claude:parent',
      kind: 'ghost',
      agent_type: 'claude',
      profile_id: 'claude',
      profile_color: '#d98a36',
      title: 'Parent',
      project: 'agentmux',
      project_color: '#1565C0',
      cwd: '/tmp/work',
      av_session_id: 'claude:parent',
      state: 'ghost',
      unread_done: false,
      children: [],
    };
    const ws: Workspace = {
      id: 'ws-1',
      name: '工作区W',
      color: '#6e8efb',
      description: '',
      sort_order: 0,
      members: [{ member_key: root.node_key, av_session_id: root.av_session_id }],
      created_at: '',
      updated_at: '',
    };
    appStore.workspaces = [ws];
    appStore.tree = {
      ...appStore.tree,
      inactive_workspace_trees: [{ workspace_id: 'ws-1', tree_key: root.node_key, status: 'retained', root }],
    } as typeof appStore.tree;
    const pane = await open();
    pane.root.querySelector<HTMLButtonElement>('.parent-link')!.click();
    await wait(0);
    expect(appStore.activeWorkspaceId).toBe('ws-1');
    expect(appStore.selectedNode?.node_key).toBe('av:claude:parent');
    expect(toasts.join()).toContain('工作区W');
    // The orphan list is unchanged: the note stays with the kept tree.
    expect(appStore.noteAnchors.orphans).toEqual([]);
    appStore.selectAllScope('');
    appStore.workspaces = [];
  });

  describe('R4-webui-11: a checkbox clicked next to the editor', () => {
    async function openSplit(content: string): Promise<Pane> {
      server.note = makeNote({ content });
      localStorage.setItem('agentmux:note-mode', 'split');
      const pane = await open();
      expect(pane.root.querySelectorAll('input.md-task-box')).toHaveLength(2);
      return pane;
    }

    it('is an edit of one character that keeps the caret and the focus', async () => {
      const pane = await openSplit('- [ ] a\n- [ ] b\n\ntail');
      const edits: string[] = [];
      const doc = document as unknown as { execCommand?: (...args: unknown[]) => boolean };
      doc.execCommand = (_cmd, _ui, text) => {
        const ta = pane.editor;
        edits.push(`${ta.selectionStart}-${ta.selectionEnd}:${text}`);
        ta.setRangeText(String(text), ta.selectionStart, ta.selectionEnd, 'end');
        ta.dispatchEvent(new Event('input', { bubbles: true }));
        return true;
      };
      try {
        pane.editor.setSelectionRange(4, 6);
        const box = pane.root.querySelectorAll<HTMLInputElement>('input.md-task-box')[1];
        box.focus();
        box.click();
        flushSync();
        expect(edits).toEqual(['11-12:x']);
        expect(pane.editor.value).toBe('- [ ] a\n- [x] b\n\ntail');
        expect([pane.editor.selectionStart, pane.editor.selectionEnd]).toEqual([4, 6]);
        expect(document.activeElement).toBe(box);
        await wait(AUTOSAVE);
        expect(server.note.content).toBe('- [ ] a\n- [x] b\n\ntail');
      } finally {
        delete doc.execCommand;
      }
    });

    it('still finds the right line in a source with CRLF line ends', async () => {
      const pane = await openSplit('- [ ] a\r\n- [ ] b\r\n');
      pane.root.querySelectorAll<HTMLInputElement>('input.md-task-box')[1].click();
      flushSync();
      await wait(AUTOSAVE);
      expect(server.note.content).toBe('- [ ] a\r\n- [x] b\r\n');
    });
  });
});
