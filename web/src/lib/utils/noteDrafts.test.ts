import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MemoryStorage } from '../testing/memoryStorage';
import {
  dropNoteDraft,
  normalizeNoteTitle,
  readNoteDraft,
  readNoteDrafts,
  sameNoteText,
  storeNoteDraft,
} from './noteDrafts';

const text = (content: string, title = 't') => ({ content, title });

describe('R4: note drafts in the browser storage', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal('localStorage', new MemoryStorage());
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('keeps one draft per editor and lists the newest first', () => {
    storeNoteDraft('nt_1', 'a', { ...text('old'), baseRevision: 1 });
    vi.advanceTimersByTime(5);
    storeNoteDraft('nt_1', 'b', { ...text('new'), baseRevision: 2 });
    storeNoteDraft('nt_10', 'a', { ...text('another note'), baseRevision: 7 });
    expect(readNoteDrafts('nt_1').map((d) => [d.content, d.baseRevision])).toEqual([
      ['new', 2],
      ['old', 1],
    ]);
    expect(readNoteDraft('nt_1')?.content).toBe('new');
    expect(readNoteDraft('nt_2')).toBeNull();
  });

  it('reads the ownerless draft of older builds and ignores broken entries', () => {
    localStorage.setItem('agentmux:note-draft:nt_1', JSON.stringify({ ...text('legacy'), baseRevision: 3 }));
    localStorage.setItem('agentmux:note-draft:nt_1:x', '{broken');
    localStorage.setItem('agentmux:note-draft:nt_1:y', JSON.stringify({ content: 1 }));
    const drafts = readNoteDrafts('nt_1');
    expect(drafts.map((d) => [d.content, d.baseRevision])).toEqual([['legacy', 3]]);
    dropNoteDraft(drafts[0]);
    expect(readNoteDrafts('nt_1')).toEqual([]);
  });

  it('does not remove a draft that was rewritten since it was read', () => {
    storeNoteDraft('nt_1', 'a', { ...text('v1'), baseRevision: 1 });
    const seen = readNoteDraft('nt_1')!;
    storeNoteDraft('nt_1', 'a', { ...text('v2'), baseRevision: 1 });
    dropNoteDraft(seen);
    expect(readNoteDraft('nt_1')?.content).toBe('v2');
  });

  it('reports a full storage and leaves the earlier draft alone', () => {
    storeNoteDraft('nt_1', 'a', { ...text('v1'), baseRevision: 1 });
    vi.spyOn(localStorage, 'setItem').mockImplementation(() => {
      throw new DOMException('full', 'QuotaExceededError');
    });
    expect(storeNoteDraft('nt_1', 'a', { ...text('v2'), baseRevision: 1 })).toBeNull();
    expect(readNoteDraft('nt_1')?.content).toBe('v1');
  });

  it('compares titles the way the server stores them', () => {
    expect(normalizeNoteTitle('  a\r\nb ')).toBe('a  b');
    expect(normalizeNoteTitle('😀'.repeat(201))).toBe('😀'.repeat(200));
    expect(sameNoteText(text('x', 'plan '), text('x', 'plan'))).toBe(true);
    expect(sameNoteText(text('x', 'plan'), text('x ', 'plan'))).toBe(false);
  });
});
