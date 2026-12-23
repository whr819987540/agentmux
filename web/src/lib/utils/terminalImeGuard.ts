/**
 * Stabilizes xterm.js `.xterm-helper-textarea` and `.composition-view` anchor
 * positioning so browser/OS IME candidate popups do not jitter when tmux or
 * TUI apps refresh terminal output.
 *
 * Three complementary guards:
 * 1. Non-composing: coalesces `_syncTextArea()` onto `requestAnimationFrame`
 *    and ignores transient moves while the hardware cursor is hidden
 *    (`CSI ? 25 l`, `coreService.isCursorHidden`), catching up on `onRender`
 *    once the cursor becomes visible again.
 * 2. Composing (`compositionstart` .. `compositionend`): locks the IME anchor
 *    `(left, top)` for the duration of the composition session and suppresses
 *    redundant `onRender`-driven `updateCompositionElements()` reflows when
 *    preedit text has not changed.
 * 3. Commits without a composition session (WebKitGTK, i.e. the Linux desktop client):
 *    keeps an unpaired `compositionend` from xterm, which would send the text twice.
 */

export interface XtermDisposableLike {
  dispose(): void;
}

export interface XtermCompositionHelperLike {
  isComposing?: boolean;
  updateCompositionElements?: (dontRecurse?: boolean) => void;
}

export interface XtermCoreLike {
  _syncTextArea?: () => void;
  _compositionHelper?: XtermCompositionHelperLike;
  coreService?: {
    isCursorHidden?: boolean;
  };
  buffer?: {
    x: number;
    y: number;
    isCursorInViewport?: boolean;
  };
  _renderService?: {
    dimensions?: {
      css?: {
        cell?: {
          width: number;
          height: number;
        };
      };
    };
  };
  optionsService?: {
    rawOptions?: {
      fontFamily?: string;
      fontSize?: number;
    };
  };
}

export interface XtermGuardTarget {
  cols: number;
  textarea?: HTMLTextAreaElement;
  options: {
    fontFamily?: string;
    fontSize?: number;
  };
  input?(data: string, wasUserInput?: boolean): void;
  onRender(listener: (ev: { start: number; end: number }) => void): XtermDisposableLike;
  onResize(listener: (ev: { cols: number; rows: number }) => void): XtermDisposableLike;
  _core?: XtermCoreLike;
}

export interface TerminalImeGuardOptions {
  /** Optional callback fired when a composition session finishes or cancels. */
  onCompositionEnd?: () => void;
  /** Injectable rAF scheduler for deterministic unit testing. */
  requestFrame?: (cb: FrameRequestCallback) => number;
  cancelFrame?: (id: number) => void;
}

export interface TerminalImeGuard {
  isComposing(): boolean;
  invalidatePosition(): void;
  dispose(): void;
}

function isValidPixelCoord(value: string | undefined): boolean {
  if (!value) return false;
  if (value.includes('-9999')) return false;
  return /^-?\d+(\.\d+)?px$/.test(value.trim());
}

function setStyleIfChanged(
  style: CSSStyleDeclaration,
  prop: 'left' | 'top' | 'width' | 'height' | 'lineHeight' | 'fontFamily' | 'fontSize',
  value: string,
): void {
  if (style[prop] !== value) {
    style[prop] = value;
  }
}

export function attachTerminalImeGuard(
  terminal: XtermGuardTarget,
  containerEl: HTMLElement,
  options: TerminalImeGuardOptions = {},
): TerminalImeGuard {
  const textarea = terminal.textarea;
  const compositionView = containerEl.querySelector<HTMLElement>('.composition-view');
  const core = terminal._core;

  const scheduleFrame: (cb: FrameRequestCallback) => number =
    options.requestFrame ??
    ((cb) =>
      typeof requestAnimationFrame === 'function'
        ? requestAnimationFrame(cb)
        : (setTimeout(() => cb(Date.now()), 16) as unknown as number));

  const cancelScheduledFrame: (id: number) => void =
    options.cancelFrame ??
    ((id) => {
      if (typeof cancelAnimationFrame === 'function') {
        cancelAnimationFrame(id);
      } else {
        clearTimeout(id as unknown as ReturnType<typeof setTimeout>);
      }
    });

  let disposed = false;
  let composing = false;
  /** Between `compositionstart` and its `compositionend`; unlike `composing`, blur keeps it. */
  let compositionOpen = false;
  /** A keydown 229 whose text xterm picks up from the textarea in its own 0 ms timer. */
  let imeKeydownPending = false;
  let hasVisibleSync = false;
  let lastSyncedKey = '';
  let lastValidLeft = '';
  let lastValidTop = '';
  let lockedLeft = '';
  let lockedTop = '';

  let needsCompositionLayout = false;
  let allowPostPaintFollowup = false;
  let lastCompositionText: string | null = null;
  let lastCompositionFontSize: number | null = null;

  let syncFrameId: number | null = null;
  let postPaintTimer: ReturnType<typeof setTimeout> | null = null;

  const origSyncTextArea =
    core && typeof core._syncTextArea === 'function' ? core._syncTextArea : null;
  const compositionHelper = core?._compositionHelper ?? null;
  const origUpdateCompositionElements =
    compositionHelper && typeof compositionHelper.updateCompositionElements === 'function'
      ? compositionHelper.updateCompositionElements
      : null;

  function isCursorHidden(): boolean {
    return Boolean(core?.coreService?.isCursorHidden);
  }

  function getCellMetrics(): { width: number; height: number } | null {
    const cell = core?._renderService?.dimensions?.css?.cell;
    if (!cell || !Number.isFinite(cell.width) || !Number.isFinite(cell.height)) {
      return null;
    }
    if (cell.width <= 0 || cell.height <= 0) return null;
    return cell;
  }

  function computeCurrentCursorPixels(): { left: string; top: string; cellHeight: number } | null {
    const buf = core?.buffer;
    const cell = getCellMetrics();
    if (!buf || !cell) return null;
    const cols = Math.max(1, terminal.cols || 1);
    const col = Math.max(0, Math.min(buf.x, cols - 1));
    const row = Math.max(0, buf.y);
    return {
      left: `${col * cell.width}px`,
      top: `${row * cell.height}px`,
      cellHeight: cell.height,
    };
  }

  function buildCursorSyncKey(): string {
    const buf = core?.buffer;
    const cell = getCellMetrics();
    if (!buf || !cell) return '';
    return `${buf.x}:${buf.y}:${cell.width}:${cell.height}:${terminal.options.fontSize ?? ''}`;
  }

  function cancelSyncFrame(): void {
    if (syncFrameId !== null) {
      cancelScheduledFrame(syncFrameId);
      syncFrameId = null;
    }
  }

  function clearPostPaintTimer(): void {
    if (postPaintTimer !== null) {
      clearTimeout(postPaintTimer);
      postPaintTimer = null;
    }
  }

  function performVisibleTextareaSync(force = false): void {
    if (disposed || composing || !origSyncTextArea || !core) return;
    if (isCursorHidden()) return;

    const key = buildCursorSyncKey();
    if (!force && hasVisibleSync && key !== '' && key === lastSyncedKey) {
      return;
    }

    origSyncTextArea.call(core);
    hasVisibleSync = true;
    lastSyncedKey = key;

    if (textarea) {
      if (isValidPixelCoord(textarea.style.left) && isValidPixelCoord(textarea.style.top)) {
        lastValidLeft = textarea.style.left;
        lastValidTop = textarea.style.top;
      } else {
        const px = computeCurrentCursorPixels();
        if (px) {
          lastValidLeft = px.left;
          lastValidTop = px.top;
        }
      }
    }
  }

  function scheduleSync(): void {
    if (disposed || composing || !origSyncTextArea) return;
    if (syncFrameId !== null) return;
    syncFrameId = scheduleFrame(() => {
      syncFrameId = null;
      performVisibleTextareaSync(false);
    });
  }

  function applyLockedAnchorCss(left: string, top: string): void {
    lockedLeft = left;
    lockedTop = top;
    containerEl.style.setProperty('--ime-lock-left', left);
    containerEl.style.setProperty('--ime-lock-top', top);
    containerEl.classList.add('ime-anchor-locked');

    const cell = getCellMetrics();
    if (textarea) {
      setStyleIfChanged(textarea.style, 'left', left);
      setStyleIfChanged(textarea.style, 'top', top);
      if (cell && (!textarea.style.height || textarea.style.height === '0px')) {
        setStyleIfChanged(textarea.style, 'height', `${cell.height}px`);
        setStyleIfChanged(textarea.style, 'lineHeight', `${cell.height}px`);
      }
      if (cell && (!textarea.style.width || textarea.style.width === '0px')) {
        setStyleIfChanged(textarea.style, 'width', `${Math.max(cell.width, 1)}px`);
      }
    }
    if (compositionView) {
      setStyleIfChanged(compositionView.style, 'left', left);
      setStyleIfChanged(compositionView.style, 'top', top);
    }
  }

  function clearLockedAnchorCss(): void {
    containerEl.classList.remove('ime-anchor-locked');
    containerEl.style.removeProperty('--ime-lock-left');
    containerEl.style.removeProperty('--ime-lock-top');
    lockedLeft = '';
    lockedTop = '';
  }

  function resolveCompositionAnchor(): { left: string; top: string } | null {
    // Prefer live cursor coordinates whenever the hardware cursor is visible.
    if (!isCursorHidden()) {
      performVisibleTextareaSync(true);
      const px = computeCurrentCursorPixels();
      if (px) {
        lastValidLeft = px.left;
        lastValidTop = px.top;
        return { left: px.left, top: px.top };
      }
      if (textarea && isValidPixelCoord(textarea.style.left) && isValidPixelCoord(textarea.style.top)) {
        return { left: textarea.style.left, top: textarea.style.top };
      }
    }

    // Cursor is hidden right now (mid-redraw or fake-cursor TUI):
    // stay anchored to the last known visible cursor position when available.
    if (hasVisibleSync && isValidPixelCoord(lastValidLeft) && isValidPixelCoord(lastValidTop)) {
      return { left: lastValidLeft, top: lastValidTop };
    }

    // Fallback for permanently hidden-cursor TUIs that never showed a hardware cursor:
    // anchor once at the current logical cell instead of leaving textarea at -9999em.
    const px = computeCurrentCursorPixels();
    if (px) {
      return { left: px.left, top: px.top };
    }
    if (textarea && isValidPixelCoord(textarea.style.left) && isValidPixelCoord(textarea.style.top)) {
      return { left: textarea.style.left, top: textarea.style.top };
    }
    return null;
  }

  function layoutLockedCompositionElements(dontRecurse?: boolean): void {
    if (!textarea || !compositionView) return;

    const currentText = compositionView.textContent ?? '';
    const fontSize =
      core?.optionsService?.rawOptions?.fontSize ?? terminal.options.fontSize ?? 14;
    const fontFamily =
      core?.optionsService?.rawOptions?.fontFamily ?? terminal.options.fontFamily ?? '';

    const textOrFontChanged =
      currentText !== lastCompositionText || fontSize !== lastCompositionFontSize;
    const isAllowedFollowup = Boolean(dontRecurse) && allowPostPaintFollowup;

    if (!needsCompositionLayout && !textOrFontChanged && !isAllowedFollowup) {
      // Background terminal `onRender` while composing: skip reflow/repositioning.
      return;
    }

    needsCompositionLayout = false;
    lastCompositionText = currentText;
    lastCompositionFontSize = fontSize;

    const cell = getCellMetrics();
    const cellHeight = cell ? cell.height : Math.max(fontSize, 1);

    if (lockedLeft && lockedTop) {
      setStyleIfChanged(compositionView.style, 'left', lockedLeft);
      setStyleIfChanged(compositionView.style, 'top', lockedTop);
    }
    setStyleIfChanged(compositionView.style, 'height', `${cellHeight}px`);
    setStyleIfChanged(compositionView.style, 'lineHeight', `${cellHeight}px`);
    if (fontFamily) {
      setStyleIfChanged(compositionView.style, 'fontFamily', fontFamily);
    }
    setStyleIfChanged(compositionView.style, 'fontSize', `${fontSize}px`);

    const rect = compositionView.getBoundingClientRect();
    const widthPx = `${Math.max(rect.width, 1)}px`;
    const heightPx = `${Math.max(rect.height || cellHeight, 1)}px`;
    const lineHeightPx = `${rect.height || cellHeight}px`;

    if (lockedLeft && lockedTop) {
      setStyleIfChanged(textarea.style, 'left', lockedLeft);
      setStyleIfChanged(textarea.style, 'top', lockedTop);
    }
    setStyleIfChanged(textarea.style, 'width', widthPx);
    setStyleIfChanged(textarea.style, 'height', heightPx);
    setStyleIfChanged(textarea.style, 'lineHeight', lineHeightPx);

    if (!dontRecurse) {
      allowPostPaintFollowup = true;
      clearPostPaintTimer();
      postPaintTimer = setTimeout(() => {
        postPaintTimer = null;
        if (!disposed && composing) {
          layoutLockedCompositionElements(true);
        }
      }, 0);
    } else {
      allowPostPaintFollowup = false;
    }
  }

  // Patch `_syncTextArea` to coalesce onto rAF and skip hidden-cursor transient states.
  if (core && origSyncTextArea) {
    core._syncTextArea = () => {
      scheduleSync();
    };
  }

  // Patch `_compositionHelper.updateCompositionElements` to keep locked coordinates
  // and ignore background `onRender` churn during active composition.
  if (compositionHelper && origUpdateCompositionElements) {
    compositionHelper.updateCompositionElements = (dontRecurse?: boolean) => {
      if (disposed) return;
      if (!composing) {
        origUpdateCompositionElements.call(compositionHelper, dontRecurse);
        return;
      }
      layoutLockedCompositionElements(dontRecurse);
    };
  }

  function handleImeKeydown(ev: KeyboardEvent): void {
    if (ev.keyCode !== 229) return;
    imeKeydownPending = true;
    setTimeout(() => {
      imeKeydownPending = false;
    }, 0);
  }

  /**
   * The Linux client's input methods commit text as keydown 229, `input`, `compositionend`,
   * without any `compositionstart`. xterm sends the text because of the keydown and again on
   * `compositionend`, cut at the offset of some earlier commit ("你好" + "中文" arrived as
   * "你好中文中文"). A commit without a key (candidate picked with the mouse) is only
   * announced by this event, so it is sent from here.
   */
  function handleUnpairedCompositionEnd(ev: CompositionEvent): void {
    if (disposed) return;
    if (compositionOpen) {
      compositionOpen = false;
      return;
    }
    ev.stopImmediatePropagation();
    if (!imeKeydownPending && ev.data) {
      terminal.input?.(ev.data, true);
    }
  }

  function handleCompositionStart(): void {
    compositionOpen = true;
    if (disposed) return;
    cancelSyncFrame();
    clearPostPaintTimer();

    const anchor = resolveCompositionAnchor();
    composing = true;
    needsCompositionLayout = true;
    allowPostPaintFollowup = false;
    lastCompositionText = null;
    lastCompositionFontSize = null;

    if (anchor) {
      applyLockedAnchorCss(anchor.left, anchor.top);
    }
  }

  function handleCompositionUpdate(): void {
    if (disposed || !composing) return;
    needsCompositionLayout = true;
  }

  function finishComposition(): void {
    if (!composing) return;
    composing = false;
    needsCompositionLayout = false;
    allowPostPaintFollowup = false;
    lastCompositionText = null;
    lastCompositionFontSize = null;
    clearPostPaintTimer();
    clearLockedAnchorCss();
    lastSyncedKey = '';
    scheduleSync();
    options.onCompositionEnd?.();
  }

  if (textarea) {
    // Use capture phase for start/update so anchor locking & layout flags are set
    // right before xterm's own CompositionHelper bubble listeners run.
    textarea.addEventListener('compositionstart', handleCompositionStart, true);
    textarea.addEventListener('compositionupdate', handleCompositionUpdate, true);
    textarea.addEventListener('keydown', handleImeKeydown, true);
    textarea.addEventListener('compositionend', handleUnpairedCompositionEnd, true);
    // Use bubble phase for end/blur so xterm finalizes composition before unlocking.
    textarea.addEventListener('compositionend', finishComposition);
    textarea.addEventListener('blur', finishComposition);
  }

  const renderDisposable = terminal.onRender(() => {
    if (!disposed && !composing) {
      scheduleSync();
    }
  });

  const resizeDisposable = terminal.onResize(() => {
    lastSyncedKey = '';
    if (!disposed && !composing) {
      scheduleSync();
    }
  });

  // Perform an initial sync if the cursor is already visible.
  scheduleSync();

  return {
    isComposing(): boolean {
      return composing;
    },
    invalidatePosition(): void {
      lastSyncedKey = '';
      if (!disposed && !composing) {
        scheduleSync();
      }
    },
    dispose(): void {
      if (disposed) return;
      disposed = true;
      cancelSyncFrame();
      clearPostPaintTimer();
      clearLockedAnchorCss();

      renderDisposable.dispose();
      resizeDisposable.dispose();

      if (textarea) {
        textarea.removeEventListener('compositionstart', handleCompositionStart, true);
        textarea.removeEventListener('compositionupdate', handleCompositionUpdate, true);
        textarea.removeEventListener('keydown', handleImeKeydown, true);
        textarea.removeEventListener('compositionend', handleUnpairedCompositionEnd, true);
        textarea.removeEventListener('compositionend', finishComposition);
        textarea.removeEventListener('blur', finishComposition);
      }

      if (core && origSyncTextArea) {
        core._syncTextArea = origSyncTextArea;
      }
      if (compositionHelper && origUpdateCompositionElements) {
        compositionHelper.updateCompositionElements = origUpdateCompositionElements;
      }
    },
  };
}
