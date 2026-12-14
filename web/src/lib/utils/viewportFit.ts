/**
 * R3-M-12: keeps the page inside the part of the screen the soft keyboard leaves visible.
 *
 * Android Chrome shrinks the layout viewport itself (`interactive-widget=resizes-content` in
 * index.html), so `height: 100%` follows the keyboard. iOS Safari does not: the keyboard
 * covers the bottom of the page (the terminal's prompt and the key bar) and only the visual
 * viewport shrinks. While that is the case, `#app` is pinned to the visual viewport
 * (`html.vv-fit`, see app.css); the terminal then re-fits its rows above the keyboard.
 *
 * Nothing happens on a desktop (the visual viewport is the layout viewport) or while the page
 * is pinch-zoomed (resizing the layout under the user's fingers would fight the zoom).
 */

export interface VisualViewportLike {
  height: number;
  offsetTop: number;
  scale: number;
  addEventListener?: (type: 'resize' | 'scroll', cb: () => void) => void;
  removeEventListener?: (type: 'resize' | 'scroll', cb: () => void) => void;
}

export interface ViewportFit {
  height: number;
  top: number;
}

export const KEYBOARD_MIN_HEIGHT = 40;

/** The box `#app` must occupy, or null when the page fills the window as usual. */
export function computeViewportFit(
  vv: Pick<VisualViewportLike, 'height' | 'offsetTop' | 'scale'> | null | undefined,
  layoutHeight: number,
): ViewportFit | null {
  if (!vv || !(vv.height > 0) || !(layoutHeight > 0)) return null;
  if (Math.abs((vv.scale || 1) - 1) > 0.01) return null;
  // A soft keyboard hides hundreds of pixels; a sub-pixel or scrollbar-sized difference (a
  // zoomed desktop browser) is not one.
  const hidden = layoutHeight - vv.height;
  if (hidden < KEYBOARD_MIN_HEIGHT && vv.offsetTop < 1) return null;
  return { height: Math.round(vv.height), top: Math.max(0, Math.round(vv.offsetTop)) };
}

export const VIEWPORT_FIT_CLASS = 'vv-fit';

export function applyViewportFit(root: HTMLElement, fit: ViewportFit | null): void {
  if (!fit) {
    root.classList.remove(VIEWPORT_FIT_CLASS);
    root.style.removeProperty('--vv-height');
    root.style.removeProperty('--vv-top');
    return;
  }
  root.style.setProperty('--vv-height', `${fit.height}px`);
  root.style.setProperty('--vv-top', `${fit.top}px`);
  root.classList.add(VIEWPORT_FIT_CLASS);
}

/** Follows `window.visualViewport`; returns the function that stops (and undoes the pin). */
export function installViewportFit(
  win: (Pick<Window, 'innerHeight'> & { visualViewport?: VisualViewportLike | null }) | undefined =
    globalThis.window,
  root: HTMLElement | undefined = globalThis.document?.documentElement,
): () => void {
  const vv = win?.visualViewport;
  if (!win || !root || !vv || typeof vv.addEventListener !== 'function') return () => {};
  // iOS keeps the layout viewport (and usually innerHeight) when the keyboard opens; take
  // whichever still reports the full height.
  const update = () =>
    applyViewportFit(root, computeViewportFit(vv, Math.max(win.innerHeight || 0, root.clientHeight || 0)));
  vv.addEventListener('resize', update);
  vv.addEventListener('scroll', update);
  update();
  return () => {
    vv.removeEventListener?.('resize', update);
    vv.removeEventListener?.('scroll', update);
    applyViewportFit(root, null);
  };
}
