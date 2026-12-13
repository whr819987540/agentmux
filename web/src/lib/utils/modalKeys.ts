/**
 * Shared keyboard helpers for modals and tree rows (R2-L-19, R2-L-22, R2-L-24).
 */

export interface ImeKeyEventLike {
  key: string;
  isComposing?: boolean;
  keyCode?: number;
}

/**
 * True while an IME composition owns the key: `isComposing`, or the legacy
 * `keyCode === 229` that some browsers (Safari, older WebViews) report for the
 * Escape / Enter that ends a composition.
 */
export function isImeComposingKey(ev: Pick<ImeKeyEventLike, 'isComposing' | 'keyCode'>): boolean {
  return Boolean(ev.isComposing || ev.keyCode === 229);
}

/**
 * R2-L-22: Escape closes a modal only when it is not cancelling an IME candidate list.
 */
export function isModalEscapeKey(ev: ImeKeyEventLike): boolean {
  return ev.key === 'Escape' && !isImeComposingKey(ev);
}

export interface RowKeyEventLike extends ImeKeyEventLike {
  target: EventTarget | null;
  currentTarget: EventTarget | null;
}

/**
 * R2-L-19: Enter / Space on a tree row selects the node only when the row itself has
 * focus. Keys on descendants (inline quick buttons, menu items) must keep their native
 * activation instead of being swallowed by the row.
 */
export function shouldActivateRowFromKey(ev: RowKeyEventLike): boolean {
  if (ev.key !== 'Enter' && ev.key !== ' ') return false;
  if (isImeComposingKey(ev)) return false;
  return ev.target === ev.currentTarget;
}

export interface ReparentEnterEventLike extends ImeKeyEventLike {
  repeat?: boolean;
}

export interface ReparentEnterContext {
  submitting: boolean;
  /** An item was explicitly picked by clicking it. */
  hasSelectedItem: boolean;
  /** The user moved the highlight with the arrow keys since the last query edit. */
  navigated: boolean;
  activeIndex: number;
  items: ReadonlyArray<{ disabledReason?: string }>;
}

export type ReparentEnterAction =
  /** IME composition owns the key: do nothing. */
  | { kind: 'ignore' }
  /** Swallow the key without doing anything (key repeat or save in flight). */
  | { kind: 'prevent' }
  /** Submit the explicitly clicked item. */
  | { kind: 'submit-selected' }
  /** Select the arrow-highlighted item and submit it. */
  | { kind: 'choose-and-submit'; index: number }
  /** The arrow-highlighted item cannot be chosen. */
  | { kind: 'error'; message: string }
  /** Nothing explicitly chosen: resolve the typed query (exact ID / unique match). */
  | { kind: 'submit-query' };

/**
 * R2-L-24: ReparentModal's Enter key. The default highlight (index 0) is never
 * submitted implicitly; only a clicked item or an arrow-key highlight counts as a
 * choice. Otherwise the typed query is resolved like the save button does, which
 * asks the user to pick when the query is empty or ambiguous.
 */
export function decideReparentEnterAction(
  ev: ReparentEnterEventLike,
  ctx: ReparentEnterContext,
): ReparentEnterAction {
  if (isImeComposingKey(ev)) return { kind: 'ignore' };
  if (ev.repeat || ctx.submitting) return { kind: 'prevent' };
  if (ctx.hasSelectedItem) return { kind: 'submit-selected' };
  if (ctx.navigated) {
    const item = ctx.items[ctx.activeIndex];
    if (item) {
      if (item.disabledReason) return { kind: 'error', message: item.disabledReason };
      return { kind: 'choose-and-submit', index: ctx.activeIndex };
    }
  }
  return { kind: 'submit-query' };
}
