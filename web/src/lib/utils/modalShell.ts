/**
 * R3-M-10 / R3-L-12: the rules every dialog follows, as one Svelte action on its backdrop:
 * - Esc closes it (never while an IME candidate list is open: `isModalEscapeKey`);
 * - nothing closes it while its request is in flight (`canClose`), so a failure is shown
 *   in the dialog instead of landing in an unmounted one;
 * - a click on the backdrop closes it only when nothing was typed or changed in it, and only
 *   when the press also started on the backdrop (a text selection dragged out of the
 *   dialog is not a click outside);
 * - Tab stays inside the topmost dialog; focus moves into it when it opens, and back to
 *   where it was (or the terminal) when it closes;
 * - R4-webui-06: a dialog that opened on its own (`unsolicited`) does not take the focus from the
 *   terminal or field the user is typing in; Tab then moves into it, Esc closes it.
 */
import { appStore } from '../stores/app.svelte';
import { isImeComposingKey, isModalEscapeKey } from './modalKeys';
import { isEditableElement, terminalInput } from './terminalFocus';

export interface ModalShellOptions {
  /** Closes the dialog (Esc, backdrop click). */
  onClose: () => void;
  /** False while the dialog must stay open, e.g. while its request is in flight. */
  canClose?: () => boolean;
  /**
   * Whether Esc closes the dialog: true (default), false (the dialog handles Esc itself), or
   * a function checked on every key (e.g. not while a shortcut is being recorded).
   */
  escape?: boolean | (() => boolean);
  /** False: a backdrop click never closes the dialog. */
  backdropClose?: boolean;
  /**
   * Unsaved changes the input / change events do not reveal (e.g. a recorded shortcut).
   * Anything typed or changed in the dialog always counts.
   */
  dirty?: () => boolean;
  /** Called when a backdrop click was refused because of unsaved input. */
  onBackdropRefused?: () => void;
  /** True for a dialog the app opens by itself, possibly in the middle of the user's typing. */
  unsolicited?: boolean;
  /**
   * True while the dialog must leave keys and focus alone. Default: while the page is locked
   * behind the sign-in overlay (AuthGate).
   */
  suspended?: () => boolean;
}

const FOCUSABLE = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
].join(',');

/** Fields a dialog may start in: text-like ones (a slider or a checkbox would take arrow keys / Space). */
const TEXT_ENTRY = ['', '[type="text"]', '[type="search"]', '[type="url"]', '[type="email"]', '[type="number"]', '[type="password"]', '[type="tel"]']
  .map((type) => `input${type || ':not([type])'}:not([disabled]):not([readonly])`)
  .concat('textarea:not([disabled]):not([readonly])')
  .join(',');

/** Open dialogs, bottom to top: only the topmost one handles Esc and Tab. */
const openShells: HTMLElement[] = [];

export function topModalShell(): HTMLElement | null {
  return openShells[openShells.length - 1] ?? null;
}

function isVisible(el: HTMLElement): boolean {
  return !el.hidden && el.getAttribute('aria-hidden') !== 'true';
}

export function focusableIn(root: HTMLElement): HTMLElement[] {
  return Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).filter(isVisible);
}

/**
 * The element focused when a dialog opens: `[data-autofocus]`, else the first text field,
 * else the first focusable element, else the dialog itself.
 */
export function initialFocusTarget(root: HTMLElement): HTMLElement | null {
  const marked = root.querySelector<HTMLElement>('[data-autofocus]');
  if (marked) return marked;
  const field = Array.from(root.querySelectorAll<HTMLElement>(TEXT_ENTRY)).find(isVisible);
  if (field) return field;
  const first = focusableIn(root)[0];
  if (first) return first;
  return root.querySelector<HTMLElement>('[role="dialog"], [role="alertdialog"]');
}

function readFlag(value: boolean | (() => boolean) | undefined, fallback: boolean): boolean {
  if (typeof value === 'function') return value();
  return value ?? fallback;
}

export function modalShell(node: HTMLElement, initial: ModalShellOptions) {
  let options = initial;
  let dirty = false;
  let pressStartedOnBackdrop = false;
  const returnFocus =
    typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null;

  openShells.push(node);

  const canClose = () => options.canClose?.() ?? true;
  const suspended = () => (options.suspended ? options.suspended() : appStore.authLocked);
  const isTop = () => topModalShell() === node;

  const markDirty = (ev: Event) => {
    const target = ev.target as HTMLElement | null;
    if (target?.closest?.('[data-modal-ignore-dirty]')) return;
    dirty = true;
  };

  const onPointerDown = (ev: Event) => {
    pressStartedOnBackdrop = ev.target === node;
  };

  const onClick = (ev: MouseEvent) => {
    if (ev.target !== node) return;
    const startedHere = pressStartedOnBackdrop;
    pressStartedOnBackdrop = false;
    if (!startedHere || !readFlag(options.backdropClose, true) || !canClose()) return;
    if (dirty || options.dirty?.()) {
      options.onBackdropRefused?.();
      return;
    }
    options.onClose();
  };

  const onKeyDown = (ev: KeyboardEvent) => {
    if (!isTop() || suspended() || ev.defaultPrevented) return;
    if (ev.key === 'Escape') {
      if (!isModalEscapeKey(ev) || !readFlag(options.escape, true)) return;
      ev.preventDefault();
      if (canClose()) options.onClose();
      return;
    }
    if (ev.key !== 'Tab' || ev.altKey || ev.ctrlKey || ev.metaKey) return;
    const items = focusableIn(node);
    if (items.length === 0) {
      ev.preventDefault();
      return;
    }
    const first = items[0];
    const last = items[items.length - 1];
    const active = document.activeElement as HTMLElement | null;
    const inside = active ? node.contains(active) : false;
    if (!inside) {
      ev.preventDefault();
      (ev.shiftKey ? last : first).focus();
    } else if (ev.shiftKey && (active === first || active?.contains(first))) {
      // `contains`: the dialog card itself has the focus.
      ev.preventDefault();
      last.focus();
    } else if (!ev.shiftKey && active === last) {
      ev.preventDefault();
      first.focus();
    }
  };

  /** The terminal or field outside an unsolicited dialog that the user is typing in. */
  const isTypingOutside = () => {
    const active = document.activeElement;
    return Boolean(options.unsolicited) && isEditableElement(active) && !node.contains(active);
  };

  // xterm consumes every key it gets, so Esc and Tab are taken before they reach it.
  const onKeyDownCapture = (ev: KeyboardEvent) => {
    if (!isTop() || suspended() || isImeComposingKey(ev) || !isTypingOutside()) return;
    if (ev.key === 'Escape') {
      if (!readFlag(options.escape, true)) return;
      ev.preventDefault();
      ev.stopPropagation();
      if (canClose()) options.onClose();
    } else if (ev.key === 'Tab' && !ev.altKey && !ev.ctrlKey && !ev.metaKey) {
      ev.preventDefault();
      ev.stopPropagation();
      initialFocusTarget(node)?.focus({ preventScroll: true });
    }
  };

  node.addEventListener('input', markDirty, true);
  node.addEventListener('change', markDirty, true);
  node.addEventListener('pointerdown', onPointerDown);
  node.addEventListener('mousedown', onPointerDown);
  node.addEventListener('click', onClick);
  window.addEventListener('keydown', onKeyDown);
  window.addEventListener('keydown', onKeyDownCapture, true);

  // Let the dialog's own autofocus (if any) run first.
  queueMicrotask(() => {
    if (!node.isConnected || suspended() || isTypingOutside()) return;
    const active = document.activeElement;
    if (active && active !== document.body && node.contains(active)) return;
    initialFocusTarget(node)?.focus({ preventScroll: true });
  });

  return {
    update(next: ModalShellOptions) {
      options = next;
    },
    destroy() {
      const idx = openShells.lastIndexOf(node);
      if (idx >= 0) openShells.splice(idx, 1);
      node.removeEventListener('input', markDirty, true);
      node.removeEventListener('change', markDirty, true);
      node.removeEventListener('pointerdown', onPointerDown);
      node.removeEventListener('mousedown', onPointerDown);
      node.removeEventListener('click', onClick);
      window.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('keydown', onKeyDownCapture, true);
      if (typeof document === 'undefined') return;
      // Give focus back only if it is still in the closing dialog (or nowhere): the user may
      // have moved it on purpose, e.g. by clicking into the terminal.
      const active = document.activeElement;
      if (active && active !== document.body && !node.contains(active)) return;
      const another = topModalShell();
      if (another) {
        initialFocusTarget(another)?.focus({ preventScroll: true });
        return;
      }
      const target = returnFocus?.isConnected && returnFocus !== document.body ? returnFocus : terminalInput();
      target?.focus({ preventScroll: true });
    },
  };
}
