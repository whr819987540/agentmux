import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createTerminalSyncCoalescer } from './terminalSyncCoalescer';

const enc = new TextEncoder();
const dec = new TextDecoder();

const BSU = '\x1b[?2026h';
const ESU = '\x1b[?2026l';

describe('terminalSyncCoalescer', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('merges a multi-chunk DEC 2026 synchronized frame into a single atomic flush on ESU', () => {
    const flushed: string[] = [];
    const coalescer = createTerminalSyncCoalescer({
      onFlush: (chunk) => flushed.push(dec.decode(chunk)),
      microBatchMs: 6,
      syncTimeoutMs: 45,
    });

    coalescer.push(enc.encode(`${BSU}\x1b[?25l\x1b[1;1Hspinner`));
    expect(coalescer.isInSync).toBe(true);
    expect(flushed).toEqual([]);

    vi.advanceTimersByTime(10);
    expect(flushed).toEqual([]);

    coalescer.push(enc.encode(`\x1b[20;5H\x1b[?25h${ESU}`));
    expect(coalescer.isInSync).toBe(false);
    expect(flushed).toEqual([`${BSU}\x1b[?25l\x1b[1;1Hspinner\x1b[20;5H\x1b[?25h${ESU}`]);

    coalescer.dispose();
  });

  it('handles BSU and ESU sequences split across arbitrary byte boundaries', () => {
    const flushed: string[] = [];
    const coalescer = createTerminalSyncCoalescer({
      onFlush: (chunk) => flushed.push(dec.decode(chunk)),
      microBatchMs: 6,
      syncTimeoutMs: 45,
    });

    // Split BSU mid-sequence across two chunks
    coalescer.push(enc.encode('\x1b[?20'));
    coalescer.push(enc.encode('26hFRAME_BODY\x1b[?202'));
    expect(coalescer.isInSync).toBe(true);
    expect(flushed).toEqual([]);

    // Complete ESU in next chunk
    coalescer.push(enc.encode('6l'));
    expect(coalescer.isInSync).toBe(false);
    expect(flushed).toEqual([`${BSU}FRAME_BODY${ESU}`]);

    coalescer.dispose();
  });

  it('flushes completed sync frame immediately while buffering a trailing next sync frame', () => {
    const flushed: string[] = [];
    const coalescer = createTerminalSyncCoalescer({
      onFlush: (chunk) => flushed.push(dec.decode(chunk)),
      microBatchMs: 6,
      syncTimeoutMs: 45,
    });

    coalescer.push(enc.encode(`${BSU}frame1${ESU}${BSU}frame2-part1`));
    expect(flushed).toEqual([`${BSU}frame1${ESU}`]);
    expect(coalescer.isInSync).toBe(true);

    coalescer.push(enc.encode(`-part2${ESU}`));
    expect(coalescer.isInSync).toBe(false);
    expect(flushed).toEqual([`${BSU}frame1${ESU}`, `${BSU}frame2-part1-part2${ESU}`]);

    coalescer.dispose();
  });

  it('coalesces non-synchronized burst chunks within microBatchMs into one flush', () => {
    const flushed: string[] = [];
    const coalescer = createTerminalSyncCoalescer({
      onFlush: (chunk) => flushed.push(dec.decode(chunk)),
      microBatchMs: 6,
      syncTimeoutMs: 45,
    });

    coalescer.push(enc.encode('abc'));
    vi.advanceTimersByTime(2);
    coalescer.push(enc.encode('def'));
    vi.advanceTimersByTime(2);
    coalescer.push(enc.encode('ghi'));
    expect(flushed).toEqual([]);

    vi.advanceTimersByTime(3);
    expect(flushed).toEqual(['abcdefghi']);

    coalescer.dispose();
  });

  it('force-flushes an unclosed DEC 2026 block after syncTimeoutMs without starving', () => {
    const flushed: string[] = [];
    const coalescer = createTerminalSyncCoalescer({
      onFlush: (chunk) => flushed.push(dec.decode(chunk)),
      microBatchMs: 6,
      syncTimeoutMs: 45,
    });

    coalescer.push(enc.encode(`${BSU}stuck-part1`));
    vi.advanceTimersByTime(25);
    coalescer.push(enc.encode('-stuck-part2'));
    expect(flushed).toEqual([]);

    // Timer was NOT reset by intermediate chunk, so 20ms later total 45ms elapses
    vi.advanceTimersByTime(20);
    expect(coalescer.isInSync).toBe(false);
    expect(flushed).toEqual([`${BSU}stuck-part1-stuck-part2`]);

    coalescer.dispose();
  });

  it('force-flushes when buffered bytes exceed maxSyncBytes', () => {
    const flushed: Uint8Array[] = [];
    const coalescer = createTerminalSyncCoalescer({
      onFlush: (chunk) => flushed.push(chunk),
      microBatchMs: 6,
      syncTimeoutMs: 45,
      maxSyncBytes: 32,
    });

    coalescer.push(enc.encode(`${BSU}${'x'.repeat(30)}`));
    expect(flushed.length).toBe(1);
    expect(coalescer.isInSync).toBe(false);

    coalescer.dispose();
  });

  it('supports manual flush, reset, and dispose cleanly', () => {
    const flushed: string[] = [];
    const coalescer = createTerminalSyncCoalescer({
      onFlush: (chunk) => flushed.push(dec.decode(chunk)),
      microBatchMs: 6,
      syncTimeoutMs: 45,
    });

    coalescer.push(enc.encode(`${BSU}tail`));
    coalescer.flush();
    expect(flushed).toEqual([`${BSU}tail`]);

    coalescer.push(enc.encode('dropped-on-reset'));
    coalescer.reset();
    vi.advanceTimersByTime(100);
    expect(flushed).toEqual([`${BSU}tail`]);

    coalescer.dispose();
    coalescer.push(enc.encode('after-dispose'));
    vi.advanceTimersByTime(100);
    expect(flushed).toEqual([`${BSU}tail`]);
  });
});
