import { describe, expect, it } from 'vitest';
import {
  MAX_WS_INPUT_CHUNK_BYTES,
  chunkBinaryBytes,
  chunkUtf8Text,
  handleClosedControlMessage,
  shouldScheduleAutoReconnect,
  type TerminalClosedKind,
} from './terminalTransport';

function concatBytes(chunks: Uint8Array[]): Uint8Array {
  const total = chunks.reduce((sum, c) => sum + c.byteLength, 0);
  const out = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    out.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return out;
}

describe('chunkUtf8Text (H-03 large paste UTF-8 chunking)', () => {
  it('returns empty array for empty text and single chunk for small text', () => {
    expect(chunkUtf8Text('')).toEqual([]);
    const chunks = chunkUtf8Text('hello 世界 🚀');
    expect(chunks).toHaveLength(1);
    expect(new TextDecoder('utf-8', { fatal: true }).decode(chunks[0])).toBe('hello 世界 🚀');
  });

  it('chunks >32 KiB ASCII + CJK + emoji/surrogate-pair payload into <=16 KiB valid UTF-8 frames', () => {
    // Mix 1-byte ASCII, 2-byte Latin/accent, 3-byte CJK, 4-byte emoji (UTF-16 surrogate pairs),
    // and bracketed paste wrappers exceeding 48 KiB total UTF-8 bytes.
    const unit = 'line-é-中文日志内容-🚀👨‍💻-end\n';
    const payload = `\x1b[200~${unit.repeat(1200)}\x1b[201~`;
    const totalBytes = new TextEncoder().encode(payload).byteLength;
    expect(totalBytes).toBeGreaterThan(32 * 1024);

    const chunks = chunkUtf8Text(payload, MAX_WS_INPUT_CHUNK_BYTES);
    expect(chunks.length).toBeGreaterThanOrEqual(3);

    const fatalDecoder = new TextDecoder('utf-8', { fatal: true });
    let reconstructed = '';
    for (const chunk of chunks) {
      expect(chunk.byteLength).toBeGreaterThan(0);
      expect(chunk.byteLength).toBeLessThanOrEqual(MAX_WS_INPUT_CHUNK_BYTES);
      // Fatal UTF-8 decode throws if any multi-byte character or surrogate pair was split.
      reconstructed += fatalDecoder.decode(chunk);
    }
    expect(reconstructed).toBe(payload);
    expect(Array.from(concatBytes(chunks))).toEqual(Array.from(new TextEncoder().encode(payload)));
  });

  it('never splits 3-byte CJK or 4-byte emoji at tight boundaries', () => {
    const cjkAndEmoji = '汉🚀字😀测🎉试🔥'.repeat(20);
    for (const limit of [4, 5, 6, 7, 10, 15]) {
      const chunks = chunkUtf8Text(cjkAndEmoji, limit);
      const fatalDecoder = new TextDecoder('utf-8', { fatal: true });
      let rebuilt = '';
      for (const chunk of chunks) {
        expect(chunk.byteLength).toBeGreaterThan(0);
        expect(chunk.byteLength).toBeLessThanOrEqual(limit);
        rebuilt += fatalDecoder.decode(chunk);
      }
      expect(rebuilt).toBe(cjkAndEmoji);
    }
  });

  it('handles pathological tiny limits (<4 bytes) without splitting codepoints or looping', () => {
    const emojiText = '🚀汉a😀';
    const chunks = chunkUtf8Text(emojiText, 2);
    const fatalDecoder = new TextDecoder('utf-8', { fatal: true });
    expect(chunks.map((c) => fatalDecoder.decode(c))).toEqual(['🚀', '汉', 'a', '😀']);
  });

  it('chunks raw binary buffers into <= maxChunkBytes slices', () => {
    const raw = new Uint8Array(40_000);
    for (let i = 0; i < raw.length; i += 1) {
      raw[i] = i & 0xff;
    }
    const chunks = chunkBinaryBytes(raw, MAX_WS_INPUT_CHUNK_BYTES);
    expect(chunks).toHaveLength(3);
    expect(chunks[0].byteLength).toBe(MAX_WS_INPUT_CHUNK_BYTES);
    expect(chunks[1].byteLength).toBe(MAX_WS_INPUT_CHUNK_BYTES);
    expect(chunks[2].byteLength).toBe(40_000 - 2 * MAX_WS_INPUT_CHUNK_BYTES);
    expect(concatBytes(chunks)).toEqual(raw);
  });
});

describe('handleClosedControlMessage & reconnect policy (H-05 detached vs session_ended)', () => {
  it('classifies detached separately from session_ended and stops auto-reconnect', () => {
    const detached = handleClosedControlMessage('detached');
    expect(detached.closedKind).toBe('detached');
    expect(detached.shouldAutoReconnect).toBe(false);
    expect(detached.shouldRefreshTree).toBe(false);
    expect(detached.terminalNotice).toContain('重新连接');
    expect(shouldScheduleAutoReconnect(false, detached.closedKind)).toBe(false);

    const ended = handleClosedControlMessage('session_ended');
    expect(ended.closedKind).toBe('ended');
    expect(ended.shouldAutoReconnect).toBe(false);
    expect(ended.shouldRefreshTree).toBe(true);
    expect(ended.terminalNotice).toContain('session_ended');
    expect(shouldScheduleAutoReconnect(false, ended.closedKind)).toBe(false);

    const unknown = handleClosedControlMessage(undefined);
    expect(unknown.closedKind).toBe('ended');
    expect(unknown.shouldRefreshTree).toBe(true);
    expect(shouldScheduleAutoReconnect(false, unknown.closedKind)).toBe(false);
  });

  it('allows auto-reconnect only for unexpected drops while mounted and not detached/ended', () => {
    const states: Array<[boolean, TerminalClosedKind, boolean]> = [
      [false, 'none', true],
      [false, 'detached', false],
      [false, 'ended', false],
      [true, 'none', false],
      [true, 'detached', false],
      [true, 'ended', false],
    ];
    for (const [destroyed, kind, want] of states) {
      expect(shouldScheduleAutoReconnect(destroyed, kind)).toBe(want);
    }
  });
});
