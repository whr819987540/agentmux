export type DeriveModalKeyAction = 'close' | 'submit' | 'prevent' | 'ignore';

export interface DeriveModalKeyContext {
  submitting: boolean;
}

export interface DeriveModalKeyEventLike {
  key: string;
  code?: string;
  altKey: boolean;
  ctrlKey: boolean;
  metaKey: boolean;
  shiftKey: boolean;
  repeat?: boolean;
  isComposing?: boolean;
  keyCode?: number;
  defaultPrevented?: boolean;
  target: EventTarget | null;
}

function isImeComposing(ev: DeriveModalKeyEventLike): boolean {
  return Boolean(ev.isComposing || ev.keyCode === 229);
}

function asElement(target: EventTarget | null): Element | null {
  if (!target || typeof target !== 'object') return null;
  if ('nodeType' in target && (target as Node).nodeType === 1) {
    return target as Element;
  }
  return null;
}

/**
 * Decides how DeriveModal should respond to a window-level keydown event.
 *
 * Rules:
 * - Escape (when not IME-composing) closes the modal.
 * - Enter (and Ctrl/Cmd+Enter) submits "创建并进入终端" across the modal:
 *   dialog card, inputs, selects, checkboxes, textarea (Shift+Enter inserts newline),
 *   submit button, and already-selected toggle/chip buttons (`aria-pressed="true"`).
 * - Plain Enter preserves native behavior on Cancel/Close/Browse buttons, unselected
 *   toggle/chip buttons (`aria-pressed="false"`), links, and interactive controls
 *   inside the inline directory browser (`.dir-browser`).
 * - Plain Enter inside the directory browser's filter input prevents accidental
 *   form submission while filtering subdirectories.
 * - Never submits during IME composition, with Alt/Shift, on key repeat, or while
 *   a submission is already in flight.
 */
export function decideDeriveModalKeyAction(
  ev: DeriveModalKeyEventLike,
  ctx: DeriveModalKeyContext,
): DeriveModalKeyAction {
  if (ev.defaultPrevented || isImeComposing(ev)) {
    return 'ignore';
  }

  if (ev.key === 'Escape') {
    return 'close';
  }

  if (ev.key !== 'Enter') {
    return 'ignore';
  }

  if (ev.altKey || ev.shiftKey) {
    return 'ignore';
  }

  const hasPrimaryModifier = ev.ctrlKey || ev.metaKey;
  const el = asElement(ev.target);

  if (el) {
    const insideDirBrowser = Boolean(el.closest('.dir-browser'));
    if (insideDirBrowser && !hasPrimaryModifier) {
      if (el.tagName.toUpperCase() === 'INPUT') {
        return 'prevent';
      }
      return 'ignore';
    }

    const button = el.closest('button');
    if (button) {
      const buttonType = (button.getAttribute('type') || 'submit').toLowerCase();
      if (buttonType === 'submit') {
        return ctx.submitting || ev.repeat ? 'prevent' : 'submit';
      }

      if (button.getAttribute('aria-pressed') === 'true') {
        return ctx.submitting || ev.repeat ? 'prevent' : 'submit';
      }

      const nativeOnly = button.getAttribute('data-enter-native') === 'true';
      if (nativeOnly || !hasPrimaryModifier) {
        return 'ignore';
      }
    }

    if (el.closest('a[href]') && !hasPrimaryModifier) {
      return 'ignore';
    }
  }

  if (ctx.submitting || ev.repeat) {
    return 'prevent';
  }

  return 'submit';
}
