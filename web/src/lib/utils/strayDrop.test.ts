import { describe, expect, it } from 'vitest';
import { NODE_DRAG_MIME } from './relationDrop';
import { guardStrayDrop, shouldBlockStrayDrop } from './strayDrop';

describe('shouldBlockStrayDrop (R2-M-09 web part)', () => {
  const div = document.createElement('div');
  const input = document.createElement('input');
  const textarea = document.createElement('textarea');

  it('blocks stray file drops everywhere', () => {
    expect(shouldBlockStrayDrop(['Files'], div)).toBe(true);
    expect(shouldBlockStrayDrop(['Files'], input)).toBe(true);
  });

  it('blocks stray link drops unless they land in a text field', () => {
    expect(shouldBlockStrayDrop(['text/uri-list', 'text/plain'], div)).toBe(true);
    expect(shouldBlockStrayDrop(['text/x-moz-url', 'text/plain'], div)).toBe(true);
    expect(shouldBlockStrayDrop(['text/uri-list'], document.body)).toBe(true);
    expect(shouldBlockStrayDrop(['text/uri-list'], null)).toBe(true);
    expect(shouldBlockStrayDrop(['text/uri-list', 'text/plain'], input)).toBe(false);
    expect(shouldBlockStrayDrop(['text/uri-list', 'text/plain'], textarea)).toBe(false);
  });

  it('leaves internal tree drags and plain text drags alone', () => {
    expect(shouldBlockStrayDrop([NODE_DRAG_MIME], div)).toBe(false);
    expect(shouldBlockStrayDrop(['text/plain'], div)).toBe(false);
    expect(shouldBlockStrayDrop([], div)).toBe(false);
    expect(shouldBlockStrayDrop(undefined, div)).toBe(false);
  });
});

describe('guardStrayDrop', () => {
  function dragEvent(type: string, types: string[], defaultPrevented = false) {
    const dataTransfer = { types, dropEffect: 'copy' } as unknown as DataTransfer;
    let prevented = defaultPrevented;
    return {
      type,
      dataTransfer,
      target: document.createElement('div'),
      get defaultPrevented() {
        return prevented;
      },
      preventDefault() {
        prevented = true;
      },
    };
  }

  it('cancels a stray file dragover and shows the no-drop cursor', () => {
    const ev = dragEvent('dragover', ['Files']);
    guardStrayDrop(ev);
    expect(ev.defaultPrevented).toBe(true);
    expect(ev.dataTransfer.dropEffect).toBe('none');
  });

  it('cancels a stray link drop', () => {
    const ev = dragEvent('drop', ['text/uri-list']);
    guardStrayDrop(ev);
    expect(ev.defaultPrevented).toBe(true);
  });

  it('leaves a drag that a handler inside the page accepted alone', () => {
    const ev = dragEvent('dragover', ['Files'], true);
    guardStrayDrop(ev);
    expect(ev.dataTransfer.dropEffect).toBe('copy');
  });

  it('leaves internal tree drags alone', () => {
    const ev = dragEvent('dragover', [NODE_DRAG_MIME]);
    guardStrayDrop(ev);
    expect(ev.defaultPrevented).toBe(false);
    expect(ev.dataTransfer.dropEffect).toBe('copy');
  });
});
