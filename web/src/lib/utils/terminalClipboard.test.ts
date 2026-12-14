import { describe, expect, it, vi } from 'vitest';
import type { ClipboardSelectionType } from '@xterm/addon-clipboard';
import { createTerminalClipboardProvider, type TextClipboard } from './terminalClipboard';

function fakeClipboard(overrides: Partial<TextClipboard> = {}): TextClipboard & {
  readText: ReturnType<typeof vi.fn>;
  writeText: ReturnType<typeof vi.fn>;
} {
  return {
    readText: vi.fn(async () => 'from clipboard'),
    writeText: vi.fn(async () => {}),
    ...overrides,
  } as never;
}

const sel = (s: string) => s as ClipboardSelectionType;

describe('createTerminalClipboardProvider (OSC 52)', () => {
  it('writes the empty selection target tmux sends', async () => {
    const clipboard = fakeClipboard();
    const provider = createTerminalClipboardProvider(() => clipboard);

    await provider.writeText(sel(''), 'hello world');

    expect(clipboard.writeText).toHaveBeenCalledWith('hello world');
  });

  it('writes every other target to the one browser clipboard', async () => {
    const clipboard = fakeClipboard();
    const provider = createTerminalClipboardProvider(() => clipboard);

    for (const target of ['c', 'p', 's', 's0', 'pc']) {
      await provider.writeText(sel(target), `text-${target}`);
    }

    expect(clipboard.writeText.mock.calls.map((c) => c[0])).toEqual([
      'text-c',
      'text-p',
      'text-s',
      'text-s0',
      'text-pc',
    ]);
  });

  it('swallows a rejected clipboard write', async () => {
    const clipboard = fakeClipboard({
      writeText: vi.fn(async () => {
        throw new DOMException('Document is not focused.', 'NotAllowedError');
      }),
    });
    const provider = createTerminalClipboardProvider(() => clipboard);

    await expect(provider.writeText(sel(''), 'x')).resolves.toBeUndefined();
  });

  it('does nothing without a clipboard API', async () => {
    const provider = createTerminalClipboardProvider(() => undefined);

    await expect(provider.writeText(sel('c'), 'x')).resolves.toBeUndefined();
    await expect(provider.readText(sel('c'))).resolves.toBe('');
  });

  it('answers clipboard queries only for the c target', async () => {
    const clipboard = fakeClipboard();
    const provider = createTerminalClipboardProvider(() => clipboard);

    await expect(provider.readText(sel('c'))).resolves.toBe('from clipboard');
    await expect(provider.readText(sel(''))).resolves.toBe('');
    await expect(provider.readText(sel('p'))).resolves.toBe('');
    expect(clipboard.readText).toHaveBeenCalledTimes(1);
  });
});
