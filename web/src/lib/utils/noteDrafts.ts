/**
 * Unsaved note edits kept in this browser while the server does not have them: the note has a
 * conflicting version, the save failed, or the page goes away before the save is confirmed.
 * Opening the note again brings them back.
 *
 * R4-webui-03: every editor writes its own entry, so two tabs with the same note never overwrite
 * each other's edits, and an entry is only removed by an editor that knows its exact content.
 *
 * R4F-19: drafts of a deleted note are kept for a while (see expireNoteDrafts).
 */
export interface NoteText {
  content: string;
  title: string;
}

export interface NoteDraft extends NoteText {
  /** Revision the edits started from: tells whether the note changed since. */
  baseRevision: number;
  /**
   * What the last save sent when its outcome was not known yet. A note holding exactly this
   * text was changed by that save, not by somebody else.
   */
  sent?: NoteText;
}

/** A draft as found in (or written to) the browser's storage. */
export interface StoredNoteDraft extends NoteDraft {
  noteId: string;
  key: string;
  /** The stored value: the entry is only removed while it still is this one. */
  raw: string;
  savedAt: number;
}

const KEY_PREFIX = 'agentmux:note-draft:';
/** R4F-19: when each note with drafts was first found missing (`{ noteId: ms }`). */
const MISSING_KEY = 'agentmux:note-drafts-missing';
/** R4F-19: how long a note must have been missing before its drafts are removed. */
export const NOTE_DRAFT_RETENTION_MS = 30 * 24 * 60 * 60 * 1000;
/** The server cuts titles to this many characters (store.MaxNoteTitleRunes). */
const MAX_TITLE_CHARS = 200;

/** A title the way the server stores it (store.NormalizeNoteTitle). */
export function normalizeNoteTitle(title: string): string {
  const trimmed = title.replace(/[\r\n]/g, ' ').trim();
  const chars = Array.from(trimmed);
  return chars.length <= MAX_TITLE_CHARS ? trimmed : chars.slice(0, MAX_TITLE_CHARS).join('').trim();
}

/** Whether both hold the same text once stored (the server trims titles). */
export function sameNoteText(a: NoteText, b: NoteText): boolean {
  return a.content === b.content && normalizeNoteTitle(a.title) === normalizeNoteTitle(b.title);
}

function parseText(value: unknown): NoteText | null {
  const t = value as Partial<NoteText> | null | undefined;
  if (typeof t?.content !== 'string' || typeof t.title !== 'string') return null;
  return { content: t.content, title: t.title };
}

function readEntry(key: string): StoredNoteDraft | null {
  try {
    const raw = localStorage.getItem(key);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as (Partial<StoredNoteDraft> & NoteText) | null;
    const text = parseText(parsed);
    if (!text) return null;
    return {
      ...text,
      baseRevision: Number(parsed?.baseRevision) || 0,
      sent: parseText(parsed?.sent) ?? undefined,
      savedAt: Number(parsed?.savedAt) || 0,
      noteId: noteIdOf(key),
      key,
      raw,
    };
  } catch {
    return null;
  }
}

/** `<prefix><note id>:<owner>`. Builds before R4 wrote a single draft, without an owner. */
function noteIdOf(key: string): string {
  return key.slice(KEY_PREFIX.length).split(':', 1)[0];
}

function readEntries(matches: (key: string) => boolean): StoredNoteDraft[] {
  const keys: string[] = [];
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i);
      if (key?.startsWith(KEY_PREFIX) && matches(key)) keys.push(key);
    }
  } catch {
    return [];
  }
  return keys
    .map(readEntry)
    .filter((d): d is StoredNoteDraft => d !== null)
    .sort((a, b) => b.savedAt - a.savedAt);
}

/** Every draft of the note, newest first. */
export function readNoteDrafts(noteId: string): StoredNoteDraft[] {
  return readEntries((key) => noteIdOf(key) === noteId);
}

/** The drafts of all notes, newest first. */
export function readAllNoteDrafts(): StoredNoteDraft[] {
  return readEntries(() => true);
}

export function readNoteDraft(noteId: string): StoredNoteDraft | null {
  return readNoteDrafts(noteId)[0] ?? null;
}

/**
 * Writes `owner`'s draft of the note (one per owner). Returns null when the browser refused to
 * store it (quota, storage disabled).
 */
export function storeNoteDraft(
  noteId: string,
  owner: string,
  draft: NoteDraft,
): StoredNoteDraft | null {
  const key = `${KEY_PREFIX}${noteId}:${owner}`;
  const savedAt = Date.now();
  const raw = JSON.stringify({ ...draft, savedAt });
  try {
    localStorage.setItem(key, raw);
  } catch {
    return null;
  }
  announceChange();
  return { ...draft, savedAt, noteId, key, raw };
}

/** Removes a draft, unless its editor wrote something else there meanwhile. */
export function dropNoteDraft(draft: StoredNoteDraft): void {
  try {
    if (localStorage.getItem(draft.key) !== draft.raw) return;
    localStorage.removeItem(draft.key);
  } catch {
    return;
  }
  announceChange();
}

const watchers = new Set<() => void>();

function announceChange(): void {
  for (const onChange of watchers) onChange();
}

/** Calls `onChange` when a draft is written or removed, by this page or another tab. */
export function watchNoteDrafts(onChange: () => void): () => void {
  const onStorage = (e: StorageEvent) => {
    if (e.key === null || e.key.startsWith(KEY_PREFIX)) onChange();
  };
  watchers.add(onChange);
  window.addEventListener?.('storage', onStorage);
  return () => {
    watchers.delete(onChange);
    window.removeEventListener?.('storage', onStorage);
  };
}

/** R4F-19: the note was deleted from this page: its editors' drafts (`<page>.<n>`) go with it. */
export function dropPageNoteDrafts(noteId: string, page: string): void {
  for (const draft of readNoteDrafts(noteId)) {
    if (draft.key.startsWith(`${KEY_PREFIX}${noteId}:${page}.`)) dropNoteDraft(draft);
  }
}

function readMissing(): Record<string, number> {
  try {
    const parsed: unknown = JSON.parse(localStorage.getItem(MISSING_KEY) ?? '{}');
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, number>) : {};
  } catch {
    return {};
  }
}

/**
 * R4F-19: removes drafts nothing can bring back: their note has been missing for the whole
 * retention period. The time counts from when it was first found missing, not from the last
 * edit: this address may serve another data directory for a while, and then the first one
 * again. `noteIds` must be the server's complete list.
 */
export function expireNoteDrafts(noteIds: ReadonlySet<string>, now = Date.now()): void {
  const orphaned = readAllNoteDrafts().filter((d) => !noteIds.has(d.noteId));
  const before = readMissing();
  const missing: Record<string, number> = {};
  for (const draft of orphaned) {
    const since = Math.min(Number(before[draft.noteId]) || now, now);
    if (now - Math.max(since, draft.savedAt) >= NOTE_DRAFT_RETENTION_MS) dropNoteDraft(draft);
    else missing[draft.noteId] = since;
  }
  try {
    const next = JSON.stringify(missing);
    if (next === JSON.stringify(before)) return;
    if (next === '{}') localStorage.removeItem(MISSING_KEY);
    else localStorage.setItem(MISSING_KEY, next);
  } catch {
    // storage full: the period starts later
  }
}
