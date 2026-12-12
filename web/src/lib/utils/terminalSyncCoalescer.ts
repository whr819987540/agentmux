/**
 * DEC Private Mode 2026 (Synchronized Output) frame coalescer + micro-batcher
 * for PTY binary streams fed into xterm.js.
 *
 * When tmux/TUI emits `CSI ? 2026 h` (BSU) ... `CSI ? 2026 l` (ESU), buffering
 * the entire synchronized update and handing it to `term.write()` as one single
 * Uint8Array lets xterm.js parse the full hide -> redraw -> restore-cursor cycle
 * atomically inside a single `InputHandler.parse()` pass, preventing visual
 * cursor flicker and intermediate `_onCursorMove` / `_syncTextArea` jumps.
 *
 * Non-synchronized bursts are also merged within a short `microBatchMs` window
 * so split TCP/PTY chunks from the same screen repaint coalesce naturally.
 */

// ESC [ ? 2 0 2 6
const SYNC_PREFIX = new Uint8Array([0x1b, 0x5b, 0x3f, 0x32, 0x30, 0x32, 0x36]);
const BYTE_BSU_END = 0x68; // 'h'
const BYTE_ESU_END = 0x6c; // 'l'

export const DEFAULT_MICRO_BATCH_MS = 6;
export const DEFAULT_SYNC_TIMEOUT_MS = 45;
export const DEFAULT_MAX_SYNC_BYTES = 512 * 1024;

export interface TerminalSyncCoalescerOptions {
  /** Callback receiving each merged binary chunk ready for `term.write()`. */
  onFlush: (chunk: Uint8Array) => void;
  /** Coalescing window (ms) for regular non-DEC-2026 output bursts. Default: 6ms. */
  microBatchMs?: number;
  /** Upper bound (ms) to hold an unclosed DEC 2026 sync block. Default: 45ms. */
  syncTimeoutMs?: number;
  /** Upper bound (bytes) before forcing an immediate flush. Default: 512 KiB. */
  maxSyncBytes?: number;
}

export interface TerminalSyncCoalescer {
  push(chunk: Uint8Array): void;
  flush(): void;
  reset(): void;
  dispose(): void;
  readonly isInSync: boolean;
}

function concatUint8Arrays(chunks: Uint8Array[], totalBytes: number): Uint8Array {
  if (chunks.length === 1) {
    return chunks[0];
  }
  const merged = new Uint8Array(totalBytes);
  let offset = 0;
  for (const part of chunks) {
    merged.set(part, offset);
    offset += part.byteLength;
  }
  return merged;
}

export function createTerminalSyncCoalescer(
  options: TerminalSyncCoalescerOptions,
): TerminalSyncCoalescer {
  const {
    onFlush,
    microBatchMs = DEFAULT_MICRO_BATCH_MS,
    syncTimeoutMs = DEFAULT_SYNC_TIMEOUT_MS,
    maxSyncBytes = DEFAULT_MAX_SYNC_BYTES,
  } = options;

  let pendingChunks: Uint8Array[] = [];
  let pendingBytes = 0;
  let inSync = false;
  let prefixMatched = 0;
  let flushTimer: ReturnType<typeof setTimeout> | null = null;
  let timerKind: 'none' | 'micro' | 'sync' = 'none';
  let disposed = false;

  function clearFlushTimer(): void {
    if (flushTimer !== null) {
      clearTimeout(flushTimer);
      flushTimer = null;
    }
    timerKind = 'none';
  }

  function appendSegment(segment: Uint8Array): void {
    if (segment.byteLength === 0) return;
    pendingChunks.push(segment);
    pendingBytes += segment.byteLength;
  }

  function flushPending(): void {
    clearFlushTimer();
    if (pendingBytes === 0) {
      pendingChunks = [];
      return;
    }
    const merged = concatUint8Arrays(pendingChunks, pendingBytes);
    pendingChunks = [];
    pendingBytes = 0;
    if (!disposed) {
      onFlush(merged);
    }
  }

  function armTimer(): void {
    if (pendingBytes === 0 || disposed) {
      clearFlushTimer();
      return;
    }

    if (pendingBytes >= maxSyncBytes) {
      inSync = false;
      flushPending();
      return;
    }

    if (inSync) {
      if (timerKind === 'sync') return;
      clearFlushTimer();
      timerKind = 'sync';
      flushTimer = setTimeout(() => {
        flushTimer = null;
        timerKind = 'none';
        inSync = false;
        flushPending();
      }, syncTimeoutMs);
      return;
    }

    if (microBatchMs <= 0) {
      flushPending();
      return;
    }

    if (timerKind === 'micro') return;
    clearFlushTimer();
    timerKind = 'micro';
    flushTimer = setTimeout(() => {
      flushTimer = null;
      timerKind = 'none';
      flushPending();
    }, microBatchMs);
  }

  function push(chunk: Uint8Array): void {
    if (disposed || chunk.byteLength === 0) return;

    let segmentStart = 0;

    for (let i = 0; i < chunk.byteLength; i++) {
      const b = chunk[i];

      if (prefixMatched === SYNC_PREFIX.length) {
        if (b === BYTE_BSU_END) {
          prefixMatched = 0;
          if (!inSync) {
            inSync = true;
            if (timerKind === 'micro') {
              clearFlushTimer();
            }
          }
          continue;
        }
        if (b === BYTE_ESU_END) {
          prefixMatched = 0;
          if (inSync) {
            const end = i + 1;
            appendSegment(chunk.subarray(segmentStart, end));
            segmentStart = end;
            inSync = false;
            flushPending();
          }
          continue;
        }
        prefixMatched = b === SYNC_PREFIX[0] ? 1 : 0;
        continue;
      }

      if (b === SYNC_PREFIX[prefixMatched]) {
        prefixMatched += 1;
      } else {
        prefixMatched = b === SYNC_PREFIX[0] ? 1 : 0;
      }
    }

    if (segmentStart < chunk.byteLength) {
      appendSegment(chunk.subarray(segmentStart));
    }

    armTimer();
  }

  function flush(): void {
    if (disposed) return;
    inSync = false;
    flushPending();
  }

  function reset(): void {
    clearFlushTimer();
    pendingChunks = [];
    pendingBytes = 0;
    inSync = false;
    prefixMatched = 0;
  }

  function dispose(): void {
    disposed = true;
    reset();
  }

  return {
    push,
    flush,
    reset,
    dispose,
    get isInSync() {
      return inSync;
    },
  };
}
