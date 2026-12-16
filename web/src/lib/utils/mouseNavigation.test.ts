import { describe, expect, it, vi } from 'vitest';
import {
  MOUSE_BUTTON_BACK,
  MOUSE_BUTTON_FORWARD,
  handleBrowserNavigationKeyEvent,
  handleMouseNavigationEvent,
  resolveBrowserNavigationKeyDirection,
  resolveMouseNavigationDirection,
  type BrowserNavigationKeyEventLike,
  type MouseNavigationEventLike,
} from './mouseNavigation';

function makeMouseEvent(
  type: string,
  button: number,
  extra: Partial<Omit<MouseNavigationEventLike, 'preventDefault' | 'stopPropagation'>> = {},
) {
  return {
    type,
    button,
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    metaKey: false,
    defaultPrevented: false,
    ...extra,
    preventDefault: vi.fn(),
    stopPropagation: vi.fn(),
  };
}

function makeKeyEvent(
  overrides: Partial<Omit<BrowserNavigationKeyEventLike, 'preventDefault' | 'stopPropagation'>> = {},
) {
  return {
    type: 'keydown',
    key: 'BrowserBack',
    code: 'BrowserBack',
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    metaKey: false,
    repeat: false,
    isComposing: false,
    defaultPrevented: false,
    ...overrides,
    preventDefault: vi.fn(),
    stopPropagation: vi.fn(),
  };
}

describe('mouseNavigation', () => {
  it('resolves mouse back/forward buttons only when unmodified', () => {
    expect(resolveMouseNavigationDirection({ button: MOUSE_BUTTON_BACK })).toBe('back');
    expect(resolveMouseNavigationDirection({ button: MOUSE_BUTTON_FORWARD })).toBe('forward');
    expect(resolveMouseNavigationDirection({ button: 0 })).toBeNull();
    expect(resolveMouseNavigationDirection({ button: 1 })).toBeNull();
    expect(resolveMouseNavigationDirection({ button: 2 })).toBeNull();
    expect(resolveMouseNavigationDirection({ button: 5 })).toBeNull();

    expect(resolveMouseNavigationDirection({ button: 3, ctrlKey: true })).toBeNull();
    expect(resolveMouseNavigationDirection({ button: 3, altKey: true })).toBeNull();
    expect(resolveMouseNavigationDirection({ button: 4, shiftKey: true })).toBeNull();
    expect(resolveMouseNavigationDirection({ button: 4, metaKey: true })).toBeNull();
  });

  it('intercepts mousedown/mouseup/auxclick for buttons 3 and 4 and navigates strictly once on mouseup', () => {
    const onBack = vi.fn();
    const onForward = vi.fn();
    const handlers = { onBack, onForward };

    // Full Back button click sequence: mousedown -> mouseup -> auxclick
    const downBack = makeMouseEvent('mousedown', MOUSE_BUTTON_BACK);
    const upBack = makeMouseEvent('mouseup', MOUSE_BUTTON_BACK);
    const auxBack = makeMouseEvent('auxclick', MOUSE_BUTTON_BACK);

    expect(handleMouseNavigationEvent(downBack, handlers)).toBeNull();
    expect(downBack.preventDefault).toHaveBeenCalledTimes(1);
    expect(downBack.stopPropagation).toHaveBeenCalledTimes(1);
    expect(onBack).not.toHaveBeenCalled();

    expect(handleMouseNavigationEvent(upBack, handlers)).toBe('back');
    expect(upBack.preventDefault).toHaveBeenCalledTimes(1);
    expect(upBack.stopPropagation).toHaveBeenCalledTimes(1);
    expect(onBack).toHaveBeenCalledTimes(1);

    expect(handleMouseNavigationEvent(auxBack, handlers)).toBeNull();
    expect(auxBack.preventDefault).toHaveBeenCalledTimes(1);
    expect(auxBack.stopPropagation).toHaveBeenCalledTimes(1);
    expect(onBack).toHaveBeenCalledTimes(1);

    // Full Forward button click sequence
    const downFwd = makeMouseEvent('mousedown', MOUSE_BUTTON_FORWARD);
    const upFwd = makeMouseEvent('mouseup', MOUSE_BUTTON_FORWARD);
    const auxFwd = makeMouseEvent('auxclick', MOUSE_BUTTON_FORWARD);

    expect(handleMouseNavigationEvent(downFwd, handlers)).toBeNull();
    expect(handleMouseNavigationEvent(upFwd, handlers)).toBe('forward');
    expect(handleMouseNavigationEvent(auxFwd, handlers)).toBeNull();
    expect(onForward).toHaveBeenCalledTimes(1);
    expect(onBack).toHaveBeenCalledTimes(1);
  });

  it('leaves primary, middle, right, modified, and unrelated events untouched', () => {
    const onBack = vi.fn();
    const onForward = vi.fn();
    const handlers = { onBack, onForward };

    for (const button of [0, 1, 2]) {
      const ev = makeMouseEvent('mouseup', button);
      expect(handleMouseNavigationEvent(ev, handlers)).toBeNull();
      expect(ev.preventDefault).not.toHaveBeenCalled();
      expect(ev.stopPropagation).not.toHaveBeenCalled();
    }

    const modified = makeMouseEvent('mouseup', MOUSE_BUTTON_BACK, { ctrlKey: true });
    expect(handleMouseNavigationEvent(modified, handlers)).toBeNull();
    expect(modified.preventDefault).not.toHaveBeenCalled();

    const clickEv = makeMouseEvent('click', MOUSE_BUTTON_BACK);
    expect(handleMouseNavigationEvent(clickEv, handlers)).toBeNull();
    expect(clickEv.preventDefault).not.toHaveBeenCalled();

    const alreadyPrevented = makeMouseEvent('mouseup', MOUSE_BUTTON_BACK, {
      defaultPrevented: true,
    });
    expect(handleMouseNavigationEvent(alreadyPrevented, handlers)).toBeNull();
    expect(alreadyPrevented.preventDefault).not.toHaveBeenCalled();

    expect(onBack).not.toHaveBeenCalled();
    expect(onForward).not.toHaveBeenCalled();
  });

  it('respects auth lock and blocking modal suppression rules', () => {
    const onBack = vi.fn();
    const onForward = vi.fn();
    const handlers = { onBack, onForward };

    // Locked (AuthGate): do not intercept or preventDefault
    const lockedEv = makeMouseEvent('mouseup', MOUSE_BUTTON_BACK);
    expect(handleMouseNavigationEvent(lockedEv, handlers, { locked: true })).toBeNull();
    expect(lockedEv.preventDefault).not.toHaveBeenCalled();
    expect(onBack).not.toHaveBeenCalled();

    // Blocking modal open: still prevent browser navigation, but do not switch sessions
    const modalEv = makeMouseEvent('mouseup', MOUSE_BUTTON_FORWARD);
    expect(handleMouseNavigationEvent(modalEv, handlers, { disabled: true })).toBeNull();
    expect(modalEv.preventDefault).toHaveBeenCalledTimes(1);
    expect(modalEv.stopPropagation).toHaveBeenCalledTimes(1);
    expect(onForward).not.toHaveBeenCalled();
  });

  it('handles BrowserBack and BrowserForward hardware/driver key events', () => {
    const onBack = vi.fn();
    const onForward = vi.fn();
    const handlers = { onBack, onForward };

    expect(resolveBrowserNavigationKeyDirection({ key: 'BrowserBack' })).toBe('back');
    expect(resolveBrowserNavigationKeyDirection({ key: 'Unidentified', code: 'BrowserForward' })).toBe(
      'forward',
    );
    expect(resolveBrowserNavigationKeyDirection({ key: 'BrowserBack', isComposing: true })).toBeNull();
    expect(resolveBrowserNavigationKeyDirection({ key: 'BrowserBack', altKey: true })).toBeNull();
    expect(resolveBrowserNavigationKeyDirection({ key: 'ArrowLeft' })).toBeNull();

    const backKey = makeKeyEvent({ key: 'BrowserBack', code: 'BrowserBack' });
    expect(handleBrowserNavigationKeyEvent(backKey, handlers)).toBe('back');
    expect(backKey.preventDefault).toHaveBeenCalledTimes(1);
    expect(backKey.stopPropagation).toHaveBeenCalledTimes(1);
    expect(onBack).toHaveBeenCalledTimes(1);

    const fwdKey = makeKeyEvent({ key: 'BrowserForward', code: 'BrowserForward' });
    expect(handleBrowserNavigationKeyEvent(fwdKey, handlers)).toBe('forward');
    expect(fwdKey.preventDefault).toHaveBeenCalledTimes(1);
    expect(onForward).toHaveBeenCalledTimes(1);

    // Key repeat suppresses browser default without double-navigating
    const repeatKey = makeKeyEvent({ key: 'BrowserBack', repeat: true });
    expect(handleBrowserNavigationKeyEvent(repeatKey, handlers)).toBeNull();
    expect(repeatKey.preventDefault).toHaveBeenCalledTimes(1);
    expect(onBack).toHaveBeenCalledTimes(1);

    // Blocking modal suppresses browser default without navigating behind modal
    const modalKey = makeKeyEvent({ key: 'BrowserForward' });
    expect(handleBrowserNavigationKeyEvent(modalKey, handlers, { disabled: true })).toBeNull();
    expect(modalKey.preventDefault).toHaveBeenCalledTimes(1);
    expect(onForward).toHaveBeenCalledTimes(1);

    // Locked leaves the event untouched
    const lockedKey = makeKeyEvent({ key: 'BrowserBack' });
    expect(handleBrowserNavigationKeyEvent(lockedKey, handlers, { locked: true })).toBeNull();
    expect(lockedKey.preventDefault).not.toHaveBeenCalled();
  });
});
