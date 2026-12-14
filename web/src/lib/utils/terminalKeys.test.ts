import { describe, expect, it, vi } from 'vitest';
import {
  CSI_U_SHIFT_ENTER,
  CTRL_C_SEQ,
  decideCtrlC,
  extractClipboardItemsPayload,
  extractPastePayload,
  formatUploadedPathForTerminal,
  getFontZoomDelta,
  handleGlobalFontZoomShortcut,
  handleGlobalJumpShortcut,
  handleTerminalFontZoomShortcut,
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
      getData: () => '',
    });
    expect(imagePaste).toEqual({ kind: 'files', files: [mockFile] });

    const textPaste = extractPastePayload({
      items: [],
      getData: (fmt) => (fmt === 'text/plain' ? 'ls -la' : ''),
    });
    expect(textPaste).toEqual({ kind: 'text', text: 'ls -la' });
  });

  it('R2-L-20: prefers non-empty text/plain over an accompanying bitmap and uploads images only without text', () => {
    const bitmap = new File(['png-bytes'], 'image.png', { type: 'image/png' });
    // Word / Excel / Feishu put a rendered bitmap next to the copied text
    const officeCopy = extractPastePayload({
      items: [
        { type: 'text/plain', getAsFile: () => null },
        { type: 'image/png', getAsFile: () => bitmap },
      ],
      files: [bitmap],
      getData: (fmt) => (fmt === 'text/plain' ? 'A1\tB1\nA2\tB2' : ''),
    });
    expect(officeCopy).toEqual({ kind: 'text', text: 'A1\tB1\nA2\tB2' });

    // Whitespace-only text does not count as text when an image is present
    const screenshotWithNewline = extractPastePayload({
      items: [{ type: 'image/png', getAsFile: () => bitmap }],
      getData: () => '\n',
    });
    expect(screenshotWithNewline).toEqual({ kind: 'files', files: [bitmap] });

    // ...but is still pasted when it is all there is
    expect(extractPastePayload({ items: [], getData: () => '  ' })).toEqual({
      kind: 'text',
      text: '  ',
    });

    // Image only via files
    expect(extractPastePayload({ files: [bitmap], getData: () => '' })).toEqual({
      kind: 'files',
      files: [bitmap],
    });
    expect(extractPastePayload({ items: [], getData: () => '' })).toEqual({ kind: 'empty' });
  });

  it('uploads files copied in a file manager, of any type, even next to text', () => {
    const pdf = new File(['%PDF'], 'report.pdf', { type: 'application/pdf' });
    const noType = new File(['x'], 'Makefile', { type: '' });
    const photo = new File(['jpg'], 'photo.jpg', { type: 'image/jpeg' });

    // Explorer copy of several files: all of them, images included, in order
    expect(
      extractPastePayload({ files: [pdf, photo, noType], getData: () => '' }),
    ).toEqual({ kind: 'files', files: [pdf, photo, noType] });

    // A file manager that also puts the names on the clipboard as text: files still win
    expect(
      extractPastePayload({ files: [noType], getData: (fmt) => (fmt === 'text/plain' ? 'Makefile' : '') }),
    ).toEqual({ kind: 'files', files: [noType] });

    // Only `items` populated: file-kind items are used, string items ignored
    expect(
      extractPastePayload({
        items: [
          { kind: 'string', type: 'text/plain', getAsFile: () => null },
          { kind: 'file', type: 'application/pdf', getAsFile: () => pdf },
        ],
        getData: () => '',
      }),
    ).toEqual({ kind: 'files', files: [pdf] });

    // Copied image files (not a rendered bitmap next to text) upload as files too
    expect(extractPastePayload({ files: [photo], getData: () => '' })).toEqual({
      kind: 'files',
      files: [photo],
    });
  });

  it('R2-L-20: async Clipboard API items also prefer text over images', async () => {
    const png = new Blob(['png'], { type: 'image/png' });
    const textBlob = (t: string) => new Blob([t], { type: 'text/plain' });

    const both = await extractClipboardItemsPayload([
      {
        types: ['image/png', 'text/plain'],
        getType: async (t) => (t === 'text/plain' ? textBlob('copied cell') : png),
      },
    ]);
    expect(both).toEqual({ kind: 'text', text: 'copied cell' });

    const imageOnly = await extractClipboardItemsPayload([
      { types: ['image/png'], getType: async () => png },
    ]);
    expect(imageOnly.kind).toBe('image');
    expect(imageOnly.kind === 'image' && imageOnly.type).toBe('image/png');

    const blankTextAndImage = await extractClipboardItemsPayload([
      {
        types: ['text/plain', 'image/png'],
        getType: async (t) => (t === 'text/plain' ? textBlob('   ') : png),
      },
    ]);
    expect(blankTextAndImage.kind).toBe('image');

    const unreadableText = await extractClipboardItemsPayload([
      {
        types: ['text/plain', 'image/png'],
        getType: async (t) => {
          if (t === 'text/plain') throw new Error('denied');
          return png;
        },
      },
    ]);
    expect(unreadableText.kind).toBe('image');

    expect(await extractClipboardItemsPayload([])).toEqual({ kind: 'empty' });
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

  it('detects Ctrl+ / Ctrl- font zoom shortcuts across main keyboard, numpad, and IME fallbacks', () => {
    // Zoom in variants
    expect(
      getFontZoomDelta({
        key: '=',
        code: 'Equal',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(1);

    expect(
      getFontZoomDelta({
        key: '+',
        code: 'Equal',
        ctrlKey: true,
        shiftKey: true,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(1);

    expect(
      getFontZoomDelta({
        key: '+',
        code: 'NumpadAdd',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(1);

    expect(
      getFontZoomDelta({
        key: 'Add',
        code: 'NumpadAdd',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(1);

    expect(
      getFontZoomDelta({
        key: 'Process',
        code: 'Equal',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
        isComposing: false,
      }),
    ).toBe(1);

    // Zoom out variants
    expect(
      getFontZoomDelta({
        key: '-',
        code: 'Minus',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(-1);

    expect(
      getFontZoomDelta({
        key: '-',
        code: 'NumpadSubtract',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(-1);

    expect(
      getFontZoomDelta({
        key: 'Subtract',
        code: 'NumpadSubtract',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(-1);

    expect(
      getFontZoomDelta({
        key: 'Process',
        code: 'Minus',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
        isComposing: false,
      }),
    ).toBe(-1);

    // Non-matching / protected shortcuts
    // Preserve Ctrl+Shift+- (Ctrl+_) for terminal readline Undo
    expect(
      getFontZoomDelta({
        key: '_',
        code: 'Minus',
        ctrlKey: true,
        shiftKey: true,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(0);

    // Ignore when Alt / AltGr or Meta is held
    expect(
      getFontZoomDelta({
        key: '=',
        code: 'Equal',
        ctrlKey: true,
        shiftKey: false,
        altKey: true,
        metaKey: false,
      }),
    ).toBe(0);

    expect(
      getFontZoomDelta({
        key: '+',
        code: 'Equal',
        ctrlKey: false,
        shiftKey: true,
        altKey: false,
        metaKey: true,
      }),
    ).toBe(0);

    // Ignore while IME composition is active
    expect(
      getFontZoomDelta({
        key: 'Process',
        code: 'Equal',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
        isComposing: true,
      }),
    ).toBe(0);

    // Ignore plain +/- without Ctrl
    expect(
      getFontZoomDelta({
        key: '+',
        code: 'Equal',
        ctrlKey: false,
        shiftKey: true,
        altKey: false,
        metaKey: false,
      }),
    ).toBe(0);
  });

  it('deduplicates Ctrl+ / Ctrl- zoom between terminal and global listeners while preventing browser zoom', () => {
    const onZoom = vi.fn();
    const child = document.createElement('textarea');
    const outside = document.createElement('div');
    document.body.appendChild(child);
    document.body.appendChild(outside);

    const onWindowBubble = (ev: KeyboardEvent) => {
      handleGlobalFontZoomShortcut(ev, onZoom);
    };
    const onTerminalKeyDown = (ev: KeyboardEvent) => {
      handleTerminalFontZoomShortcut(ev, onZoom);
    };

    child.addEventListener('keydown', onTerminalKeyDown);
    window.addEventListener('keydown', onWindowBubble);

    try {
      // 1. Inside terminal: fires once, stops propagation, prevents default
      const evInsidePlus = new KeyboardEvent('keydown', {
        key: '=',
        code: 'Equal',
        ctrlKey: true,
        bubbles: true,
        cancelable: true,
      });
      child.dispatchEvent(evInsidePlus);
      expect(onZoom).toHaveBeenCalledTimes(1);
      expect(onZoom).toHaveBeenLastCalledWith(1);
      expect(evInsidePlus.defaultPrevented).toBe(true);

      // 2. Non-keydown (keyup) returns true for xterm suppression without firing zoom again
      const evKeyUp = new KeyboardEvent('keyup', {
        key: '=',
        code: 'Equal',
        ctrlKey: true,
        bubbles: true,
        cancelable: true,
      });
      expect(handleTerminalFontZoomShortcut(evKeyUp, onZoom)).toBe(true);
      expect(onZoom).toHaveBeenCalledTimes(1);

      // 3. Even without stopPropagation, WeakSet deduplicates while keeping preventDefault
      const evUnstopped = new KeyboardEvent('keydown', {
        key: '-',
        code: 'Minus',
        ctrlKey: true,
        bubbles: true,
        cancelable: true,
      });
      evUnstopped.stopPropagation = () => {};
      expect(handleTerminalFontZoomShortcut(evUnstopped, onZoom)).toBe(true);
      expect(handleGlobalFontZoomShortcut(evUnstopped, onZoom)).toBe(false);
      expect(onZoom).toHaveBeenCalledTimes(2);
      expect(onZoom).toHaveBeenLastCalledWith(-1);

      // 4. Outside terminal: global handler prevents default browser zoom and fires once
      const evOutsideMinus = new KeyboardEvent('keydown', {
        key: '-',
        code: 'Minus',
        ctrlKey: true,
        bubbles: true,
        cancelable: true,
      });
      outside.dispatchEvent(evOutsideMinus);
      expect(evOutsideMinus.defaultPrevented).toBe(true);
      expect(onZoom).toHaveBeenCalledTimes(3);
      expect(onZoom).toHaveBeenLastCalledWith(-1);
    } finally {
      child.removeEventListener('keydown', onTerminalKeyDown);
      window.removeEventListener('keydown', onWindowBubble);
      child.remove();
      outside.remove();
    }
  });
});
