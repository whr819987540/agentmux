import { describe, expect, it } from 'vitest';
import { NODE_DRAG_MIME } from './relationDrop';
import { shouldBlockStrayDrop } from './strayDrop';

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
