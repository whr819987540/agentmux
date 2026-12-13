import { describe, expect, it } from 'vitest';
import {
  decideReparentEnterAction,
  isImeComposingKey,
  isModalEscapeKey,
  shouldActivateRowFromKey,
  type ReparentEnterContext,
} from './modalKeys';

describe('modalKeys', () => {
  it('detects IME composition via isComposing or keyCode 229', () => {
    expect(isImeComposingKey({ isComposing: true })).toBe(true);
    expect(isImeComposingKey({ keyCode: 229 })).toBe(true);
    expect(isImeComposingKey({ isComposing: false, keyCode: 27 })).toBe(false);
    expect(isImeComposingKey({})).toBe(false);
  });

  it('R2-L-22: Escape closes a modal only outside IME composition', () => {
    expect(isModalEscapeKey({ key: 'Escape', keyCode: 27 })).toBe(true);
    expect(isModalEscapeKey({ key: 'Escape', isComposing: true })).toBe(false);
    expect(isModalEscapeKey({ key: 'Escape', keyCode: 229 })).toBe(false);
    expect(isModalEscapeKey({ key: 'Enter' })).toBe(false);
  });

  it('R2-L-19: row Enter/Space activates only when the row itself is the target', () => {
    const row = document.createElement('div');
    const button = document.createElement('button');
    row.appendChild(button);

    expect(shouldActivateRowFromKey({ key: 'Enter', target: row, currentTarget: row })).toBe(true);
    expect(shouldActivateRowFromKey({ key: ' ', target: row, currentTarget: row })).toBe(true);
    expect(shouldActivateRowFromKey({ key: 'Enter', target: button, currentTarget: row })).toBe(false);
    expect(shouldActivateRowFromKey({ key: ' ', target: button, currentTarget: row })).toBe(false);
    expect(shouldActivateRowFromKey({ key: 'a', target: row, currentTarget: row })).toBe(false);
    expect(
      shouldActivateRowFromKey({ key: 'Enter', isComposing: true, target: row, currentTarget: row }),
    ).toBe(false);
  });

  describe('R2-L-24: ReparentModal Enter', () => {
    const items = [{}, { disabledReason: 'self' }, {}];
    const ctx = (over: Partial<ReparentEnterContext> = {}): ReparentEnterContext => ({
      submitting: false,
      hasSelectedItem: false,
      navigated: false,
      activeIndex: 0,
      items,
      ...over,
    });

    it('never submits the default first candidate implicitly', () => {
      expect(decideReparentEnterAction({ key: 'Enter' }, ctx())).toEqual({ kind: 'submit-query' });
      expect(decideReparentEnterAction({ key: 'Enter' }, ctx({ items: [] }))).toEqual({
        kind: 'submit-query',
      });
    });

    it('submits a clicked item or an arrow-key highlight', () => {
      expect(decideReparentEnterAction({ key: 'Enter' }, ctx({ hasSelectedItem: true }))).toEqual({
        kind: 'submit-selected',
      });
      expect(
        decideReparentEnterAction({ key: 'Enter' }, ctx({ navigated: true, activeIndex: 2 })),
      ).toEqual({ kind: 'choose-and-submit', index: 2 });
      expect(
        decideReparentEnterAction({ key: 'Enter' }, ctx({ navigated: true, activeIndex: 1 })),
      ).toEqual({ kind: 'error', message: 'self' });
      // Stale index (list shrank): fall back to resolving the query
      expect(
        decideReparentEnterAction({ key: 'Enter' }, ctx({ navigated: true, activeIndex: 7 })),
      ).toEqual({ kind: 'submit-query' });
    });

    it('ignores IME composition and swallows key repeat or Enter while saving', () => {
      expect(decideReparentEnterAction({ key: 'Enter', isComposing: true }, ctx())).toEqual({
        kind: 'ignore',
      });
      expect(decideReparentEnterAction({ key: 'Enter', keyCode: 229 }, ctx())).toEqual({
        kind: 'ignore',
      });
      expect(
        decideReparentEnterAction({ key: 'Enter', repeat: true }, ctx({ hasSelectedItem: true })),
      ).toEqual({ kind: 'prevent' });
      expect(
        decideReparentEnterAction({ key: 'Enter' }, ctx({ hasSelectedItem: true, submitting: true })),
      ).toEqual({ kind: 'prevent' });
    });
  });
});
