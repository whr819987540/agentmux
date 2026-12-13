export const MAX_WS_INPUT_CHUNK_BYTES = 16 * 1024;

export type TerminalClosedKind = 'none' | 'detached' | 'ended';

export interface ClosedControlResult {
  closedKind: Exclude<TerminalClosedKind, 'none'>;
  shouldAutoReconnect: false;
  shouldRefreshTree: boolean;
  terminalNotice: string;
}

/**
 * Encodes UTF-8 text and splits oversized payloads into chunks of at most
 * `maxChunkBytes` UTF-8 bytes without ever splitting a multi-byte UTF-8
 * character (such as CJK characters or 4-byte emoji / surrogate pairs).
 */
export function chunkUtf8Text(
  text: string,
  maxChunkBytes = MAX_WS_INPUT_CHUNK_BYTES,
  encoder = new TextEncoder(),
): Uint8Array[] {
  if (!text) return [];
  const limit =
    Number.isFinite(maxChunkBytes) && maxChunkBytes > 0
      ? Math.floor(maxChunkBytes)
      : MAX_WS_INPUT_CHUNK_BYTES;

  const encoded = encoder.encode(text);
  if (encoded.byteLength <= limit) {
    return [encoded];
  }

  const chunks: Uint8Array[] = [];
  let offset = 0;
  while (offset < encoded.byteLength) {
    let end = Math.min(offset + limit, encoded.byteLength);
    if (end < encoded.byteLength) {
      // Back up off any UTF-8 continuation bytes (10xxxxxx) so every slice
      // starts and ends on a valid UTF-8 codepoint boundary.
      while (end > offset && (encoded[end] & 0xc0) === 0x80) {
        end -= 1;
      }
      // If a caller supplied a limit smaller than a single multi-byte sequence
      // (e.g. limit < 4 for a 4-byte emoji), advance to the end of that sequence
      // so we never split it or loop indefinitely.
      if (end === offset) {
        end = offset + 1;
        while (end < encoded.byteLength && (encoded[end] & 0xc0) === 0x80) {
          end += 1;
        }
      }
    }
    chunks.push(encoded.slice(offset, end));
    offset = end;
  }
  return chunks;
}

/**
 * Splits a raw binary byte array into chunks of at most `maxChunkBytes`.
 */
export function chunkBinaryBytes(
  bytes: Uint8Array,
  maxChunkBytes = MAX_WS_INPUT_CHUNK_BYTES,
): Uint8Array[] {
  if (bytes.byteLength === 0) return [];
  const limit =
    Number.isFinite(maxChunkBytes) && maxChunkBytes > 0
      ? Math.floor(maxChunkBytes)
      : MAX_WS_INPUT_CHUNK_BYTES;

  if (bytes.byteLength <= limit) {
    return [bytes];
  }

  const chunks: Uint8Array[] = [];
  for (let offset = 0; offset < bytes.byteLength; offset += limit) {
    chunks.push(bytes.slice(offset, Math.min(offset + limit, bytes.byteLength)));
  }
  return chunks;
}

/**
 * Classifies server `{"type":"closed","reason":...}` control frames,
 * distinguishing another client taking over (`detached`) from true session exit (`session_ended`).
 */
export function handleClosedControlMessage(reason?: string): ClosedControlResult {
  if (reason === 'detached') {
    return {
      closedKind: 'detached',
      shouldAutoReconnect: false,
      shouldRefreshTree: false,
      terminalNotice:
        '\r\n\x1b[33m[agentmux] 终端已被其他客户端接管，已暂停自动重连（点击下方「重新连接」恢复）\x1b[0m\r\n',
    };
  }
  return {
    closedKind: 'ended',
    shouldAutoReconnect: false,
    shouldRefreshTree: true,
    terminalNotice: `\r\n\x1b[90m[agentmux] terminal closed (${reason || 'ended'})\x1b[0m\r\n`,
  };
}

/**
 * Returns whether `ws.onclose` should schedule an automatic backoff reconnect.
 * Both `detached` and `ended` stop auto-reconnecting so a detached client never
 * enters an infinite tug-of-war loop with another attached client.
 */
export function shouldScheduleAutoReconnect(
  destroyed: boolean,
  closedKind: TerminalClosedKind,
): boolean {
  return !destroyed && closedKind === 'none';
}
