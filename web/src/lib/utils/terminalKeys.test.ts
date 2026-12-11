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

  it('invokes jump-to-urgent strictly once when handled inside terminal and bubbling to window', () => {
    const onJump = vi.fn();
    const child = document.createElement('textarea');
    document.body.appendChild(child);

    const onWindowKeyDown = (ev: KeyboardEvent) => {
      if (ev.defaultPrevented) return;
      handleGlobalJumpShortcut(ev, onJump);
    };
    child.addEventListener('keydown', (ev) => {
      handleTerminalJumpShortcut(ev, onJump);
    });
    window.addEventListener('keydown', onWindowKeyDown);

    try {
      const ev = new KeyboardEvent('keydown', {
        key: 'n',
        altKey: true,
        bubbles: true,
        cancelable: true,
      });
      child.dispatchEvent(ev);
      expect(onJump).toHaveBeenCalledTimes(1);
      expect(ev.defaultPrevented).toBe(true);

      // Even if propagation is not stopped by a caller, defaultPrevented blocks the second call
      const ev2 = new KeyboardEvent('keydown', {
        key: 'U',
        ctrlKey: true,
        shiftKey: true,
        bubbles: true,
        cancelable: true,
      });
      ev2.preventDefault();
      window.dispatchEvent(ev2);
      expect(onJump).toHaveBeenCalledTimes(1);
    } finally {
      window.removeEventListener('keydown', onWindowKeyDown);
      child.remove();
    }
  });
});
