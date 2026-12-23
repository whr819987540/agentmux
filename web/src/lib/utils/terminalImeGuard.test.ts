import { afterEach, describe, expect, it, vi } from 'vitest';
import { attachTerminalImeGuard, type XtermGuardTarget } from './terminalImeGuard';

interface MockTerminalHarness {
  container: HTMLDivElement;
  textarea: HTMLTextAreaElement;
  compositionView: HTMLDivElement;
  terminal: XtermGuardTarget;
  syncSpy: ReturnType<typeof vi.fn>;
  origUpdateSpy: ReturnType<typeof vi.fn>;
  getBoundingClientRectSpy: ReturnType<typeof vi.fn>;
  triggerRender: () => void;
  triggerResize: (cols: number, rows: number) => void;
  flushFrame: () => void;
  setCursor: (x: number, y: number, hidden?: boolean) => void;
  cleanup: () => void;
}

function createMockHarness(initialX = 4, initialY = 10, initialHidden = false): MockTerminalHarness {
  const container = document.createElement('div');
  const textarea = document.createElement('textarea');
  textarea.className = 'xterm-helper-textarea';
  textarea.style.left = '-9999em';
  textarea.style.top = '0px';

  const compositionView = document.createElement('div');
  compositionView.className = 'composition-view';

  const getBoundingClientRectSpy = vi.fn(() => ({
    width: Math.max((compositionView.textContent?.length ?? 0) * 10, 12),
    height: 20,
    top: 0,
    left: 0,
    bottom: 20,
    right: 12,
    x: 0,
    y: 0,
    toJSON: () => ({}),
  }));
  compositionView.getBoundingClientRect = getBoundingClientRectSpy as unknown as () => DOMRect;

  container.appendChild(textarea);
  container.appendChild(compositionView);
  document.body.appendChild(container);

  const cellWidth = 8;
  const cellHeight = 20;

  const state = {
    x: initialX,
    y: initialY,
    isCursorHidden: initialHidden,
    isComposing: false,
  };

  const renderListeners = new Set<(ev: { start: number; end: number }) => void>();
  const resizeListeners = new Set<(ev: { cols: number; rows: number }) => void>();

  const syncSpy = vi.fn(() => {
    if (state.isComposing) return;
    textarea.style.left = `${state.x * cellWidth}px`;
    textarea.style.top = `${state.y * cellHeight}px`;
    textarea.style.width = `${cellWidth}px`;
    textarea.style.height = `${cellHeight}px`;
    textarea.style.lineHeight = `${cellHeight}px`;
  });

  const origUpdateSpy = vi.fn(() => {
    const left = `${state.x * cellWidth}px`;
    const top = `${state.y * cellHeight}px`;
    compositionView.style.left = left;
    compositionView.style.top = top;
    textarea.style.left = left;
    textarea.style.top = top;
  });

  const core = {
    _syncTextArea: syncSpy,
    _compositionHelper: {
      get isComposing() {
        return state.isComposing;
      },
      set isComposing(v: boolean) {
        state.isComposing = v;
      },
      updateCompositionElements: origUpdateSpy,
    },
    coreService: {
      get isCursorHidden() {
        return state.isCursorHidden;
      },
      set isCursorHidden(v: boolean) {
        state.isCursorHidden = v;
      },
    },
    buffer: {
      get x() {
        return state.x;
      },
      get y() {
        return state.y;
      },
      isCursorInViewport: true,
    },
    _renderService: {
      dimensions: {
        css: {
          cell: { width: cellWidth, height: cellHeight },
        },
      },
    },
    optionsService: {
      rawOptions: {
        fontFamily: 'monospace',
        fontSize: 14,
      },
    },
  };

  // Mimic xterm's own bubble-phase composition listeners registered during terminal.open()
  const onXtermCompositionStart = () => {
    state.isComposing = true;
    compositionView.textContent = '';
    compositionView.classList.add('active');
  };
  const onXtermCompositionUpdate = (ev: Event) => {
    compositionView.textContent = (ev as CompositionEvent).data ?? '';
    core._compositionHelper.updateCompositionElements();
  };
  const onXtermCompositionEnd = () => {
    state.isComposing = false;
    compositionView.classList.remove('active');
  };

  textarea.addEventListener('compositionstart', onXtermCompositionStart);
  textarea.addEventListener('compositionupdate', onXtermCompositionUpdate);
  textarea.addEventListener('compositionend', onXtermCompositionEnd);

  let nextFrameId = 1;
  const pendingFrames = new Map<number, FrameRequestCallback>();

  const terminal: XtermGuardTarget = {
    cols: 80,
    textarea,
    options: {
      fontFamily: 'monospace',
      fontSize: 14,
    },
    onRender(cb) {
      renderListeners.add(cb);
      return {
        dispose: () => renderListeners.delete(cb),
      };
    },
    onResize(cb) {
      resizeListeners.add(cb);
      return {
        dispose: () => resizeListeners.delete(cb),
      };
    },
    _core: core,
  };

  // xterm itself calls updateCompositionElements() on every render
  renderListeners.add(() => {
    core._compositionHelper.updateCompositionElements();
  });

  return {
    container,
    textarea,
    compositionView,
    terminal,
    syncSpy,
    origUpdateSpy,
    getBoundingClientRectSpy,
    triggerRender: () => {
      for (const cb of renderListeners) {
        cb({ start: 0, end: 23 });
      }
    },
    triggerResize: (cols: number, rows: number) => {
      terminal.cols = cols;
      for (const cb of resizeListeners) {
        cb({ cols, rows });
      }
    },
    flushFrame: () => {
      const entries = Array.from(pendingFrames.entries());
      pendingFrames.clear();
      for (const [, cb] of entries) {
        cb(performance.now());
      }
    },
    setCursor: (x: number, y: number, hidden?: boolean) => {
      state.x = x;
      state.y = y;
      if (hidden !== undefined) {
        state.isCursorHidden = hidden;
      }
    },
    cleanup: () => {
      textarea.removeEventListener('compositionstart', onXtermCompositionStart);
      textarea.removeEventListener('compositionupdate', onXtermCompositionUpdate);
      textarea.removeEventListener('compositionend', onXtermCompositionEnd);
      container.remove();
    },
    // Helper fields bound below
    _pendingFrames: pendingFrames,
    _nextFrameId: () => nextFrameId++,
  } as MockTerminalHarness & {
    _pendingFrames: Map<number, FrameRequestCallback>;
    _nextFrameId: () => number;
  };
}

function attachWithHarness(harness: MockTerminalHarness, onCompositionEnd?: () => void) {
  const internal = harness as MockTerminalHarness & {
    _pendingFrames: Map<number, FrameRequestCallback>;
    _nextFrameId: () => number;
  };
  return attachTerminalImeGuard(harness.terminal, harness.container, {
    onCompositionEnd,
    requestFrame: (cb) => {
      const id = internal._nextFrameId();
      internal._pendingFrames.set(id, cb);
      return id;
    },
    cancelFrame: (id) => {
      internal._pendingFrames.delete(id);
    },
  });
}

describe('terminalImeGuard', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it('coalesces rapid cursor moves onto rAF and ignores transient hidden-cursor positions', () => {
    const h = createMockHarness(5, 10, false);
    const guard = attachWithHarness(h);

    try {
      // Initial rAF sync places textarea at visible cursor (5, 10) -> (40px, 200px)
      h.flushFrame();
      expect(h.syncSpy).toHaveBeenCalledTimes(1);
      expect(h.textarea.style.left).toBe('40px');
      expect(h.textarea.style.top).toBe('200px');

      // Simulated tmux redraw: cursor hidden, jumps to spinner at (0, 2)
      h.setCursor(0, 2, true);
      h.terminal._core?._syncTextArea?.();
      h.terminal._core?._syncTextArea?.();
      h.flushFrame();

      // Must NOT move textarea while cursor is hidden
      expect(h.syncSpy).toHaveBeenCalledTimes(1);
      expect(h.textarea.style.left).toBe('40px');
      expect(h.textarea.style.top).toBe('200px');

      // Redraw finishes: prompt shifted down to (5, 11) and cursor shown again (CSI ? 25 h -> onRender)
      h.setCursor(5, 11, false);
      h.triggerRender();
      h.flushFrame();

      expect(h.syncSpy).toHaveBeenCalledTimes(2);
      expect(h.textarea.style.left).toBe('40px');
      expect(h.textarea.style.top).toBe('220px');

      // Subsequent renders at the exact same cursor position do not re-invoke _syncTextArea
      h.triggerRender();
      h.flushFrame();
      expect(h.syncSpy).toHaveBeenCalledTimes(2);
    } finally {
      guard.dispose();
      h.cleanup();
    }
  });

  it('locks IME anchor during composition and ignores background onRender churn', () => {
    vi.useFakeTimers();
    const onCompEnd = vi.fn();
    const h = createMockHarness(6, 15, false);
    const guard = attachWithHarness(h, onCompEnd);

    try {
      h.flushFrame();
      expect(h.textarea.style.left).toBe('48px');
      expect(h.textarea.style.top).toBe('300px');

      // Start Chinese IME composition at (6, 15) -> (48px, 300px)
      h.textarea.dispatchEvent(new Event('compositionstart'));
      expect(guard.isComposing()).toBe(true);
      expect(h.container.classList.contains('ime-anchor-locked')).toBe(true);
      expect(h.container.style.getPropertyValue('--ime-lock-left')).toBe('48px');
      expect(h.container.style.getPropertyValue('--ime-lock-top')).toBe('300px');

      // First pinyin input updates preedit text & width at the locked anchor
      const updateEv1 = new Event('compositionupdate') as CompositionEvent;
      Object.defineProperty(updateEv1, 'data', { value: 'ni' });
      h.textarea.dispatchEvent(updateEv1);
      vi.advanceTimersByTime(10);

      expect(h.compositionView.style.left).toBe('48px');
      expect(h.compositionView.style.top).toBe('300px');
      expect(h.textarea.style.left).toBe('48px');
      expect(h.textarea.style.top).toBe('300px');

      const measureCountBeforeSpam = h.getBoundingClientRectSpy.mock.calls.length;

      // Background tmux streaming jumps logical cursor around and fires many onRender frames
      for (let i = 0; i < 20; i++) {
        h.setCursor(i % 40, i % 10, i % 2 === 0);
        h.terminal._core?._syncTextArea?.();
        h.triggerRender();
      }
      h.flushFrame();

      // Anchor remains rock-solid and zero extra reflow measurements occur
      expect(h.compositionView.style.left).toBe('48px');
      expect(h.compositionView.style.top).toBe('300px');
      expect(h.textarea.style.left).toBe('48px');
      expect(h.textarea.style.top).toBe('300px');
      expect(h.getBoundingClientRectSpy.mock.calls.length).toBe(measureCountBeforeSpam);

      // Next pinyin keystroke still updates width at the locked anchor
      const updateEv2 = new Event('compositionupdate') as CompositionEvent;
      Object.defineProperty(updateEv2, 'data', { value: 'nihao' });
      h.textarea.dispatchEvent(updateEv2);
      expect(h.textarea.style.width).toBe('50px');
      expect(h.textarea.style.left).toBe('48px');
      expect(h.textarea.style.top).toBe('300px');

      // Composition finishes: unlocks CSS, invokes callback, and syncs to new visible cursor
      h.setCursor(10, 15, false);
      h.textarea.dispatchEvent(new Event('compositionend'));
      expect(guard.isComposing()).toBe(false);
      expect(h.container.classList.contains('ime-anchor-locked')).toBe(false);
      expect(onCompEnd).toHaveBeenCalledTimes(1);

      h.flushFrame();
      expect(h.textarea.style.left).toBe('80px');
      expect(h.textarea.style.top).toBe('300px');
    } finally {
      guard.dispose();
      h.cleanup();
    }
  });

  it('anchors at last visible cursor if composition starts mid-hidden-cursor redraw', () => {
    const h = createMockHarness(4, 12, false);
    const guard = attachWithHarness(h);

    try {
      h.flushFrame();
      expect(h.textarea.style.left).toBe('32px');
      expect(h.textarea.style.top).toBe('240px');

      // Mid-redraw: cursor hidden and parked at row 0
      h.setCursor(0, 0, true);
      h.textarea.dispatchEvent(new Event('compositionstart'));

      // Should lock to last valid visible position (32px, 240px), NOT (0px, 0px)
      expect(h.container.style.getPropertyValue('--ime-lock-left')).toBe('32px');
      expect(h.container.style.getPropertyValue('--ime-lock-top')).toBe('240px');
      expect(h.textarea.style.left).toBe('32px');
      expect(h.textarea.style.top).toBe('240px');
    } finally {
      guard.dispose();
      h.cleanup();
    }
  });

  it('falls back to current cell for permanently hidden-cursor TUIs that never showed cursor', () => {
    const h = createMockHarness(3, 18, true);
    const guard = attachWithHarness(h);

    try {
      h.flushFrame();
      // Initially stayed offscreen because cursor was never visible
      expect(h.textarea.style.left).toBe('-9999em');

      // User starts composing -> anchors cleanly at current cell (24px, 360px) instead of -9999em
      h.textarea.dispatchEvent(new Event('compositionstart'));
      expect(h.textarea.style.left).toBe('24px');
      expect(h.textarea.style.top).toBe('360px');
      expect(h.textarea.style.height).toBe('20px');
    } finally {
      guard.dispose();
      h.cleanup();
    }
  });

  it('restores original xterm core methods on dispose', () => {
    const h = createMockHarness(1, 1, false);
    const origSync = h.terminal._core?._syncTextArea;
    const origUpdate = h.terminal._core?._compositionHelper?.updateCompositionElements;

    const guard = attachWithHarness(h);
    expect(h.terminal._core?._syncTextArea).not.toBe(origSync);
    expect(h.terminal._core?._compositionHelper?.updateCompositionElements).not.toBe(origUpdate);

    guard.dispose();
    expect(h.terminal._core?._syncTextArea).toBe(origSync);
    expect(h.terminal._core?._compositionHelper?.updateCompositionElements).toBe(origUpdate);
    h.cleanup();
  });
});

describe('commits without compositionstart (WebKitGTK)', () => {
  function setup() {
    const h = createMockHarness();
    const input = vi.fn();
    h.terminal.input = input;
    // Registered before the guard, like xterm's own listener.
    const xtermEnd = vi.fn();
    h.textarea.addEventListener('compositionend', xtermEnd);
    const guard = attachTerminalImeGuard(h.terminal, h.container);
    const key229 = () =>
      h.textarea.dispatchEvent(new KeyboardEvent('keydown', { keyCode: 229 } as KeyboardEventInit));
    const composition = (type: string, data = '') =>
      h.textarea.dispatchEvent(new CompositionEvent(type, { data, bubbles: true }));
    return { h, input, xtermEnd, guard, key229, composition };
  }

  it('hides the unpaired compositionend: xterm already sends the text for keydown 229', () => {
    const { h, input, xtermEnd, guard, key229, composition } = setup();
    key229();
    composition('compositionend', '中文');
    expect(xtermEnd).not.toHaveBeenCalled();
    expect(input).not.toHaveBeenCalled();
    guard.dispose();
    h.cleanup();
  });

  it('sends a commit that no key announced exactly once', async () => {
    const { h, input, xtermEnd, guard, key229, composition } = setup();
    key229();
    await new Promise((resolve) => setTimeout(resolve, 5));
    composition('compositionend', '号');
    expect(xtermEnd).not.toHaveBeenCalled();
    expect(input.mock.calls).toEqual([['号', true]]);
    guard.dispose();
    h.cleanup();
  });

  it('leaves regular composition sessions to xterm, also when blur came first', () => {
    const { h, input, xtermEnd, guard, composition } = setup();
    composition('compositionstart');
    composition('compositionupdate', 'ni');
    composition('compositionend', '你');
    expect(xtermEnd).toHaveBeenCalledTimes(1);

    composition('compositionstart');
    h.textarea.dispatchEvent(new FocusEvent('blur'));
    composition('compositionend', '好');
    expect(xtermEnd).toHaveBeenCalledTimes(2);
    expect(input).not.toHaveBeenCalled();
    guard.dispose();
    h.cleanup();
  });
});
