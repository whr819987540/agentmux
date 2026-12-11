import { describe, expect, it } from 'vitest';
import {
  CSI_U_SHIFT_ENTER,
  CTRL_C_SEQ,
  decideCtrlC,
  extractPastePayload,
  formatUploadedPathForTerminal,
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
});
