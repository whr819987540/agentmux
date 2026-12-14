export interface KeyLikeEvent {
  type?: string;
  key: string;
  code?: string;
  ctrlKey: boolean;
  shiftKey: boolean;
  altKey: boolean;
  metaKey: boolean;
  isComposing?: boolean;
  repeat?: boolean;
}

export const CSI_U_SHIFT_ENTER = '\x1b[13;2u';
export const CTRL_C_SEQ = '\x03';

/**
 * Detects Shift+Enter (without Ctrl/Alt/Meta) so xterm can forward CSI u `\x1b[13;2u`.
 */
export function isShiftEnter(ev: KeyLikeEvent): boolean {
  return (
    ev.key === 'Enter' &&
    ev.shiftKey &&
    !ev.ctrlKey &&
    !ev.altKey &&
    !ev.metaKey
  );
}

/**
 * Browser/WebView2 shortcuts that must be swallowed from browser default handling
 * and passed directly to the terminal (tmux / shell / CLI).
 */
export function isTerminalPassthroughShortcut(ev: KeyLikeEvent): boolean {
  if (ev.metaKey || ev.altKey) return false;
  if (!ev.ctrlKey) return false;
  const k = ev.key.toLowerCase();
  if (k === 'w' || k === 't' || k === 'n' || k === 'tab') {
    return true;
  }
  return false;
}

/**
 * Global cockpit shortcut to jump to the highest-priority pending node (`waiting_input` > `done`).
 * Matches Alt+N or Ctrl+Shift+U.
 */
export function isJumpUrgentShortcut(ev: KeyLikeEvent): boolean {
  const k = ev.key.toLowerCase();
  if (ev.altKey && !ev.ctrlKey && !ev.metaKey && !ev.shiftKey && k === 'n') {
    return true;
  }
  if (ev.ctrlKey && ev.shiftKey && !ev.altKey && !ev.metaKey && k === 'u') {
    return true;
  }
  return false;
}

export interface JumpEventLike extends KeyLikeEvent {
  preventDefault(): void;
  stopPropagation(): void;
}

export const handledJumpEvents = new WeakSet<object>();

/**
 * Handles jump-to-urgent inside TerminalPane (capture/custom key handler),
 * marking the event in handledJumpEvents, preventing default, and stopping propagation
 * so window-level listener never fires twice.
 */
export function handleTerminalJumpShortcut(
  ev: JumpEventLike,
  onJump: () => void,
): boolean {
  if (!isJumpUrgentShortcut(ev)) return false;
  if (ev.type === 'keydown') {
    handledJumpEvents.add(ev);
    ev.preventDefault();
    ev.stopPropagation();
    onJump();
  }
  return true;
}

/**
 * Handles jump-to-urgent at window level, deduplicating via handledJumpEvents
 * (rather than ev.defaultPrevented, so outer capture listeners like Tauri's
 * initialization_script calling preventDefault() do not suppress it).
 */
export function handleGlobalJumpShortcut(
  ev: Pick<
    KeyboardEvent,
    'key' | 'ctrlKey' | 'shiftKey' | 'altKey' | 'metaKey' | 'preventDefault'
  >,
  onJump: () => void,
): boolean {
  if (handledJumpEvents.has(ev)) return false;
  if (!isJumpUrgentShortcut(ev)) return false;
  handledJumpEvents.add(ev);
  ev.preventDefault();
  onJump();
  return true;
}

export type FontZoomDelta = -1 | 0 | 1;

/**
 * Detects Ctrl+ / Ctrl- terminal font zoom shortcuts.
 *
 * - Zoom in (+1): Ctrl+=, Ctrl+Shift+= (Ctrl++), Ctrl+NumpadAdd, or unshifted Ctrl++
 *   (plus IME fallback when key is 'Process'/'Unidentified' on code 'Equal' while not composing).
 * - Zoom out (-1): Ctrl+- or Ctrl+NumpadSubtract without Shift
 *   (preserving Ctrl+Shift+- / Ctrl+_ for terminal readline Undo).
 */
export function getFontZoomDelta(ev: KeyLikeEvent): FontZoomDelta {
  if (!ev.ctrlKey || ev.altKey || ev.metaKey) return 0;
  if (ev.isComposing) return 0;

  const key = ev.key;
  const code = ev.code ?? '';

  if (
    key === '+' ||
    key === '=' ||
    code === 'NumpadAdd' ||
    ((key === 'Process' || key === 'Unidentified') && code === 'Equal')
  ) {
    return 1;
  }

  if (
    !ev.shiftKey &&
    (key === '-' ||
      code === 'NumpadSubtract' ||
      ((key === 'Process' || key === 'Unidentified') && code === 'Minus'))
  ) {
    return -1;
  }

  return 0;
}

export const handledFontZoomEvents = new WeakSet<object>();

/**
 * Handles Ctrl+ / Ctrl- inside TerminalPane's custom key event handler:
 * prevents browser zoom, stops propagation, deduplicates via WeakSet,
 * and returns true on keydown/keypress/keyup so xterm suppresses the key.
 */
export function handleTerminalFontZoomShortcut(
  ev: JumpEventLike,
  onZoom: (delta: -1 | 1) => void,
): boolean {
  const delta = getFontZoomDelta(ev);
  if (delta === 0) return false;
  if (ev.type === 'keydown') {
    if (!handledFontZoomEvents.has(ev)) {
      handledFontZoomEvents.add(ev);
      onZoom(delta);
    }
    ev.preventDefault();
    ev.stopPropagation();
  }
  return true;
}

/**
 * Handles Ctrl+ / Ctrl- at window level, deduplicating via handledFontZoomEvents
 * while always preventing default browser page zoom.
 */
export function handleGlobalFontZoomShortcut(
  ev: Pick<
    KeyboardEvent,
    'key' | 'code' | 'ctrlKey' | 'shiftKey' | 'altKey' | 'metaKey' | 'isComposing' | 'preventDefault'
  >,
  onZoom: (delta: -1 | 1) => void,
): boolean {
  const delta = getFontZoomDelta(ev);
  if (delta === 0) return false;
  ev.preventDefault();
  if (handledFontZoomEvents.has(ev)) return false;
  handledFontZoomEvents.add(ev);
  onZoom(delta);
  return true;
}

export type CtrlCDecision =
  | { action: 'copy'; text: string }
  | { action: 'sigint'; sequence: string }
  | { action: 'ignore' };

/**
 * Smart Ctrl+C decision:
 * - Ctrl+C (without Shift/Alt/Meta) with active selection -> copy selection & clear.
 * - Ctrl+C without selection -> send `\x03` (SIGINT) to PTY.
 * - Ctrl+Shift+C -> copy if selection exists, otherwise ignore (do not send SIGINT).
 */
export function decideCtrlC(ev: KeyLikeEvent, hasSelection: boolean, selectionText: string): CtrlCDecision {
  if (!ev.ctrlKey || ev.altKey || ev.metaKey || ev.key.toLowerCase() !== 'c') {
    return { action: 'ignore' };
  }
  if (ev.shiftKey) {
    return hasSelection && selectionText ? { action: 'copy', text: selectionText } : { action: 'ignore' };
  }
  if (hasSelection && selectionText) {
    return { action: 'copy', text: selectionText };
  }
  return { action: 'sigint', sequence: CTRL_C_SEQ };
}

export function isCtrlV(ev: KeyLikeEvent): boolean {
  return ev.ctrlKey && !ev.altKey && !ev.metaKey && ev.key.toLowerCase() === 'v';
}

export interface ClipboardDataLike {
  items?: ArrayLike<{ type: string; kind?: string; getAsFile(): File | null }>;
  files?: ArrayLike<File>;
  getData?(format: string): string;
}

export type PastePayload =
  | { kind: 'text'; text: string }
  | { kind: 'files'; files: File[] }
  | { kind: 'empty' };

/** Clipboard text counts as present only when it has non-whitespace content. */
function hasPasteableText(text: string | null | undefined): text is string {
  return typeof text === 'string' && text.trim() !== '';
}

function isImageFile(file: File): boolean {
  return !!file.type && file.type.startsWith('image/');
}

/** Files on the clipboard: `files` when the browser fills it, else file-kind `items`. */
function clipboardFiles(data: ClipboardDataLike): File[] {
  const out: File[] = [];
  if (data.files) {
    for (let i = 0; i < data.files.length; i++) {
      if (data.files[i]) out.push(data.files[i]);
    }
  }
  if (out.length > 0 || !data.items) return out;
  for (let i = 0; i < data.items.length; i++) {
    const item = data.items[i];
    if (!item) continue;
    const isFileItem = item.kind ? item.kind === 'file' : !!item.type && item.type.startsWith('image/');
    if (!isFileItem) continue;
    const file = item.getAsFile();
    if (file) out.push(file);
  }
  return out;
}

/**
 * Extracts plain text or files from a paste event.
 *
 * - Files copied in a file manager (any non-image file on the clipboard) are uploaded,
 *   even when the clipboard also carries text such as their names.
 * - R2-L-20: otherwise non-empty `text/plain` wins. Office suites, spreadsheets and chat
 *   apps put a rendered bitmap next to the copied text; uploading that PNG instead of
 *   pasting the text is never what the user wants. Images are uploaded only without text.
 */
export function extractPastePayload(data: ClipboardDataLike | null | undefined): PastePayload {
  if (!data) return { kind: 'empty' };

  const text = data.getData ? data.getData('text/plain') : '';
  const files = clipboardFiles(data);
  if (files.some((f) => !isImageFile(f))) {
    return { kind: 'files', files };
  }
  if (hasPasteableText(text)) {
    return { kind: 'text', text };
  }
  if (files.length > 0) {
    return { kind: 'files', files };
  }
  if (text) {
    return { kind: 'text', text };
  }
  return { kind: 'empty' };
}

export interface ClipboardItemLike {
  types: ReadonlyArray<string>;
  getType(type: string): Promise<Blob>;
}

export type AsyncClipboardPayload =
  | { kind: 'text'; text: string }
  | { kind: 'image'; blob: Blob; type: string }
  | { kind: 'empty' };

async function readBlobText(blob: Blob): Promise<string> {
  if (typeof blob.text === 'function') return blob.text();
  if (typeof FileReader !== 'undefined') {
    return new Promise<string>((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(typeof reader.result === 'string' ? reader.result : '');
      reader.onerror = () => reject(reader.error);
      reader.readAsText(blob);
    });
  }
  return new Response(blob).text();
}

/**
 * R2-L-20: Same priority as `extractPastePayload` for the async Clipboard API
 * (`navigator.clipboard.read()`), used when a paste event carried no data.
 */
export async function extractClipboardItemsPayload(
  items: ReadonlyArray<ClipboardItemLike>,
): Promise<AsyncClipboardPayload> {
  for (const item of items) {
    if (!item.types.includes('text/plain')) continue;
    try {
      const text = await readBlobText(await item.getType('text/plain'));
      if (hasPasteableText(text)) {
        return { kind: 'text', text };
      }
    } catch {
      // unreadable text flavor: fall through to images
    }
  }
  for (const item of items) {
    const imgType = item.types.find((t) => t.startsWith('image/'));
    if (imgType) {
      return { kind: 'image', blob: await item.getType(imgType), type: imgType };
    }
  }
  return { kind: 'empty' };
}

/**
 * Quotes or formats an uploaded remote image path for terminal insertion.
 */
export function formatUploadedPathForTerminal(remotePath: string): string {
  if (!remotePath) return '';
  if (/[\s"'\\$`!()]/.test(remotePath)) {
    return `'${remotePath.replace(/'/g, "'\\''")}' `;
  }
  return `${remotePath} `;
}
