import { describe, expect, it, vi } from 'vitest';
import {
  CSI_U_SHIFT_ENTER,
  CTRL_C_SEQ,
  decideCtrlC,
  extractPastePayload,
  formatUploadedPathForTerminal,
  handleGlobalJumpShortcut,
  handleTerminalJumpShortcut,
  isCtrlV,
  isJumpUrgentShortcut,
  isShiftEnter,
  isTerminalPassthroughShortcut,
} from './terminalKeys';

describe('terminalKeys', () => {
  it('detects Shift+Enter for CSI u mapping', () => {
    expect(
      isShiftEnter({
        key: 'Enter',
        shiftKey: true,
        ctrlKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(true);
    expect(CSI_U_SHIFT_ENTER).toBe('\x1b[13;2u');

    expect(
      isShiftEnter({
        key: 'Enter',
        shiftKey: false,
        ctrlKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(false);

    expect(
      isShiftEnter({
        key: 'Enter',
        shiftKey: true,
        ctrlKey: true,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(false);
  });

  it('detects Ctrl+W, Ctrl+T, Ctrl+N, Ctrl+Tab for terminal passthrough', () => {
    for (const key of ['w', 'W', 't', 'n', 'Tab']) {
      expect(
        isTerminalPassthroughShortcut({
          key,
          ctrlKey: true,
          shiftKey: false,
          altKey: false,
          metaKey: false,
        }),
      ).toBe(true);
    }

    expect(
      isTerminalPassthroughShortcut({
        key: 'c',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(false);
  });

  it('detects Alt+N and Ctrl+Shift+U for jump-to-urgent', () => {
    expect(
      isJumpUrgentShortcut({
        key: 'n',
        altKey: true,
        ctrlKey: false,
        shiftKey: false,
        metaKey: false,
      }),
    ).toBe(true);

    expect(
      isJumpUrgentShortcut({
        key: 'U',
        altKey: false,
        ctrlKey: true,
        shiftKey: true,
        metaKey: false,
      }),
    ).toBe(true);

    expect(
      isJumpUrgentShortcut({
        key: 'n',
        altKey: false,
        ctrlKey: true,
        shiftKey: false,
        metaKey: false,
      }),
    ).toBe(false);
  });

  it('implements smart Ctrl+C (copy when selected, SIGINT otherwise)', () => {
    const ev = {
      key: 'c',
      ctrlKey: true,
      shiftKey: false,
      altKey: false,
      metaKey: false,
    };

    expect(decideCtrlC(ev, true, 'hello world')).toEqual({
      action: 'copy',
      text: 'hello world',
    });

    expect(decideCtrlC(ev, false, '')).toEqual({
      action: 'sigint',
      sequence: CTRL_C_SEQ,
    });

    expect(
      decideCtrlC({ ...ev, shiftKey: true }, false, ''),
    ).toEqual({ action: 'ignore' });
  });

  it('identifies Ctrl+V and extracts image or text from paste payload', () => {
    expect(
      isCtrlV({
        key: 'v',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(true);

    const mockFile = new File(['png-bytes'], 'clip.png', { type: 'image/png' });
    const imagePaste = extractPastePayload({
      items: [
        {
          type: 'image/png',
          getAsFile: () => mockFile,
        },
      ],
      getData: () => 'ignored text',
    });
    expect(imagePaste).toEqual({ kind: 'image', file: mockFile });

    const textPaste = extractPastePayload({
      items: [],
      getData: (fmt) => (fmt === 'text/plain' ? 'ls -la' : ''),
    });
    expect(textPaste).toEqual({ kind: 'text', text: 'ls -la' });
  });

  it('formats uploaded image path safely for terminal insertion', () => {
    expect(formatUploadedPathForTerminal('/home/user/.local/share/agentmux/uploads/clip-1.png')).toBe(
      '/home/user/.local/share/agentmux/uploads/clip-1.png ',
    );
    expect(formatUploadedPathForTerminal('/tmp/my clip (1).png')).toBe(
      "'/tmp/my clip (1).png' ",
    );
  });

  it('invokes jump-to-urgent strictly once when handled inside terminal and preserves outer capture preventDefault outside terminal', () => {
    const onJump = vi.fn();
    const child = document.createElement('textarea');
    const outside = document.createElement('div');
    document.body.appendChild(child);
    document.body.appendChild(outside);

    // Simulates Tauri initialization_script capture listener calling preventDefault()
    const onWindowCapture = (ev: KeyboardEvent) => {
      if (isJumpUrgentShortcut(ev)) {
        ev.preventDefault();
      }
    };
    const onWindowBubble = (ev: KeyboardEvent) => {
      handleGlobalJumpShortcut(ev, onJump);
    };
    const onTerminalKeyDown = (ev: KeyboardEvent) => {
      handleTerminalJumpShortcut(ev, onJump);
    };

    window.addEventListener('keydown', onWindowCapture, true);
    child.addEventListener('keydown', onTerminalKeyDown);
    window.addEventListener('keydown', onWindowBubble);

    try {
      // 1. Inside TerminalPane: fires once and stops propagation
      const evInside = new KeyboardEvent('keydown', {
        key: 'n',
        altKey: true,
        bubbles: true,
        cancelable: true,
      });
      child.dispatchEvent(evInside);
      expect(onJump).toHaveBeenCalledTimes(1);
      expect(evInside.defaultPrevented).toBe(true);

      // 2. Even if stopPropagation were NOT called on a terminal-handled event, handledJumpEvents deduplicates
      const evUnstopped = new KeyboardEvent('keydown', {
        key: 'U',
        ctrlKey: true,
        shiftKey: true,
        bubbles: true,
        cancelable: true,
      });
      evUnstopped.stopPropagation = () => {};
      handleTerminalJumpShortcut(evUnstopped, onJump);
      handleGlobalJumpShortcut(evUnstopped, onJump);
      expect(onJump).toHaveBeenCalledTimes(2);

      // 3. Outside TerminalPane with capture listener calling preventDefault(): App bubble handler STILL fires once!
      const evOutside = new KeyboardEvent('keydown', {
        key: 'n',
        altKey: true,
        bubbles: true,
        cancelable: true,
      });
      outside.dispatchEvent(evOutside);
      expect(evOutside.defaultPrevented).toBe(true);
      expect(onJump).toHaveBeenCalledTimes(3);

      const evOutsideCtrlShiftU = new KeyboardEvent('keydown', {
        key: 'U',
        ctrlKey: true,
        shiftKey: true,
        bubbles: true,
        cancelable: true,
      });
      outside.dispatchEvent(evOutsideCtrlShiftU);
      expect(evOutsideCtrlShiftU.defaultPrevented).toBe(true);
      expect(onJump).toHaveBeenCalledTimes(4);
    } finally {
      window.removeEventListener('keydown', onWindowCapture, true);
      child.removeEventListener('keydown', onTerminalKeyDown);
      window.removeEventListener('keydown', onWindowBubble);
      child.remove();
      outside.remove();
    }
  });
});
