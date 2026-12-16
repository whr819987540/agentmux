/**
 * Mouse Back / Forward side buttons (X1 / X2: DOM button 3 / 4) and dedicated
 * BrowserBack / BrowserForward navigation keys switch sessions along the live
 * terminal visit history (`nav_back` / `nav_forward`).
 *
 * Attached on `window` in the capture phase so:
 * - xterm.js (which stops propagation on mouse events whenever tmux/TUI mouse
 *   tracking is enabled) never swallows side-button clicks or forwards bogus
 *   mouse reports into the PTY;
 * - calling `preventDefault()` on `mouseup` marks the event consumed in Blink
 *   (Chrome / Edge / Windows WebView2) and Firefox so browser history navigation
 *   does not leave the cockpit.
 */

export const MOUSE_BUTTON_BACK = 3;
export const MOUSE_BUTTON_FORWARD = 4;

export type HistoryNavigationDirection = 'back' | 'forward';

export interface MouseNavigationHandlers {
  onBack: () => void;
  onForward: () => void;
}

export interface MouseNavigationOptions {
  /** True while AuthGate locks the cockpit (leave browser events untouched). */
  locked?: boolean;
  /**
   * True while a blocking modal is open: still suppress browser history navigation
   * so an accidental side-button press does not leave the app, without switching
   * terminals behind the modal.
   */
  disabled?: boolean;
}

export interface MouseNavigationEventLike {
  type: string;
  button: number;
  ctrlKey?: boolean;
  altKey?: boolean;
  shiftKey?: boolean;
  metaKey?: boolean;
  defaultPrevented?: boolean;
  preventDefault(): void;
  stopPropagation?(): void;
}

export interface BrowserNavigationKeyEventLike {
  type?: string;
  key?: string;
  code?: string;
  ctrlKey?: boolean;
  altKey?: boolean;
  shiftKey?: boolean;
  metaKey?: boolean;
  repeat?: boolean;
  isComposing?: boolean;
  defaultPrevented?: boolean;
  preventDefault(): void;
  stopPropagation?(): void;
}

const INTERCEPTED_MOUSE_TYPES = new Set(['mousedown', 'mouseup', 'auxclick']);

function hasModifier(ev: {
  ctrlKey?: boolean;
  altKey?: boolean;
  shiftKey?: boolean;
  metaKey?: boolean;
}): boolean {
  return Boolean(ev.ctrlKey || ev.altKey || ev.shiftKey || ev.metaKey);
}

export function resolveMouseNavigationDirection(
  ev: Pick<MouseNavigationEventLike, 'button' | 'ctrlKey' | 'altKey' | 'shiftKey' | 'metaKey'>,
): HistoryNavigationDirection | null {
  if (hasModifier(ev)) return null;
  if (ev.button === MOUSE_BUTTON_BACK) return 'back';
  if (ev.button === MOUSE_BUTTON_FORWARD) return 'forward';
  return null;
}

export function resolveBrowserNavigationKeyDirection(
  ev: Pick<
    BrowserNavigationKeyEventLike,
    'key' | 'code' | 'ctrlKey' | 'altKey' | 'shiftKey' | 'metaKey' | 'isComposing'
  >,
): HistoryNavigationDirection | null {
  if (ev.isComposing || hasModifier(ev)) return null;
  if (ev.key === 'BrowserBack' || ev.code === 'BrowserBack') return 'back';
  if (ev.key === 'BrowserForward' || ev.code === 'BrowserForward') return 'forward';
  return null;
}

/**
 * Intercepts mouse Back (button 3) and Forward (button 4) events.
 * Suppresses default & propagation on mousedown/mouseup/auxclick and dispatches
 * the session switch on mouseup (matching browser/WebView2 navigation timing).
 */
export function handleMouseNavigationEvent(
  ev: MouseNavigationEventLike,
  handlers: MouseNavigationHandlers,
  options?: MouseNavigationOptions,
): HistoryNavigationDirection | null {
  if (options?.locked || ev.defaultPrevented) return null;
  if (!INTERCEPTED_MOUSE_TYPES.has(ev.type)) return null;

  const direction = resolveMouseNavigationDirection(ev);
  if (!direction) return null;

  ev.preventDefault();
  ev.stopPropagation?.();

  if (ev.type !== 'mouseup' || options?.disabled) {
    return null;
  }

  if (direction === 'back') {
    handlers.onBack();
  } else {
    handlers.onForward();
  }
  return direction;
}

/**
 * Intercepts hardware/driver BrowserBack and BrowserForward key events
 * (emitted by some mouse utilities and multimedia keyboards).
 */
export function handleBrowserNavigationKeyEvent(
  ev: BrowserNavigationKeyEventLike,
  handlers: MouseNavigationHandlers,
  options?: MouseNavigationOptions,
): HistoryNavigationDirection | null {
  if (options?.locked || ev.defaultPrevented) return null;

  const direction = resolveBrowserNavigationKeyDirection(ev);
  if (!direction) return null;

  ev.preventDefault();
  ev.stopPropagation?.();

  if ((ev.type && ev.type !== 'keydown') || ev.repeat || options?.disabled) {
    return null;
  }

  if (direction === 'back') {
    handlers.onBack();
  } else {
    handlers.onForward();
  }
  return direction;
}
