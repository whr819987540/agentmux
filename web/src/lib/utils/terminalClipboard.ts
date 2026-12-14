import type { ClipboardSelectionType, IClipboardProvider } from '@xterm/addon-clipboard';

/**
 * OSC 52 clipboard provider for xterm's ClipboardAddon.
 *
 * tmux copies (mouse drag in copy mode, `copy-selection`, `set-buffer -w`, ...) with an
 * empty selection parameter: `ESC ] 52 ; ; <base64> BEL`. The addon's default
 * BrowserClipboardProvider writes only the `c` target and drops everything else, so text
 * selected in a pane whose program does not take the mouse itself (a plain shell, where
 * tmux turns the drag into copy mode) never reached the browser clipboard, while Claude
 * Code / agy, which handle the mouse and send `c`, did.
 *
 * A browser has a single clipboard, so every target writes to it, as Windows Terminal
 * does. Reading (an OSC 52 `?` query) stays limited to `c`, as with the default provider.
 */

/** The subset of `navigator.clipboard` the provider needs. */
export interface TextClipboard {
  readText(): Promise<string>;
  writeText(text: string): Promise<void>;
}

function browserClipboard(): TextClipboard | undefined {
  return typeof navigator !== 'undefined' ? navigator.clipboard : undefined;
}

export function createTerminalClipboardProvider(
  getClipboard: () => TextClipboard | undefined = browserClipboard,
): IClipboardProvider {
  return {
    readText(selection: ClipboardSelectionType): Promise<string> {
      const clipboard = getClipboard();
      if ((selection as string) !== 'c' || !clipboard) return Promise.resolve('');
      return clipboard.readText();
    },
    async writeText(_selection: ClipboardSelectionType, text: string): Promise<void> {
      const clipboard = getClipboard();
      if (!clipboard) return;
      try {
        await clipboard.writeText(text);
      } catch {
        // Document not focused or clipboard access denied: nothing to fall back to.
      }
    },
  };
}
