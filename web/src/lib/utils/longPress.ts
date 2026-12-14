/**
 * R3-M-12: long-press as the touch way to open a context menu. iOS Safari never fires
 * `contextmenu`, and a touch has no right button. Android fires `contextmenu` on a long press
 * as well; both open the same menu at the same point, so the second one changes nothing.
 *
 * Only touch and pen presses count (a held mouse button stays a click / drag). The press must
 * stay within a few pixels (a scroll cancels it), and the click that ends it is swallowed so the
 * row is not also selected, nor the menu closed again by the window's outside-click handler, nor
 * whatever opened under the finger clicked.
 */

export const LONG_PRESS_MS = 500;
export const LONG_PRESS_MOVE_TOLERANCE_PX = 10;

export interface LongPressOptions {
  onLongPress: (x: number, y: number) => void;
  /** False: presses are ignored (default true). */
  enabled?: boolean;
  delayMs?: number;
}

export function longPress(node: HTMLElement, initial: LongPressOptions) {
  let options = initial;
  let timer: ReturnType<typeof setTimeout> | null = null;
  let startX = 0;
  let startY = 0;
  let pointerId: number | null = null;
  // The press turned into a long press: swallow the click (and contextmenu) it ends with.
  let fired = false;

  const cancel = () => {
    if (timer) clearTimeout(timer);
    timer = null;
    pointerId = null;
  };

  const onPointerDown = (ev: PointerEvent) => {
    fired = false;
    if (options.enabled === false) return;
    if (ev.pointerType !== 'touch' && ev.pointerType !== 'pen') return;
    // A press on the open menu (rendered inside the row) is a tap on a menu item.
    if ((ev.target as Element | null)?.closest?.('[role="menu"]')) return;
    if (ev.isPrimary === false) {
      cancel();
      return;
    }
    cancel();
    pointerId = ev.pointerId;
    startX = ev.clientX;
    startY = ev.clientY;
    timer = setTimeout(() => {
      timer = null;
      pointerId = null;
      fired = true;
      options.onLongPress(startX, startY);
    }, options.delayMs ?? LONG_PRESS_MS);
  };

  const onPointerMove = (ev: PointerEvent) => {
    if (timer === null || ev.pointerId !== pointerId) return;
    if (Math.hypot(ev.clientX - startX, ev.clientY - startY) > LONG_PRESS_MOVE_TOLERANCE_PX) cancel();
  };

  const onPointerEnd = (ev: PointerEvent) => {
    if (ev.pointerId === pointerId) cancel();
  };

  // The browser hit-tests the click that ends a touch where the finger is lifted, and what
  // the long press opened (a menu, a dialog's backdrop) may be there by then. Cancelling the
  // touchend (always targeted at the element the touch started on) drops that click and the
  // emulated mouse events.
  const onTouchEnd = (ev: TouchEvent) => {
    if (fired && ev.cancelable) ev.preventDefault();
  };

  const onClick = (ev: MouseEvent) => {
    if (!fired) return;
    fired = false;
    ev.preventDefault();
    ev.stopPropagation();
  };

  const onContextMenu = (ev: MouseEvent) => {
    // Android's own long-press contextmenu after ours, or the long press still in progress.
    if (fired || timer !== null) {
      ev.preventDefault();
      if (timer !== null) {
        // Let the native event open the menu now, once.
        cancel();
        fired = true;
        options.onLongPress(ev.clientX || startX, ev.clientY || startY);
      }
      ev.stopPropagation();
    }
  };

  node.addEventListener('pointerdown', onPointerDown);
  node.addEventListener('pointermove', onPointerMove);
  node.addEventListener('pointerup', onPointerEnd);
  node.addEventListener('pointercancel', onPointerEnd);
  node.addEventListener('touchend', onTouchEnd);
  node.addEventListener('click', onClick, true);
  node.addEventListener('contextmenu', onContextMenu, true);

  return {
    update(next: LongPressOptions) {
      options = next;
      if (options.enabled === false) cancel();
    },
    destroy() {
      cancel();
      node.removeEventListener('pointerdown', onPointerDown);
      node.removeEventListener('pointermove', onPointerMove);
      node.removeEventListener('pointerup', onPointerEnd);
      node.removeEventListener('pointercancel', onPointerEnd);
      node.removeEventListener('touchend', onTouchEnd);
      node.removeEventListener('click', onClick, true);
      node.removeEventListener('contextmenu', onContextMenu, true);
    },
  };
}
