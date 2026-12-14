import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { installMatchMedia } from '../testing/matchMedia';
import { installMemoryStorage } from '../testing/memoryStorage';
import { LONG_PRESS_MS, longPress } from './longPress';
import {
  NARROW_LAYOUT_QUERY,
  TOUCH_INPUT_QUERY,
  readLayoutMedia,
  topbarCompactLevel,
  watchLayoutMedia,
} from './responsiveLayout';
import {
  SIDEBAR_COLLAPSED_STORAGE_KEY,
  SIDEBAR_WIDTH_STORAGE_KEY,
  readStoredSidebarCollapsed,
  readStoredSidebarWidth,
  writeStoredSidebarCollapsed,
  writeStoredSidebarWidth,
} from './sidebarMemory';
import { KEY_BAR_BUTTONS, keyBarSequence } from './terminalKeyBar';
import { applyViewportFit, computeViewportFit, installViewportFit } from './viewportFit';

/** jsdom has no PointerEvent: a MouseEvent of that type with the pointer fields. */
export function pointer(
  type: string,
  init: { pointerType?: string; pointerId?: number; x?: number; y?: number; isPrimary?: boolean } = {},
): MouseEvent {
  const ev = new MouseEvent(type, {
    bubbles: true,
    cancelable: true,
    clientX: init.x ?? 0,
    clientY: init.y ?? 0,
  });
  Object.defineProperty(ev, 'pointerType', { value: init.pointerType ?? 'touch' });
  Object.defineProperty(ev, 'pointerId', { value: init.pointerId ?? 1 });
  Object.defineProperty(ev, 'isPrimary', { value: init.isPrimary ?? true });
  return ev;
}

describe('Round 3 Batch G (R3-M-12): layout media queries', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('reads narrow / touch, follows their changes, and stops listening', () => {
    const media = installMatchMedia(vi.stubGlobal, { narrow: true, touch: true });
    expect(readLayoutMedia()).toEqual({ narrow: true, touch: true });

    const seen: Array<{ narrow: boolean; touch: boolean }> = [];
    const stop = watchLayoutMedia((m) => seen.push(m));
    expect(seen).toEqual([{ narrow: true, touch: true }]);

    media.set({ narrow: false });
    expect(seen.at(-1)).toEqual({ narrow: false, touch: true });

    stop();
    const watched = media.lists.filter((l) => l.media === NARROW_LAYOUT_QUERY || l.media === TOUCH_INPUT_QUERY);
    expect(watched.every((l) => l.listenerCount === 0)).toBe(true);
    media.set({ touch: false });
    expect(seen).toHaveLength(2);
  });

  it('without matchMedia (old WebView, tests) it is a wide mouse screen', () => {
    vi.stubGlobal('matchMedia', undefined);
    expect(readLayoutMedia()).toEqual({ narrow: false, touch: false });
    const seen: unknown[] = [];
    watchLayoutMedia((m) => seen.push(m))();
    expect(seen).toEqual([{ narrow: false, touch: false }]);
  });

  it('falls back to addListener (Safari < 14)', () => {
    const listeners: Array<() => void> = [];
    let narrow = false;
    vi.stubGlobal('matchMedia', (q: string) => ({
      get matches() {
        return q === NARROW_LAYOUT_QUERY ? narrow : false;
      },
      addListener: (cb: () => void) => listeners.push(cb),
      removeListener: (cb: () => void) => listeners.splice(listeners.indexOf(cb), 1),
    }));
    const seen: boolean[] = [];
    const stop = watchLayoutMedia((m) => seen.push(m.narrow));
    narrow = true;
    listeners.forEach((cb) => cb());
    expect(seen).toEqual([false, true, true]);
    stop();
    expect(listeners).toHaveLength(0);
  });

  it('top bar folding levels: desktop width in full, tools folded below 900 px (more with status pills), phone below 600 px', () => {
    expect(topbarCompactLevel(0)).toBe(0); // not measured yet
    expect(topbarCompactLevel(908)).toBe(0); // 1280 px window, 320 px sidebar
    expect(topbarCompactLevel(1548)).toBe(0);
    expect(topbarCompactLevel(899)).toBe(1);
    expect(topbarCompactLevel(652)).toBe(1); // 1024 px window with the sidebar
    expect(topbarCompactLevel(908, 1)).toBe(1); // e.g. an update pill on top of everything
    expect(topbarCompactLevel(1120, 2)).toBe(0);
    expect(topbarCompactLevel(1119, 2)).toBe(1);
    expect(topbarCompactLevel(599)).toBe(2);
    expect(topbarCompactLevel(390, 3)).toBe(2);
  });
});

describe('Round 3 Batch G (R3-M-12): sidebar width and fold are remembered', () => {
  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('round-trips, clamps to the resize limits and ignores garbage', () => {
    expect(readStoredSidebarWidth()).toBe(320);
    writeStoredSidebarWidth(401.6);
    expect(localStorage.getItem(SIDEBAR_WIDTH_STORAGE_KEY)).toBe('402');
    expect(readStoredSidebarWidth()).toBe(402);
    writeStoredSidebarWidth(320);
    expect(localStorage.getItem(SIDEBAR_WIDTH_STORAGE_KEY)).toBeNull();
    localStorage.setItem(SIDEBAR_WIDTH_STORAGE_KEY, '9000');
    expect(readStoredSidebarWidth()).toBe(520);
    localStorage.setItem(SIDEBAR_WIDTH_STORAGE_KEY, 'wide');
    expect(readStoredSidebarWidth()).toBe(320);

    expect(readStoredSidebarCollapsed()).toBe(false);
    writeStoredSidebarCollapsed(true);
    expect(localStorage.getItem(SIDEBAR_COLLAPSED_STORAGE_KEY)).toBe('1');
    expect(readStoredSidebarCollapsed()).toBe(true);
    writeStoredSidebarCollapsed(false);
    expect(localStorage.getItem(SIDEBAR_COLLAPSED_STORAGE_KEY)).toBeNull();
  });
});

describe('Round 3 Batch G (R3-M-12): soft keyboard viewport fit', () => {
  it('pins the page only while a keyboard hides part of it, never when zoomed', () => {
    expect(computeViewportFit({ height: 844, offsetTop: 0, scale: 1 }, 844)).toBeNull();
    expect(computeViewportFit({ height: 799.5, offsetTop: 0, scale: 1 }, 800)).toBeNull(); // zoomed desktop
    expect(computeViewportFit({ height: 508, offsetTop: 0, scale: 1 }, 844)).toEqual({ height: 508, top: 0 });
    expect(computeViewportFit({ height: 508.4, offsetTop: 120.6, scale: 1 }, 844)).toEqual({ height: 508, top: 121 });
    expect(computeViewportFit({ height: 400, offsetTop: 30, scale: 2 }, 844)).toBeNull(); // pinch zoom
    expect(computeViewportFit(null, 844)).toBeNull();
  });

  it('follows visualViewport, sets the variables and the class, and undoes them', () => {
    const root = document.createElement('html');
    const listeners: Record<string, () => void> = {};
    const vv = {
      height: 844,
      offsetTop: 0,
      scale: 1,
      addEventListener: (t: 'resize' | 'scroll', cb: () => void) => (listeners[t] = cb),
      removeEventListener: (t: 'resize' | 'scroll') => delete listeners[t],
    };
    const stop = installViewportFit({ innerHeight: 844, visualViewport: vv }, root);
    expect(root.classList.contains('vv-fit')).toBe(false);

    vv.height = 500;
    vv.offsetTop = 40;
    listeners.resize();
    expect(root.classList.contains('vv-fit')).toBe(true);
    expect(root.style.getPropertyValue('--vv-height')).toBe('500px');
    expect(root.style.getPropertyValue('--vv-top')).toBe('40px');

    vv.height = 844;
    vv.offsetTop = 0;
    listeners.scroll();
    expect(root.classList.contains('vv-fit')).toBe(false);
    expect(root.style.getPropertyValue('--vv-height')).toBe('');

    applyViewportFit(root, { height: 300, top: 0 });
    stop();
    expect(root.classList.contains('vv-fit')).toBe(false);
    expect(Object.keys(listeners)).toEqual([]);
  });

  it('does nothing without visualViewport', () => {
    const root = document.createElement('html');
    installViewportFit({ innerHeight: 800 }, root)();
    expect(root.className).toBe('');
  });
});

describe('Round 3 Batch G (R3-M-12): key bar sequences', () => {
  it('sends what xterm.js sends for the key, arrows per the cursor keys mode', () => {
    expect(KEY_BAR_BUTTONS.map((k) => k.id)).toEqual(['esc', 'tab', 'up', 'down', 'ctrl-c', 'enter']);
    expect(KEY_BAR_BUTTONS.map((k) => keyBarSequence(k.id))).toEqual(['\x1b', '\t', '\x1b[A', '\x1b[B', '\x03', '\r']);
    expect(keyBarSequence('up', true)).toBe('\x1bOA');
    expect(keyBarSequence('down', true)).toBe('\x1bOB');
  });
});

describe('Round 3 Batch G (R3-M-12): long press', () => {
  let el: HTMLDivElement;
  let child: HTMLButtonElement;
  let onLongPress: ReturnType<typeof vi.fn>;
  let action: ReturnType<typeof longPress>;
  let clicks: number;

  beforeEach(() => {
    vi.useFakeTimers();
    el = document.createElement('div');
    child = document.createElement('button');
    el.appendChild(child);
    document.body.appendChild(el);
    onLongPress = vi.fn();
    clicks = 0;
    el.addEventListener('click', () => (clicks += 1));
    action = longPress(el, { onLongPress });
  });

  afterEach(() => {
    action.destroy();
    el.remove();
    vi.useRealTimers();
  });

  it('a held touch fires once at its point; the click that ends it and the touchend are swallowed', () => {
    child.dispatchEvent(pointer('pointerdown', { x: 40, y: 50 }));
    vi.advanceTimersByTime(LONG_PRESS_MS - 1);
    expect(onLongPress).not.toHaveBeenCalled();
    child.dispatchEvent(pointer('pointermove', { x: 44, y: 53 })); // within the tolerance
    vi.advanceTimersByTime(1);
    expect(onLongPress).toHaveBeenCalledWith(40, 50);

    child.dispatchEvent(pointer('pointerup', { x: 44, y: 53 }));
    const touchEnd = new Event('touchend', { bubbles: true, cancelable: true });
    child.dispatchEvent(touchEnd);
    expect(touchEnd.defaultPrevented).toBe(true);
    const click = new MouseEvent('click', { bubbles: true, cancelable: true });
    child.dispatchEvent(click);
    expect(click.defaultPrevented).toBe(true);
    expect(clicks).toBe(0);

    // The next tap is an ordinary click again.
    child.dispatchEvent(pointer('pointerdown'));
    child.dispatchEvent(pointer('pointerup'));
    child.dispatchEvent(new MouseEvent('click', { bubbles: true }));
    expect(clicks).toBe(1);
    expect(onLongPress).toHaveBeenCalledTimes(1);
  });

  it('a scroll, a lifted finger, a mouse or a disabled action do not count', () => {
    child.dispatchEvent(pointer('pointerdown', { x: 0, y: 0 }));
    child.dispatchEvent(pointer('pointermove', { x: 0, y: 30 }));
    vi.advanceTimersByTime(LONG_PRESS_MS * 2);
    child.dispatchEvent(pointer('pointerdown'));
    child.dispatchEvent(pointer('pointerup'));
    vi.advanceTimersByTime(LONG_PRESS_MS * 2);
    child.dispatchEvent(pointer('pointerdown', { pointerType: 'mouse' }));
    vi.advanceTimersByTime(LONG_PRESS_MS * 2);
    child.dispatchEvent(pointer('pointerdown'));
    child.dispatchEvent(pointer('pointercancel'));
    vi.advanceTimersByTime(LONG_PRESS_MS * 2);
    action.update({ onLongPress, enabled: false });
    child.dispatchEvent(pointer('pointerdown'));
    vi.advanceTimersByTime(LONG_PRESS_MS * 2);
    expect(onLongPress).not.toHaveBeenCalled();
  });

  it("Android's native long-press contextmenu opens it once, at the menu event's point", () => {
    child.dispatchEvent(pointer('pointerdown', { x: 10, y: 10 }));
    vi.advanceTimersByTime(300);
    const ctx = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 12, clientY: 11 });
    child.dispatchEvent(ctx);
    expect(ctx.defaultPrevented).toBe(true);
    vi.advanceTimersByTime(LONG_PRESS_MS);
    expect(onLongPress).toHaveBeenCalledTimes(1);
    expect(onLongPress).toHaveBeenCalledWith(12, 11);
  });

  it('a press inside an open menu is a tap on a menu item', () => {
    const menu = document.createElement('div');
    menu.setAttribute('role', 'menu');
    const item = document.createElement('button');
    menu.appendChild(item);
    el.appendChild(menu);
    item.dispatchEvent(pointer('pointerdown'));
    vi.advanceTimersByTime(LONG_PRESS_MS * 2);
    expect(onLongPress).not.toHaveBeenCalled();
  });
});
