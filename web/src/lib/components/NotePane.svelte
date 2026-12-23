<script module lang="ts">
  /** Notes left while their last save still runs; opening one again waits for it. */
  const leaving = new Map<string, Promise<void>>();
  /** Numbers the editors of this page: each one stores its own drafts. */
  let editors = 0;
</script>

<script lang="ts">
  import { onDestroy, onMount, tick, untrack } from 'svelte';
  import Icon from './Icon.svelte';
  import TranscriptMarkdown from './TranscriptMarkdown.svelte';
  import { appStore } from '../stores/app.svelte';
  import { ApiError, getNote, NoteConflictError, updateNote } from '../api';
  import type { Note, UpdateNoteRequest } from '../types';
  import { copyTextToClipboard } from '../utils/clipboard';
  import {
    dropNoteDraft,
    readNoteDrafts,
    sameNoteText,
    storeNoteDraft,
    type NoteText,
    type StoredNoteDraft,
  } from '../utils/noteDrafts';
  import { applyTextEdit, continueListEdit, indentEdit } from '../utils/noteEditing';
  import { countTaskItems, setTaskChecked } from '../utils/noteTasks';
  import { noteDisplayTitle, noteExportFileName } from '../utils/notesTree';
  import { parseTranscriptMarkdown } from '../utils/transcriptMarkdown';
  import { downloadMarkdown } from '../stores/app.svelte';

  /**
   * Markdown note editor: source (textarea) / split with live preview / rendered preview.
   * Saves on its own (debounced), on Ctrl+S, on blur, when the note is left and when the page
   * hides. Edits from another client either load silently (nothing unsaved here) or raise a
   * conflict banner.
   *
   * Drafts (R4-webui-01/02/03): edits the server has not confirmed are kept in this browser
   * whenever a save fails or conflicts, the note is left, or the page hides or goes away. The
   * draft is dropped once they are saved (or given up for the remote version) and otherwise
   * comes back when the note is opened again. It always names the revision its edits started
   * from: saved silently on top of that one only, a conflict on top of any other.
   */
  let { noteId }: { noteId: string } = $props();
  // One instance per note ({#key} in App.svelte). Saves outlive the component, and the prop
  // already names the next selection by then.
  const id = untrack(() => noteId);
  const draftOwner = `${appStore.clientId}.${++editors}`;

  type Mode = 'edit' | 'split' | 'preview';
  type SaveState = 'saved' | 'dirty' | 'saving' | 'error' | 'conflict';

  const MODE_KEY = 'agentmux:note-mode';
  const SAVE_DEBOUNCE_MS = 800;
  const TASK_SAVE_DEBOUNCE_MS = 250;
  const PREVIEW_THROTTLE_MS = 150;
  const KEEPALIVE_MAX_BYTES = 60_000;

  let loading = $state(true);
  let loadError = $state('');
  let draft = $state('');
  let title = $state('');
  let savedContent = $state('');
  let savedTitle = $state('');
  let baseRevision = $state(0);
  let saveState = $state<SaveState>('saved');
  let saveError = $state('');
  let lastSavedAt = $state('');
  let remote = $state.raw<Note | null>(null);
  let mode = $state<Mode>(readStoredMode());
  let previewText = $state('');

  let textareaEl = $state<HTMLTextAreaElement | null>(null);
  let previewEl = $state<HTMLElement | null>(null);
  let saveTimer: ReturnType<typeof setTimeout> | null = null;
  let previewTimer: ReturnType<typeof setTimeout> | null = null;
  let inFlight: Promise<void> | null = null;
  let destroyed = false;
  let noteGone = false;
  /** The stored draft holding (an earlier state of) this editor's text. */
  let kept: StoredNoteDraft | null = null;
  /** What the last save sent while nobody knows whether it arrived (in flight, or no answer). */
  let unconfirmed: NoteText | null = null;

  const effectiveMode = $derived<Mode>(mode === 'split' && appStore.narrowLayout ? 'edit' : mode);
  const parent = $derived(appStore.selectedNoteParent);
  const meta = $derived(appStore.notes.find((n) => n.id === noteId) ?? null);
  const displayTitle = $derived(noteDisplayTitle({ title }, draft));

  function readStoredMode(): Mode {
    try {
      const v = localStorage.getItem(MODE_KEY);
      if (v === 'edit' || v === 'split' || v === 'preview') return v;
    } catch {
      // ignore
    }
    return 'preview';
  }

  function setMode(next: Mode): void {
    mode = next;
    try {
      localStorage.setItem(MODE_KEY, next);
    } catch {
      // ignore
    }
    if (next !== 'preview') void tick().then(() => textareaEl?.focus());
  }

  function applyLoaded(note: Note): void {
    draft = note.content;
    title = note.title;
    savedContent = note.content;
    savedTitle = note.title;
    baseRevision = note.revision;
    previewText = note.content;
    lastSavedAt = note.updated_at;
    saveState = 'saved';
    remote = null;
    unconfirmed = null;
    dropDraft();
    appStore.applyNoteSaved(note);
  }

  async function load(): Promise<void> {
    loading = true;
    loadError = '';
    try {
      await leaving.get(id);
      const note = await getNote(id);
      if (destroyed) return;
      applyLoaded(note);
      restoreDraft(note);
      const editRequested = appStore.noteEditRequest === noteId;
      if (editRequested) appStore.noteEditRequest = '';
      if (editRequested || !note.content.trim()) {
        mode = mode === 'split' ? 'split' : 'edit';
        await tick();
        textareaEl?.focus();
      }
    } catch (err) {
      loadError = err instanceof Error ? err.message : String(err);
    } finally {
      loading = false;
    }
  }

  /** Brings back edits the server did not get when the note was last open. */
  function restoreDraft(note: Note): void {
    const drafts = readNoteDrafts(id).filter((d) => {
      if (!sameNoteText(d, note)) return true;
      // Saved after all: the request outlived the page that sent it.
      dropNoteDraft(d);
      return false;
    });
    const latest = drafts[0];
    if (!latest) return;
    kept = latest;
    draft = latest.content;
    title = latest.title;
    previewText = latest.content;
    const more =
      drafts.length > 1 ? `另有 ${drafts.length - 1} 份暂存的修改，处理完这份后重新打开笔记即可看到` : '';
    if (latest.baseRevision === note.revision || (latest.sent && sameNoteText(latest.sent, note))) {
      saveState = 'dirty';
      scheduleSave();
      appStore.showToast(['已恢复上次未保存的修改', more].filter(Boolean).join('；'), more ? 6000 : 2600);
    } else {
      // Still edits of the older revision: kept again with the new one, they would be saved
      // over the other side's version without asking the next time.
      baseRevision = latest.baseRevision;
      remote = note;
      saveState = 'conflict';
      if (more) appStore.showToast(more, 6000);
    }
  }

  function hasUnsaved(): boolean {
    return draft !== savedContent || title !== savedTitle;
  }

  /** Stores the current text as this editor's draft; false when the browser cannot keep it. */
  function keepDraft(): boolean {
    if (noteGone) return false;
    const sent = unconfirmed && !sameNoteText(unconfirmed, { content: draft, title }) ? unconfirmed : undefined;
    const next = storeNoteDraft(id, draftOwner, { content: draft, title, baseRevision, sent });
    if (!next) return false;
    // Restored from an earlier editor's draft: this one continues it.
    if (kept && kept.key !== next.key) dropNoteDraft(kept);
    kept = next;
    return true;
  }

  function dropDraft(): void {
    if (kept) dropNoteDraft(kept);
    kept = null;
  }

  /** Saves after a pause. While a conflict is open nothing is sent, only kept. */
  function scheduleSave(delay = SAVE_DEBOUNCE_MS): void {
    if (saveTimer) clearTimeout(saveTimer);
    saveTimer = setTimeout(() => {
      saveTimer = null;
      if (saveState === 'conflict') keepDraft();
      else void save();
    }, delay);
  }

  function buildPatch(): UpdateNoteRequest | null {
    const patch: UpdateNoteRequest = { base_revision: baseRevision, client_id: appStore.clientId };
    let changed = false;
    if (draft !== savedContent) {
      patch.content = draft;
      changed = true;
    }
    if (title !== savedTitle) {
      patch.title = title;
      changed = true;
    }
    return changed ? patch : null;
  }

  /** The server holds `text` at `note`'s revision: what is typed beyond it starts from there. */
  function markSaved(note: Note, text: NoteText): void {
    baseRevision = note.revision;
    savedContent = text.content;
    savedTitle = text.title;
    lastSavedAt = note.updated_at;
    saveError = '';
    unconfirmed = null;
    appStore.applyNoteSaved(note);
    saveState = hasUnsaved() ? 'dirty' : 'saved';
    if (saveState === 'saved') dropDraft();
    else if (kept) keepDraft();
  }

  function openConflict(current: Note): void {
    remote = current;
    saveState = 'conflict';
    unconfirmed = null;
    keepDraft();
  }

  /**
   * The text of `current` when it is only what this editor already had: one of its own saves
   * whose answer got lost, or a new revision without a text change (the note was moved).
   */
  function knownText(current: Note, ...own: (NoteText | null)[]): NoteText | null {
    const known = [{ content: savedContent, title: savedTitle }, ...own];
    return known.find((t) => t !== null && sameNoteText(t, current)) ?? null;
  }

  /** Saves the draft once; a save requested while one is in flight runs after it. */
  async function save(options: { keepalive?: boolean } = {}): Promise<void> {
    if (saveState === 'conflict' || loading || loadError) return;
    if (saveTimer) {
      clearTimeout(saveTimer);
      saveTimer = null;
    }
    if (inFlight) {
      await inFlight;
      if (hasUnsaved()) return save(options);
      return;
    }
    const patch = buildPatch();
    if (!patch) {
      dropDraft();
      if (saveState !== 'error') saveState = 'saved';
      return;
    }
    const sent: NoteText = { content: patch.content ?? savedContent, title: patch.title ?? savedTitle };
    const earlier = unconfirmed;
    const keepalive =
      Boolean(options.keepalive) && new Blob([JSON.stringify(patch)]).size <= KEEPALIVE_MAX_BYTES;
    let moved = false;
    saveState = 'saving';
    unconfirmed = sent;
    inFlight = (async () => {
      try {
        markSaved(await updateNote(id, patch, { keepalive }), sent);
      } catch (err) {
        if (err instanceof NoteConflictError) {
          const known = knownText(err.current, earlier, sent);
          if (known) {
            markSaved(err.current, known);
            moved = true;
          } else {
            openConflict(err.current);
          }
        } else {
          noteGone = err instanceof ApiError && err.status === 404;
          saveError = err instanceof Error ? err.message : String(err);
          saveState = 'error';
          keepDraft();
        }
      } finally {
        inFlight = null;
      }
    })();
    await inFlight;
    if (moved && hasUnsaved()) return save(options);
    // A save in flight while the user kept typing leaves the draft dirty.
    if ((saveState as SaveState) === 'dirty' && !destroyed) scheduleSave();
  }

  /** The page hides or goes away: nothing may run after this, so the draft is stored first. */
  function flush(): void {
    if (!hasUnsaved() && !inFlight) {
      dropDraft();
      return;
    }
    keepDraft();
    if (saveState !== 'conflict') void save({ keepalive: true });
  }

  /** The browser cannot keep the edits (storage full): let it ask before the page goes away. */
  function handleBeforeUnload(e: BeforeUnloadEvent): void {
    if (!hasUnsaved() || keepDraft()) return;
    e.preventDefault();
    e.returnValue = true; // older WebKit only looks at this
  }

  /**
   * Leaving the note: waits for a save still in flight, then saves the rest from the revision
   * it produced (saving from the old one would conflict with ourselves). The draft is stored
   * first and stays when that fails, or when the page goes away before there is an answer.
   */
  async function saveBeforeLeaving(): Promise<void> {
    keepDraft();
    while (inFlight) await inFlight;
    if (hasUnsaved() && saveState !== 'conflict') await save({ keepalive: true });
    while (inFlight) await inFlight;
    if (!hasUnsaved()) {
      dropDraft();
      return;
    }
    if (noteGone) {
      dropDraft();
      appStore.showToast('笔记已被删除，未保存的修改没有保留', 4000);
      return;
    }
    const why = saveState === 'conflict' ? '笔记已在其他窗口修改' : '离开笔记时保存失败';
    appStore.showToast(
      keepDraft() ? `${why}，你的修改已暂存，重新打开这篇笔记即可处理` : `${why}，你的修改未能保存`,
      4000,
    );
  }

  function onDraftInput(): void {
    if (textareaEl) draft = textareaEl.value;
    if (saveState !== 'conflict') saveState = 'dirty';
    schedulePreview();
    scheduleSave();
  }

  function schedulePreview(): void {
    if (effectiveMode !== 'split') {
      previewText = draft;
      return;
    }
    if (previewTimer) return;
    previewTimer = setTimeout(() => {
      previewTimer = null;
      previewText = draft;
    }, PREVIEW_THROTTLE_MS);
  }

  $effect(() => {
    // Entering preview / split shows the current draft right away.
    if (effectiveMode !== 'edit') previewText = untrack(() => draft);
  });

  // Another client changed this note.
  let handledRemoteSeq = 0;
  $effect(() => {
    const change = appStore.remoteNoteChange;
    if (!change || change.id !== id || change.seq === handledRemoteSeq) return;
    handledRemoteSeq = change.seq;
    untrack(() => void onRemoteChange(change.revision));
  });

  async function onRemoteChange(revision: number): Promise<void> {
    if (revision <= baseRevision || loading) return;
    if (inFlight) await inFlight;
    if (revision <= baseRevision) return;
    try {
      const current = await getNote(id);
      while (inFlight) await inFlight;
      if (destroyed || current.revision <= baseRevision) return;
      if (!hasUnsaved() || sameNoteText({ content: draft, title }, current)) {
        applyLoaded(current);
        return;
      }
      // With a conflict open, savedContent may be the other side's text: only the user decides.
      const known = saveState === 'conflict' ? null : knownText(current, unconfirmed);
      if (known) {
        markSaved(current, known);
        scheduleSave();
      } else {
        openConflict(current);
      }
    } catch {
      // the next change or a save will tell
    }
  }

  function resolveLoadRemote(): void {
    if (remote) applyLoaded(remote);
  }

  function resolveOverwrite(): void {
    if (!remote) return;
    baseRevision = remote.revision;
    savedContent = remote.content;
    savedTitle = remote.title;
    remote = null;
    saveState = 'dirty';
    void save();
  }

  async function resolveCopyMine(): Promise<void> {
    const ok = await copyTextToClipboard(draft);
    appStore.showToast(ok ? '已复制我的版本' : '复制失败', 1600);
  }

  function handleTextareaKeyDown(e: KeyboardEvent): void {
    // Never interfere with an IME composition (Chinese / Japanese input).
    if (e.isComposing || e.keyCode === 229) return;
    const ta = textareaEl;
    if (!ta) return;
    let edit = null;
    if (e.key === 'Tab' && !e.ctrlKey && !e.altKey && !e.metaKey) {
      edit = indentEdit(ta.value, ta.selectionStart, ta.selectionEnd, e.shiftKey);
    } else if (e.key === 'Enter' && !e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey) {
      edit = continueListEdit(ta.value, ta.selectionStart, ta.selectionEnd);
    }
    if (!edit) return;
    e.preventDefault();
    draft = applyTextEdit(ta, edit);
    onDraftInput();
  }

  function handlePaneKeyDown(e: KeyboardEvent): void {
    if (e.isComposing) return;
    const mod = e.ctrlKey || e.metaKey;
    if (mod && !e.altKey && !e.shiftKey && e.key.toLowerCase() === 's') {
      e.preventDefault();
      e.stopPropagation();
      void save();
    } else if (mod && !e.altKey && !e.shiftKey && e.key.toLowerCase() === 'e') {
      e.preventDefault();
      e.stopPropagation();
      setMode(effectiveMode === 'preview' ? 'edit' : 'preview');
    }
  }

  /** Returns false when the source was left as it is. */
  function handleToggleTask(taskIndex: number, checked: boolean): boolean {
    if (saveState === 'conflict') return false;
    const next = setTaskChecked(draft, taskIndex, checked, countTaskItems(parseTranscriptMarkdown(draft)));
    if (next === null) {
      appStore.showToast('无法在源码中定位这个任务项，请在编辑模式中修改', 2600);
      return false;
    }
    previewText = next;
    if (next === draft) return true;
    const focused = document.activeElement;
    // (A textarea shows CRLF as LF: its offsets do not fit such a source.)
    if (textareaEl?.value === draft) replaceTaskMark(textareaEl, next);
    draft = next;
    saveState = 'dirty';
    scheduleSave(TASK_SAVE_DEBOUNCE_MS);
    // The edit moved the focus into the text; a checkbox toggled with Space keeps it.
    if (focused instanceof HTMLElement && focused !== document.activeElement) {
      focused.focus({ preventScroll: true });
    }
    return true;
  }

  /**
   * R4-webui-11: turns the textarea's text into `next` (one character differs) as an edit of
   * its own. Assigning the whole value would drop the undo history and move the caret.
   */
  function replaceTaskMark(ta: HTMLTextAreaElement, next: string): void {
    let at = 0;
    while (at < next.length && next[at] === ta.value[at]) at++;
    const { selectionStart, selectionEnd, scrollTop } = ta;
    applyTextEdit(ta, {
      start: at,
      end: at + 1,
      text: next.slice(at, at + 1),
      selStart: selectionStart,
      selEnd: selectionEnd,
    });
    ta.scrollTop = scrollTop;
  }

  function handleEditorScroll(): void {
    if (effectiveMode !== 'split' || !textareaEl || !previewEl) return;
    const max = textareaEl.scrollHeight - textareaEl.clientHeight;
    const ratio = max > 0 ? textareaEl.scrollTop / max : 0;
    previewEl.scrollTop = ratio * (previewEl.scrollHeight - previewEl.clientHeight);
  }

  function handlePreviewDblClick(e: MouseEvent): void {
    if (effectiveMode !== 'preview') return;
    const target = e.target as HTMLElement | null;
    if (target?.closest('a, input, button')) return;
    setMode('edit');
  }

  function openParent(): void {
    // R4-webstore-09: it may be in another workspace (an exited tree kept there).
    if (parent) void appStore.switchToNode(parent);
  }

  async function copyMarkdown(): Promise<void> {
    const ok = await copyTextToClipboard(draft);
    appStore.showToast(ok ? '已复制 Markdown' : '复制失败', 1600);
  }

  function exportMarkdown(): void {
    downloadMarkdown(noteExportFileName(displayTitle), draft);
  }

  function requestDelete(): void {
    if (meta) appStore.requestDeleteNote(meta);
  }

  const saveLabel = $derived.by(() => {
    switch (saveState) {
      case 'saving':
        return '保存中…';
      case 'dirty':
        return '未保存';
      case 'error':
        return '保存失败';
      case 'conflict':
        return '有冲突';
      default: {
        const t = Date.parse(lastSavedAt);
        return Number.isFinite(t)
          ? `已保存 ${new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`
          : '已保存';
      }
    }
  });

  function handleVisibility(): void {
    if (document.visibilityState === 'hidden') flush();
  }

  onMount(() => {
    void load();
    document.addEventListener('visibilitychange', handleVisibility);
    window.addEventListener('pagehide', flush);
    window.addEventListener('beforeunload', handleBeforeUnload);
  });

  onDestroy(() => {
    destroyed = true;
    if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', handleVisibility);
    if (typeof window !== 'undefined') {
      window.removeEventListener('pagehide', flush);
      window.removeEventListener('beforeunload', handleBeforeUnload);
    }
    if (previewTimer) clearTimeout(previewTimer);
    if (saveTimer) clearTimeout(saveTimer);
    saveTimer = null;
    if (loading || loadError) return;
    if (!hasUnsaved() && !inFlight) {
      dropDraft();
      return;
    }
    const done: Promise<void> = saveBeforeLeaving().finally(() => {
      if (leaving.get(id) === done) leaving.delete(id);
    });
    leaving.set(id, done);
  });
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="note-pane" data-testid="note-pane" onkeydown={handlePaneKeyDown}>
  <header class="note-head">
    <div class="note-title-row">
      <span class="note-glyph" aria-hidden="true"><Icon name="note" size={16} /></span>
      <input
        class="note-title-input"
        type="text"
        placeholder={noteDisplayTitle({ title: '' }, draft)}
        aria-label="笔记标题"
        maxlength="200"
        bind:value={title}
        oninput={(e) => {
          title = (e.currentTarget as HTMLInputElement).value;
          if (saveState !== 'conflict') saveState = 'dirty';
          scheduleSave();
        }}
        onblur={() => void save()}
        onkeydown={(e) => {
          if (e.key === 'Enter' && !e.isComposing) {
            e.preventDefault();
            void save();
            if (effectiveMode !== 'preview') textareaEl?.focus();
          }
        }}
        disabled={loading || Boolean(loadError)}
      />
    </div>
    <div class="note-meta">
      {#if parent}
        <button type="button" class="parent-link" onclick={openParent} title="打开所挂的会话">
          <span>挂在：</span>
          <strong>{parent.title || parent.tmux_session_name || parent.node_key}</strong>
          <Icon name="arrow-right" size={11} />
        </button>
      {:else if meta}
        <span class="orphan-tag" title="所挂的会话已不在会话树中，可在侧边栏「孤立笔记」中重新挂载">
          孤立笔记{meta.anchor.title ? `（原挂在：${meta.anchor.title}）` : ''}
        </span>
      {/if}
    </div>
    <div class="note-toolbar">
      <div class="mode-switch" role="radiogroup" aria-label="显示模式">
        <button
          type="button"
          role="radio"
          aria-checked={effectiveMode === 'edit'}
          class:active={effectiveMode === 'edit'}
          title="编辑源码（Ctrl+E 切换预览）"
          data-testid="note-mode-edit"
          onclick={() => setMode('edit')}
        >
          <Icon name="edit" size={13} />
          <span>编辑</span>
        </button>
        {#if !appStore.narrowLayout}
          <button
            type="button"
            role="radio"
            aria-checked={effectiveMode === 'split'}
            class:active={effectiveMode === 'split'}
            title="左侧编辑，右侧实时预览"
            data-testid="note-mode-split"
            onclick={() => setMode('split')}
          >
            <Icon name="columns" size={13} />
            <span>分栏</span>
          </button>
        {/if}
        <button
          type="button"
          role="radio"
          aria-checked={effectiveMode === 'preview'}
          class:active={effectiveMode === 'preview'}
          title="渲染预览（双击进入编辑）"
          data-testid="note-mode-preview"
          onclick={() => setMode('preview')}
        >
          <Icon name="eye" size={13} />
          <span>预览</span>
        </button>
      </div>

      <span
        class="save-state state-{saveState}"
        data-testid="note-save-state"
        title={saveState === 'error' ? saveError : 'Ctrl+S 立即保存'}
      >
        {saveLabel}
      </span>
      {#if saveState === 'error'}
        <button type="button" class="tool-btn" onclick={() => void save()}>重试</button>
      {/if}

      <span class="toolbar-spacer"></span>

      <button type="button" class="tool-btn icon" title="复制 Markdown" aria-label="复制 Markdown" onclick={copyMarkdown}>
        <Icon name="copy" size={14} />
      </button>
      <button type="button" class="tool-btn icon" title="导出 .md" aria-label="导出 .md" onclick={exportMarkdown}>
        <Icon name="download" size={14} />
      </button>
      <button
        type="button"
        class="tool-btn icon danger"
        title="删除笔记"
        aria-label="删除笔记"
        data-testid="note-delete"
        onclick={requestDelete}
      >
        <Icon name="trash" size={14} />
      </button>
    </div>
  </header>

  {#if saveState === 'conflict' && remote}
    <div class="conflict-banner" role="alert" data-testid="note-conflict">
      <Icon name="alert-triangle" size={14} />
      <span>此笔记已在其他窗口修改（版本 {remote.revision}）。</span>
      <button type="button" class="tool-btn" onclick={resolveLoadRemote}>载入远端版本</button>
      <button type="button" class="tool-btn" onclick={resolveOverwrite}>用我的版本覆盖</button>
      <button type="button" class="tool-btn" onclick={() => void resolveCopyMine()}>复制我的版本</button>
    </div>
  {/if}

  {#if loading}
    <div class="note-status">正在加载笔记…</div>
  {:else if loadError}
    <div class="note-status error">
      <p>加载笔记失败：{loadError}</p>
      <button type="button" class="tool-btn" onclick={() => void load()}>重试</button>
    </div>
  {:else}
    <div class="note-body mode-{effectiveMode}">
      {#if effectiveMode !== 'preview'}
        <textarea
          bind:this={textareaEl}
          class="note-editor"
          data-testid="note-editor"
          spellcheck="false"
          placeholder="用 Markdown 记录这个任务的笔记…&#10;&#10;# 标题&#10;- [ ] 待办&#10;```代码```"
          aria-label="笔记 Markdown 源码"
          bind:value={draft}
          oninput={onDraftInput}
          onkeydown={handleTextareaKeyDown}
          onblur={() => void save()}
          onscroll={handleEditorScroll}
        ></textarea>
      {/if}
      {#if effectiveMode !== 'edit'}
        <!-- svelte-ignore a11y_no_static_element_interactions -->
        <div
          bind:this={previewEl}
          class="note-preview"
          data-testid="note-preview"
          ondblclick={handlePreviewDblClick}
        >
          {#if previewText.trim()}
            <TranscriptMarkdown text={previewText} note onToggleTask={handleToggleTask} />
          {:else}
            <p class="preview-empty">
              空笔记。{effectiveMode === 'preview' ? '双击或切换到「编辑」开始记录。' : ''}
            </p>
          {/if}
        </div>
      {/if}
    </div>
  {/if}
</div>

<style>
  .note-pane {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    background: var(--surface-canvas);
  }

  .note-head {
    flex-shrink: 0;
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 12px 20px 10px;
    background: var(--surface-panel);
    border-bottom: 1px solid var(--border-strong);
    border-left: 3px solid var(--accent);
  }

  .note-title-row {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .note-glyph {
    display: inline-flex;
    color: var(--accent);
  }

  .note-title-input {
    flex: 1;
    min-width: 0;
    border: 1px solid transparent;
    background: transparent;
    color: var(--ink-primary);
    font-size: 16px;
    font-weight: 600;
    padding: 3px 6px;
    border-radius: 5px;
  }

  .note-title-input:hover {
    border-color: var(--border-hairline);
  }

  .note-title-input:focus {
    outline: none;
    border-color: var(--accent-border);
    background: var(--surface-inset);
  }

  .note-meta {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12px;
    color: var(--ink-muted);
    min-height: 18px;
  }

  .parent-link {
    display: inline-flex;
    align-items: center;
    gap: 3px;
    border: none;
    background: transparent;
    padding: 0;
    color: var(--ink-secondary);
    cursor: pointer;
    font-size: 12px;
    max-width: 100%;
  }

  .parent-link strong {
    font-weight: 500;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .parent-link:hover {
    color: var(--accent);
  }

  .orphan-tag {
    color: var(--signal-waiting);
  }

  .note-toolbar {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .toolbar-spacer {
    flex: 1;
  }

  .mode-switch {
    display: inline-flex;
    border: 1px solid var(--border-strong);
    border-radius: 6px;
    overflow: hidden;
  }

  .mode-switch button {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    border: none;
    background: transparent;
    color: var(--ink-secondary);
    font-size: 12px;
    padding: 4px 10px;
    cursor: pointer;
  }

  .mode-switch button + button {
    border-left: 1px solid var(--border-strong);
  }

  .mode-switch button:hover {
    color: var(--ink-primary);
    background: var(--surface-hover);
  }

  .mode-switch button.active {
    background: var(--accent-soft);
    color: var(--accent);
  }

  .save-state {
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .save-state.state-dirty,
  .save-state.state-saving {
    color: var(--ink-secondary);
  }

  .save-state.state-error,
  .save-state.state-conflict {
    color: var(--signal-danger);
  }

  .tool-btn {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: 5px;
    padding: 3px 9px;
    font-size: 12px;
    cursor: pointer;
  }

  .tool-btn.icon {
    padding: 4px 6px;
    border-color: transparent;
    background: transparent;
    color: var(--ink-secondary);
  }

  .tool-btn:hover {
    border-color: var(--accent-border);
    color: var(--accent);
  }

  .tool-btn.danger:hover {
    border-color: transparent;
    color: var(--signal-danger);
  }

  .conflict-banner {
    flex-shrink: 0;
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    padding: 8px 20px;
    font-size: 12.5px;
    background: var(--signal-waiting-bg);
    color: var(--ink-primary);
    border-bottom: 1px solid var(--border-strong);
  }

  .note-status {
    padding: 32px 20px;
    text-align: center;
    color: var(--ink-muted);
    font-size: 13px;
  }

  .note-status.error {
    color: var(--signal-danger);
  }

  .note-body {
    flex: 1;
    min-height: 0;
    display: flex;
  }

  .note-editor {
    flex: 1;
    min-width: 0;
    resize: none;
    border: none;
    outline: none;
    padding: 16px 20px;
    background: var(--surface-canvas);
    color: var(--ink-primary);
    font-family: var(--font-mono);
    font-size: 13.5px;
    line-height: 1.65;
    tab-size: 2;
  }

  .note-body.mode-split .note-editor {
    border-right: 1px solid var(--border-strong);
  }

  .note-preview {
    flex: 1;
    min-width: 0;
    overflow-y: auto;
    padding: 16px 24px 40px;
  }

  .note-body.mode-preview .note-preview {
    max-width: 920px;
    margin: 0 auto;
    width: 100%;
  }

  .preview-empty {
    color: var(--ink-muted);
    font-size: 13px;
  }
</style>
