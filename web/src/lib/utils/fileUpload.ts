import { formatUploadedPathForTerminal } from './terminalKeys';

/** Per-file terminal upload limit (MiB); mirrors `store.DefaultUploadMaxMB` and its bounds. */
export const DEFAULT_UPLOAD_MAX_MB = 100;
export const MIN_UPLOAD_MAX_MB = 1;
export const MAX_UPLOAD_MAX_MB = 4096;

export function isValidUploadMaxMb(value: unknown): value is number {
  return (
    typeof value === 'number' &&
    Number.isInteger(value) &&
    value >= MIN_UPLOAD_MAX_MB &&
    value <= MAX_UPLOAD_MAX_MB
  );
}

/** The configured limit in MiB, falling back to the default for a missing or bad value. */
export function effectiveUploadMaxMb(value: number | null | undefined): number {
  return isValidUploadMaxMb(value) ? value : DEFAULT_UPLOAD_MAX_MB;
}

export function uploadLimitBytes(value: number | null | undefined): number {
  return effectiveUploadMaxMb(value) * 1024 * 1024;
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 1024) return `${Math.max(0, Math.round(bytes || 0))} B`;
  const units = ['KB', 'MB', 'GB'];
  let value = bytes / 1024;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return `${value >= 100 ? Math.round(value) : value.toFixed(1)} ${units[unit]}`;
}

/** True when a drag carries files from outside the page (not an in-page tree drag). */
export function hasDraggedFiles(types: ArrayLike<string> | null | undefined): boolean {
  return !!types && Array.from(types).includes('Files');
}

interface FileSystemEntryLike {
  isDirectory: boolean;
  name?: string;
}

export interface DroppedItemLike {
  kind: string;
  getAsFile(): File | null;
  webkitGetAsEntry?(): FileSystemEntryLike | null;
}

export interface DroppedDataLike {
  items?: ArrayLike<DroppedItemLike> | null;
  files?: ArrayLike<File> | null;
}

export interface DroppedFiles {
  files: File[];
  /** Names of dropped folders, which are not uploaded. */
  directories: string[];
}

/**
 * Collects the files of a drop. Must run synchronously inside the `drop` handler: the
 * DataTransfer items are emptied once the event returns. Folders show up as zero-byte
 * `File`s that cannot be read, so they are reported separately instead of uploaded.
 */
export function collectDroppedFiles(data: DroppedDataLike | null | undefined): DroppedFiles {
  const result: DroppedFiles = { files: [], directories: [] };
  if (!data) return result;
  const items = data.items;
  if (items && items.length > 0) {
    for (let i = 0; i < items.length; i++) {
      const item = items[i];
      if (!item || item.kind !== 'file') continue;
      const entry = typeof item.webkitGetAsEntry === 'function' ? item.webkitGetAsEntry() : null;
      const file = item.getAsFile();
      if (entry?.isDirectory) {
        result.directories.push(entry.name || file?.name || '');
        continue;
      }
      if (file) result.files.push(file);
    }
    return result;
  }
  const files = data.files;
  if (files) {
    for (let i = 0; i < files.length; i++) {
      if (files[i]) result.files.push(files[i]);
    }
  }
  return result;
}

export function splitBySizeLimit<T extends { size: number }>(
  files: T[],
  limitBytes: number,
): { accepted: T[]; oversized: T[] } {
  const accepted: T[] = [];
  const oversized: T[] = [];
  for (const file of files) {
    (file.size > limitBytes ? oversized : accepted).push(file);
  }
  return { accepted, oversized };
}

/** Name to send for a file; clipboard bitmaps can arrive without one. */
export function uploadFileName(file: { name?: string; type?: string }): string {
  if (file.name) return file.name;
  const subtype = (file.type || '').split('/')[1]?.split(/[+;]/)[0];
  return file.type?.startsWith('image/') && subtype ? `clipboard.${subtype}` : 'clipboard.bin';
}

/** Server paths typed into the terminal, each shell-quoted when needed and space-separated. */
export function formatUploadedPathsForTerminal(paths: string[]): string {
  return paths.map((p) => formatUploadedPathForTerminal(p)).join('');
}

/** Banner text for file `index` of `count`; `fraction` is the share of its request sent (0–1). */
export function describeUploadProgress(
  name: string,
  index: number,
  count: number,
  fraction: number,
  size: number,
): string {
  const counter = count > 1 ? ` (${index + 1}/${count})` : '';
  const pct = Number.isFinite(fraction) ? Math.min(100, Math.max(0, Math.floor(fraction * 100))) : 0;
  return `正在上传 ${name}${counter} · ${pct}% / ${formatBytes(size)}`;
}

export function joinNamesForToast(names: string[], max = 3): string {
  const shown = names.slice(0, max).map((n) => n || '(未命名)');
  return names.length > max ? `${shown.join('、')} 等 ${names.length} 个` : shown.join('、');
}
