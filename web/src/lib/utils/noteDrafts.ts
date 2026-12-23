/**
 * Unsaved note edits kept in this browser while the server does not have them: the note has a
 * conflicting version, the save failed, or the page goes away before the save is confirmed.
 * Opening the note again brings them back.
 *
 * R4-webui-03: every editor writes its own entry, so two tabs with the same note never overwrite
 * each other's edits, and an entry is only removed by an editor that knows its exact content.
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
  key: string;
  /** The stored value: the entry is only removed while it still is this one. */
  raw: string;
  savedAt: number;
}

const KEY_PREFIX = 'agentmux:note-draft:';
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
      key,
      raw,
    };
  } catch {
    return null;
  }
}

/** Every draft of the note, newest first. Builds before R4 wrote a single one, without an owner. */
export function readNoteDrafts(noteId: string): StoredNoteDraft[] {
  const own = KEY_PREFIX + noteId;
  const keys: string[] = [];
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i);
      if (key === own || key?.startsWith(`${own}:`)) keys.push(key);
    }
  } catch {
    return [];
  }
  return keys
    .map(readEntry)
    .filter((d): d is StoredNoteDraft => d !== null)
    .sort((a, b) => b.savedAt - a.savedAt);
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
    return { ...draft, savedAt, key, raw };
  } catch {
    return null;
  }
}

/** Removes a draft, unless its editor wrote something else there meanwhile. */
export function dropNoteDraft(draft: StoredNoteDraft): void {
  try {
    if (localStorage.getItem(draft.key) === draft.raw) localStorage.removeItem(draft.key);
  } catch {
    // ignore
  }
}
