import { isEditableElement } from './terminalFocus';

/**
 * R2-M-09 (web part): drops that nothing in the page handles fall through to the
 * browser default, which navigates the page (or the desktop webview, whose native drop
 * handler is disabled so tree drag & drop works) to the dropped file or link.
 *
 * - Files are always blocked.
 * - Links (`text/uri-list`, Firefox `text/x-moz-url`) are blocked unless they land in a
 *   text field, where the default action just inserts the URL text.
 * - Internal tree drags carry only the custom node MIME type and are left alone.
 */
const LINK_DRAG_TYPES = ['text/uri-list', 'text/x-moz-url'];

export function shouldBlockStrayDrop(
  types: ArrayLike<string> | null | undefined,
  target: EventTarget | null,
): boolean {
  if (!types) return false;
  const list = Array.from(types);
  if (list.includes('Files')) return true;
  if (!list.some((t) => LINK_DRAG_TYPES.includes(t))) return false;
  const el =
    target && typeof target === 'object' && 'nodeType' in target && (target as Node).nodeType === 1
      ? (target as Element)
      : null;
  return !isEditableElement(el);
}

export type StrayDropEvent = Pick<
  DragEvent,
  'type' | 'dataTransfer' | 'target' | 'defaultPrevented' | 'preventDefault'
>;

/**
 * Window-level `dragover` / `drop` listener. Cancels drops that would navigate the page and,
 * on dragover, shows the no-drop cursor: cancelling dragover alone would show a copy cursor
 * over areas where letting go does nothing. A drag that a handler inside the page already
 * accepted (it called preventDefault, e.g. a drop zone) is left alone.
 */
export function guardStrayDrop(ev: StrayDropEvent): void {
  if (ev.defaultPrevented) return;
  if (!shouldBlockStrayDrop(ev.dataTransfer?.types, ev.target)) return;
  ev.preventDefault();
  if (ev.type === 'dragover' && ev.dataTransfer) {
    ev.dataTransfer.dropEffect = 'none';
  }
}
