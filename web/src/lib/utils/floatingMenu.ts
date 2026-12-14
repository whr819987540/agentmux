/**
 * R3-L-09 / R3-L-14: the tree row's ⋯ menu as a fixed-position popup.
 *
 * It used to be absolutely positioned inside the row: in a deep tree or a narrow sidebar it
 * opened outside the visible part of the tree, on the bottom rows it ran past the window, and
 * Esc did not close it. Now it is placed in viewport coordinates next to what opened it,
 * flipped above / to the left when there is no room, and handled like a menu: focus moves
 * into it, ↑ / ↓ / Home / End move between items, Esc and Tab close it, and focus goes back
 * to the row.
 */

export interface AnchorRect {
  left: number;
  right: number;
  top: number;
  bottom: number;
}

export interface MenuPosition {
  left: number;
  top: number;
  /** The menu opens above the anchor (no room below). */
  above: boolean;
}

const MARGIN = 6;

/** A point (right-click) as a zero-size anchor. */
export function pointAnchor(x: number, y: number): AnchorRect {
  return { left: x, right: x, top: y, bottom: y };
}

/**
 * Where a `width` × `height` menu goes for `anchor` inside a `viewportWidth` ×
 * `viewportHeight` window: below the anchor with its right edge on the anchor's right edge
 * (as before), else left-aligned on the anchor; above the anchor when it does not fit below;
 * always clamped inside the window.
 */
export function computeMenuPosition(
  anchor: AnchorRect,
  width: number,
  height: number,
  viewportWidth: number,
  viewportHeight: number,
): MenuPosition {
  let left = anchor.right - width;
  if (left < MARGIN) left = anchor.left;
  left = Math.max(MARGIN, Math.min(left, viewportWidth - width - MARGIN));

  let top = anchor.bottom + 2;
  let above = false;
  if (top + height > viewportHeight - MARGIN) {
    const up = anchor.top - height - 2;
    if (up >= MARGIN) {
      top = up;
      above = true;
    } else {
      top = Math.max(MARGIN, viewportHeight - height - MARGIN);
    }
  }
  return { left: Math.round(left), top: Math.round(top), above };
}

export interface FloatingMenuOptions {
  anchor: AnchorRect;
  /**
   * The element the menu belongs to (the row). When it scrolls, the menu moves with it, and
   * closes once the row has left its scroll area. Without it any outside scroll closes it.
   */
  anchorElement?: () => HTMLElement | null | undefined;
  /** Closes the menu (the caller unmounts it). */
  onClose: () => void;
  /** Where focus goes when the menu closes with focus inside it (the row). */
  returnFocus?: () => HTMLElement | null | undefined;
}

function menuItems(menu: HTMLElement): HTMLElement[] {
  return Array.from(
    menu.querySelectorAll<HTMLElement>(
      '[role="menuitem"]:not([disabled]), [role="menuitemcheckbox"]:not([disabled])',
    ),
  );
}

function scrollParent(el: HTMLElement): HTMLElement | null {
  for (let p = el.parentElement; p; p = p.parentElement) {
    const { overflowY } = getComputedStyle(p);
    if (overflowY === 'auto' || overflowY === 'scroll') return p;
  }
  return null;
}

function rectOf(el: HTMLElement): AnchorRect {
  const r = el.getBoundingClientRect();
  return { left: r.left, right: r.right, top: r.top, bottom: r.bottom };
}

export function floatingMenu(menu: HTMLElement, initial: FloatingMenuOptions) {
  let options = initial;
  let anchor = initial.anchor;
  const anchorEl = initial.anchorElement?.() ?? null;
  let anchorElRect = anchorEl ? rectOf(anchorEl) : null;

  const place = () => {
    const rect = menu.getBoundingClientRect();
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    menu.style.maxHeight = `${vh - MARGIN * 2}px`;
    const pos = computeMenuPosition(anchor, rect.width, Math.min(rect.height, vh - MARGIN * 2), vw, vh);
    menu.style.left = `${pos.left}px`;
    menu.style.top = `${pos.top}px`;
    menu.dataset.placement = pos.above ? 'above' : 'below';
  };

  const focusItem = (items: HTMLElement[], index: number) => {
    if (items.length === 0) return;
    items[(index + items.length) % items.length].focus({ preventScroll: true });
  };

  const onKeyDown = (ev: KeyboardEvent) => {
    if (ev.isComposing) return;
    const items = menuItems(menu);
    const current = items.indexOf(document.activeElement as HTMLElement);
    switch (ev.key) {
      case 'ArrowDown':
        focusItem(items, current + 1);
        break;
      case 'ArrowUp':
        focusItem(items, current < 0 ? -1 : current - 1);
        break;
      case 'Home':
        focusItem(items, 0);
        break;
      case 'End':
        focusItem(items, -1);
        break;
      case 'Escape':
      case 'Tab':
        options.onClose();
        break;
      default:
        return;
    }
    ev.preventDefault();
    ev.stopPropagation();
  };

  // Esc while focus is elsewhere (e.g. still on the row after a right-click).
  const onWindowKeyDown = (ev: KeyboardEvent) => {
    if (ev.key !== 'Escape' || ev.isComposing || ev.defaultPrevented) return;
    ev.preventDefault();
    options.onClose();
  };

  // The menu is placed in window coordinates: when the row scrolls (including the scroll that
  // brings a clicked row into view) the menu moves with it, and closes once the row is out of
  // its scroll area. Scrolling inside the menu itself is fine.
  const onScroll = (ev: Event) => {
    if (ev.target instanceof Node && menu.contains(ev.target)) return;
    if (!anchorEl || !anchorElRect || !anchorEl.isConnected) {
      options.onClose();
      return;
    }
    const now = rectOf(anchorEl);
    const dx = now.left - anchorElRect.left;
    const dy = now.top - anchorElRect.top;
    if (dx === 0 && dy === 0) return;
    anchorElRect = now;
    const area = scrollParent(anchorEl)?.getBoundingClientRect();
    if (area && (now.bottom <= area.top || now.top >= area.bottom)) {
      options.onClose();
      return;
    }
    anchor = { left: anchor.left + dx, right: anchor.right + dx, top: anchor.top + dy, bottom: anchor.bottom + dy };
    place();
  };
  const onResize = () => options.onClose();

  menu.style.position = 'fixed';
  place();
  // A section that unfolds (工作区归属) changes the height: place it again.
  const resizeObserver = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(() => place()) : null;
  resizeObserver?.observe(menu);
  menu.addEventListener('keydown', onKeyDown);
  window.addEventListener('keydown', onWindowKeyDown);
  window.addEventListener('scroll', onScroll, true);
  window.addEventListener('resize', onResize);
  focusItem(menuItems(menu), 0);

  return {
    update(next: FloatingMenuOptions) {
      const a = options.anchor;
      const b = next.anchor;
      options = next;
      // Opened again somewhere else (another right-click on the same row): move there.
      if (a.left !== b.left || a.right !== b.right || a.top !== b.top || a.bottom !== b.bottom) {
        anchor = b;
        if (anchorEl) anchorElRect = rectOf(anchorEl);
        place();
      }
    },
    destroy() {
      resizeObserver?.disconnect();
      menu.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('keydown', onWindowKeyDown);
      window.removeEventListener('scroll', onScroll, true);
      window.removeEventListener('resize', onResize);
      const active = document.activeElement;
      if (active && active !== document.body && !menu.contains(active)) return;
      options.returnFocus?.()?.focus({ preventScroll: true });
    },
  };
}
