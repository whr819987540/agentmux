/**
 * R3-M-12: what the page knows about the screen it runs on.
 *
 * - Narrow layout: phones (< 768 px) and touch tablets in portrait (< 1024 px without hover).
 *   The rail and the sidebar become a drawer over the terminal instead of taking 372 px of a
 *   390 px screen (the terminal was 2 columns wide), and a touch tablet in portrait no longer
 *   resizes the terminal (and the tmux window) every time the sidebar opens.
 * - Touch input: the primary pointer cannot hover (`hover: none`). Row actions are always
 *   offered, long-press replaces right-click, and a key bar sends the keys a soft keyboard
 *   lacks. A desktop with a touch screen keeps its mouse behaviour (its primary pointer hovers).
 */

export const NARROW_LAYOUT_QUERY = '(max-width: 767px), (hover: none) and (max-width: 1023px)';
export const TOUCH_INPUT_QUERY = '(hover: none)';

export interface LayoutMedia {
  narrow: boolean;
  touch: boolean;
}

type MediaQueryListLike = Pick<MediaQueryList, 'matches'> & {
  addEventListener?: MediaQueryList['addEventListener'];
  removeEventListener?: MediaQueryList['removeEventListener'];
  addListener?: (cb: () => void) => void;
  removeListener?: (cb: () => void) => void;
};

function queryList(win: Pick<Window, 'matchMedia'> | undefined, query: string): MediaQueryListLike | null {
  try {
    return typeof win?.matchMedia === 'function' ? win.matchMedia(query) : null;
  } catch {
    return null;
  }
}

/** The current state, without listening (no `matchMedia`: a wide mouse screen). */
export function readLayoutMedia(win: Pick<Window, 'matchMedia'> | undefined = globalThis.window): LayoutMedia {
  return {
    narrow: queryList(win, NARROW_LAYOUT_QUERY)?.matches ?? false,
    touch: queryList(win, TOUCH_INPUT_QUERY)?.matches ?? false,
  };
}

/**
 * Calls `onChange` now and whenever either query flips (rotation, window resize, a mouse
 * plugged into a tablet). Returns the function that stops listening.
 */
export function watchLayoutMedia(
  onChange: (media: LayoutMedia) => void,
  win: Pick<Window, 'matchMedia'> | undefined = globalThis.window,
): () => void {
  const lists = [queryList(win, NARROW_LAYOUT_QUERY), queryList(win, TOUCH_INPUT_QUERY)];
  const emit = () => onChange(readLayoutMedia(win));
  const stops: Array<() => void> = [];
  for (const list of lists) {
    if (!list) continue;
    if (typeof list.addEventListener === 'function') {
      list.addEventListener('change', emit);
      stops.push(() => list.removeEventListener?.('change', emit));
    } else if (typeof list.addListener === 'function') {
      // Safari < 14
      list.addListener(emit);
      stops.push(() => list.removeListener?.(emit));
    }
  }
  emit();
  return () => {
    for (const stop of stops) stop();
  };
}

/**
 * How much the top bar folds into its ⋯ menu, from its own width (so the sidebar's width
 * counts, not just the window's):
 * - 0: everything inline, as on a desktop (a 1280 px window with the default 320 px sidebar
 *   leaves 908 px). Every status pill shown (desktop channel, event stream, update) needs
 *   about 110 px more before the bar falls back to 1.
 * - 1: the secondary tools (shortcuts, font size, AgentsView, clear / mark unread, collapse,
 *   kill) and the session chips move into the ⋯ menu; statuses and the attention counter stay.
 * - 2 (phone): history back / forward also move into the menu, only the current crumb is
 *   shown, and the counters shrink to numbers.
 * An unmeasured bar (width 0) is shown in full.
 */
export const TOPBAR_FULL_MIN_WIDTH = 900;
export const TOPBAR_PILL_EXTRA_WIDTH = 110;
export const TOPBAR_PHONE_MAX_WIDTH = 600;

export function topbarCompactLevel(width: number, statusPills = 0): 0 | 1 | 2 {
  if (!(width > 0)) return 0;
  if (width < TOPBAR_PHONE_MAX_WIDTH) return 2;
  if (width < TOPBAR_FULL_MIN_WIDTH + TOPBAR_PILL_EXTRA_WIDTH * Math.max(0, statusPills)) return 1;
  return 0;
}
