/**
 * R2-M-10: Decides whether TerminalPane may move keyboard focus into xterm on its own
 * (WS connect / reconnect, end of a clipboard image upload).
 *
 * Plain keystrokes reach the PTY whenever xterm holds focus, so stealing focus while the
 * user types in a modal or another input sends those characters into the Agent session.
 */

export interface TerminalAutoFocusContext {
  /** appStore.hasBlockingModalOpen: auth lock, any modal, kill confirm, shortcut recording. */
  blockingModalOpen: boolean;
  /** document.activeElement at decision time. */
  activeElement: Element | null;
  /** The terminal container element (xterm's helper textarea lives inside it). */
  container: Element | null | undefined;
  /**
   * True when the focus request follows an explicit user action on this terminal: the
   * first connection after the user selected the node (the pane is keyed on the
   * session, so selecting a node mounts a fresh pane) or a manual reconnect click.
   */
  explicitIntent: boolean;
  /**
   * R3-M-12: the primary pointer is a finger. Focusing the terminal there opens the soft
   * keyboard over half of it on every session switch; the user taps the terminal to type.
   */
  touchInput?: boolean;
}

/** True for text-entry controls whose keystrokes must never be redirected into xterm. */
export function isEditableElement(el: Element | null | undefined): boolean {
  if (!el) return false;
  const tag = el.tagName?.toUpperCase();
  if (tag === 'TEXTAREA' || tag === 'SELECT') return true;
  if (tag === 'INPUT') {
    const type = ((el as HTMLInputElement).type || 'text').toLowerCase();
    return !['button', 'checkbox', 'radio', 'submit', 'reset', 'image', 'color', 'range', 'file'].includes(
      type,
    );
  }
  if ((el as HTMLElement).isContentEditable === true) return true;
  const ce = el.getAttribute?.('contenteditable');
  return ce === '' || ce === 'true' || ce === 'plaintext-only';
}

/** xterm's input element, when a terminal is on screen. */
export function terminalInput(): HTMLElement | null {
  if (typeof document === 'undefined') return null;
  return document.querySelector<HTMLElement>('.xterm-helper-textarea');
}

function isDocumentLevel(el: Element | null): boolean {
  if (!el) return true;
  const doc = el.ownerDocument;
  return el === doc?.body || el === doc?.documentElement;
}

/**
 * Rules:
 * - Never while a blocking modal / auth lock / kill confirm is open, nor on a touch screen
 *   (R3-M-12).
 * - Always when nothing in particular holds focus (body / document) or focus is already
 *   inside the terminal container.
 * - For an explicit selection or manual reconnect, also when focus sits on a
 *   non-editable control outside the terminal (e.g. the tree row the user just clicked).
 * - Otherwise (background reconnects, upload completion) leave focus where the user put it.
 */
export function shouldAutoFocusTerminal(ctx: TerminalAutoFocusContext): boolean {
  if (ctx.blockingModalOpen || ctx.touchInput) return false;
  const active = ctx.activeElement;
  if (isDocumentLevel(active)) return true;
  if (ctx.container && active && ctx.container.contains(active)) return true;
  if (ctx.explicitIntent && !isEditableElement(active)) return true;
  return false;
}
