/**
 * Unsaved note edits kept in this browser when a note is left (or the page goes away) while
 * they cannot be saved: the note has a conflicting version, or the save failed. Opening the
 * note again brings them back.
 */
export interface NoteDraft {
  content: string;
  title: string;
  /** Revision the edits started from: tells whether the note changed since. */
  baseRevision: number;
}

const KEY_PREFIX = 'agentmux:note-draft:';

export function readNoteDraft(noteId: string): NoteDraft | null {
  try {
    const raw = localStorage.getItem(KEY_PREFIX + noteId);
    if (!raw) return null;
    const d = JSON.parse(raw) as Partial<NoteDraft> | null;
    if (typeof d?.content !== 'string' || typeof d.title !== 'string') return null;
    return { content: d.content, title: d.title, baseRevision: Number(d.baseRevision) || 0 };
  } catch {
    return null;
  }
}

/** Returns false when the browser refused to store it (quota, storage disabled). */
export function storeNoteDraft(noteId: string, draft: NoteDraft): boolean {
  try {
    localStorage.setItem(KEY_PREFIX + noteId, JSON.stringify(draft));
    return true;
  } catch {
    return false;
  }
}

export function clearNoteDraft(noteId: string): void {
  try {
    localStorage.removeItem(KEY_PREFIX + noteId);
  } catch {
    // ignore
  }
}
